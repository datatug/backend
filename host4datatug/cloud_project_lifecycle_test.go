// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/sneat-co/contactus/backend/dto4contactus"
	"github.com/sneat-co/sneat-core-modules/invitus/facade4invitus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestCloudProjectLifecycleBindsCorePorts(t *testing.T) {
	options := CloudProjectLifecycle()
	if _, ok := options.Invites.(*facade4invitus.SpaceInvites); !ok || options.Spaces == nil || options.Members == nil {
		t.Fatalf("options = %+v", options)
	}
	original := deleteCoreSpace
	t.Cleanup(func() { deleteCoreSpace = original })
	var got dto4spaceus.SpaceRequest
	refused := errors.New("refused")
	deleteCoreSpace = func(_ facade.ContextWithUser, request dto4spaceus.SpaceRequest) error {
		got = request
		return refused
	}
	if err := options.Spaces.DeleteCloudProjectSpace(facade.NewContextWithUserID(context.Background(), "u1"), "space1"); !errors.Is(err, refused) || got.SpaceID != "space1" {
		t.Fatalf("delete = %v, request = %+v", err, got)
	}
	originalRemove := removeContactusSpaceMember
	t.Cleanup(func() { removeContactusSpaceMember = originalRemove })
	var removed dto4contactus.ContactRequest
	removeContactusSpaceMember = func(_ facade.ContextWithUser, request dto4contactus.ContactRequest) error {
		removed = request
		return refused
	}
	if err := options.Members.RemoveSpaceMember(facade.NewContextWithUserID(context.Background(), "u1"), "space1", "c1"); !errors.Is(err, refused) || removed.SpaceID != "space1" || removed.ContactID != "c1" {
		t.Fatalf("remove = %v, request = %+v", err, removed)
	}
}

type brokenGetDB struct{ dal.DB }

func (brokenGetDB) Get(context.Context, record.Record) error { return errors.New("down") }

// Core answers not_owner for a missing Space: a Space an earlier call already
// deleted is done; an existing one, or an unreadable one, stays refused.
func TestCloudProjectSpaceDeleterTreatsAGoneSpaceAsDone(t *testing.T) {
	original := deleteCoreSpace
	t.Cleanup(func() { deleteCoreSpace = original })
	deleteCoreSpace = func(facade.ContextWithUser, dto4spaceus.SpaceRequest) error {
		return facade4spaceus.ErrDeleteSpaceNotOwner
	}
	db := sneatcoretesting.NewMemoryDB()
	user := func(db dal.DB) facade.ContextWithUser {
		ctx := context.Background()
		if db != nil {
			ctx = facade.WithSneatDB(ctx, db)
		}
		return facade.NewContextWithUserID(ctx, "u1")
	}
	deleter := CloudProjectLifecycle().Spaces
	if err := deleter.DeleteCloudProjectSpace(user(db), "space1"); err != nil {
		t.Fatalf("gone Space = %v", err)
	}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(record.NewKeyWithID("spaces", "space1"), &map[string]any{"title": "S"}))
	}); err != nil {
		t.Fatal(err)
	}
	for name, ctx := range map[string]facade.ContextWithUser{"existing Space": user(db), "unreadable Space": user(brokenGetDB{db}), "no database": facade.NewContextWithUserID(facade.WithSneatDBProvider(context.Background(), func(context.Context) (dal.DB, error) { return nil, errors.New("none") }), "u1")} {
		if err := deleter.DeleteCloudProjectSpace(ctx, "space1"); !errors.Is(err, facade4spaceus.ErrDeleteSpaceNotOwner) {
			t.Errorf("%s = %v", name, err)
		}
	}
}
