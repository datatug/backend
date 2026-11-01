package api4datatug_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

func ordinaryDiscoveryReadHTTP(t *testing.T, f *githubVisibilityFixture, actor, path string, contexts ...context.Context) *httptest.ResponseRecorder {
	t.Helper()
	previous := apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = previous })
	apicore.GetAuthTokenFromHttpRequest = func(*http.Request, bool) (*sneatauth.Token, error) { return &sneatauth.Token{UID: actor}, nil }
	routes := map[string]http.HandlerFunc{}
	api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { routes[method+" "+path] = h }, nil, api4datatug.RouteOptions{GitHubProjects: f.options})
	request := httptest.NewRequest("GET", path+"?storage=github.com&project=repo@owner@demo&branch=work", nil)
	if len(contexts) != 0 {
		request = request.WithContext(contexts[0])
	}
	request = request.WithContext(facade.WithSneatDB(request.Context(), f.project.DB))
	response := httptest.NewRecorder()
	before := f.refCalls
	routes["GET "+path](response, request)
	if response.Code == http.StatusOK && f.refCalls != before+1 {
		t.Fatal("successful discovery did not use exactly one immutable source head")
	}
	return response
}

func TestOrdinaryGitHubDiscoveryAdmitsSourceBudgetBeforeBlobFetch(t *testing.T) {
	f := newGitHubVisibilityFixture(t)
	bytesByOID := map[string]int{}
	body := []byte(`{"id":"small"}`)
	f.files["demo/dbs/postgres/small.dbserver.json"] = body
	bytesByOID[visibilityOID(body)] = len(body)
	base := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = base })
	fetched, calls := 0, 0
	http.DefaultTransport = environmentTransport(func(r *http.Request) (*http.Response, error) {
		if oid, ok := strings.CutPrefix(r.URL.Path, "/repos/owner/repo/git/blobs/"); ok {
			if size, server := bytesByOID[oid]; server {
				fetched += size
				calls++
			}
		}
		return base.RoundTrip(r)
	})
	positive := ordinaryDiscoveryReadHTTP(t, f, testsupport4datatug.MemberUID, "/v0/datatug/dbservers/discovery_refs")
	if positive.Code != http.StatusOK || calls != 1 || fetched != len(body) {
		t.Fatalf("positive did not exercise actual owning blob client: %d calls=%d bytes=%d", positive.Code, calls, fetched)
	}
	for i := 0; i < 9; i++ {
		body := []byte(fmt.Sprintf(`{"id":"server%d","padding":"%s"}`, i, strings.Repeat("x", 1<<20)))
		f.files[fmt.Sprintf("demo/dbs/postgres/server%d.dbserver.json", i)] = body
		bytesByOID[visibilityOID(body)] = len(body)
	}
	fetched, calls = 0, 0
	negative := ordinaryDiscoveryReadHTTP(t, f, testsupport4datatug.MemberUID, "/v0/datatug/dbservers/discovery_refs")
	if negative.Code < 400 || calls != 0 || fetched != 0 {
		t.Fatalf("oversized source fetched before admission: %d calls=%d bytes=%d", negative.Code, calls, fetched)
	}
}

type discoveryCancelAfterArchiveDB struct {
	dal.DB
	cancel    context.CancelFunc
	completed *bool
}

func (db discoveryCancelAfterArchiveDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	archive := false
	err := db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, discoveryObserveArchiveTx{ReadTransaction: tx, archive: &archive})
	}, options...)
	if archive && err == nil {
		*db.completed = true
		db.cancel()
	}
	return err
}

type discoveryObserveArchiveTx struct {
	dal.ReadTransaction
	archive *bool
}

func (tx discoveryObserveArchiveTx) Get(ctx context.Context, value record.Record) error {
	err := tx.ReadTransaction.Get(ctx, value)
	if value.Key().Collection() == "projectLifecycle" {
		*tx.archive = true
	}
	return err
}

func TestOrdinaryGitHubMeaningDiscoveryRefusesCancellationAfterArchiveSession(t *testing.T) {
	f := newGitHubVisibilityFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	completed := false
	database := discoveryCancelAfterArchiveDB{DB: f.project.DB, cancel: cancel, completed: &completed}
	service, err := facade4datatug.NewBusinessSharedProjectService(database, environmentUnusedAuthority{}, environmentUnusedAuthority{}, time.Now, f.project.Business)
	if err != nil {
		t.Fatal(err)
	}
	f.options.Service = service
	response := ordinaryDiscoveryReadHTTP(t, f, testsupport4datatug.MemberUID, "/v0/datatug/meanings/discovery", ctx)
	if !completed || ctx.Err() == nil || response.Code < 400 || strings.Contains(response.Body.String(), `"revision"`) {
		t.Fatalf("late archive cancellation released catalog: completed=%v status=%d body=%s", completed, response.Code, response.Body)
	}
}

