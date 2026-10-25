package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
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

func TestHostedSessionContextSharedCatalogPrecedesVerifiedDemoFallback(t *testing.T) {
	ctx := context.Background()
	selected := SessionContextProject{Storage: "firestore", SpaceID: "space", ProjectID: "project"}
	configured := []SessionContextEnvironment{{EnvironmentID: "operator-env", IdentityDomain: "operator-identity"}}
	// A nil demo service would fail. Returning configured scope proves there is
	// no demo lookup that could override operator-owned admission.
	got, err := sharedSessionEnvironments(ctx, nil, "actor", selected, func(context.Context, SessionContextProject) ([]SessionContextEnvironment, error) {
		return configured, nil
	})
	if err != nil || !reflect.DeepEqual(got, configured) {
		t.Fatalf("configured=%v err=%v", got, err)
	}
	refused := errors.New("operator refused catalog")
	if _, err := sharedSessionEnvironments(ctx, nil, "actor", selected, func(context.Context, SessionContextProject) ([]SessionContextEnvironment, error) { return nil, refused }); !errors.Is(err, refused) {
		t.Fatalf("catalog failure=%v", err)
	}
	for _, catalog := range []SessionContextCatalog{nil, func(context.Context, SessionContextProject) ([]SessionContextEnvironment, error) { return nil, nil }} {
		if got, err := sharedSessionEnvironments(ctx, nil, "actor", selected, catalog); err == nil || len(got) > 0 {
			t.Fatalf("missing admission environments=%v err=%v", got, err)
		}
	}
}

func TestHostedSessionContextPrivateDemoUsesOnlyPinnedChinookAndDeclaredScopes(t *testing.T) {
	body, err := sharedPublicConnectionCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if !admittedChinookCatalog(body) {
		t.Fatal("pinned private demo catalog is not admitted")
	}
	var changed map[string]any
	if err := json.Unmarshal(body, &changed); err != nil {
		t.Fatal(err)
	}
	connections := changed["connections"].([]any)
	for _, item := range connections {
		connection := item.(map[string]any)
		if connection["id"] == "chinook-sqlite" {
			connection["fixtureSha256"] = "changed"
		}
	}
	unreviewed, _ := json.Marshal(changed)
	if admittedChinookCatalog(unreviewed) {
		t.Fatal("changed fixture admitted")
	}
	selected := SessionContextProject{Storage: "firestore", SpaceID: "space", ProjectID: "private-demo"}
	environments := admittedDemoSessionEnvironments(selected, []string{"demo"})
	if len(environments) != 1 || environments[0].EnvironmentID != "demo" || len(environments[0].Subjects) != 1 {
		t.Fatalf("scopes=%+v", environments)
	}
	subject := environments[0].Subjects[0]
	wantSource := SessionContextQuerySource{Kind: "public-sqlite", ConnectionID: "chinook-sqlite", DatabaseID: "chinook", FixtureSHA256: "7651ba378ac2fcd0dfc3c66fb101f7a7eed3ba39a612ec642b96e20702061f15"}
	if !reflect.DeepEqual(environments[0].QuerySources, []SessionContextQuerySource{wantSource}) {
		t.Fatalf("concrete source=%+v", environments[0].QuerySources)
	}
	if subject.Subject.FieldID != "InvoiceId" || subject.Scope.EnvironmentID != "demo" || subject.Scope.IdentityDomain != environments[0].IdentityDomain {
		t.Fatalf("subject=%+v", subject)
	}
	if again := admittedDemoSessionEnvironments(selected, []string{"demo"}); !reflect.DeepEqual(again, environments) {
		t.Fatal("identity is not deterministic")
	}
	selected.SpaceID = "other-space"
	if other := admittedDemoSessionEnvironments(selected, []string{"demo"}); other[0].IdentityDomain == environments[0].IdentityDomain {
		t.Fatal("cross-space identity alias")
	}
}
