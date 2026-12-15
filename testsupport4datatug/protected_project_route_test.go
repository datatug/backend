// Copyright 2026 Sneat.co
package testsupport4datatug_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/host4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/api4linkage"
	"github.com/sneat-co/sneat-core-modules/linkage/dbo4linkage"
	"github.com/sneat-co/sneat-core-modules/linkage/dto4linkage"
	"github.com/sneat-co/sneat-core-modules/linkage/facade4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

// mutateRoles posts to Core's generic reciprocal-linkage endpoint as actorUID,
// exactly as a host binds it: the trusted registry is bound to the request
// context before the handler runs.
func mutateRoles(t *testing.T, fixture *testsupport4datatug.ProtectedProject, registry *facade4linkage.RelationshipMutationPolicies, actorUID, contactID string, add ...string) *httptest.ResponseRecorder {
	t.Helper()
	previous := apicore.GetAuthTokenFromHttpRequest
	apicore.GetAuthTokenFromHttpRequest = func(*http.Request, bool) (*sneatauth.Token, error) {
		return &sneatauth.Token{UID: actorUID}, nil
	}
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = previous })
	body, err := json.Marshal(dto4linkage.UpdateItemRequest{
		SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(testsupport4datatug.SpaceID)},
		ItemRef:      fixture.ProjectItemRef(),
		UpdateRelatedFieldRequest: dto4linkage.UpdateRelatedFieldRequest{Related: []dbo4linkage.RelationshipItemRolesCommand{{
			ItemRef: testsupport4datatug.ContactItemRef(contactID),
			Add:     &dbo4linkage.RolesCommand{RolesOfItem: add},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	router := http.NewServeMux()
	api4linkage.RegisterHttpRoutes(func(method, path string, handler http.HandlerFunc) {
		router.Handle(method+" "+path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if registry != nil {
				r = r.WithContext(registry.Bind(r.Context()))
			}
			handler(w, r)
		}))
	})
	request := httptest.NewRequest(http.MethodPost, "/linkage/update_item_relationships", bytes.NewReader(body))
	request = request.WithContext(facade.WithSneatDB(request.Context(), fixture.DB))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

// refusedByPolicy reports whether the DataTug policy, and not Core's missing
// registry check (a 401), refused the mutation. Core surfaces the policy's
// ErrSharedProjectUnauthorized as an HTTP 500 carrying this exact message; that
// refusal-as-500 is existing behaviour, asserted here precisely.
func refusedByPolicy(response *httptest.ResponseRecorder) bool {
	return response.Code == http.StatusInternalServerError &&
		strings.Contains(response.Body.String(), `"message":"failed to execute space worker: shared project creation is unauthorized"`)
}

// storedRoles reads the roles the project stores for a contact.
func storedRoles(t *testing.T, fixture *testsupport4datatug.ProtectedProject, contactID string) map[string]bool {
	t.Helper()
	stored := &dbo4linkage.WithRelatedAndIDsAndUserID{WithRelatedAndIDs: new(dbo4linkage.WithRelatedAndIDs)}
	key := dbo4spaceus.NewSpaceModuleItemKeyFromItemRef(coretypes.SpaceID(testsupport4datatug.SpaceID), fixture.ProjectItemRef())
	if err := fixture.DB.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		return tx.Get(ctx, record.NewRecordWithData(key, stored))
	}); err != nil {
		t.Fatal(err)
	}
	roles := map[string]bool{}
	if item := dbo4linkage.GetRelatedItemByRef(stored.Related, dbo4linkage.ItemRef(testsupport4datatug.ContactItemRef(contactID)), false); item != nil {
		for role := range item.RolesOfItem {
			roles[role] = true
		}
	}
	return roles
}

func TestProjectRolesAreChangedOnlyByAnAdminThroughCoreLinkageEndpoint(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	policies, err := host4datatug.ProjectRelationshipMutationPolicies(fixture.DB, fixture.Business)
	if err != nil {
		t.Fatal(err)
	}

	// A Space member with no role at all on the project cannot change it. This
	// runs first, while only the owner is linked, so the member is truly role-less.
	for _, contact := range []string{testsupport4datatug.TargetContactID, testsupport4datatug.MemberContactID} {
		if response := mutateRoles(t, fixture, policies, testsupport4datatug.TargetUID, contact, "owner"); !refusedByPolicy(response) {
			t.Fatalf("role-less member granting owner to %s: %d %s", contact, response.Code, response.Body.String())
		}
		if roles := storedRoles(t, fixture, contact); len(roles) != 0 {
			t.Fatalf("a refused role-less mutation changed the roles of %s: %v", contact, roles)
		}
	}

	// The project owner (an admin of the project) can still manage roles.
	if response := mutateRoles(t, fixture, policies, testsupport4datatug.OwnerUID, testsupport4datatug.MemberContactID, "viewer"); response.Code != http.StatusNoContent {
		t.Fatalf("admin granting a role: %d %s", response.Code, response.Body.String())
	}
	if response := mutateRoles(t, fixture, policies, testsupport4datatug.OwnerUID, testsupport4datatug.TargetContactID, "viewer"); response.Code != http.StatusNoContent {
		t.Fatalf("admin granting a second role: %d %s", response.Code, response.Body.String())
	}
	if roles := storedRoles(t, fixture, testsupport4datatug.TargetContactID); len(roles) != 1 || !roles["viewer"] {
		t.Fatalf("admin grant not stored: %v", roles)
	}

	// A member who holds only the viewer role is not an admin: the policy
	// refuses every attempt, and the stored roles do not change.
	for _, attempt := range []struct{ contact, role string }{
		{testsupport4datatug.TargetContactID, "contributor"},
		{testsupport4datatug.MemberContactID, "owner"},
		{testsupport4datatug.MemberContactID, "contributor"},
	} {
		response := mutateRoles(t, fixture, policies, testsupport4datatug.MemberUID, attempt.contact, attempt.role)
		if !refusedByPolicy(response) {
			t.Fatalf("non-admin granting %s to %s: %d %s", attempt.role, attempt.contact, response.Code, response.Body.String())
		}
	}
	if roles := storedRoles(t, fixture, testsupport4datatug.TargetContactID); len(roles) != 1 || !roles["viewer"] {
		t.Fatalf("a refused mutation changed the target roles: %v", roles)
	}
	if roles := storedRoles(t, fixture, testsupport4datatug.MemberContactID); len(roles) != 1 || !roles["viewer"] {
		t.Fatalf("a refused mutation changed the member roles: %v", roles)
	}

	// Positive control for the refusal: once the policy registry is left unbound
	// Core refuses every request for a different reason (no registry), so a host
	// that forgets to bind it is caught by the status check above.
	if response := mutateRoles(t, fixture, nil, testsupport4datatug.OwnerUID, testsupport4datatug.TargetContactID, "contributor"); response.Code != http.StatusUnauthorized {
		t.Fatalf("unbound registry: %d %s", response.Code, response.Body.String())
	}
}
