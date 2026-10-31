package api4datatug_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

func visibilityReadHTTP(t *testing.T, f *githubVisibilityFixture, options api4datatug.GitHubProjectRouteOptions, path string) *httptest.ResponseRecorder {
	t.Helper()
	previous := apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = previous })
	apicore.GetAuthTokenFromHttpRequest = func(*http.Request, bool) (*sneatauth.Token, error) {
		return &sneatauth.Token{UID: testsupport4datatug.OwnerUID}, nil
	}
	handlers := map[string]http.HandlerFunc{}
	api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { handlers[method+" "+path] = h }, nil, api4datatug.RouteOptions{GitHubProjects: options})
	request := httptest.NewRequest(http.MethodGet, path+"?storage=github.com&project=repo@owner@demo&branch=work", nil)
	request = request.WithContext(facade.WithSneatDB(request.Context(), f.project.DB))
	w := httptest.NewRecorder()
	handlers[http.MethodGet+" "+path](w, request)
	return w
}
func TestGitHubNormalReadsRetainArchivedDefinitionsAndAnnotateSummaryHeaders(t *testing.T) {
	f := newGitHubVisibilityFixture(t)
	manifest := []byte(fmt.Sprintf(`{"id":%q,"title":"Owned","access":"protected","dbModels":[{"id":"model","title":"Model","precision":9007199254740993}],"environments":[{"id":"dev","title":"Dev"}],"dbServers":[{"id":"postgres/warehouse"}],"dataModels":{"externalSchema":{"maximum":9007199254740993}}}`, f.project.ProjectID))
	f.files["demo/datatug-project.json"] = manifest
	f.files["demo/connections/catalog.json"] = []byte(`{"connections":[{"id":"connection","label":"Retained","maximum":9007199254740993}]}`)
	f.files["demo/dbmodels/model.dbmodel.json"] = []byte(`{"id":"model","title":"Model"}`)
	f.files["demo/environments/dev/dev.env.json"] = []byte(`{"id":"dev","title":"Dev"}`)
	f.files["demo/dbs/postgres/warehouse.dbserver.json"] = []byte(`{"id":"warehouse"}`)
	store, err := facade4datatug.NewProjectVisibilityStore(facade4datatug.ProjectVisibilityOptions{Project: f.options.Service, GitHub: api4datatug.NewGitHubProjectVisibilityInventory(f.options)})
	if err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: testsupport4datatug.OwnerUID, Storage: m.GithubStoreID, Project: "repo@owner@demo", Branch: "work"}
	for _, ref := range []datatug.ProjectObjectRef{{Kind: "connection", ID: "connection"}, {Kind: "data-model", ID: "model"}, {Kind: "environment", ID: "dev"}, {Kind: "server", ID: "postgres/warehouse"}} {
		review, err := store.ReviewProjectLifecycle(context.Background(), scope, ref)
		if err != nil || !review.CanArchive {
			t.Fatal(review, err)
		}
		if _, err = store.ChangeProjectLifecycle(context.Background(), scope, datatug.ProjectLifecycleWrite{OperationID: "archive-" + ref.Kind, ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "archive"}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/v0/datatug/projects/project_summary", "/v0/datatug/projects/connection_catalog"} {
		w := visibilityReadHTTP(t, f, f.options, path)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"archived":true`) || !strings.Contains(w.Body.String(), "9007199254740993") {
			t.Fatal("owning definitions or precision lost", w.Code, w.Body.String())
		}
	}
	if !bytes.Equal(f.files["demo/datatug-project.json"], manifest) {
		t.Fatal("visibility changed the owning immutable manifest")
	}
	// Metadata failures must not fall back to a misleading, unannotated active list.
	failed, err := facade4datatug.NewBusinessSharedProjectService(visibilityReadFaultDB{DB: f.project.DB}, environmentUnusedAuthority{}, environmentUnusedAuthority{}, time.Now, f.project.Business)
	if err != nil {
		t.Fatal(err)
	}
	options := f.options
	options.Service = failed
	w := visibilityReadHTTP(t, f, options, "/v0/datatug/projects/connection_catalog")
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "Retained") {
		t.Fatal("metadata failure published partial catalog", w.Code, w.Body.String())
	}
	f.files["demo/datatug-project.json"] = []byte(fmt.Sprintf(`{"id":%q,"title":"Owned","access":"protected","dbModels":[{"id":false}]}`, f.project.ProjectID))
	w = visibilityReadHTTP(t, f, f.options, "/v0/datatug/projects/project_summary")
	if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "dbModels") {
		t.Fatal("invalid summary headers published", w.Code, w.Body.String())
	}
}

type visibilityReadFaultDB struct{ dal.DB }

func (db visibilityReadFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error { return worker(ctx, visibilityReadFaultTx{tx}) }, options...)
}

type visibilityReadFaultTx struct{ dal.ReadTransaction }

func (tx visibilityReadFaultTx) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == "projectLifecycle" {
		return errors.New("visibility metadata unavailable")
	}
	return tx.ReadTransaction.Get(ctx, r)
}

type visibilityNativeMount struct{ database dal.DB }

func (m visibilityNativeMount) ID() string     { return "native-mount" }
func (m visibilityNativeMount) DB() dal.DB     { return m.database }
func (m visibilityNativeMount) Engine() string { return "firestore" }
func TestGitHubPrivateSessionsUseAttestedCanonicalNamespaceAndOwningACL(t *testing.T) {
	f := newGitHubVisibilityFixture(t)
	f.files["demo/environments/dev/dev.env.json"] = []byte(`{"id":"dev","title":"Dev"}`)
	mounted := visibilityNativeMount{database: f.project.DB}
	ctx := context.Background()
	routes := api4datatug.NewSessionContextRouteOptions(mounted, f.options.Service, f.options, nil)
	selected := api4datatug.SessionContextProject{Storage: m.GithubStoreID, Project: "repo@owner@demo", Branch: "work"}
	service, principal, caps, err := routes.Resolve(ctx, testsupport4datatug.OwnerUID, selected)
	if err != nil || caps.OperationScope == nil || caps.OperationScope.SpaceID != testsupport4datatug.SpaceID || caps.OperationScope.NamespaceID == "" {
		t.Fatal("registered GitHub operation namespace missing", caps, err)
	}
	privateScope := &sessioncontext.Scope{EnvironmentID: caps.Environments[0].EnvironmentID, IdentityDomain: caps.Environments[0].IdentityDomain}
	if _, err = service.Execute(ctx, principal, sessioncontext.Command{OpID: "create-owned", Action: "createSession", SessionID: "owned-session", BagID: "owned-bag", DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, Title: "Private owned", Scope: privateScope}); err != nil {
		t.Fatal(err)
	}
	// Retained native archives predate visibility overlays; restore still uses the
	// owning session transition and must retain the invalidated execution fence.
	repo, err := facade4datatug.SessionNativeRepository(mounted, *caps.OperationScope)
	if err != nil {
		t.Fatal(err)
	}
	native, _ := sessioncontext.NewService(repo, func(context.Context, sessioncontext.Access) error { return nil })
	created, err := native.Execute(ctx, principal, sessioncontext.Command{OpID: "create-legacy", Action: "createSession", SessionID: "legacy", BagID: "legacy-bag", DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, Title: "Retained private", Scope: privateScope})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = native.Execute(ctx, principal, sessioncontext.Command{OpID: "archive-legacy", Action: "transitionSession", SessionID: "legacy", DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, ExpectedVersion: created.Receipt.SessionVersion, Transition: "archive"}); err != nil {
		t.Fatal(err)
	}
	before, err := native.GetSnapshot(ctx, principal, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	source := api4datatug.NewGitHubProjectVisibilityInventory(f.options)
	additional := facade4datatug.NewOperationalProjectVisibilityInventory(facade4datatug.OperationalProjectVisibilityOptions{Project: f.options.Service, Mounted: mounted, GitHub: source})
	store, _ := facade4datatug.NewProjectVisibilityStore(facade4datatug.ProjectVisibilityOptions{Project: f.options.Service, GitHub: source, Additional: additional})
	scope := datatug.ProjectLifecycleScope{ActorID: testsupport4datatug.OwnerUID, Storage: m.GithubStoreID, Project: selected.Project, Branch: selected.Branch}
	for _, row := range []struct{ id, action string }{{"owned-session", "archive"}, {"legacy", "restore"}} {
		id, err := sessioncontext.SessionLifecycleID(repo.NativeNamespace(), row.id)
		if err != nil {
			t.Fatal(err)
		}
		ref := datatug.ProjectObjectRef{Kind: "session", ID: id}
		review, err := store.ReviewProjectLifecycle(ctx, scope, ref)
		if err != nil || row.action == "archive" && !review.CanArchive || row.action == "restore" && !review.CanRestore {
			t.Fatal("owning GitHub session excluded", review, err)
		}
		if _, err = store.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "visibility-" + row.action, ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: row.action}}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := service.GetSnapshot(ctx, principal, "owned-session")
	if err != nil || snapshot.Session.State != "active" {
		t.Fatal("visibility revoked private session access", snapshot, err)
	}
	visible, err := f.options.Service.ActiveProjectSessions(ctx, scope, *caps.OperationScope, []sessioncontext.Session{snapshot.Session})
	if err != nil || len(visible) != 0 {
		t.Fatal("canonical archive not applied to owning list", visible, err)
	}
	after, err := native.GetSnapshot(ctx, principal, "legacy")
	if err != nil || after.Session.State != "stopped" || after.Session.NativeFenceGeneration != before.Session.NativeFenceGeneration {
		t.Fatal("legacy restore changed namespace/fence", after.Session, err)
	}
	stranger := scope
	stranger.ActorID = testsupport4datatug.TargetUID
	if _, err = store.ListProjectLifecycle(ctx, stranger, true); err == nil {
		t.Fatal("project non-member enumerated private sessions")
	}
}
