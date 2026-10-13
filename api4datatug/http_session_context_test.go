package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

func TestHostedSessionContextAuthenticatesEveryCapabilityAndRecoveryRead(t *testing.T) {
	verifySharedQueryActor(t)
	const prefix = "/v0/datatug/session-context"
	calls := 0
	revoked := false
	options := SessionContextRouteOptions{Resolve: func(_ context.Context, actor string, project SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		calls++
		if actor != "verified-actor" || project.Storage != "firestore" || project.Project != "project" || project.SpaceID != "space" {
			t.Fatalf("unattested scope %q %+v", actor, project)
		}
		if revoked {
			return nil, sessioncontext.Principal{}, SessionContextCapabilities{}, sessioncontext.ErrForbidden
		}
		p := sessioncontext.Principal{Actor: actor, DatabaseID: "mounted", ProjectID: "project"}
		return nil, p, SessionContextCapabilities{SchemaVersion: 1, DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, Environments: []SessionContextEnvironment{{EnvironmentID: "uat", IdentityDomain: "uat-domain"}}}, nil
	}}
	h := sessionContextHandler(options, prefix)
	request := func(path string, want int) {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(http.MethodGet, prefix+path, nil))
		if w.Code != want {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		if want == http.StatusOK {
			var caps SessionContextCapabilities
			if json.Unmarshal(w.Body.Bytes(), &caps) != nil || caps.ActorID != "verified-actor" {
				t.Fatalf("unattested capabilities: %s", w.Body.String())
			}
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("private response cacheable")
		}
	}
	request("/capabilities?storage=firestore&spaceID=space&project=project", http.StatusOK)
	request("/sessions?storage=firestore&spaceID=space&project=project&databaseId=foreign&projectId=project", http.StatusForbidden)
	revoked = true
	request("/operations/op1?storage=firestore&spaceID=space&project=project&databaseId=mounted&projectId=project", http.StatusForbidden)
	if calls != 3 {
		t.Fatalf("fresh admissions=%d", calls)
	}
	request("/capabilities?storage=firestore&storage=github.com&spaceID=space&project=project", http.StatusBadRequest)
	if calls != 3 {
		t.Fatal("duplicate selector reached admission")
	}
}

func TestHostedSessionContextMissingBindingAndAuthenticationFailClosed(t *testing.T) {
	const prefix = "/v0/datatug/session-context"
	w := httptest.NewRecorder()
	sessionContextHandler(SessionContextRouteOptions{}, prefix)(w, httptest.NewRequest(http.MethodPost, prefix+"/commands", strings.NewReader(`{"actor":"admin"}`)))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unbound route %d", w.Code)
	}
	setQueryActivityVerifier(t, func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("denied")
	})
	called := false
	options := SessionContextRouteOptions{Resolve: func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		called = true
		return nil, sessioncontext.Principal{}, SessionContextCapabilities{}, nil
	}}
	w = httptest.NewRecorder()
	sessionContextHandler(options, prefix)(w, httptest.NewRequest(http.MethodGet, prefix+"/capabilities", nil))
	if w.Code != http.StatusUnauthorized || called {
		t.Fatalf("unauthenticated admission status=%d called=%v", w.Code, called)
	}
}

func TestHostedSessionContextRejectsMalformedPaginationLimits(t *testing.T) {
	verifySharedQueryActor(t)
	const prefix = "/v0/datatug/session-context"
	options := SessionContextRouteOptions{Resolve: func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		t.Fatal("malformed limit reached source admission")
		return nil, sessioncontext.Principal{}, SessionContextCapabilities{}, nil
	}}
	handler := sessionContextHandler(options, prefix)
	for _, path := range []string{"/sessions", "/sessions/s/runs", "/sessions/s/messages", "/sessions/s/entries/e/revisions"} {
		for _, limit := range []string{"bad", "0", "101"} {
			w := httptest.NewRecorder()
			handler(w, httptest.NewRequest(http.MethodGet, prefix+path+"?storage=firestore&spaceID=space&project=project&limit="+limit, nil))
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s limit=%s status=%d body=%s", path, limit, w.Code, w.Body.String())
			}
		}
	}
}
