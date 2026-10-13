package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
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
