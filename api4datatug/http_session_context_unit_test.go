package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// This mount is a unit-test port, not Firestore conformance evidence. The
// separately tagged test uses actual OVDB+Firestore for storage guarantees.
type sessionContextUnitMount struct {
	db         dal.DB
	engine, id string
}

func (m sessionContextUnitMount) ID() string     { return m.id }
func (m sessionContextUnitMount) DB() dal.DB     { return m.db }
func (m sessionContextUnitMount) Engine() string { return m.engine }

func TestHostedSessionContextConstructorDiscoversAndRevalidatesGitHubScope(t *testing.T) {
	github, provider, admission := routeOptions(t, githubauth4datatug.RepositoryRead)
	mount := sessionContextUnitMount{db: sneatcoretesting.NewMemoryDB(), engine: "firestore", id: "mounted"}
	options := NewSessionContextRouteOptions(mount, nil, github, nil)
	selected := SessionContextProject{Storage: "github.com", Project: "repo@owner@datatug", Branch: "work"}
	service, principal, caps, err := options.Resolve(context.Background(), "firebase-actor", selected)
	if err != nil || service == nil || principal.Actor != "firebase-actor" || principal.ProjectID != "shared-project" || caps.ActorID != principal.Actor || len(caps.Environments) == 0 {
		t.Fatalf("discovery principal=%+v caps=%+v err=%v", principal, caps, err)
	}
	scope := sessioncontext.Scope{EnvironmentID: caps.Environments[0].EnvironmentID, IdentityDomain: caps.Environments[0].IdentityDomain}
	command := sessioncontext.Command{Action: "createSession", OpID: "create", SessionID: "session", BagID: "bag", Scope: &scope, DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, Title: "Private"}
	if _, err = service.Execute(context.Background(), principal, command); err != nil {
		t.Fatal(err)
	}
	if _, err = service.GetSnapshot(context.Background(), principal, "session"); err != nil {
		t.Fatal(err)
	}
	foreign := principal
	foreign.Actor = "other"
	if _, err = service.GetSnapshot(context.Background(), foreign, "session"); !errors.Is(err, sessioncontext.ErrForbidden) {
		t.Fatalf("foreign actor=%v", err)
	}
	command.OpID, command.SessionID, command.BagID = "foreign-env", "foreign-session", "foreign-bag"
	command.Scope = &sessioncontext.Scope{EnvironmentID: "foreign", IdentityDomain: "foreign"}
	if _, err = service.Execute(context.Background(), principal, command); !errors.Is(err, sessioncontext.ErrForbidden) {
		t.Fatalf("foreign environment=%v", err)
	}
	admission.readErr = errors.New("revoked")
	if _, _, _, err = options.Resolve(context.Background(), "firebase-actor", selected); !errors.Is(err, sessioncontext.ErrForbidden) {
		t.Fatalf("revoked source=%v", err)
	}
	if provider.authorized < 2 || admission.readCalls < 2 {
		t.Fatal("fresh source grants not checked")
	}
}

func TestHostedSessionContextHandlerRoutesRetainedReadsAndErrors(t *testing.T) {
	verifySharedQueryActor(t)
	github, _, _ := routeOptions(t, githubauth4datatug.RepositoryRead)
	mount := sessionContextUnitMount{db: sneatcoretesting.NewMemoryDB(), engine: "firestore", id: "mounted"}
	configured := NewSessionContextRouteOptions(mount, nil, github, nil)
	service, principal, caps, err := configured.Resolve(context.Background(), "firebase-actor", SessionContextProject{Storage: "github.com", Project: "repo@owner@datatug", Branch: "work"})
	if err != nil {
		t.Fatal(err)
	}
	options := SessionContextRouteOptions{Resolve: func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		return service, principal, caps, nil
	}}
	const prefix = "/v0/datatug/session-context"
	handler := sessionContextHandler(options, prefix)
	command := sessioncontext.Command{Action: "createSession", OpID: "http-create", SessionID: "http-session", BagID: "http-bag", Scope: &sessioncontext.Scope{EnvironmentID: caps.Environments[0].EnvironmentID, IdentityDomain: caps.Environments[0].IdentityDomain}, DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, Title: "Private"}
	body, _ := json.Marshal(command)
	created := httptest.NewRecorder()
	handler(created, httptest.NewRequest(http.MethodPost, prefix+"/commands?databaseId=mounted&projectId=shared-project", strings.NewReader(string(body))))
	if created.Code != http.StatusOK || strings.Contains(created.Body.String(), "Private") {
		t.Fatalf("create receipt=%d %s", created.Code, created.Body.String())
	}
	for _, query := range []string{"%xx=value", "unsupported=1"} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodGet, prefix+"/capabilities?"+query, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("malformedquery=%d", w.Code)
		}
	}
	for _, path := range []string{"/sessions/missing", "/sessions/missing/runs", "/sessions/missing/messages", "/sessions/missing/entries/e/revisions", "/sessions/missing/entries/e/revisions/r", "/runs/missing", "/inputs/missing", "/operations/missing"} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodGet, prefix+path+"?databaseId=mounted&projectId=shared-project", nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s=%d %s", path, w.Code, w.Body.String())
		}
	}
	for _, body := range []string{`{"actor":"forged"}`, `{"opId":"a","opId":"b"}`} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodPost, prefix+"/commands?databaseId=mounted&projectId=shared-project", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalidcommand=%d %s", w.Code, w.Body.String())
		}
	}
	for _, path := range []string{"/sessions/s/entries/e/extra/revisions/r", "/sessions/s/extra/entries/e/revisions", "/sessions/s/extra/runs"} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodGet, prefix+path+"?databaseId=mounted&projectId=shared-project", nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s=%d %s", path, w.Code, w.Body.String())
		}
	}
}

