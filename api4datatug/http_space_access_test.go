package api4datatug_test

import (
	"encoding/json"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/datatugext"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/contactus/backend/contactusext"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Native service/record wiring; credentials and financial provider composition
// are separately proved by the Cloud emulator host, not this identity seam.
func TestSpaceAccessMountedNativeHTTPJourney(t *testing.T) {
	cloudImportProfiles.Do(func() { _ = contactusext.Extension(); _ = datatugext.Extension(shippingNativeFixtureAuthority{}) })
	f := testsupport4datatug.NewProtectedProject(t)
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, f.DB, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	actor := testsupport4datatug.OwnerUID
	api4datatug.InstallSpaceAccessHTTPTestActor(t, f.DB, func() string { return actor })
	routes := map[string]http.HandlerFunc{}
	api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { routes[method+" "+path] = h }, nil, api4datatug.RouteOptions{SharedProjectQueries: api4datatug.SharedProjectQueryRouteOptions{Service: f.Service}})
	ref := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: f.ProjectID}
	call := func(path string, body any, want int, result any) {
		t.Helper()
		b, e := json.Marshal(body)
		if e != nil {
			t.Fatal(e)
		}
		w := httptest.NewRecorder()
		routes["POST /v0/datatug/projects/"+path](w, httptest.NewRequest("POST", "/", strings.NewReader(string(b))))
		if w.Code != want {
			t.Fatalf("%s %d %s", path, w.Code, w.Body.String())
		}
		if result != nil {
			if e = json.Unmarshal(w.Body.Bytes(), result); e != nil {
				t.Fatal(e)
			}
		}
	}
	preview := func(roles []string, operation string) {
		t.Helper()
		var p m.SpaceAccessPreview
		intent := m.SpaceAccessSetRoles
		if len(roles) == 0 {
			intent = m.SpaceAccessClearRoles
		}
		call("space_access_preview", api4datatug.SpaceAccessHTTPTestRequest{ExpectedActor: actor, ProjectRef: ref, GranteeSpaceID: teams[0].ID, Intent: intent, Roles: roles}, 200, &p)
		call("space_access_commit", api4datatug.SpaceAccessHTTPTestRequest{ExpectedActor: actor, ProjectRef: ref, PreviewID: p.PreviewID, OperationID: operation}, 200, nil)
	}
	preview([]string{"viewer"}, "native_http_grant")
	var view m.SpaceAccessView
	call("space_access", api4datatug.SpaceAccessHTTPTestRequest{ExpectedActor: actor, ProjectRef: ref}, 200, &view)
	if len(view.Spaces[teams[0].ID].Roles) != 1 {
		t.Fatalf("native grant response %+v", view)
	}
	actor = testsupport4datatug.MemberUID
	var memberView m.SpaceAccessView
	call("space_access", api4datatug.SpaceAccessHTTPTestRequest{ExpectedActor: actor, ProjectRef: ref}, 200, &memberView)
	if memberView.CanManage || len(memberView.Contacts) > 0 {
		t.Fatalf("viewer received management directory %+v", memberView)
	}
	call("space_access_admit", api4datatug.SpaceAccessHTTPTestRequest{ExpectedActor: actor, ProjectRef: ref, GranteeSpaceID: teams[0].ID}, 200, nil)
	call("space_access", api4datatug.SpaceAccessHTTPTestRequest{ExpectedActor: testsupport4datatug.OwnerUID, ProjectRef: ref}, 409, nil)
	actor = testsupport4datatug.OwnerUID
	preview([]string{}, "native_http_clear")
	actor = testsupport4datatug.MemberUID
	call("space_access", api4datatug.SpaceAccessHTTPTestRequest{ExpectedActor: actor, ProjectRef: ref}, 403, nil)
}
