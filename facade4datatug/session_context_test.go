package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/sneat-co/sneat-go-core/facade"
	"reflect"
	"testing"
)

func TestSessionContextAdmissionRequiresCurrentAssignedProjectContact(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	ctx := context.Background()
	created, err := service.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	if err = service.AuthorizeSessionContextProject(ctx, "actor", created.SpaceID, created.ProjectID); err != nil {
		t.Fatal(err)
	}
	if err = service.AuthorizeSessionContextProject(ctx, "unassigned", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("unassigned admission=%v", err)
	}
	contact, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef(created.SpaceID, "owner-contact"))
	var current projectContactFixture
	if err = db.Get(ctx, record.NewRecordWithData(contact.Key(), &current)); err != nil {
		t.Fatal(err)
	}
	current.Active = false
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(contact.Key(), &current))
	}); err != nil {
		t.Fatal(err)
	}
	if err = service.AuthorizeSessionContextProject(ctx, "actor", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("revoked admission=%v", err)
	}
	if err = service.AuthorizeSessionContextProject(ctx, "actor", created.SpaceID, "../foreign"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("foreign project=%v", err)
	}
	if err = (*SharedProjectService)(nil).AuthorizeSessionContextProject(ctx, "actor", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("absent service=%v", err)
	}
}

func TestSessionContextDemoEnvironmentsRequirePinnedAdmissionAndCurrentContact(t *testing.T) {
	db, detective := demoActivationFixture(t, demoPersonalOwner{}, true)
	ctx := facade.NewContextWithUserID(context.Background(), "actor")
	ref, err := detective.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "session-demo"})
	if err != nil {
		t.Fatal(err)
	}
	service := detective.project
	read := func(actor string) ([]string, error) {
		return service.SessionContextDemoEnvironments(ctx, actor, ref.SpaceID, ref.ProjectID)
	}
	environments, err := read("actor")
	if err != nil || !reflect.DeepEqual(environments, []string{"demo"}) {
		t.Fatalf("admitted environments=%v err=%v", environments, err)
	}
	environments[0] = "mutated"
	if again, err := read("actor"); err != nil || !reflect.DeepEqual(again, []string{"demo"}) {
		t.Fatalf("copy=%v err=%v", again, err)
	}
	if envs, err := read("other"); err == nil || len(envs) > 0 {
		t.Fatalf("wrong actor=%v err=%v", envs, err)
	}
	admissionRecord, admission := models4datatug.NewDetectiveDemoAdmissionRecord(ref.SpaceID, ref.ProjectID)
	if err := db.Get(ctx, admissionRecord); err != nil {
		t.Fatal(err)
	}
	store := func() {
		t.Helper()
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, admissionRecord) }); err != nil {
			t.Fatal(err)
		}
	}
	admission.TemplateCommit = "unreviewed-template"
	store()
	if envs, err := read("actor"); err == nil || len(envs) > 0 {
		t.Fatalf("changed template=%v err=%v", envs, err)
	}
	admission.TemplateCommit = template4datatug.DemoProjectCommit
	for _, envs := range [][]string{nil, {""}, {"demo", "demo"}, {"../foreign"}} {
		admission.Environments = envs
		store()
		if got, err := read("actor"); err == nil || len(got) > 0 {
			t.Fatalf("invalid environments=%v got=%v err=%v", envs, got, err)
		}
	}
	admission.Environments = []string{"demo"}
	store()
	contact, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef(ref.SpaceID, "owner-contact"))
	var current projectContactFixture
	if err := db.Get(ctx, record.NewRecordWithData(contact.Key(), &current)); err != nil {
		t.Fatal(err)
	}
	current.Active = false
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(contact.Key(), &current))
	}); err != nil {
		t.Fatal(err)
	}
	if envs, err := read("actor"); err == nil || len(envs) > 0 {
		t.Fatalf("revoked=%v err=%v", envs, err)
	}
}

func TestSessionContextDemoEnvironmentsDoNotGrantOrdinaryProjects(t *testing.T) {
	_, service := sharedProjectQueryServiceFixture(t)
	ctx := context.Background()
	created, err := service.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{created.ProjectID, "missing-admission"} {
		envs, err := service.SessionContextDemoEnvironments(ctx, "actor", created.SpaceID, project)
		if err != nil || len(envs) != 0 {
			t.Fatalf("non-demo=%s environments=%v err=%v", project, envs, err)
		}
	}
	if envs, err := (*SharedProjectService)(nil).SessionContextDemoEnvironments(ctx, "actor", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) || len(envs) != 0 {
		t.Fatalf("nil service=%v err=%v", envs, err)
	}
	if envs, err := service.SessionContextDemoEnvironments(ctx, "", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) || len(envs) != 0 {
		t.Fatalf("empty actor=%v err=%v", envs, err)
	}
	noLinksService := *service
	noLinksService.ownerLinks = nil
	if envs, err := noLinksService.SessionContextDemoEnvironments(ctx, "actor", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) || len(envs) != 0 {
		t.Fatalf("nil ownerLinks=%v err=%v", envs, err)
	}
}
