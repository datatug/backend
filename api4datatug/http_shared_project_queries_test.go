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
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type sharedQueryRouteServiceFake struct {
	actorID, spaceID, projectID, folderPath, queryID string
	request                                          dto.SaveQueryRequest
	calls                                            int
	err                                              error
}

func (s *sharedQueryRouteServiceFake) ReadSharedProjectQuery(_ context.Context, actorID, spaceID, projectID, folderPath, queryID string) (*facade4datatug.SharedProjectQueryReadResult, error) {
	s.capture(actorID, spaceID, projectID)
	s.folderPath, s.queryID = folderPath, queryID
	if s.err != nil {
		return nil, s.err
	}
	query, _ := json.Marshal(map[string]string{"id": queryID, "text": "SELECT 1"})
	return &facade4datatug.SharedProjectQueryReadResult{Query: query, Revision: "q1-revision", SaveSupported: true}, nil
}

func (s *sharedQueryRouteServiceFake) ListSharedProjectQueries(_ context.Context, actorID, spaceID, projectID string) ([]datatug.QueryDefWithFolderPath, error) {
	s.capture(actorID, spaceID, projectID)
	if s.err != nil {
		return nil, s.err
	}
	return []datatug.QueryDefWithFolderPath{{FolderPath: "~", QueryDef: datatug.QueryDef{ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: "q"}}, Text: "SELECT secret"}}}, nil
}

func (s *sharedQueryRouteServiceFake) SaveSharedProjectQuery(_ context.Context, actorID, spaceID string, request dto.SaveQueryRequest) (*dto.SaveQueryResponse, error) {
	s.capture(actorID, spaceID, request.ProjectID)
	s.request = request
	if s.err != nil {
		return nil, s.err
	}
	return &dto.SaveQueryResponse{Query: request.Query, Revision: "q1-saved"}, nil
}

func (s *sharedQueryRouteServiceFake) SharedProjectQueryCapabilities(_ context.Context, actorID, spaceID, projectID string) (dto.ProjectCapabilities, error) {
	s.capture(actorID, spaceID, projectID)
	if s.err != nil {
		return dto.ProjectCapabilities{}, s.err
	}
	return dto.ProjectCapabilities{QueryRead: true, QuerySave: true}, nil
}

func (s *sharedQueryRouteServiceFake) ReadSharedProjectSummary(_ context.Context, actorID, spaceID, projectID string) (json.RawMessage, error) {
	s.capture(actorID, spaceID, projectID)
	if s.err != nil {
		return nil, s.err
	}
	return json.RawMessage(`{"id":"project","storage":"firestore"}`), nil
}

func (s *sharedQueryRouteServiceFake) capture(actorID, spaceID, projectID string) {
	s.calls++
	s.actorID, s.spaceID, s.projectID = actorID, spaceID, projectID
}

func verifySharedQueryActor(t *testing.T) {
	t.Helper()
	setQueryActivityVerifier(t, func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	})
}

func TestProjectReadDispatchUsesOneExplicitStorage(t *testing.T) {
	github := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	shared := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }
	handler := projectReadHandler(github, shared)
	for _, test := range []struct {
		name, target string
		want         int
	}{
		{"GitHub", "/?storage=github.com&project=repo@owner@datatug", http.StatusOK},
		{"Firestore", "/?storage=firestore&spaceID=space&project=project", http.StatusAccepted},
		{"duplicate storage", "/?storage=firestore&storage=github.com&spaceID=space&project=project", http.StatusBadRequest},
		{"malformed query", "/?storage=firestore&spaceID=%ZZ", http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler(w, httptest.NewRequest(http.MethodGet, test.target, nil))
			if w.Code != test.want {
				t.Fatalf("status=%d body=%q want %d", w.Code, w.Body.String(), test.want)
			}
		})
	}
}

func TestSaveQueryDispatchRejectsDuplicateMembersAndSelectsFirestore(t *testing.T) {
	handler := httpPostSaveQuery(GitHubProjectRouteOptions{}, SharedProjectQueryRouteOptions{})
	for _, test := range []struct {
		name, body string
		want       int
	}{
		{"Firestore", `{"storage":"firestore"}`, http.StatusServiceUnavailable},
		{"GitHub", `{"storage":"github.com"}`, http.StatusServiceUnavailable},
		{"duplicate storage", `{"storage":"github.com","storage":"firestore"}`, http.StatusBadRequest},
		{"duplicate nested member", `{"storage":"firestore","query":{"text":"a","text":"b"}}`, http.StatusBadRequest},
		{"non-object", `[]`, http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/v0/datatug/queries/save_query", strings.NewReader(test.body))
			w := httptest.NewRecorder()
			handler(w, r)
			if w.Code != test.want {
				t.Fatalf("status=%d body=%q want %d", w.Code, w.Body.String(), test.want)
			}
			if test.name == "Firestore" && !strings.Contains(w.Body.String(), "shared_query_unavailable") {
				t.Fatalf("Firestore request did not select shared handler: %q", w.Body.String())
			}
			if test.name == "GitHub" && !strings.Contains(w.Body.String(), "github_unavailable") {
				t.Fatalf("GitHub request did not select GitHub handler: %q", w.Body.String())
			}
		})
	}
}

