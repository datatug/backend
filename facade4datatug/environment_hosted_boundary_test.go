package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
	"strings"
	"testing"
	"time"
)

func hostedEnvironmentFixture(t *testing.T) (dal.DB, *SharedProjectService, dto.EnvironmentState) {
	t.Helper()
	db, s := sharedProjectQueryServiceFixture(t)
	created, err := s.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	state, err := s.ReadEnvironmentState(context.Background(), "actor", dto.EnvironmentScope{StoreID: "firestore", ProjectID: created.ProjectID, SpaceID: &created.SpaceID})
	if err != nil {
		t.Fatal(err)
	}
	return db, s, *state
}
func TestEnvironmentHostedInvalidScopeAndIDCollision(t *testing.T) {
	for _, name := range []string{"世界", "QA", "Q A", "---", strings.Repeat("a", 100)} {
		id := environmentNewID(name, []dto.EnvironmentBrief{{ID: "qa"}})
		if id == "" || id == "qa" || len(id) > 113 {
			t.Fatalf("identity %q %q", name, id)
		}
	}
	_, s, state := hostedEnvironmentFixture(t)
	for _, mode := range []string{"store", "authority", "space", "project", "branch"} {
		scope := state.Scope
		switch mode {
		case "store":
			scope.StoreID = "github"
		case "authority":
			scope.AuthorityID = "foreign"
		case "space":
			scope.SpaceID = nil
		case "project":
			scope.ProjectID = "../bad"
		case "branch":
			v := "work"
			scope.Branch = &v
		}
		if _, err := s.ReadEnvironmentState(context.Background(), "actor", scope); !errors.Is(err, ErrEnvironmentInvalid) {
			t.Fatal(err)
		}
		if _, err := s.SaveEnvironmentOrder(context.Background(), "actor", dto.SaveEnvironmentOrderRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: scope, IfRevision: "x"}}); !errors.Is(err, ErrEnvironmentInvalid) {
			t.Fatal(err)
		}
		if _, err := s.EnvironmentOperationStatus(context.Background(), "actor", dto.EnvironmentOperationStatusRequest{Scope: scope}); !errors.Is(err, ErrEnvironmentInvalid) {
			t.Fatal(err)
		}
	}
	if _, err := s.ReadEnvironmentState(context.Background(), "", state.Scope); err == nil {
		t.Fatal("empty actor accepted")
	}
	if _, err := s.CreateEnvironment(context.Background(), "actor", dto.CreateEnvironmentRequest{Name: ""}); err == nil {
		t.Fatal("blank name accepted")
	}
	if _, err := s.SaveEnvironmentOrder(context.Background(), "actor", dto.SaveEnvironmentOrderRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: "wrong"}}); !errors.Is(err, ErrEnvironmentOperationConflict) {
		t.Fatal(err)
	}
	if _, err := hostedEnvironmentState("actor", state.Scope, &models4datatug.SharedEnvironmentMetadata{}, []dto.EnvironmentBrief{{ID: string([]byte{255})}}, true); err == nil {
		t.Fatal("invalid membership admitted")
	}
}
func TestEnvironmentHostedDemoAdmissionAndReceiptTamper(t *testing.T) {
	ctx := context.Background()
	db, s, state := hostedEnvironmentFixture(t)
	projectRecord, linked := models4datatug.NewSharedLinkedProjectRecord(*state.Scope.SpaceID, state.Scope.ProjectID)
	if err := db.Get(ctx, projectRecord); err != nil || linked.Created == nil {
		t.Fatalf("project creation metadata: %v", err)
	}
	demoRecord, demo := models4datatug.NewDetectiveDemoAdmissionRecord(*state.Scope.SpaceID, state.Scope.ProjectID)
	*demo = models4datatug.DetectiveDemoAdmission{Version: 1, SpaceID: *state.Scope.SpaceID, ProjectID: state.Scope.ProjectID, ActorID: "actor", CreatedAt: linked.Created.At, TemplateCommit: template4datatug.DemoProjectCommit, Environments: []string{"training"}}
	set := func(r record.Record) {
		t.Helper()
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
			t.Fatal(err)
		}
	}
	readDemo := func() ([]dto.EnvironmentBrief, error) {
		var out []dto.EnvironmentBrief
		err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			var e error
			out, e = readHostedEnvironments(ctx, tx, state.Scope, nil)
			return e
		})
		return out, err
	}
	set(demoRecord)
	visible, err := readDemo()
	if err != nil || len(visible) != 1 || visible[0].ID != "training" {
		t.Fatalf("demo %+v %v", visible, err)
	}

	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		root, _ := models4datatug.NewSharedProjectRecord(*state.Scope.SpaceID, state.Scope.ProjectID)
		store, e := dalgostore.NewProjectItemsStore(tx, state.Scope.ProjectID, root.Key())
		if e != nil {
			return e
		}
		env := new(datatug.Environment)
		env.ID = "training"
		env.Title = "Training"
		return store.SaveEnvironment(ctx, env)
	}); err != nil {
		t.Fatal(err)
	}
	if list, e := readDemo(); e != nil || len(list) != 1 {
		t.Fatalf("virtual and stored identity duplicated %+v %v", list, e)
	}
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		root, _ := models4datatug.NewSharedProjectRecord(*state.Scope.SpaceID, state.Scope.ProjectID)
		return tx.Delete(ctx, record.NewKeyWithParentAndID(root.Key(), "environments", "training"))
	}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"invalid-id", "version"} {
		old := *demo
		if mode == "invalid-id" {
			demo.Environments = []string{"../bad"}
		} else {
			demo.Version = 2
		}
		set(demoRecord)
		if _, err = readDemo(); !errors.Is(err, ErrEnvironmentInvalid) {
			t.Fatalf("demo %s %v", mode, err)
		}
		*demo = old
		set(demoRecord)
	}
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, demoRecord.Key()) }); err != nil {
		t.Fatal(err)
	}
	request := dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111"}, Name: "training"}
	if _, err = s.CreateEnvironment(ctx, "actor", request); err != nil {
		t.Fatal(err)
	}
	receipt, op := models4datatug.NewEnvironmentOperationRecord("actor", request.OperationID)
	if err = db.Get(ctx, receipt); err != nil {
		t.Fatal(err)
	}
	statusRequest := dto.EnvironmentOperationStatusRequest{Scope: state.Scope, OperationID: request.OperationID}
	for _, mode := range []string{"actor", "time", "expired"} {
		old := *op
		switch mode {
		case "actor":
			op.ActorID = "other"
		case "time":
			op.Result.ReplayUntil = "bad"
		case "expired":
			op.Result.ReplayUntil = sharedTestTime.Add(-time.Hour).Format(time.RFC3339Nano)
		}
		set(receipt)
		got, e := s.EnvironmentOperationStatus(ctx, "actor", statusRequest)
		if mode == "expired" {
			if e != nil || got.Status != "expired" {
				t.Fatalf("expiry %+v %v", got, e)
			}
		} else if e == nil {
			t.Fatal("bad receipt accepted")
		}
		if _, e = s.CreateEnvironment(ctx, "actor", request); e == nil {
			t.Fatal("bad retry accepted")
		}
		*op = old
		set(receipt)
	}
	latest, err := s.ReadEnvironmentState(ctx, "actor", state.Scope)
	if err != nil {
		t.Fatal(err)
	}
	request.IfRevision = latest.Revision
	request.OperationID = latest.ScopeBinding + ".22222222-2222-4222-8222-222222222222"
	request.Name = "training"
	if _, err = s.CreateEnvironment(ctx, "actor", request); !errors.Is(err, ErrEnvironmentDuplicate) {
		t.Fatalf("duplicate %v", err)
	}
	if _, err = s.SaveEnvironmentOrder(ctx, "actor", dto.SaveEnvironmentOrderRequest{EnvironmentMutation: request.EnvironmentMutation, EnvironmentOrder: []string{"foreign"}}); !errors.Is(err, ErrEnvironmentInvalid) {
		t.Fatal(err)
	}
}

