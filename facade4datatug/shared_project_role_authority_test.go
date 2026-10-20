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

func TestNativeProjectRoleManager_Coverage(t *testing.T) {
	var nilManager *NativeProjectRoleManager
	withRoleAuthorizationTx(t, func(tx dal.ReadTransaction) {
		req := roleAuthorization("user1", nil)
		if err := nilManager.AuthorizeProjectRoleMutation(context.Background(), tx, req); !errors.Is(err, ErrSharedProjectUnavailable) {
			t.Fatalf("expected ErrSharedProjectUnavailable on nil manager, got %v", err)
		}

		emptyMgr := &NativeProjectRoleManager{}
		if err := emptyMgr.AuthorizeProjectRoleMutation(context.Background(), tx, req); !errors.Is(err, ErrSharedProjectUnavailable) {
			t.Fatalf("expected ErrSharedProjectUnavailable on empty manager, got %v", err)
		}

		validMgr, err := NewNativeProjectRoleManager(activityActorVerifierFunc(func(_ context.Context, _ dal.ReadTransaction, _ string) error {
			return nil
		}))
		if err != nil {
			t.Fatal(err)
		}

		// nil ctx
		var nilCtx context.Context
		if err := validMgr.AuthorizeProjectRoleMutation(nilCtx, tx, req); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on nil ctx, got %v", err)
		}
		// nil tx
		if err := validMgr.AuthorizeProjectRoleMutation(context.Background(), nil, req); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on nil tx, got %v", err)
		}

		// empty ActorContacts (len(seen) == 0)
		if err := validMgr.AuthorizeProjectRoleMutation(context.Background(), tx, req); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on empty ActorContacts, got %v", err)
		}

		// Duplicate contact in ActorContacts
		contact := roleContact("c1", true, true, "user1")
		dupReq := roleAuthorization("user1", []ProjectRoleEvidence{
			{Contact: contact, Roles: []string{"owner"}},
			{Contact: contact, Roles: []string{"owner"}},
		})
		if err := validMgr.AuthorizeProjectRoleMutation(context.Background(), tx, dupReq); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on dup contact, got %v", err)
		}

		// Invalid role set (duplicate role in single evidence)
		dupRoleReq := roleAuthorization("user1", []ProjectRoleEvidence{
			{Contact: contact, Roles: []string{"owner", "owner"}},
		})
		if err := validMgr.AuthorizeProjectRoleMutation(context.Background(), tx, dupRoleReq); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on dup role in evidence, got %v", err)
		}

		// Invalid project scope
		badScopeReq := req
		badScopeReq.Project.StoreID = "other_store"
		badScopeReq.ActorContacts = []ProjectRoleEvidence{{Contact: contact, Roles: []string{"owner"}}}
		if err := validMgr.AuthorizeProjectRoleMutation(context.Background(), tx, badScopeReq); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on bad store ID, got %v", err)
		}
	})
}

func TestNativeProjectContactRoleTarget_Coverage(t *testing.T) {
	var nilTarget *NativeProjectContactRoleTarget
	withRoleAuthorizationTx(t, func(tx dal.ReadTransaction) {
		req := roleAuthorization("owner-user", []ProjectRoleEvidence{{Contact: roleContact("owner-contact", true, true, "owner-user"), Roles: []string{"owner"}}})
		change := ProjectContactRoleChange{Contact: roleContact("c1", true, true, "u1"), Proposed: []string{"viewer"}}
		if err := nilTarget.AuthorizeProjectContactRoleChange(context.Background(), tx, req, change); !errors.Is(err, ErrSharedProjectUnavailable) {
			t.Fatalf("expected ErrSharedProjectUnavailable on nil target, got %v", err)
		}

		emptyTarget := &NativeProjectContactRoleTarget{}
		if err := emptyTarget.AuthorizeProjectContactRoleChange(context.Background(), tx, req, change); !errors.Is(err, ErrSharedProjectUnavailable) {
			t.Fatalf("expected ErrSharedProjectUnavailable on empty target, got %v", err)
		}

		actor := activityActorVerifierFunc(func(context.Context, dal.ReadTransaction, string) error { return nil })
		state := roleContact("c1", true, true, "u1")
		contacts := businessActivityContactReaderFunc(func(_ context.Context, _ dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
			if ref.ItemRef.ItemID == "err-contact" {
				return ProjectContactState{}, errors.New("read error")
			}
			return state, nil
		})
		target, err := NewNativeProjectContactRoleTarget(contacts, actor)
		if err != nil {
			t.Fatal(err)
		}

		// ReadCurrentProjectContact error
		errChange := ProjectContactRoleChange{Contact: roleContact("err-contact", true, true, "u1"), Proposed: []string{"viewer"}}
		if err := target.AuthorizeProjectContactRoleChange(context.Background(), tx, req, errChange); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on read contact error, got %v", err)
		}

		// Mismatched current != change.Contact
		mismatchChange := ProjectContactRoleChange{Contact: roleContact("c1", false, false, "u2"), Proposed: []string{"viewer"}}
		if err := target.AuthorizeProjectContactRoleChange(context.Background(), tx, req, mismatchChange); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on contact mismatch, got %v", err)
		}

		// equalRoleSets (before == proposed)
		sameChange := ProjectContactRoleChange{Contact: state, Before: []string{"viewer"}, Proposed: []string{"viewer"}}
		if err := target.AuthorizeProjectContactRoleChange(context.Background(), tx, req, sameChange); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on equal roles, got %v", err)
		}

		// Invalid before or proposed roles
		badRoleChange := ProjectContactRoleChange{Contact: state, Before: []string{"invalid_role"}, Proposed: []string{"viewer"}}
		if err := target.AuthorizeProjectContactRoleChange(context.Background(), tx, req, badRoleChange); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on bad before role, got %v", err)
		}

		// verifyProjectRoleMutationActor error
		badReq := roleAuthorization("owner-user", nil)
		if err := target.AuthorizeProjectContactRoleChange(context.Background(), tx, badReq, change); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on bad actor req, got %v", err)
		}
	})
}

func TestEqualRoleSets_EdgeCases(t *testing.T) {
	// equalRoleSets with same size but different elements
	a := map[string]struct{}{"viewer": {}}
	b := map[string]struct{}{"contributor": {}}
	if equalRoleSets(a, b) {
		t.Fatal("expected false for different keys of same length")
	}
}