func TestSharedProjectSaveWrapperKeepsCoreDTOFlatAndBranchless(t *testing.T) {
	valid := `{"spaceID":"space","storage":"firestore","project":"project","operationId":"save-1","ifNoneMatch":true,"query":{"folderPath":"~","id":"customers","title":"Customers","type":"SQL","text":"SELECT CustomerId FROM chinook.Customer","connectionId":"chinook-sqlite"}}`
	var request sharedProjectQuerySaveRequest
	if err := json.Unmarshal([]byte(valid), &request); err != nil || request.Validate() != nil || request.SpaceID != "space" || request.Query.ID != "customers" {
		t.Fatalf("valid shared save wrapper = %+v, err=%v", request, err)
	}
	for _, body := range []string{
		strings.Replace(valid, `"project":"project"`, `"project":"project","branch":"main"`, 1),
		strings.Replace(valid, `"spaceID":"space"`, `"spaceID":"space","spaceID":"other"`, 1),
		strings.Replace(valid, `"connectionId":"chinook-sqlite"`, `"connectionId":"chinook-sqlite","unexpected":true`, 1),
	} {
		if err := json.Unmarshal([]byte(body), &request); err == nil {
			t.Fatalf("invalid shared save wrapper accepted: %s", body)
		}
	}
}

func TestSharedQueryFolderProjectionOmitsQueryBodies(t *testing.T) {
	folder := buildSharedQueryFolder([]datatug.QueryDefWithFolderPath{
		{FolderPath: "~", QueryDef: datatug.QueryDef{ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: "root"}}, Text: "SELECT secret FROM private_table"}},
		{FolderPath: "reports/monthly", QueryDef: datatug.QueryDef{ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: "monthly"}}, Text: "SELECT private_column FROM private_table"}},
	})
	if folder.ID != "~" || len(folder.Items) != 1 || len(folder.Folders) != 1 || folder.Folders[0].ID != "reports" || len(folder.Folders[0].Folders) != 1 {
		t.Fatalf("unexpected folder tree: %+v", folder)
	}
	encoded, err := json.Marshal(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"SELECT secret", "SELECT private_column", "private_table"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("query body leaked into folder projection: %s", encoded)
		}
	}
}

func TestSharedQueryLocationMatchesPersistedQueryPathGrammar(t *testing.T) {
	for _, test := range []struct {
		location, folder, id string
		valid                bool
	}{
		{"customers", "~", "customers", true},
		{"reports/monthly-summary", "reports", "monthly-summary", true},
		{"customer@x", "", "", false},
		{"reports/archive.v1", "", "", false},
		{"reports//customers", "", "", false},
		{"../customers", "", "", false},
	} {
		folder, id, valid := sharedQueryLocation(test.location)
		if valid != test.valid || valid && (folder != test.folder || id != test.id) {
			t.Errorf("sharedQueryLocation(%q)=(%q,%q,%v), want (%q,%q,%v)", test.location, folder, id, valid, test.folder, test.id, test.valid)
		}
	}
}

