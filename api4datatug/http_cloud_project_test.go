package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type cloudProjectRouteFake struct {
	create  facade4datatug.CloudProjectCreateCommand
	save    facade4datatug.ProjectConnectionSaveCommand
	err     error
	created int
}

func (f *cloudProjectRouteFake) CreateCloudProject(_ context.Context, c facade4datatug.CloudProjectCreateCommand) (facade4datatug.CloudProjectRef, error) {
	f.create = c
	f.created++
	if f.err != nil {
		return facade4datatug.CloudProjectRef{}, f.err
	}
	return facade4datatug.CloudProjectRef{SpaceID: "sp1", ProjectID: "cp1", EnvironmentID: "dev"}, nil
}

func (f *cloudProjectRouteFake) SaveProjectConnection(_ context.Context, c facade4datatug.ProjectConnectionSaveCommand) (models4datatug.ProjectConnectionSaveResult, error) {
	f.save = c
	if f.err != nil {
		return models4datatug.ProjectConnectionSaveResult{}, f.err
	}
	return models4datatug.ProjectConnectionSaveResult{ConnectionID: "chinook-sqlite", ConnectionsRevision: 2}, nil
}

func TestCreateCloudProjectHTTP(t *testing.T) {
	if w := postShared(httpPostCreateCloudProject(CloudProjectRouteOptions{}), `{}`); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unbound = %d", w.Code)
	}
	stubVerification(t, sneatcoretesting.NewMemoryDB())
	fake := &cloudProjectRouteFake{}
	h := httpPostCreateCloudProject(CloudProjectRouteOptions{Service: fake})
	w := postShared(h, `{"commandID":"cmd1","title":"My first project","spaceID":"forged","type":"company"}`)
	if w.Code != http.StatusCreated || w.Header().Get("Cache-Control") != "no-store" || strings.TrimSpace(w.Body.String()) != `{"spaceID":"sp1","projectID":"cp1","environmentID":"dev"}` {
		t.Fatalf("create = %d %s", w.Code, w.Body.String())
	}
	if fake.create != (facade4datatug.CloudProjectCreateCommand{ActorID: "user1", CommandID: "cmd1", Title: "My first project"}) {
		t.Fatalf("command = %+v", fake.create)
	}
	for _, body := range []string{`{"commandID":"bad/id","title":"T"}`, `{"commandID":"c","title":" T"}`} {
		if w := postShared(h, body); w.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d", body, w.Code)
		}
	}
	for err, want := range map[error]int{
		facade4datatug.ErrSharedProjectUnauthorized: http.StatusForbidden,
		facade4datatug.ErrSharedProjectConflict:     http.StatusConflict,
		facade4datatug.ErrSharedProjectInvalid:      http.StatusBadRequest,
		facade4datatug.ErrCloudProjectDeleted:       http.StatusGone,
		errors.New("internal"):                      http.StatusServiceUnavailable,
	} {
		fake.err = err
		if w := postShared(h, `{"commandID":"cmd1","title":"T"}`); w.Code != want || strings.Contains(w.Body.String(), "internal") {
			t.Fatalf("%v = %d %s", err, w.Code, w.Body.String())
		}
	}
	original := verifyAuthenticatedRequestAndDecodeBody
	t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody = original })
	verifyAuthenticatedRequestAndDecodeBody = func(http.ResponseWriter, *http.Request, verify.RequestOptions, facade.Request) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), nil), nil
	}
	if w := postShared(h, `{}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d", w.Code)
	}
}

func postConnection(handler http.HandlerFunc, contentType, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v0/datatug/connections/save_connection", strings.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}

func TestSaveProjectConnectionHTTP(t *testing.T) {
	if w := postConnection(httpPostSaveProjectConnection(CloudProjectRouteOptions{}), "application/json", `{}`); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unbound = %d", w.Code)
	}
	fake := &cloudProjectRouteFake{}
	h := httpPostSaveProjectConnection(CloudProjectRouteOptions{Service: fake})
	if w := postConnection(h, "text/plain", `{}`); w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("content type = %d", w.Code)
	}
	setQueryActivityVerifier(t, func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("unauthenticated")
	})
	if w := postConnection(h, "application/json", `{}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d", w.Code)
	}
	setQueryActivityVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), nil), nil
	})
	if w := postConnection(h, "application/json", `{}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("no uid = %d", w.Code)
	}
	verifySharedQueryActor(t)
	valid := `{"storage":"firestore","spaceID":"sp1","project":"cp1","operationId":"op1","ifMatch":"1","demoDb":"chinook"}`
	w := postConnection(h, "application/json", valid)
	if w.Code != http.StatusOK || w.Header().Get("ETag") != `"2"` || strings.TrimSpace(w.Body.String()) != `{"connectionID":"chinook-sqlite","connectionsRevision":2}` {
		t.Fatalf("save = %d %s %s", w.Code, w.Header().Get("ETag"), w.Body.String())
	}
	if fake.save != (facade4datatug.ProjectConnectionSaveCommand{ActorID: "verified-actor", SpaceID: "sp1", ProjectID: "cp1", OperationID: "op1", IfMatch: "1", DemoDB: "chinook"}) {
		t.Fatalf("command = %+v", fake.save)
	}
	for body, code := range map[string]string{
		`{"storage":"firestore","demoDb":"pubs"}`:                                            "unsupported_demo_db",
		`{"storage":"firestore","demoDb":"mysql"}`:                                           "unsupported_demo_db",
		`{"storage":"github.com","demoDb":"chinook"}`:                                        "invalid_connection",
		`{"storage":"firestore","demoDb":"chinook","extra":1}`:                               "invalid_connection",
		`{"storage":"firestore","storage":"firestore"}`:                                      "invalid_connection",
		`{"storage":"firestore","demoDb":"chinook"} {}`:                                      "invalid_connection",
		`{"storage":"firestore","demoDb":"chinook","x":"` + strings.Repeat("a", 5000) + `"}`: "invalid_connection",
	} {
		if w := postConnection(h, "application/json", body); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), code) {
			t.Fatalf("%.60s = %d %s", body, w.Code, w.Body.String())
		}
	}
	for err, want := range map[error]int{
		facade4datatug.ErrProjectConnectionsUnsupported: http.StatusConflict,
		facade4datatug.ErrSharedProjectQueryInvalid:     http.StatusBadRequest,
		facade4datatug.ErrSharedProjectQueryConflict:    http.StatusConflict,
		dto.ErrOperationConflict:                        http.StatusConflict,
		facade4datatug.ErrSharedProjectUnauthorized:     http.StatusForbidden,
		errors.New("internal"):                          http.StatusServiceUnavailable,
	} {
		fake.err = err
		if w := postConnection(h, "application/json", valid); w.Code != want {
			t.Fatalf("%v = %d %s", err, w.Code, w.Body.String())
		}
	}
}

type ownCatalogQueryFake struct {
	sharedQueryRouteServiceFake
	catalog facade4datatug.ProjectConnectionCatalog
	readErr error
}

func (f *ownCatalogQueryFake) ReadProjectConnectionCatalog(context.Context, string, string, string) (facade4datatug.ProjectConnectionCatalog, error) {
	return f.catalog, f.readErr
}

func getCatalog(handler http.HandlerFunc) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/projects/connection_catalog?storage=firestore&spaceID=sp1&project=cp1", nil))
	return w
}

func TestConnectionCatalogServesOwnEntriesOrPinnedDemo(t *testing.T) {
	verifySharedQueryActor(t)
	own := &ownCatalogQueryFake{catalog: facade4datatug.ProjectConnectionCatalog{Own: true, Revision: 3, Format: json.RawMessage(`"datatug-demo-connections/v1"`), Entries: []json.RawMessage{json.RawMessage(`{"id":"chinook-sqlite"}`)}}}
	w := getCatalog(httpGetSharedProjectConnectionCatalog(SharedProjectQueryRouteOptions{Service: own}))
	if w.Code != http.StatusOK || w.Header().Get("ETag") != `"3"` || strings.TrimSpace(w.Body.String()) != `{"format":"datatug-demo-connections/v1","connections":[{"id":"chinook-sqlite"}],"connectionsRevision":3}` {
		t.Fatalf("own catalog = %d %s %s", w.Code, w.Header().Get("ETag"), w.Body.String())
	}
	own.catalog = facade4datatug.ProjectConnectionCatalog{}
	pinned, err := sharedPublicConnectionCatalog()
	if err != nil {
		t.Fatal(err)
	}
	w = getCatalog(httpGetSharedProjectConnectionCatalog(SharedProjectQueryRouteOptions{Service: own}))
	var got, want any
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || json.Unmarshal(pinned, &want) != nil || w.Header().Get("ETag") != "" {
		t.Fatalf("legacy catalog = %d", w.Code)
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatal("legacy project no longer serves the pinned demo catalog")
	}
	older := getCatalog(httpGetSharedProjectConnectionCatalog(SharedProjectQueryRouteOptions{Service: &sharedQueryRouteServiceFake{}}))
	if older.Code != http.StatusOK || older.Header().Get("ETag") != "" {
		t.Fatalf("service without own catalogs = %d", older.Code)
	}
	own.readErr = facade4datatug.ErrSharedProjectUnauthorized
	if w := getCatalog(httpGetSharedProjectConnectionCatalog(SharedProjectQueryRouteOptions{Service: own})); w.Code != http.StatusForbidden {
		t.Fatalf("catalog read error = %d", w.Code)
	}
}

func TestCloudProjectRoutesRegistered(t *testing.T) {
	routes := map[string]bool{}
	RegisterHttpRoutesWithOptions(func(method, path string, _ http.HandlerFunc) { routes[method+" "+path] = true }, fakeIDs{}, RouteOptions{})
	for _, route := range []string{"POST /v0/datatug/projects/create_cloud_project", "POST /v0/datatug/connections/save_connection"} {
		if !routes[route] {
			t.Fatalf("%s is not registered", route)
		}
	}
}

// cloudProjectRouteCount is the number of routes registerCloudProjectRoutes adds.
const cloudProjectRouteCount = 2

func TestConnectionCatalogOlderServiceKeepsCapabilitiesGate(t *testing.T) {
	verifySharedQueryActor(t)
	denied := &sharedQueryRouteServiceFake{err: facade4datatug.ErrSharedProjectUnauthorized}
	if w := getCatalog(httpGetSharedProjectConnectionCatalog(SharedProjectQueryRouteOptions{Service: denied})); w.Code != http.StatusForbidden || denied.calls != 1 {
		t.Fatalf("older service denial = %d after %d calls", w.Code, denied.calls)
	}
	own := &ownCatalogQueryFake{}
	if w := getCatalog(httpGetSharedProjectConnectionCatalog(SharedProjectQueryRouteOptions{Service: own})); w.Code != http.StatusOK || own.calls != 0 {
		t.Fatalf("own-catalog service ran the capabilities gate too: %d calls", own.calls)
	}
}

func TestCreateCloudProjectHTTPBindsImmutableDemoSource(t *testing.T) {
	stubVerification(t, sneatcoretesting.NewMemoryDB())
	fake := &cloudProjectRouteFake{}
	handler := httpPostCreateCloudProject(CloudProjectRouteOptions{Service: fake})
	source := models4datatug.GitHubProjectCloneSource{Kind: "github-project", RepositoryID: 330379815, Owner: "datatug", Name: "datatug-demo-project", Folder: "demo-project-1", Branch: "main", Commit: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40)}
	body, _ := json.Marshal(map[string]any{"commandID": "copy1", "title": "My demo", "source": source})
	w := postShared(handler, string(body))
	if w.Code != http.StatusCreated || fake.create.ActorID != "user1" || fake.create.Clone == nil || fake.create.Clone.Source != source || fake.create.Clone.ReadFiles == nil {
		t.Fatalf("source binding: %d %s %+v", w.Code, w.Body.String(), fake.create)
	}
	for _, mutate := range []func(*models4datatug.GitHubProjectCloneSource){func(s *models4datatug.GitHubProjectCloneSource) { s.Commit = "main" }, func(s *models4datatug.GitHubProjectCloneSource) { s.RepositoryID = 42 }, func(s *models4datatug.GitHubProjectCloneSource) { s.Tree = "" }, func(s *models4datatug.GitHubProjectCloneSource) { s.Folder = "other" }} {
		bad := source
		mutate(&bad)
		body, _ = json.Marshal(map[string]any{"commandID": "copy1", "title": "My demo", "source": bad})
		count := fake.created
		w = postShared(handler, string(body))
		if w.Code != http.StatusBadRequest || fake.created != count {
			t.Fatalf("invalid source reached service: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestGitHubActiveQueryProjectionPreservesSourceForDirectReads(t *testing.T) {
	source := &githubstore4datatug.QueryFolder{ID: "~", Items: []json.RawMessage{json.RawMessage(`{"id":"active"}`), json.RawMessage(`{"id":"archived"}`)}, Folders: []*githubstore4datatug.QueryFolder{{ID: "nested", Items: []json.RawMessage{json.RawMessage(`{"id":"nested-query"}`)}}}}
	filterGitHubQueryFolder(source, "", map[datatug.ProjectObjectRef]bool{{Kind: "query", ID: "archived"}: true, {Kind: "query-folder", ID: "nested"}: true})
	if len(source.Items) != 1 || len(source.Folders) != 0 || string(source.Items[0]) != `{"id":"active"}` {
		t.Fatalf("active projection=%+v", source)
	}
}

func TestSharedCloudEmptyQueryFoldersSurviveTreeProjection(t *testing.T) {
	root := buildSharedQueryFolder(nil, "reports/empty")
	if len(root.Items) != 0 || len(root.Folders) != 1 || root.Folders[0].ID != "reports" || len(root.Folders[0].Folders) != 1 || root.Folders[0].Folders[0].ID != "empty" || len(root.Folders[0].Folders[0].Items) != 0 {
		t.Fatalf("empty declarations lost: %+v", root)
	}
}
