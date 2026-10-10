// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"slices"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
)

// NativeProjectRoleManager authorizes project assignment changes from the
// current versioned role catalog and a server-verified actor identity.
type NativeProjectRoleManager struct {
	actors BusinessActivityActorVerifier
}

func NewNativeProjectRoleManager(actors BusinessActivityActorVerifier) (*NativeProjectRoleManager, error) {
	if sharedProjectPortAbsent(actors) {
		return nil, ErrSharedProjectUnavailable
	}
	return &NativeProjectRoleManager{actors: actors}, nil
}

func (a *NativeProjectRoleManager) AuthorizeProjectRoleMutation(ctx context.Context, tx dal.ReadTransaction, request ProjectRoleMutationAuthorization) error {
	if a == nil || sharedProjectPortAbsent(a.actors) {
		return ErrSharedProjectUnavailable
	}
	if err := verifyProjectRoleMutationActor(ctx, tx, request, a.actors); err != nil {
		return err
	}
	catalog := projectRolePermissions()
	for _, evidence := range request.ActorContacts {
		for _, roleID := range evidence.Roles {
			role, ok := catalog[roleID]
			if !ok {
				return ErrSharedProjectUnauthorized
			}
			if role.CanManageAssignments {
				return nil
			}
		}
	}
	return ErrSharedProjectUnauthorized
}

// NativeProjectContactRoleTarget validates additions against the current full
// Contactus record. Stale assignments may only be removed as a strict subset;
// the linkage policy separately verifies both reciprocal records in its caller
// transaction before calling this port.
type NativeProjectContactRoleTarget struct {
	contacts CurrentProjectContactPort
	actors   BusinessActivityActorVerifier
}

func NewNativeProjectContactRoleTarget(contacts CurrentProjectContactPort, actors BusinessActivityActorVerifier) (*NativeProjectContactRoleTarget, error) {
	if sharedProjectPortAbsent(contacts) || sharedProjectPortAbsent(actors) {
		return nil, ErrSharedProjectUnavailable
	}
	return &NativeProjectContactRoleTarget{contacts: contacts, actors: actors}, nil
}

func (a *NativeProjectContactRoleTarget) AuthorizeProjectContactRoleChange(ctx context.Context, tx dal.ReadTransaction, request ProjectRoleMutationAuthorization, change ProjectContactRoleChange) error {
	if a == nil || sharedProjectPortAbsent(a.contacts) || sharedProjectPortAbsent(a.actors) {
		return ErrSharedProjectUnavailable
	}
	if err := verifyProjectRoleMutationActor(ctx, tx, request, a.actors); err != nil {
		return err
	}
	if !validProjectRoleAuthorizationScope(request) || !validProjectRoleContactState(change.Contact, request.Project.SpaceID) ||
		!validRoleSet(change.Before) || !validRoleSet(change.Proposed) {
		return ErrSharedProjectUnauthorized
	}
	current, err := a.contacts.ReadCurrentProjectContact(ctx, tx, change.Contact.Ref)
	if err != nil {
		return ErrSharedProjectUnauthorized
	}
	if current != change.Contact {
		return ErrSharedProjectUnauthorized
	}
	before := roleSet(change.Before)
	proposed := roleSet(change.Proposed)
	if equalRoleSets(before, proposed) {
		return ErrSharedProjectUnauthorized
	}
	adds := false
	for role := range proposed {
		if _, existed := before[role]; !existed {
			adds = true
			break
		}
	}
	if adds && (!current.Exists || !current.Active || current.UserID == "") {
		return ErrSharedProjectUnauthorized
	}
	if !adds && !projectRoleSubset(change.Proposed, change.Before) {
		// Missing, inactive, or unclaimed contacts can only lose roles. Active
		// contacts also cannot use a removal request to smuggle an equal-sized
		// role replacement.
		return ErrSharedProjectUnauthorized
	}
	return nil
}

func verifyProjectRoleMutationActor(ctx context.Context, tx dal.ReadTransaction, request ProjectRoleMutationAuthorization, actors BusinessActivityActorVerifier) error {
	if ctx == nil || sharedProjectPortAbsent(tx) || sharedProjectPortAbsent(actors) || !validProjectRoleAuthorizationScope(request) {
		return ErrSharedProjectUnauthorized
	}
	if err := actors.VerifyBusinessActivityActor(ctx, sharedProjectReadTransaction{tx}, request.ActorID); err != nil {
		return ErrSharedProjectUnauthorized
	}
	seen := make(map[string]struct{}, len(request.ActorContacts))
	for _, evidence := range request.ActorContacts {
		if !validProjectRoleContactState(evidence.Contact, request.Project.SpaceID) || !evidence.Contact.Exists || !evidence.Contact.Active || evidence.Contact.UserID != request.ActorID || !validRoleSet(evidence.Roles) {
			return ErrSharedProjectUnauthorized
		}
		contactID := evidence.Contact.Ref.ItemRef.ID()
		if _, exists := seen[contactID]; exists {
			return ErrSharedProjectUnauthorized
		}
		seen[contactID] = struct{}{}
	}
	if len(seen) == 0 {
		return ErrSharedProjectUnauthorized
	}
	return nil
}

func validProjectRoleAuthorizationScope(request ProjectRoleMutationAuthorization) bool {
	return request.ActorID != "" && request.Project.StoreID == models4datatug.FirestoreStoreID &&
		models4datatug.ValidateSharedProjectIdentifier(request.Project.SpaceID) == nil &&
		models4datatug.ValidateSharedProjectIdentifier(request.Project.ProjectID) == nil
}

func validProjectRoleContactState(state ProjectContactState, spaceID string) bool {
	return models4datatug.ValidateProjectContactRef(state.Ref) == nil && string(state.Ref.SpaceID) == spaceID
}

func projectRolePermissions() map[string]models4datatug.ProjectRoleDefinition {
	definitions := models4datatug.ProjectRoleCatalog().Roles
	result := make(map[string]models4datatug.ProjectRoleDefinition, len(definitions))
	for _, role := range definitions {
		result[string(role.ID)] = role
	}
	return result
}

func validRoleSet(roles []string) bool {
	catalog := projectRolePermissions()
	seen := make(map[string]struct{}, len(roles))
	for _, role := range roles {
		if _, ok := catalog[role]; !ok {
			return false
		}
		if _, duplicate := seen[role]; duplicate {
			return false
		}
		seen[role] = struct{}{}
	}
	return true
}

func roleSet(roles []string) map[string]struct{} {
	result := make(map[string]struct{}, len(roles))
	for _, role := range roles {
		result[role] = struct{}{}
	}
	return result
}

func equalRoleSets(a, b map[string]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for role := range a {
		if _, exists := b[role]; !exists {
			return false
		}
	}
	return true
}

func projectRoleSubset(subset, superset []string) bool {
	if len(subset) >= len(superset) || !validRoleSet(subset) || !validRoleSet(superset) {
		return false
	}
	for _, role := range subset {
		if !slices.Contains(superset, role) {
			return false
		}
	}
	return true
}