func TestSharedProjectQueryReadRoutesAuthenticateAndKeepExistingShapes(t *testing.T) {
	verifySharedQueryActor(t)
	service := &sharedQueryRouteServiceFake{}
	options := SharedProjectQueryRouteOptions{Service: service}
	queries := "/?storage=firestore&spaceID=space&project=project"
	for _, test := range []struct {
		name, target string
		handler      http.HandlerFunc
		contains     string
	}{
		{"summary", queries, httpGetSharedProjectSummary(options), `"storage":"firestore"`},
		{"capabilities", queries, httpGetSharedProjectCapabilities(options), `"queryRead":true`},
		{"all queries", queries, httpGetSharedProjectAllQueries(options), `"items"`},
		{"query revision", queries + "&id=reports%2Fcustomers", httpGetSharedProjectQueryRevision(options), `"revision":"q1-revision"`},
		{"catalog", queries, httpGetSharedProjectConnectionCatalog(options), `"id":"chinook-sqlite"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			test.handler(w, httptest.NewRequest(http.MethodGet, test.target, nil))
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), test.contains) || service.actorID != "verified-actor" || service.spaceID != "space" || service.projectID != "project" {
				t.Fatalf("response=%d body=%q service=%+v", w.Code, w.Body.String(), service)
			}
			if test.name == "all queries" && strings.Contains(w.Body.String(), "SELECT secret") {
				t.Fatalf("folder listing exposed query body: %s", w.Body.String())
			}
			if test.name == "query revision" && (service.folderPath != "reports" || service.queryID != "customers") {
				t.Fatalf("query location was not resolved: folder=%q id=%q", service.folderPath, service.queryID)
			}
		})
	}
	if service.calls != 5 {
		t.Fatalf("read routes made %d service calls", service.calls)
	}
}

func TestSharedProjectQueryRoutesFailClosedForBadScopeAndAuthority(t *testing.T) {
	service := &sharedQueryRouteServiceFake{}
	handler := httpGetSharedProjectCapabilities(SharedProjectQueryRouteOptions{Service: service})
	setQueryActivityVerifier(t, func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("invalid token")
	})
	bad := httptest.NewRecorder()
	handler(bad, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project&extra=1", nil))
	if bad.Code != http.StatusBadRequest || service.calls != 0 {
		t.Fatalf("bad scope response=%d calls=%d", bad.Code, service.calls)
	}
	unauthorized := httptest.NewRecorder()
	handler(unauthorized, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project", nil))
	if unauthorized.Code != http.StatusUnauthorized || service.calls != 0 {
		t.Fatalf("auth failure response=%d calls=%d", unauthorized.Code, service.calls)
	}
	verifySharedQueryActor(t)
	service.err = facade4datatug.ErrSharedProjectUnauthorized
	denied := httptest.NewRecorder()
	handler(denied, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project", nil))
	if denied.Code != http.StatusForbidden || service.calls != 1 || strings.Contains(denied.Body.String(), "verified-actor") {
		t.Fatalf("authority denial response=%d body=%q calls=%d", denied.Code, denied.Body.String(), service.calls)
	}
	missing := httptest.NewRecorder()
	httpGetSharedProjectSummary(SharedProjectQueryRouteOptions{})(missing, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project", nil))
	if missing.Code != http.StatusServiceUnavailable {
		t.Fatalf("unbound route status=%d", missing.Code)
	}
}

func TestSharedProjectQuerySaveHTTPUsesVerifiedActorAndBoundsBody(t *testing.T) {
	verifySharedQueryActor(t)
	service := &sharedQueryRouteServiceFake{}
	handler := httpPostSharedProjectQuery(SharedProjectQueryRouteOptions{Service: service})
	valid := `{"spaceID":"space","storage":"firestore","project":"project","operationId":"save-1","ifNoneMatch":true,"query":{"folderPath":"~","id":"customers","title":"Customers","type":"SQL","text":"SELECT 1","connectionId":"chinook-sqlite"}}`
	r := httptest.NewRequest(http.MethodPost, "/v0/datatug/queries/save_query", strings.NewReader(valid))
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	w := httptest.NewRecorder()
	handler(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"revision":"q1-saved"`) || service.calls != 1 || service.actorID != "verified-actor" || service.spaceID != "space" || service.projectID != "project" || service.request.OperationID != "save-1" {
		t.Fatalf("save response=%d body=%q service=%+v", w.Code, w.Body.String(), service)
	}
	for _, test := range []struct {
		name, contentType, body string
		want                    int
	}{
		{"wrong media type", "application/jsonfoo", valid, http.StatusUnsupportedMediaType},
		{"duplicate member", "application/json", strings.Replace(valid, `"spaceID":"space"`, `"spaceID":"space","spaceID":"other"`, 1), http.StatusBadRequest},
		{"unknown member", "application/json", strings.Replace(valid, `"operationId":"save-1"`, `"operationId":"save-1","actorID":"forged"`, 1), http.StatusBadRequest},
		{"branch rejected", "application/json", strings.Replace(valid, `"project":"project"`, `"project":"project","branch":"main"`, 1), http.StatusBadRequest},
		{"oversized", "application/json", `{"padding":"` + strings.Repeat("x", sharedQueryBodyLimit) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := service.calls
			request := httptest.NewRequest(http.MethodPost, "/v0/datatug/queries/save_query", strings.NewReader(test.body))
			request.Header.Set("Content-Type", test.contentType)
			response := httptest.NewRecorder()
			handler(response, request)
			if response.Code != test.want || service.calls != before {
				t.Fatalf("response=%d body=%q service calls=%d want=%d", response.Code, response.Body.String(), service.calls-before, test.want)
			}
		})
	}
}

