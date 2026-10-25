package datatugext

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/const4datatug"
	"github.com/sneat-co/sneat-go-core/extension"
)

func TestSharedProjectExtensionOptionsAreAdditive(t *testing.T) {
	config := ExtensionWithOptions(fakeIDs{}, api4datatug.RouteOptions{})
	// 106 shared-project routes, 6 Postmortem routes (4 GET + 2 POST) and 35
	// per environment-mode routes, plus two separately disabled summary routes.
	extension.AssertExtension(t, config, extension.Expected{ExtID: const4datatug.ExtensionID, HandlersCount: 106 + 6 + 35*3 + 2})

	routes := make(map[string]http.HandlerFunc)
	config.Register(extension.NewModuleRegistrationArgs(func(method, path string, handler http.HandlerFunc) {
		route := method + " " + path
		if _, exists := routes[route]; exists {
			t.Errorf("duplicate route registration: %s", route)
		}
		routes[route] = handler
	}, nil))
	for _, route := range []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/v0/datatug/watch/:spaceID/:project/:environment/v1/watch/event"},
		{method: http.MethodGet, path: "/v0/datatug/watch/:spaceID/:project/:environment/v1/watch/events"},
		{method: http.MethodPost, path: "/v0/datatug/shipping/action"},
		{method: http.MethodGet, path: "/v0/datatug/shipping/revision"},
		{method: http.MethodGet, path: "/v0/datatug/shipping/publication"},
		{method: http.MethodGet, path: "/v0/datatug/shipping/check-summary"},
		{method: http.MethodPost, path: "/v0/datatug/shipping/check-summary"},
		{method: http.MethodGet, path: "/v0/datatug/boards/all_boards"},
		{method: http.MethodGet, path: "/v0/datatug/boards/board"},
		{method: http.MethodGet, path: "/v0/datatug/entities/all_entities"},
		{method: http.MethodGet, path: "/v0/datatug/entities/entity"},
		{method: http.MethodGet, path: "/v0/datatug/environments/all_environments"},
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
	} {
		key := route.method + " " + route.path
		handler := routes[key]
		if handler == nil {
			t.Fatalf("missing extension route %s", key)
		}
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest(route.method, route.path, nil))
		if response.Code != http.StatusServiceUnavailable || response.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("unconfigured extension route %s returned status=%d headers=%v; want fail-closed 503 with no-store", key, response.Code, response.Header())
		}
	}
}
