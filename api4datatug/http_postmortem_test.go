package api4datatug

import (
	"github.com/datatug/backend/facade4datatug"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPostmortemRoutesAreExplicitAndDisabledWithoutComposition(t *testing.T) {
	routes := map[string]http.HandlerFunc{}
	registerPostmortemRoutes(func(method, path string, h http.HandlerFunc) { routes[method+" "+path] = h }, PostmortemRouteOptions{})
	if len(routes) != 6 {
		t.Fatalf("routes %d", len(routes))
	}
	for route, h := range routes {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s unconfigured status=%d", route, w.Code)
		}
	}
}
func TestPostmortemPublicShareDoesNotAuthenticateFirebaseOrAcceptURLTokens(t *testing.T) {
	h := postmortemHandler(PostmortemRouteOptions{Service: &facade4datatug.PostmortemService{}}, "shared")
	for _, raw := range []string{"/v0/datatug/postmortems/shared?token=secret", "/v0/datatug/postmortems/shared?unknown=x"} {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, raw, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("URL token accepted %d", w.Code)
		}
	}
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/postmortems/shared", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("share missing token status=%d", w.Code)
	}
	if w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store, private" {
		t.Fatal("public privacy headers missing")
	}
}
