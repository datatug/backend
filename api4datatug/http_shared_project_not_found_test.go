package api4datatug

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
)

// The facade reports a missing project to a Space member as
// ErrSharedProjectNotFound joined with the store's not-found error.
var missingSharedProject = errors.Join(facade4datatug.ErrSharedProjectNotFound, record.ErrRecordNotFound)

func TestSharedProjectReadRoutesAnswerMissingProjectWith404(t *testing.T) {
	verifySharedQueryActor(t)
	shared := SharedProjectQueryRouteOptions{Service: &sharedQueryRouteServiceFake{err: missingSharedProject}}
	environments := EnvironmentRouteOptions{Service: &environmentRouteFake{readErr: missingSharedProject}}
	target := "/?storage=firestore&spaceID=space&project=missing"
	for _, test := range []struct {
		name, code string
		handler    http.HandlerFunc
	}{
		{"projects/project_summary", "project_not_found", httpGetProjectSummary(GitHubProjectRouteOptions{}, shared)},
		{"queries/all_queries", "project_not_found", httpGetProjectAllQueries(GitHubProjectRouteOptions{}, shared)},
		{"projects/connection_catalog", "project_not_found", httpGetProjectConnectionCatalog(GitHubProjectRouteOptions{}, shared)},
		{"environments/state", "PROJECT_NOT_FOUND", httpGetEnvironmentState(environments)},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			test.handler(w, httptest.NewRequest(http.MethodGet, target, nil))
			if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), test.code) {
				t.Fatalf("response=%d body=%q, want 404 %s", w.Code, w.Body.String(), test.code)
			}
		})
	}
}

func TestEnvironmentErrorKeepsDenialForNonMembers(t *testing.T) {
	w := httptest.NewRecorder()
	environmentError(w, errors.Join(facade4datatug.ErrSharedProjectUnauthorized, record.ErrRecordNotFound))
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "ACCESS_DENIED") {
		t.Fatalf("response=%d body=%q", w.Code, w.Body.String())
	}
}
