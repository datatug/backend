package api4datatug

import (
	"github.com/julienschmidt/httprouter"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAccessControlRoutesMountWithExistingRouter(t *testing.T) {
	router := httprouter.New()
	registerAccessControlRoutes(router.HandlerFunc, AccessControlRouteOptions{})
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/v0/datatug/access/protection"},
		{http.MethodPost, "/v0/datatug/access/requests"},
		{http.MethodPost, "/v0/datatug/access/grants/grant-id/approve"},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(route.method, route.path, nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: %d", route.path, w.Code)
		}
	}
}