func TestOrdinaryGitHubDiscoveryRealAuthorizationAndFullCatalogBinding(t *testing.T) {
	f := newGitHubVisibilityFixture(t)
	f.files["demo/datatug-project.json"] = []byte(fmt.Sprintf(`{"id":%q,"title":"Owned","access":"protected","dbServers":[{"id":"postgres/warehouse"}]}`, f.project.ProjectID))
	f.files["demo/dbs/postgres/warehouse.dbserver.json"] = []byte(`{"id":"warehouse","host":"private-host","password":"private-value"}`)
	f.files["demo/dbs/postgres/unlisted.dbserver.json"] = []byte(`{"id":"unlisted","host":"private-host"}`)
	f.files["demo/datatug-meanings.json"] = []byte(`{"version":1,"entities":[{"documentId":"project","conceptId":"active","name":"Active","origin":"project","fields":[]},{"documentId":"project","conceptId":"hidden","name":"Hidden","origin":"project","fields":[]}]}`)
	store, err := facade4datatug.NewProjectVisibilityStore(facade4datatug.ProjectVisibilityOptions{Project: f.options.Service, GitHub: api4datatug.NewGitHubProjectVisibilityInventory(f.options)})
	if err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: testsupport4datatug.OwnerUID, Storage: m.GithubStoreID, Project: "repo@owner@demo", Branch: "work"}
	for _, ref := range []datatug.ProjectObjectRef{{Kind: "server", ID: "postgres/warehouse"}, {Kind: "meaning", ID: "project/hidden"}} {
		review, err := store.ReviewProjectLifecycle(t.Context(), scope, ref)
		if err != nil || !review.CanArchive {
			t.Fatal("owning source cannot archive fixture", review, err)
		}
		if _, err := store.ChangeProjectLifecycle(t.Context(), scope, datatug.ProjectLifecycleWrite{OperationID: "hide-" + ref.Kind, ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "archive"}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, actor := range []string{testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID} {
		response := ordinaryDiscoveryReadHTTP(t, f, actor, "/v0/datatug/dbservers/discovery_refs")
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "private") || strings.Contains(response.Body.String(), "warehouse") {
			t.Fatalf("identity projection %d %s", response.Code, response.Body)
		}
		var refs []datatug.ProjectObjectRef
		if json.Unmarshal(response.Body.Bytes(), &refs) != nil || !reflect.DeepEqual(refs, []datatug.ProjectObjectRef{{Kind: "server", ID: "postgres/unlisted"}}) {
			t.Fatal("unlisted owned source lost", response.Body)
		}
		fullResponse := ordinaryDiscoveryReadHTTP(t, f, actor, "/v0/datatug/meanings/catalog")
		activeResponse := ordinaryDiscoveryReadHTTP(t, f, actor, "/v0/datatug/meanings/discovery")
		if fullResponse.Code != http.StatusOK || activeResponse.Code != http.StatusOK {
			t.Fatalf("catalog/discovery %d %d %s", fullResponse.Code, activeResponse.Code, activeResponse.Body)
		}
		var full, active datatug.ProjectMeaningsCatalog
		if json.Unmarshal(fullResponse.Body.Bytes(), &full) != nil || json.Unmarshal(activeResponse.Body.Bytes(), &active) != nil || len(full.Entities) != 2 || len(active.Entities) != 1 || active.Entities[0].ConceptID != "active" {
			t.Fatal("wrong full/active source binding", full, active)
		}
		full.Entities = active.Entities
		if !reflect.DeepEqual(full, active) {
			t.Fatal("projection changed complete-snapshot revision, scope or flags")
		}
		if active.Scope.Branch != "work" || active.Scope.Project != scope.Project || active.Writable || active.Revision == "public-read-only" {
			t.Fatal("hosted read invented browser metadata", active)
		}
	}
	for _, route := range []string{"/v0/datatug/dbservers/discovery_refs", "/v0/datatug/meanings/discovery"} {
		response := ordinaryDiscoveryReadHTTP(t, f, testsupport4datatug.TargetUID, route)
		if response.Code != http.StatusForbidden || strings.Contains(response.Body.String(), "unlisted") || strings.Contains(response.Body.String(), "Active") {
			t.Fatal("unassigned actor read discovery", response.Code, response.Body)
		}
	}
	failed, err := facade4datatug.NewBusinessSharedProjectService(visibilityReadFaultDB{DB: f.project.DB}, environmentUnusedAuthority{}, environmentUnusedAuthority{}, time.Now, f.project.Business)
	if err != nil {
		t.Fatal(err)
	}
	f.options.Service = failed
	for _, route := range []string{"/v0/datatug/dbservers/discovery_refs", "/v0/datatug/meanings/discovery"} {
		response := ordinaryDiscoveryReadHTTP(t, f, testsupport4datatug.OwnerUID, route)
		if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "unlisted") || strings.Contains(response.Body.String(), "Active") {
			t.Fatal("archive-state failure became all active", response.Code, response.Body)
		}
	}
}
