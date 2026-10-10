// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestNativeProjectRoleManagerUsesOneVerifiedCurrentOwnerContact(t *testing.T) {
	manager, err := NewNativeProjectRoleManager(activityActorVerifierFunc(func(_ context.Context, tx dal.ReadTransaction, actor string) error {
		if tx == nil || actor != "owner-user" {
			return errors.New("actor is not authenticated")
		}
		if _, writable := tx.(dal.WriteSession); writable {
			return errors.New("actor verifier received writable transaction")
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	contact := roleContact("owner-contact", true, true, "owner-user")

	for _, test := range []struct {
		name     string
		evidence []ProjectRoleEvidence
		actor    string
		wantErr  bool
	}{
		{name: "current project owner", evidence: []ProjectRoleEvidence{{Contact: contact, Roles: []string{"owner"}}}, actor: "owner-user"},
		{name: "viewer cannot manage", evidence: []ProjectRoleEvidence{{Contact: contact, Roles: []string{"viewer"}}}, actor: "owner-user", wantErr: true},
		{name: "contributor cannot manage", evidence: []ProjectRoleEvidence{{Contact: contact, Roles: []string{"contributor"}}}, actor: "owner-user", wantErr: true},
		{name: "separate roles are not unioned", evidence: []ProjectRoleEvidence{{Contact: contact, Roles: []string{"viewer"}}, {Contact: roleContact("other-owner-contact", true, true, "owner-user"), Roles: []string{"contributor"}}}, actor: "owner-user", wantErr: true},
		{name: "unknown role fails closed", evidence: []ProjectRoleEvidence{{Contact: contact, Roles: []string{"administrator"}}}, actor: "owner-user", wantErr: true},
		{name: "inactive actor contact refused", evidence: []ProjectRoleEvidence{{Contact: roleContact("owner-contact", true, false, "owner-user"), Roles: []string{"owner"}}}, actor: "owner-user", wantErr: true},
		{name: "body actor must match verified request", evidence: []ProjectRoleEvidence{{Contact: roleContact("owner-contact", true, true, "other-user"), Roles: []string{"owner"}}}, actor: "other-user", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			withRoleAuthorizationTx(t, func(tx dal.ReadTransaction) {
				request := roleAuthorization(test.actor, test.evidence)
				err := manager.AuthorizeProjectRoleMutation(context.Background(), tx, request)
				if test.wantErr != errors.Is(err, ErrSharedProjectUnauthorized) {
					t.Fatalf("manager error = %v, wantErr=%v", err, test.wantErr)
				}
			})
		})
	}
}

func TestNativeProjectContactRoleTargetRequiresClaimedAddsAndStrictStaleRemoval(t *testing.T) {
	actor := activityActorVerifierFunc(func(_ context.Context, tx dal.ReadTransaction, actor string) error {
		if tx == nil || actor != "owner-user" {
			return errors.New("actor is not authenticated")
		}
		if _, writable := tx.(dal.WriteSession); writable {
			return errors.New("actor verifier received writable transaction")
		}
		return nil
	})
	state := roleContact("assigned", true, true, "invitee-user")
	contacts := businessActivityContactReaderFunc(func(_ context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
		if tx == nil || ref != state.Ref {
			return ProjectContactState{}, ErrSharedProjectUnauthorized
		}
		if _, writable := tx.(dal.WriteSession); writable {
			return ProjectContactState{}, ErrSharedProjectUnauthorized
		}
		return state, nil
	})
	targets, err := NewNativeProjectContactRoleTarget(contacts, actor)
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name     string
		contact  ProjectContactState
		before   []string
		proposed []string
		wantErr  bool
	}{
		{name: "active claimed nonmember may be assigned", contact: state, before: nil, proposed: []string{"viewer"}},
		{name: "active contact can replace a role", contact: state, before: []string{"viewer"}, proposed: []string{"contributor"}},
		{name: "unclaimed contact cannot receive role", contact: roleContact("assigned", true, true, ""), before: nil, proposed: []string{"viewer"}, wantErr: true},
		{name: "inactive contact cannot receive role", contact: roleContact("assigned", true, false, "invitee-user"), before: nil, proposed: []string{"viewer"}, wantErr: true},
		{name: "missing contact cannot receive role", contact: roleContact("assigned", false, false, ""), before: nil, proposed: []string{"viewer"}, wantErr: true},
		{name: "stale contact strict subset cleanup", contact: roleContact("assigned", true, false, "invitee-user"), before: []string{"viewer", "contributor"}, proposed: []string{"viewer"}},
		{name: "missing contact strict subset cleanup", contact: roleContact("assigned", false, false, ""), before: []string{"viewer", "contributor"}, proposed: []string{"viewer"}},
		{name: "stale equal-sized replace refused", contact: roleContact("assigned", true, false, "invitee-user"), before: []string{"viewer"}, proposed: []string{"contributor"}, wantErr: true},
		{name: "unknown role refused", contact: state, before: nil, proposed: []string{"administrator"}, wantErr: true},
		{name: "cross-space target refused", contact: roleContactSpace("other-space", "assigned", true, true, "invitee-user"), before: nil, proposed: []string{"viewer"}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			state = test.contact
			withRoleAuthorizationTx(t, func(tx dal.ReadTransaction) {
				request := roleAuthorization("owner-user", []ProjectRoleEvidence{{Contact: roleContact("owner-contact", true, true, "owner-user"), Roles: []string{"owner"}}})
				change := ProjectContactRoleChange{Contact: test.contact, Before: test.before, Proposed: test.proposed}
				err := targets.AuthorizeProjectContactRoleChange(context.Background(), tx, request, change)
				if test.wantErr != errors.Is(err, ErrSharedProjectUnauthorized) {
					t.Fatalf("target error = %v, wantErr=%v", err, test.wantErr)
				}
			})
		})
	}
}

func TestNativeProjectRoleAuthoritiesRequireTheirPorts(t *testing.T) {
	if _, err := NewNativeProjectRoleManager(nil); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("manager without verified actor port: %v", err)
	}
	if _, err := NewNativeProjectContactRoleTarget(nil, activityActorVerifierFunc(func(context.Context, dal.ReadTransaction, string) error { return nil })); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("target without current contact port: %v", err)
	}
	if _, err := NewNativeProjectContactRoleTarget(businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
		return ProjectContactState{}, nil
	}), nil); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("target without verified actor port: %v", err)
	}
}

func withRoleAuthorizationTx(t *testing.T, run func(dal.ReadTransaction)) {
	t.Helper()
	db := sneatcoretesting.NewMemoryDB()
	if err := db.RunReadwriteTransaction(context.Background(), func(_ context.Context, tx dal.ReadwriteTransaction) error {
		run(sharedProjectReadTransaction{tx})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func roleAuthorization(actor string, contacts []ProjectRoleEvidence) ProjectRoleMutationAuthorization {
	return ProjectRoleMutationAuthorization{
		ActorID:       actor,
		Project:       models4datatug.SharedProjectRef{StoreID: models4datatug.FirestoreStoreID, SpaceID: "space", ProjectID: "project"},
		ActorContacts: contacts,
	}
}

func roleContact(id string, exists, active bool, userID string) ProjectContactState {
	return roleContactSpace("space", id, exists, active, userID)
}

func roleContactSpace(space, id string, exists, active bool, userID string) ProjectContactState {
	return ProjectContactState{
		Ref: contract4linkage.RelationshipEntityRef{
			SpaceID: coretypes.SpaceID(space),
			ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: id},
		},
		Exists: exists, Active: active, UserID: userID,
	}
}
