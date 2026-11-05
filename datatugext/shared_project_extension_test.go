package datatugext

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/const4datatug"
	"github.com/sneat-co/sneat-go-core/extension"
)

func TestSharedProjectExtensionOptionsAreAdditive(t *testing.T) {
	config := ExtensionWithOptions(fakeIDs{}, api4datatug.RouteOptions{})
	// 113 shared-project routes (including favorites and lifecycle), 6 Postmortem routes (4 GET + 2 POST) and 35
	// per environment-mode routes, plus the first-cloud-project routes, 5 space-access routes
	// (preview, commit, POST/GET read and admit), 18 dormant access routes (including 3 native-proof decision aliases) and 2 ordinary
	// metadata discovery GET projections, plus 9 dormant Perimeter agent routes (D29 adds the 3 session routes) and their 5 web review aliases.
	extension.AssertExtension(t, config, extension.Expected{ExtID: const4datatug.ExtensionID, HandlersCount: 113 + 6 + 35*3 + cloudProjectRoutes + 5 + 18 + 2 + 3 + 4 + 6 + 3 + 5})

	routes := make(map[string]http.HandlerFunc)
	config.Register(extension.NewModuleRegistrationArgs(func(method, path string, handler http.HandlerFunc) {
		route := method + " " + path
		if _, exists := routes[route]; exists {
			t.Errorf("duplicate route registration: %s", route)
		}
		routes[route] = handler
	}, nil))
	// These unbound handlers retain their own early refusal contract: server
	// discovery requires a strict selector; Meaning discovery first needs a service.
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/v0/datatug/dbservers/discovery_refs", http.StatusBadRequest},
		{"/v0/datatug/meanings/discovery", http.StatusServiceUnavailable},
	} {
		handler := routes[http.MethodGet+" "+tc.path]
		if handler == nil {
			t.Fatalf("missing discovery GET %s", tc.path)
		}
		if routes[http.MethodPost+" "+tc.path] != nil {
			t.Fatalf("discovery unexpectedly permits POST %s", tc.path)
		}
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if response.Code != tc.status || response.Header().Get("Cache-Control") != "no-store, no-transform" {
			t.Errorf("unbound discovery %s returned %d %v", tc.path, response.Code, response.Header())
		}
	}
	for _, route := range []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/v0/datatug/watch/:spaceID/:project/:environment/v1/watch/event"},
		{method: http.MethodGet, path: "/v0/datatug/watch/:spaceID/:project/:environment/v1/watch/events"},
		{method: http.MethodPost, path: "/v0/datatug/shipping/action"},
		{method: http.MethodGet, path: "/v0/datatug/shipping/revision"},
		{method: http.MethodGet, path: "/v0/datatug/shipping/publication"},
		{method: http.MethodGet, path: "/v0/datatug/boards/all_boards"},
		{method: http.MethodGet, path: "/v0/datatug/boards/board"},
		{method: http.MethodGet, path: "/v0/datatug/entities/all_entities"},
		{method: http.MethodGet, path: "/v0/datatug/entities/entity"},
		{method: http.MethodGet, path: "/v0/datatug/environments/all_environments"},
		{method: http.MethodGet, path: "/v0/datatug/projects/lifecycle/review"},
		{method: http.MethodGet, path: "/v0/datatug/projects/lifecycle/catalog"},
		{method: http.MethodPost, path: "/v0/datatug/projects/lifecycle/change"},
		{method: http.MethodPost, path: "/v0/datatug/projects/space_access_admit"},
		{method: http.MethodGet, path: "/v0/datatug/projects/query_activity_context"},
		{method: http.MethodPost, path: "/v0/datatug/projects/query_activity_report"},
		{method: http.MethodGet, path: "/v0/datatug/detective/state"},
		{method: http.MethodPost, path: "/v0/datatug/detective/action"},
		{method: http.MethodGet, path: "/v0/datatug/detective/case_events"},
		{method: http.MethodPost, path: "/v0/datatug/detective/demo_project"},
		{method: http.MethodPost, path: "/v0/datatug/queries/run_query"},
		{method: http.MethodGet, path: "/v0/datatug/detective/incidents"},
		{method: http.MethodGet, path: "/v0/datatug/detective/project_incidents"},
		{method: http.MethodGet, path: "/v0/datatug/detective/incident"},
		{method: http.MethodPost, path: "/v0/datatug/detective/incident_action"},
		{method: http.MethodGet, path: "/v0/datatug/detective/knowledge_proposals"},
		{method: http.MethodPost, path: "/v0/datatug/detective/knowledge_proposal_action"},
		{method: http.MethodGet, path: "/v0/datatug/session-context/capabilities"},
		{method: http.MethodPost, path: "/v0/datatug/session-context/commands"},
		{method: http.MethodPost, path: "/v0/datatug/session-context/detective"},
		{method: http.MethodGet, path: "/v0/datatug/session-context/detective/operations/:clientOpId"},
		{method: http.MethodPost, path: "/v0/datatug/session-context/detective/reconcile"},
		{method: http.MethodGet, path: "/v0/datatug/access/decision/activation"},
		{method: http.MethodPost, path: "/v0/datatug/access/decision/activation"},
		{method: http.MethodGet, path: "/v0/datatug/access/protection"},
		{method: http.MethodGet, path: "/v0/datatug/access/decision/protection"},
		{method: http.MethodGet, path: "/v0/datatug/access/decision/requests"},
		{method: http.MethodGet, path: "/v0/datatug/access/requests"},
		{method: http.MethodPost, path: "/v0/datatug/access/protection"},
		{method: http.MethodPost, path: "/v0/datatug/access/requests"},
		{method: http.MethodPost, path: "/v0/datatug/access/resolve"},
		{method: http.MethodPost, path: "/v0/datatug/access/read"},
		{method: http.MethodPost, path: "/v0/datatug/access/table/read"},
		{method: http.MethodPost, path: "/v0/datatug/access/agent/resolve"},
		{method: http.MethodPost, path: "/v0/datatug/access/agent/read"},
		{method: http.MethodPost, path: "/v0/datatug/access/agent/table/read"},
		{method: http.MethodPost, path: "/v0/datatug/access/grants/:id/approve"},
		{method: http.MethodPost, path: "/v0/datatug/access/grants/:id/refuse"},
		{method: http.MethodPost, path: "/v0/datatug/access/grants/:id/revoke"},
		{method: http.MethodPost, path: "/v0/datatug/access/decision/grants/:id/revoke"},
	} {
		key := route.method + " " + route.path
		handler := routes[key]
		if handler == nil {
			t.Fatalf("missing extension route %s", key)
		}
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest(route.method, strings.ReplaceAll(route.path, ":id", "fixture"), nil))
		expectedCache := "no-store"
		if strings.Contains(route.path, "/projects/lifecycle/") {
			expectedCache = "no-store, no-transform"
		}
		if strings.HasPrefix(route.path, "/v0/datatug/access/") && !strings.Contains(response.Body.String(), "ACCESS_CONTROL_UNAVAILABLE") {
			t.Errorf("unconfigured access route %s did not return the closed unavailable response: %s", key, response.Body)
		}
		if response.Code != http.StatusServiceUnavailable || response.Header().Get("Cache-Control") != expectedCache {
			t.Errorf("unconfigured extension route %s returned status=%d headers=%v; want fail-closed 503 with %s", key, response.Code, response.Header(), expectedCache)
		}
	}
}

// cloudProjectRoutes are create_cloud_project and save_connection.
const cloudProjectRoutes = 2