func TestWriteSharedProjectQueryError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
		body string
	}{
		{facade4datatug.ErrSharedProjectNotFound, http.StatusNotFound, "project_not_found"},
		{facade4datatug.ErrSharedProjectUnauthorized, http.StatusForbidden, "project_denied"},
		{facade4datatug.ErrBusinessServiceEnded, http.StatusForbidden, "project_denied"},
		{facade4datatug.ErrSharedProjectQueryInvalid, http.StatusBadRequest, "invalid_query"},
		{dto.ErrUnsupportedCapability, http.StatusBadRequest, "invalid_query"},
		{facade4datatug.ErrSharedProjectQueryConflict, http.StatusConflict, "conflict"},
		{dto.ErrOperationConflict, http.StatusConflict, "conflict"},
		{dto.ErrQueryRevisionConflict, http.StatusConflict, "conflict"},
		{context.Canceled, http.StatusRequestTimeout, "request_canceled"},
		{errors.New("other"), http.StatusServiceUnavailable, "shared_query_unavailable"},
	} {
		t.Run(tc.body, func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeSharedProjectQueryError(rec, tc.err)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.body) {
				t.Fatalf("expected code=%d body=%s, got %d %s", tc.code, tc.body, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestSharedProjectQueryEndpoints_Coverage(t *testing.T) {
	verifySharedQueryActor(t)
	service := &sharedQueryRouteServiceFake{}
	opts := SharedProjectQueryRouteOptions{Service: service}

	// 1. httpGetSharedProjectQueryRevision
	revHandler := httpGetSharedProjectQueryRevision(opts)

	// Invalid location
	rec := httptest.NewRecorder()
	revHandler(rec, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project&id=/bad/path/", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad location, got %d", rec.Code)
	}

	// Service error
	service.err = errors.New("read failed")
	rec = httptest.NewRecorder()
	revHandler(rec, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project&id=valid_id", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on service error, got %d", rec.Code)
	}

	// Success
	service.err = nil
	rec = httptest.NewRecorder()
	revHandler(rec, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project&id=subfolder/valid_id", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on success, got %d", rec.Code)
	}

	// 2. httpGetSharedProjectConnectionCatalog
	catHandler := httpGetSharedProjectConnectionCatalog(opts)

	// Capabilities error
	service.err = errors.New("caps failed")
	rec = httptest.NewRecorder()
	catHandler(rec, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on caps error, got %d", rec.Code)
	}

	// Public catalog error
	service.err = nil
	oldCat := sharedPublicConnectionCatalog
	t.Cleanup(func() { sharedPublicConnectionCatalog = oldCat })
	sharedPublicConnectionCatalog = func() ([]byte, error) {
		return nil, errors.New("no catalog")
	}
	rec = httptest.NewRecorder()
	catHandler(rec, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on catalog error, got %d", rec.Code)
	}

	// Catalog success
	sharedPublicConnectionCatalog = oldCat
	rec = httptest.NewRecorder()
	catHandler(rec, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on catalog success, got %d", rec.Code)
	}

	// 3. sharedQueryLocation and sharedQueryPathSegment branches
	for _, bad := range []string{"", "/a", "a/", "a\\b", "a/../b", "a/!bad"} {
		if _, _, ok := sharedQueryLocation(bad); ok {
			t.Fatalf("expected bad location %q rejected", bad)
		}
	}
	if sharedQueryPathSegment("") {
		t.Fatal("expected empty segment rejected")
	}
	if !sharedQueryPathSegment("valid-Segment_123") {
		t.Fatal("expected valid-Segment_123 accepted")
	}

	// 4. httpPostSaveQuery routing
	saveHandler := httpPostSaveQuery(GitHubProjectRouteOptions{}, opts)

	// Content-Length too large
	reqLarge := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`))
	reqLarge.ContentLength = maxSaveGitHubQueryRequestBytes + 1
	rec = httptest.NewRecorder()
	saveHandler(rec, reqLarge)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", rec.Code)
	}

	// Duplicate JSON members
	rec = httptest.NewRecorder()
	saveHandler(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":1,"a":2}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for duplicate members, got %d", rec.Code)
	}

	// Storage firestore routing
	rec = httptest.NewRecorder()
	saveHandler(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"storage":"firestore"}`)))
	// Passes to httpPostSharedProjectQuery, which checks Content-Type
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 from shared post, got %d", rec.Code)
	}

	// Combined handlers: httpGetProjectAllQueries and httpGetProjectQueryRevision
	allQueriesHandler := httpGetProjectAllQueries(GitHubProjectRouteOptions{}, opts)
	rec = httptest.NewRecorder()
	allQueriesHandler(rec, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from all queries, got %d", rec.Code)
	}

	queryRevHandler := httpGetProjectQueryRevision(GitHubProjectRouteOptions{}, opts)
	rec = httptest.NewRecorder()
	queryRevHandler(rec, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project&id=valid", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from query rev, got %d", rec.Code)
	}
}
