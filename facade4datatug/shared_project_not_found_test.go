package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

// seedSpaceDirectoryMember makes userID an active member of spaceID, the proof
// nativeDirectoryMember reads.
func seedSpaceDirectoryMember(t *testing.T, db dal.DB, spaceID, userID string) {
	t.Helper()
	spaceData := guardRemainingSpace(spaceID)
	spaceData.UserIDs = []string{userID}
	userData := guardRemainingUser(userID)
	userData.SpaceIDs = []string{spaceID}
	userData.Spaces = map[string]*dbo4userus.UserSpaceBrief{spaceID: {SpaceBrief: spaceData.SpaceBrief, UserContactID: "membercontact", Roles: []string{"member"}}}
	contact := dal4contactus.NewContactEntry(coretypes.SpaceID(spaceID), "membercontact")
	contact.Data.ContactBrief = userData.ContactBrief
	contact.Data.CreatedAt, contact.Data.CreatedBy = time.Now().UTC(), "owner"
	contact.Data.RelatedIDs = []string{"-"}
	contact.Data.Status = dbmodels.StatusActive
	contact.Data.UserID = userID
	contact.Data.Roles = []string{"member"}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, []record.Record{
			record.NewRecordWithData(dbo4userus.NewUserEntry(userID).Record.Key(), userData),
			record.NewRecordWithData(dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(spaceID)).Record.Key(), spaceData),
			contact.Record,
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSharedProjectMissingProjectIsNotFoundOnlyForSpaceMembers(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	seedSpaceDirectoryMember(t, db, created.SpaceID, "spacemember")
	const missing = "missing-project"
	reads := map[string]func(actor, project string) error{
		"project_summary": func(actor, project string) error {
			_, err := service.ReadSharedProjectSummary(context.Background(), actor, created.SpaceID, project)
			return err
		},
		"all_queries": func(actor, project string) error {
			_, err := service.ListSharedProjectQueries(context.Background(), actor, created.SpaceID, project)
			return err
		},
		"capabilities": func(actor, project string) error {
			_, err := service.SharedProjectQueryCapabilities(context.Background(), actor, created.SpaceID, project)
			return err
		},
		"connection_catalog": func(actor, project string) error {
			_, err := service.ReadProjectConnectionCatalog(context.Background(), actor, created.SpaceID, project)
			return err
		},
		"environments_state": func(actor, project string) error {
			spaceID := created.SpaceID
			_, err := service.ReadEnvironmentState(context.Background(), actor, dto.EnvironmentScope{StoreID: models4datatug.FirestoreStoreID, ProjectID: project, SpaceID: &spaceID})
			return err
		},
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			// A Space member learns the project is gone; the original
			// not-found stays in the chain for record.IsNotFound callers.
			if err := read("spacemember", missing); !errors.Is(err, ErrSharedProjectNotFound) || !record.IsNotFound(err) || errors.Is(err, ErrSharedProjectUnauthorized) {
				t.Fatalf("member missing project error = %v", err)
			}
			// A non-member gets the denial an existing project gives them,
			// so a 404 never discloses absence outside the Space.
			missingErr := read("stranger", missing)
			if !errors.Is(missingErr, ErrSharedProjectUnauthorized) || errors.Is(missingErr, ErrSharedProjectNotFound) {
				t.Fatalf("non-member missing project error = %v", missingErr)
			}
			if existingErr := read("stranger", created.ProjectID); !errors.Is(existingErr, ErrSharedProjectUnauthorized) {
				t.Fatalf("non-member existing project error = %v", existingErr)
			}
			// A member with no project role on an existing project is still
			// denied, not told the project is missing.
			if err := read("spacemember", created.ProjectID); errors.Is(err, ErrSharedProjectNotFound) {
				t.Fatalf("existing project reported missing: %v", err)
			}
		})
	}
}

func TestNativeDirectoryMemberDeniesKeysTheConstructorsReject(t *testing.T) {
	db, _ := sharedProjectQueryServiceFixture(t)
	if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		// "nonexistent-space" passes the project identifier grammar but not
		// the Space key's, whose constructor would panic.
		_, err := nativeDirectoryMember(ctx, tx, "nonexistent-space", "actor")
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "denied" {
			t.Fatalf("hyphenated Space error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	spaceData := guardRemainingSpace("space")
	spaceData.UserIDs = []string{"hyphenmember"}
	userData := guardRemainingUser("hyphenmember")
	userData.SpaceIDs = []string{"space"}
	userData.Spaces = map[string]*dbo4userus.UserSpaceBrief{"space": {SpaceBrief: spaceData.SpaceBrief, UserContactID: "member-contact", Roles: []string{"member"}}}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, []record.Record{record.NewRecordWithData(dbo4userus.NewUserEntry("hyphenmember").Record.Key(), userData), record.NewRecordWithData(dbo4spaceus.NewSpaceEntry("space").Record.Key(), spaceData)})
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := nativeDirectoryMember(ctx, tx, "space", "hyphenmember")
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "denied" {
			t.Fatalf("hyphenated contact error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSharedProjectMissingProjectKeepsMembershipStorageFailureRetryable(t *testing.T) {
	db, _ := sharedProjectQueryServiceFixture(t)
	seedSpaceDirectoryMember(t, db, "space", "spacemember")
	contacts := dal4contactus.NewContactEntry("space", "membercontact").Record.Key().Collection()
	failing := guardRemainingReadErrorDB{DB: db, collections: map[string]bool{contacts: true}}
	if err := failing.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		err := missingSharedProjectError(ctx, tx, "spacemember", "space", record.ErrRecordNotFound)
		if err == nil || errors.Is(err, ErrSharedProjectUnauthorized) || errors.Is(err, ErrSharedProjectNotFound) {
			t.Fatalf("membership storage failure error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
