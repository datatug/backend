package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type workCoordinationRouteRecorder struct{ *workRouteRecorder }

func (f *workCoordinationRouteRecorder) PublishWatchCoordination(_ context.Context, actor, space, project string) error {
	f.capture(actor, space, project, "")
	return f.err
}

func TestWorkWatchCoordinationHTTPStrictScopeAndVerifiedActor(t *testing.T) {
	verifySharedQueryActor(t)
	for _, tc := range []struct {
		path, body  string
		want, calls int
	}{
		{"/", `{"spaceID":"space","projectID":"project"}`, 200, 1},
		{"/?spaceID=other", `{"spaceID":"space","projectID":"project"}`, 400, 0},
		{"/", `{"spaceID":"space","projectID":"project","endpoint":"https://untrusted.example"}`, 400, 0},
		{"/", `{"spaceID":"space","projectID":"project","token":"untrusted"}`, 400, 0},
		{"/", `{"spaceID":"space","projectID":"project","actorId":"owner"}`, 400, 0},
		{"/", `{"spaceId":"space","projectID":"project"}`, 400, 0},
		{"/", `{"spaceID":"space","projectId":"project"}`, 400, 0},
		{"/", `{"spaceID":"space","projectID":"project","spaceID":"other"}`, 400, 0},
		{"/", `{"spaceID":"space","projectID":"project"} {}`, 400, 0},
		{"/", `{"spaceID":"space"}`, 400, 0},
		{"/", `{"spaceID":"space","projectID":"../other"}`, 400, 0},
		{"/", `null`, 400, 0},
	} {
		recorder := &workCoordinationRouteRecorder{new(workRouteRecorder)}
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		workWatchCoordinationHandler(recorder)(response, req)
		if response.Code != tc.want || recorder.calls != tc.calls {
			t.Fatalf("%s: %d calls%d %s", tc.body, response.Code, recorder.calls, response.Body.String())
		}
		if tc.calls > 0 && (recorder.actor != "verified-actor" || recorder.space != "space" || recorder.project != "project" || strings.TrimSpace(response.Body.String()) != "{\"configured\":true}") {
			t.Fatalf("untrusted activation identity/scope or response: %+v %s", recorder, response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("administrative response cached")
		}
	}
	routes := map[string]http.HandlerFunc{}
	registerWorkRoutes(func(method, path string, handler http.HandlerFunc) { routes[method+" "+path] = handler }, &workCoordinationRouteRecorder{new(workRouteRecorder)})
	if routes["POST /v0/datatug/work/watch-coordination"] == nil || routes["GET /v0/datatug/work/watch-coordination"] != nil {
		t.Fatal("activation route method or composition missing")
	}
}

func TestWorkWatchCoordinationHTTPRequiresAuthenticationAndOptionalPort(t *testing.T) {
	recorder := &workCoordinationRouteRecorder{new(workRouteRecorder)}
	setQueryActivityVerifier(t, func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("authentication required")
	})
	request := func(service WorkRouteService) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"spaceID":"space","projectID":"project"}`))
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		workWatchCoordinationHandler(service)(response, req)
		return response
	}
	if response := request(recorder); response.Code != 401 || recorder.calls != 0 {
		t.Fatal("unauthenticated activation reached service")
	}
	setQueryActivityVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return nil, nil
	})
	if response := request(recorder); response.Code != 403 || recorder.calls != 0 {
		t.Fatal("missing verified principal activated coordinator")
	}
	verifySharedQueryActor(t)
	recorder.err = facade4datatug.ErrDetectiveUnauthorized
	if response := request(recorder); response.Code != 403 {
		t.Fatal("manager denial lost")
	}
	if response := request(new(workRouteRecorder)); response.Code != 503 {
		t.Fatal("missing optional publisher port did not fail closed")
	}
}
