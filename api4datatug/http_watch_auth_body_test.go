package api4datatug

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

// Exercise the actual host verifier: replacing the full verifier with a fixture
// user hides its Content-Length policy and rejected every live browser mutation.
func TestCloudWatchHTTPRealVerifierAllowsBoundedAuthenticatedMutations(t *testing.T) {
	service, _ := cloudWatchHTTPFixture(t)
	beforeVerify, beforeToken := verifyAuthenticatedRequest, apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() {
		verifyAuthenticatedRequest = beforeVerify
		apicore.GetAuthTokenFromHttpRequest = beforeToken
	})
	verifyAuthenticatedRequest = apicore.VerifyRequestAndCreateUserContext
	apicore.GetAuthTokenFromHttpRequest = func(r *http.Request, required bool) (*sneatauth.Token, error) {
		if !required {
			t.Error("Watch request did not require authentication")
		}
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			return nil, nil
		}
		return &sneatauth.Token{UID: "alice"}, nil
	}
	base := "/v0/datatug/watch/space/project/demo/v1/watch/"
	makeBody := func(id string) string {
		now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
		d := watch.Definition{Scope: watch.Scope{Namespace: "space", Project: "project", Environment: "demo"}, ID: id, Version: 0, Title: "Invoice recovery", Owner: "alice", Visibility: "personal", CheckID: "http-check", CheckVersion: "1", Schedule: watch.Schedule{IntervalSeconds: 60}, Trigger: "becomes_false", InitialObservation: "baseline", Mode: "continuous", Lifecycle: "paused", CreatedAt: now, UpdatedAt: now}
		body, err := json.Marshal(map[string]any{"definition": d, "operationId": id, "expectedVersion": 0})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	for _, tc := range []struct {
		name, method, path, body                  string
		unknownLength, oversizedLength, anonymous bool
		status                                    int
	}{
		{name: "get", method: http.MethodGet, path: "identity", status: http.StatusOK},
		{name: "browser_post", method: http.MethodPost, path: "definition", body: makeBody("browser-post"), status: http.StatusOK},
		{name: "unknown_length", method: http.MethodPost, path: "definition", body: makeBody("unknown-length"), unknownLength: true, status: http.StatusOK},
		{name: "get_body", method: http.MethodGet, path: "identity", body: "{}", status: http.StatusBadRequest},
		{name: "declared_oversized", method: http.MethodPost, path: "definition", body: "{}", oversizedLength: true, status: http.StatusBadRequest},
		{name: "unknown_oversized", method: http.MethodPost, path: "definition", body: makeBody("too-large") + strings.Repeat(" ", 256<<10), unknownLength: true, status: http.StatusBadRequest},
		{name: "unknown_field", method: http.MethodPost, path: "definition", body: `{"foreign":true}`, status: http.StatusBadRequest},
		{name: "trailing_json", method: http.MethodPost, path: "definition", body: makeBody("trailing") + " {}", status: http.StatusBadRequest},
		{name: "empty", method: http.MethodPost, path: "definition", status: http.StatusBadRequest},
		{name: "anonymous", method: http.MethodPost, path: "definition", body: makeBody("anonymous"), anonymous: true, status: http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, base+tc.path, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			if !tc.anonymous {
				r.Header.Set("Authorization", "Bearer fixture-token")
			}
			if tc.unknownLength {
				r.ContentLength = -1
			}
			if tc.oversizedLength {
				r.ContentLength = (256 << 10) + 1
			}
			w := httptest.NewRecorder()
			httpCloudWatch(CloudWatchRouteOptions{Service: service})(w, r)
			if w.Code != tc.status {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.status, w.Body.String())
			}
			if tc.method == http.MethodPost && tc.status == http.StatusOK {
				var saved struct {
					Definition watch.Definition `json:"definition"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil || saved.Definition.Version != 1 || saved.Definition.Lifecycle != "paused" || saved.Definition.Owner != "alice" {
					t.Fatalf("authenticated mutation was not saved: %s", w.Body.String())
				}
			}
		})
	}
}
