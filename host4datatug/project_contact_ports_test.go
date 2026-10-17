// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/briefs4contactus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"github.com/strongo/strongoapp/person"
	"github.com/strongo/strongoapp/with"
)

const (
	projectContactTestID = "shared_contact"
	projectActorTestID   = "project_actor"
	projectSpaceTestID   = "project_space"
)

func TestProjectContactsBindCurrentCreatorAndFullContact(t *testing.T) {
	db, ctx := projectContactFixture(t)
	seedProjectOwnerContact(t, db, dbmodels.StatusActive, projectActorTestID)
	port := ProjectContacts()
	binding := facade4datatug.SharedProjectCreateBinding{ActorID: projectActorTestID, SpaceID: projectSpaceTestID}
	if err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		ref, err := port.ResolveProjectOwnerContact(txCtx, tx, binding)
		if err != nil {
			return err
		}
		if ref.SpaceID != projectSpaceTestID || ref.ItemRef.ExtID != const4contactus.ExtensionID || ref.ItemRef.Collection != "contacts" || ref.ItemRef.ItemID != projectContactTestID {
			t.Fatalf("resolved wrong contact: %+v", ref)
		}
		state, err := port.ReadCurrentProjectContact(txCtx, tx, ref)
		if err != nil || !state.Exists || !state.Active || state.UserID != projectActorTestID {
			t.Fatalf("full contact state = %+v, %v", state, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectContactsResolveRealFreshSpaceCreator(t *testing.T) {
	registerContactusForPlanTests()
	db, ctx := projectContactFixture(t)
	created, err := facade4spaceus.CreateSpace(ctx, dto4spaceus.CreateSpaceRequest{
		Type: coretypes.SpaceTypeGroup, Title: "New project workspace", RequestID: "project-workspace",
	})
	if err != nil || !created.Created {
		t.Fatalf("create real Space: created=%v error=%v", created.Created, err)
	}
	binding := facade4datatug.SharedProjectCreateBinding{ActorID: projectActorTestID, SpaceID: string(created.Space.ID)}
	if err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		ref, err := ProjectContacts().ResolveProjectOwnerContact(txCtx, tx, binding)
		if err != nil {
			return err
		}
		state, err := ProjectContacts().ReadCurrentProjectContact(txCtx, tx, ref)
		if err != nil || !state.Exists || !state.Active || state.UserID != projectActorTestID {
			t.Fatalf("real fresh Space creator contact = %+v, %v", state, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectContactsRefuseUnboundActorAndInactiveFullContact(t *testing.T) {
	db, ctx := projectContactFixture(t)
	seedProjectOwnerContact(t, db, dbmodels.StatusArchived, projectActorTestID)
	port := ProjectContacts()
	binding := facade4datatug.SharedProjectCreateBinding{ActorID: projectActorTestID, SpaceID: projectSpaceTestID}
	if err := db.RunReadonlyTransaction(context.Background(), func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := port.ResolveProjectOwnerContact(txCtx, tx, binding)
		if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("unbound context error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadonlyTransaction(facade.NewContextWithUserID(ctx, "another-actor"), func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := port.ResolveProjectOwnerContact(txCtx, tx, binding)
		if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("different actor error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		ref, err := port.ResolveProjectOwnerContact(txCtx, tx, binding)
		if err != nil {
			return err
		}
		state, err := port.ReadCurrentProjectContact(txCtx, tx, ref)
		if err != nil || !state.Exists || state.Active || state.UserID != projectActorTestID {
			t.Fatalf("archived contact state = %+v, %v", state, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectContactsRefuseStaleSpaceBriefAndReturnMissingFullRecord(t *testing.T) {
	db, ctx := projectContactFixture(t)
	port := ProjectContacts()
	binding := facade4datatug.SharedProjectCreateBinding{ActorID: projectActorTestID, SpaceID: projectSpaceTestID}
	if err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := port.ResolveProjectOwnerContact(txCtx, tx, binding)
		if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("missing Contactus brief error = %v", err)
		}
		ref := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(projectSpaceTestID), ItemRef: coretypes.ItemRef{ExtID: const4contactus.ExtensionID, Collection: "contacts", ItemID: projectContactTestID}}
		state, err := port.ReadCurrentProjectContact(txCtx, tx, ref)
		if err != nil || state.Exists || state.Active || state.UserID != "" {
			t.Fatalf("missing full record state = %+v, %v", state, err)
		}
		ref.ItemRef.ItemID = "shared-contact"
		if _, err := port.ReadCurrentProjectContact(txCtx, tx, ref); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("invalid Contactus key error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seedProjectOwnerContact(t, db, dbmodels.StatusActive, "different_user")
	if err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := port.ResolveProjectOwnerContact(txCtx, tx, binding)
		if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("stale brief user error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func seedProjectOwnerContact(t *testing.T, db dal.DB, status dbmodels.Status, userID string) {
	t.Helper()
	actor := dbo4userus.NewUserEntry(projectActorTestID)
	if err := db.Get(context.Background(), actor.Record); err != nil {
		t.Fatal(err)
	}
	brief := actor.Data.ContactBrief
	brief.UserID = userID
	brief.Roles = []string{const4contactus.SpaceMemberRoleMember, const4contactus.SpaceMemberRoleOwner}
	spaceContacts := dal4contactus.NewContactusSpaceEntry(coretypes.SpaceID(projectSpaceTestID))
	spaceContacts.Data.AddContact(projectContactTestID, &brief)
	contact := dal4contactus.NewContactEntry(coretypes.SpaceID(projectSpaceTestID), projectContactTestID)
	contact.Data.ContactBrief = brief
	contact.Data.Status = status
	contact.Data.RelatedIDs = []string{contract4linkage.NoRelatedID}
	contact.Data.CreatedAt = time.Now().UTC()
	contact.Data.CreatedBy = projectActorTestID
	if err := db.RunReadwriteTransaction(context.Background(), func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.InsertMulti(txCtx, []record.Record{spaceContacts.Record, contact.Record})
	}); err != nil {
		t.Fatal(err)
	}
}

func projectContactFixture(t *testing.T) (dal.DB, facade.ContextWithUser) {
	t.Helper()
	db := sneatcoretesting.NewMemoryDB()
	now := time.Now().UTC()
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(projectSpaceTestID))
	space.Data.Type = coretypes.SpaceTypeGroup
	space.Data.Status = dbmodels.StatusActive
	space.Data.Title = "Project Space"
	space.Data.UserIDs = []string{projectActorTestID}
	space.Data.Version = 1
	space.Data.CreatedBy, space.Data.UpdatedBy = projectActorTestID, projectActorTestID
	space.Data.CreatedAt, space.Data.UpdatedAt = now, now
	user := dbo4userus.NewUserEntry(projectActorTestID)
	user.Data.Type = briefs4contactus.ContactTypePerson
	user.Data.Status = dbmodels.StatusActive
	user.Data.Names = &person.NameFields{FirstName: "Project", LastName: "Actor"}
	user.Data.Gender = "unknown"
	user.Data.AgeGroup = "unknown"
	user.Data.CountryID = with.UnknownCountryID
	user.Data.CreatedBy, user.Data.CreatedAt = projectActorTestID, now
	user.Data.Created = dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "unit-test", RemoteAddr: "127.0.0.1"}}
	user.Data.SetSpaceBrief(space.ID, &dbo4userus.UserSpaceBrief{SpaceBrief: space.Data.SpaceBrief, UserContactID: projectContactTestID, Roles: []string{const4contactus.SpaceMemberRoleOwner}})
	if err := db.RunReadwriteTransaction(context.Background(), func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.InsertMulti(txCtx, []record.Record{space.Record, user.Record})
	}); err != nil {
		t.Fatal(err)
	}
	return db, facade.NewContextWithUserID(facade.WithSneatDB(context.Background(), db), projectActorTestID)
}
