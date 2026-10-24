package api4datatug

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/julienschmidt/httprouter"
)

func TestCloudWatchRealHostRegistersCompleteDaemonContract(t *testing.T) {
	router := httprouter.New()
	registerCloudWatchRoutes(func(method, path string, h http.HandlerFunc) { router.HandlerFunc(method, path, h) }, CloudWatchRouteOptions{})
	// Every user and runner operation must reach the configured facade. A nil
	// service is deliberately503;404 would hide a missing bridge registration.
	matrix := map[string][]string{
		"GET":  {"identity", "definitions", "definition", "subscriptions", "runs", "event", "events", "status", "inbox", "deliveries", "telegram/status", "sources", "enrollments"},
		"POST": {"definition", "delete", "lifecycle", "reset", "subscription", "retry", "read", "telegram/connect", "telegram/disconnect", "enrollments", "enrollments/revoke", "enrollments/rotate", "runner/register", "runner/claim", "runner/heartbeat", "runner/complete", "runner/bundle", "runner/telegram/poll", "runner/telegram/renew", "runner/telegram/defer", "runner/telegram/advance", "runner/telegram/link", "runner/telegram/claim", "runner/telegram/complete"},
	}
	for method, paths := range matrix {
		for _, path := range paths {
			t.Run(method+"/"+path, func(t *testing.T) {
				response := httptest.NewRecorder()
				router.ServeHTTP(response, httptest.NewRequest(method, "/v0/datatug/watch/space/project/training/v1/watch/"+path, strings.NewReader("{}")))
				if response.Code != 503 || !strings.Contains(response.Body.String(), "UNAVAILABLE") {
					t.Fatalf("contract route unavailable: status%d body%s", response.Code, response.Body.String())
				}
			})
		}
	}
}