func TestEnvironmentHostedOpaquePresentationIsValidated(t *testing.T) {
	ctx := context.Background()
	db, _, state := hostedEnvironmentFixture(t)
	for _, body := range []string{`{"id":"qa","title":"QA","presentation":7}`, `{"id":"qa","title":"QA","presentation":{"icon":"flask","tone":"blue"}}`} {
		var env datatug.Environment
		if err := json.Unmarshal([]byte(body), &env); err != nil {
			t.Fatal(err)
		}
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			root, _ := models4datatug.NewSharedProjectRecord(*state.Scope.SpaceID, state.Scope.ProjectID)
			store, e := dalgostore.NewProjectItemsStore(tx, state.Scope.ProjectID, root.Key())
			if e != nil {
				return e
			}
			return store.SaveEnvironment(ctx, &env)
		}); err != nil {
			t.Fatal(err)
		}
		var list []dto.EnvironmentBrief
		err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			var e error
			list, e = readHostedEnvironments(ctx, tx, state.Scope, nil)
			return e
		})
		if strings.Contains(body, `"presentation":7`) {
			if !errors.Is(err, ErrEnvironmentInvalid) {
				t.Fatalf("opaque malformed presentation accepted %+v %v", list, err)
			}
		} else if err != nil || len(list) != 1 || list[0].Presentation == nil || list[0].Presentation.Icon != "flask" {
			t.Fatalf("presentation lost %+v %v", list, err)
		}
	}
	bad := state.Scope
	bad.ProjectID = "../bad"
	if err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := readHostedEnvironments(ctx, tx, bad, nil)
		return e
	}); err == nil {
		t.Fatal("unscoped asset store accepted")
	}
}

func TestEnvironmentOrderUsesProjectMetadataSnapshot(t *testing.T) {
	ctx := context.Background()
	db, _, state := hostedEnvironmentFixture(t)
	if err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		out, e := orderedProjectEnvironmentsInTx(ctx, tx, *state.Scope.SpaceID, state.Scope.ProjectID, []string{"prod", "dev"})
		if e != nil || len(out) != 2 || out[0] != "dev" {
			t.Fatalf("order %v %v", out, e)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := orderedProjectEnvironmentsInTx(ctx, environmentFaultRead{tx, &environmentFault{at: 1}}, *state.Scope.SpaceID, state.Scope.ProjectID, nil)
		return e
	})
	if !errors.Is(err, errEnvironmentStorageOutage) {
		t.Fatalf("order outage hidden %v", err)
	}
}