func TestHostedSessionContextConstructorRejectsUnadmittedCatalogs(t *testing.T) {
	github, _, _ := routeOptions(t, githubauth4datatug.RepositoryRead)
	mount := sessionContextUnitMount{db: sneatcoretesting.NewMemoryDB(), engine: "firestore", id: "mounted"}
	selected := SessionContextProject{Storage: "github.com", Project: "repo@owner@datatug", Branch: "work"}
	for _, test := range []struct {
		name     string
		mount    sessionContextUnitMount
		actor    string
		selected SessionContextProject
		catalog  SessionContextCatalog
		want     error
	}{
		{name: "wrong engine", mount: sessionContextUnitMount{db: mount.db, engine: "sqlite", id: "mounted"}, actor: "firebase-actor", selected: selected, want: sessioncontext.ErrUnavailable},
		{name: "missing actor", mount: mount, selected: selected, want: sessioncontext.ErrUnavailable},
		{name: "unknown storage", mount: mount, actor: "firebase-actor", selected: SessionContextProject{Storage: "foreign"}, want: sessioncontext.ErrInvalid},
		{name: "missing registered branch", mount: mount, actor: "firebase-actor", selected: SessionContextProject{Storage: "github.com", Project: selected.Project}, want: sessioncontext.ErrInvalid},
		{name: "invalid project selector", mount: mount, actor: "firebase-actor", selected: SessionContextProject{Storage: "github.com", Project: "bad", Branch: "work"}, want: sessioncontext.ErrInvalid},
		{name: "shared admission absent", mount: mount, actor: "firebase-actor", selected: SessionContextProject{Storage: "firestore", Project: "project", SpaceID: "space"}, want: sessioncontext.ErrForbidden},
		{name: "catalog unavailable", mount: mount, actor: "firebase-actor", selected: selected, catalog: func(context.Context, SessionContextProject) ([]SessionContextEnvironment, error) {
			return nil, errors.New("unavailable")
		}, want: sessioncontext.ErrUnavailable},
		{name: "identity domain absent", mount: mount, actor: "firebase-actor", selected: selected, catalog: func(context.Context, SessionContextProject) ([]SessionContextEnvironment, error) {
			return []SessionContextEnvironment{{EnvironmentID: "local"}}, nil
		}, want: sessioncontext.ErrUnavailable},
		{name: "invalid mount identity", mount: sessionContextUnitMount{db: mount.db, engine: "firestore", id: "invalid/mount"}, actor: "firebase-actor", selected: selected, want: sessioncontext.ErrInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, _, _, err := NewSessionContextRouteOptions(test.mount, nil, github, test.catalog).Resolve(context.Background(), test.actor, test.selected)
			if !errors.Is(err, test.want) {
				t.Fatalf("got%v want%v", err, test.want)
			}
		})
	}
	override := NewSessionContextRouteOptions(mount, nil, github, func(_ context.Context, source SessionContextProject) ([]SessionContextEnvironment, error) {
		if source.ProjectID != "shared-project" || source.SpaceID != "space" {
			t.Fatal("catalog evaluated before project admission")
		}
		return []SessionContextEnvironment{{EnvironmentID: "configured", IdentityDomain: "domain"}}, nil
	})
	_, _, caps, err := override.Resolve(context.Background(), "firebase-actor", selected)
	if err != nil || len(caps.Environments) != 1 || caps.Environments[0].EnvironmentID != "configured" {
		t.Fatalf("configuredcatalog %+v %v", caps, err)
	}
}

func TestHostedSessionContextErrorConflictsAreMetadataOnly(t *testing.T) {
	for _, test := range []struct {
		err  error
		code string
	}{{sessioncontext.ErrConflict, "version_conflict"}, {sessioncontext.ErrReadOnly, "session_read_only"}} {
		w := httptest.NewRecorder()
		sessionContextError(w, test.err)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), test.code) {
			t.Fatalf("%v: %d %s", test.err, w.Code, w.Body.String())
		}
	}
}

func TestSharedSessionEnvironmentsAndDemo(t *testing.T) {
	ctx := context.Background()
	sel := SessionContextProject{Storage: "firestore", SpaceID: "s", ProjectID: "p"}

	// 1. catalog error
	catErr := errors.New("cat error")
	_, err := sharedSessionEnvironments(ctx, nil, "actor", sel, func(context.Context, SessionContextProject) ([]SessionContextEnvironment, error) {
		return nil, catErr
	})
	if !errors.Is(err, catErr) {
		t.Fatalf("expected cat error, got %v", err)
	}

	// 2. catalog returns environments
	envs, err := sharedSessionEnvironments(ctx, nil, "actor", sel, func(context.Context, SessionContextProject) ([]SessionContextEnvironment, error) {
		return []SessionContextEnvironment{{EnvironmentID: "e1"}}, nil
	})
	if err != nil || len(envs) != 1 {
		t.Fatalf("expected 1 env, got %v %v", envs, err)
	}

	// 3. catalog returns empty -> calls privateDemoSessionEnvironments with shared==nil -> error
	_, err = sharedSessionEnvironments(ctx, nil, "actor", sel, func(context.Context, SessionContextProject) ([]SessionContextEnvironment, error) {
		return nil, nil
	})
	if err == nil {
		t.Fatal("expected error with shared==nil")
	}

	// 4. admittedDemoSessionEnvironments directly
	demoEnvs := admittedDemoSessionEnvironments(sel, []string{"demo"})
	if len(demoEnvs) != 1 || demoEnvs[0].EnvironmentID != "demo" {
		t.Fatalf("unexpected demoEnvs: %+v", demoEnvs)
	}

	// 5. demoSessionEnvironments returns empty -> nil, nil
	oldDemo := demoSessionEnvironments
	t.Cleanup(func() { demoSessionEnvironments = oldDemo })
	demoSessionEnvironments = func(context.Context, *facade4datatug.SharedProjectService, string, string, string) ([]string, error) {
		return []string{}, nil
	}
	emptyEnvs, err := privateDemoSessionEnvironments(ctx, nil, "actor", sel)
	if err != nil || len(emptyEnvs) != 0 {
		t.Fatalf("expected empty envs, got %v %v", emptyEnvs, err)
	}

	// 6. demoSessionEnvironments returns demo env, catalog succeeds
	demoSessionEnvironments = func(context.Context, *facade4datatug.SharedProjectService, string, string, string) ([]string, error) {
		return []string{"demo"}, nil
	}
	realEnvs, err := privateDemoSessionEnvironments(ctx, nil, "actor", sel)
	if err != nil || len(realEnvs) < 1 {
		t.Fatalf("expected real environments, got %v %v", realEnvs, err)
	}

	// 7. sharedPublicConnectionCatalog returns error -> sessioncontext.ErrUnavailable
	oldCat := sharedPublicConnectionCatalog
	t.Cleanup(func() { sharedPublicConnectionCatalog = oldCat })
	sharedPublicConnectionCatalog = func() ([]byte, error) {
		return nil, errors.New("cat fail")
	}
	_, err = privateDemoSessionEnvironments(ctx, nil, "actor", sel)
	if !errors.Is(err, sessioncontext.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable on cat fail, got %v", err)
	}

	// 8. sharedPublicConnectionCatalog returns invalid json
	sharedPublicConnectionCatalog = func() ([]byte, error) {
		return []byte("bad json"), nil
	}
	_, err = privateDemoSessionEnvironments(ctx, nil, "actor", sel)
	if !errors.Is(err, sessioncontext.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable on bad catalog, got %v", err)
	}
}
