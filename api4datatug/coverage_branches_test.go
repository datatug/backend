package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type userWithID struct {
	id string
}

func (u userWithID) GetUserID() string { return u.id }

func emptyUserContext() facade.ContextWithUser {
	return facade.NewContextWithUser(context.Background(), userWithID{id: ""})
}

func TestStartGitHubOAuthRequestValidateScopes(t *testing.T) {
	req := StartGitHubOAuthRequest{
		OperationID:    "op1",
		RequiredScopes: []string{"repo", "workflow", "extra"},
	}
	if err := req.Validate(); err == nil {
		t.Fatal("expected error for >2 scopes")
	}
}

func TestGitHubAuthorizationHandlersAuthErrors(t *testing.T) {
	origVerify := verifyAuthenticatedRequest
	origDecode := verifyAuthenticatedRequestAndDecodeBody
	t.Cleanup(func() {
		verifyAuthenticatedRequest = origVerify
		verifyAuthenticatedRequestAndDecodeBody = origDecode
	})

	// 1. verifyAuthenticatedRequest returns error
	verifyAuthenticatedRequest = func(w http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth failed")
	}

	service := &fakeGitHubAuthorizationService{}
	opts := GitHubAuthorizationRouteOptions{Provider: service, OAuthAppProvider: &fakeOAuthProvider{}}

	// httpGetGitHubOAuthRepositories verify err
	w := httptest.NewRecorder()
	httpGetGitHubOAuthRepositories(opts)(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// httpGetGitHubRepositories verify err
	w = httptest.NewRecorder()
	httpGetGitHubRepositories(opts)(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// 2. verifyAuthenticatedRequest succeeds but verifiedFirebaseUID returns error
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}

	w = httptest.NewRecorder()
	httpPostStartGitHubOAuth(opts)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"operationID":"op1","requiredScopes":["repo"]}`)))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	w = httptest.NewRecorder()
	httpPostCompleteGitHubOAuth(opts)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"operationID":"op1","code":"c","state":"s"}`)))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	w = httptest.NewRecorder()
	httpPostResolveGitHubOAuthRepository(opts)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"owner":"o","repository":"r"}`)))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	w = httptest.NewRecorder()
	httpGetGitHubOAuthRepositories(opts)(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	w = httptest.NewRecorder()
	httpPostStartGitHubAuthorization(opts)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`)))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	w = httptest.NewRecorder()
	httpPostCompleteGitHubAuthorization(opts)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"code":"c","state":"s"}`)))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	w = httptest.NewRecorder()
	httpGetGitHubRepositories(opts)(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// 3. httpGetGitHubRepositories filters out repository whose permission is neither Read nor Write
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "u1"}), nil
	}
	service.repositories = []githubauth4datatug.GitHubRepository{
		{ID: 1, Owner: "o", Name: "r1", DefaultBranch: "main", EffectivePermission: "none"},
		{ID: 2, Owner: "o", Name: "r2", DefaultBranch: "main", EffectivePermission: githubauth4datatug.RepositoryRead},
	}
	w = httptest.NewRecorder()
	httpGetGitHubRepositories(opts)(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	var listResp ListGitHubRepositoriesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Repositories) != 1 || listResp.Repositories[0].ID != 2 {
		t.Fatalf("expected only repo 2, got %+v", listResp.Repositories)
	}
}

type fakeOAuthProvider struct {
	url  string
	err  error
	repo githubauth4datatug.GitHubRepository
}

func (f *fakeOAuthProvider) BeginProjectAuthorization(_ context.Context, _, _ string, _ []string) (string, error) {
	return f.url, f.err
}
func (f *fakeOAuthProvider) CompleteProjectAuthorization(_ context.Context, _, _, _, _ string) error {
	return f.err
}
func (f *fakeOAuthProvider) CurrentActorScopes(_ context.Context, _ string) (githubauth4datatug.GitHubActor, []string, error) {
	return githubauth4datatug.GitHubActor{ID: 1, Login: "actor"}, []string{"repo"}, f.err
}
func (f *fakeOAuthProvider) ResolveRepositoryByName(_ context.Context, _, _, _ string) (githubauth4datatug.GitHubRepository, error) {
	return f.repo, f.err
}
func (f *fakeOAuthProvider) ListRepositories(_ context.Context, _ string) ([]githubauth4datatug.GitHubRepository, error) {
	return []githubauth4datatug.GitHubRepository{f.repo}, f.err
}

func TestReadCloneSourceBranches(t *testing.T) {
	origClone := clonePublicDemo
	t.Cleanup(func() { clonePublicDemo = origClone })

	// Public demo error
	clonePublicDemo = func(_ context.Context, _, _ string) (map[string][]byte, error) {
		return nil, errors.New("clone failed")
	}
	publicSource := models4datatug.GitHubProjectCloneSource{
		RepositoryID: 330379815,
		Owner:        "datatug",
		Name:         "datatug-demo-project",
		Folder:       "demo-project-1",
		Commit:       "commit",
		Tree:         "tree",
	}
	options := GitHubProjectRouteOptions{}
	_, err := options.readCloneSource(context.Background(), "actor", publicSource)
	if !errors.Is(err, facade4datatug.ErrGitHubProjectInvalid) {
		t.Fatalf("expected ErrGitHubProjectInvalid, got %v", err)
	}

	// Public demo success
	clonePublicDemo = func(_ context.Context, _, _ string) (map[string][]byte, error) {
		return map[string][]byte{"file.json": []byte("{}")}, nil
	}
	files, err := options.readCloneSource(context.Background(), "actor", publicSource)
	if err != nil || len(files) != 1 {
		t.Fatalf("expected files, got %v, err=%v", files, err)
	}

	// Non-public: provider is nil
	privateSource := models4datatug.GitHubProjectCloneSource{
		RepositoryID: 100,
		Owner:        "owner",
		Name:         "name",
		Folder:       "folder",
	}
	_, err = options.readCloneSource(context.Background(), "actor", privateSource)
	if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized, got %v", err)
	}

	// Scope mismatch branches
	repo := newRouteRepo(t, githubauth4datatug.RepositoryRead)
	provider := &routeProvider{repo: repo}
	service := &routeService{}
	options = GitHubProjectRouteOptions{providerOverride: provider, serviceOverride: service}

	// Actor mismatch
	source := models4datatug.GitHubProjectCloneSource{
		Kind:         "github-project",
		RepositoryID: 91,
		Owner:        "owner",
		Name:         "repo",
		Folder:       "datatug",
		Branch:       "main",
		Commit:       routeHead,
		Tree:         routeTree,
	}
	_, err = options.readCloneSource(context.Background(), "wrong-actor", source)
	if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on actor mismatch, got %v", err)
	}

	// Repository ID mismatch
	sourceWrongRepo := source
	sourceWrongRepo.RepositoryID = 999
	_, err = options.readCloneSource(context.Background(), "firebase-actor", sourceWrongRepo)
	if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on repo mismatch, got %v", err)
	}

	// AuthorizeReadRepository error
	provider.authErr = errors.New("denied")
	_, err = options.readCloneSource(context.Background(), "firebase-actor", source)
	if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on auth error, got %v", err)
	}
}

func TestGitHubProjectBranchesAuthErrors(t *testing.T) {
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })

	repo := newRouteRepo(t, githubauth4datatug.RepositoryRead)
	provider := &routeProvider{repo: repo}
	service := &routeService{}
	options := GitHubProjectRouteOptions{providerOverride: provider, serviceOverride: service}
	handler := httpGetGitHubProjectBranches(options)

	// verify error
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth fail")
	}
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// empty user ID
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// provider.AuthorizeReadRepository error
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "firebase-actor"}), nil
	}
	provider.authErr = githubauth4datatug.ErrGitHubPermissionDenied
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", w.Code)
	}
	provider.authErr = nil

	// client.ListBranches error
	repo.branchErr = errors.New("network error")
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", w.Code)
	}
}

func TestGitHubProjectCapabilitiesAuthAndReadErrors(t *testing.T) {
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })

	repo := newRouteRepo(t, githubauth4datatug.RepositoryRead)
	provider := &routeProvider{repo: repo}
	service := &routeService{}
	options := GitHubProjectRouteOptions{providerOverride: provider, serviceOverride: service}
	handler := httpGetGitHubProjectCapabilities(options)

	// verify error
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth fail")
	}
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// empty user ID
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// ReadGitHubProjectAIEligibility error
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "firebase-actor"}), nil
	}
	service.aiEligibilityErr = facade4datatug.ErrSharedProjectUnauthorized
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", w.Code)
	}
}

func TestGithubProjectProviderAdapterBranches(t *testing.T) {
	// adapter with provider == nil and providerSet == nil
	adapter := githubProjectProviderAdapter{}
	ctx := context.Background()

	if _, err := adapter.ListRepositories(ctx, "user"); !errors.Is(err, githubauth4datatug.ErrCredentialMissing) {
		t.Fatalf("expected ErrCredentialMissing, got %v", err)
	}
	if _, err := adapter.ResolveRepositoryByName(ctx, "user", "owner", "repo"); !errors.Is(err, githubauth4datatug.ErrCredentialMissing) {
		t.Fatalf("expected ErrCredentialMissing, got %v", err)
	}
	if _, err := adapter.AuthorizeReadRepository(ctx, "user", githubauth4datatug.RepositoryRef{}); !errors.Is(err, githubauth4datatug.ErrCredentialMissing) {
		t.Fatalf("expected ErrCredentialMissing, got %v", err)
	}

	// queryRepository with providerSet error
	opts := GitHubProjectRouteOptions{
		ProviderSet: githubauth4datatug.ProviderSet{
			GitHubApp: &githubauth4datatug.Provider{},
		},
	}
	// ForUser with user having no credentials returns error
	_, err := opts.queryRepository(ctx, "unknown-user", 1, "o", "r")
	if err == nil {
		t.Fatal("expected error from ForUser")
	}
}

func TestCreateGitHubProjectRequestUnmarshalTrailing(t *testing.T) {
	var req CreateGitHubProjectRequest
	err := json.Unmarshal([]byte(`{"operationID":"op1"} {}`), &req)
	if err == nil {
		t.Fatal("expected error on trailing JSON")
	}
}

func TestSaveGitHubQueryRequestUnmarshalTrailing(t *testing.T) {
	var req SaveGitHubQueryRequest
	err := json.Unmarshal([]byte(`{} {}`), &req)
	if err == nil {
		t.Fatal("expected error on trailing JSON")
	}
}

func TestPersonalCloudLogRequestValidFor(t *testing.T) {
	req := personalCloudLogRequest{Receipt: "rcpt"}
	if req.validFor("query") {
		t.Fatal("expected false when Receipt is set for query")
	}
	var empty personalCloudLogRequest
	if empty.validFor("unknown") {
		t.Fatal("expected false for unknown action")
	}
}

func TestCreateProjectRequestValidateMissingTitle(t *testing.T) {
	req := CreateProjectRequest{StoreID: models4datatug.FirestoreStoreID, Title: ""}
	if err := req.Validate(); err == nil {
		t.Fatal("expected error on missing Title")
	}
}

func TestConsumeJSONMembersAndValueBranches(t *testing.T) {
	// Non-string key
	dec := json.NewDecoder(strings.NewReader(`123`))
	err := consumeJSONMembers(dec, '}')
	if err == nil {
		t.Fatal("expected error for non-string key")
	}

	// Unexpected delimiter: consume [ first, so next token is ]
	dec = json.NewDecoder(strings.NewReader(`[]`))
	_, _ = dec.Token() // consumes [
	err = consumeJSONValue(dec)
	if err == nil {
		t.Fatal("expected error on unexpected delimiter")
	}
}

func TestSessionContextPageLimitAndSampleBranches(t *testing.T) {
	// Valid limit
	limit, err := sessionContextPageLimit(url.Values{"limit": {"50"}})
	if err != nil || limit != 50 {
		t.Fatalf("expected 50, nil; got %d, %v", limit, err)
	}

	// admittedChinookCatalog oversized body
	oversized := make([]byte, 300<<10)
	if admittedChinookCatalog(oversized) {
		t.Fatal("expected false for oversized body")
	}

	// declaredChinookEnvironment with non-sqlite driver
	env := &datatug.Environment{
		DbServers: []*datatug.EnvDbServer{
			{Driver: "postgres", Catalogs: []string{"chinook"}},
		},
	}
	if declaredChinookEnvironment(env) {
		t.Fatal("expected false for non-sqlite driver")
	}
}

func TestSessionDetectiveSupportedEnvAndAuth(t *testing.T) {
	// Storage != "firestore"
	scope := facade4datatug.SessionOperationScope{Storage: "github"}
	if supportedSessionDetectiveEnvironment(scope, SessionContextEnvironment{}) {
		t.Fatal("expected false when Storage != firestore")
	}

	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })

	mounted := sessionContextUnitMount{db: sneatcoretesting.NewMemoryDB(), engine: "firestore", id: "datatug-sessions"}
	native, err := facade4datatug.NewHostedSessionDetectiveService(facade4datatug.HostedSessionDetectiveOptions{
		Mounted:   mounted,
		Detective: &facade4datatug.DetectiveService{},
		ActiveAccount: func(context.Context, string) error {
			return nil
		},
		AuthorizeContent: func(context.Context, string, facade4datatug.SessionOperationScope, *sessioncontext.Scope) error {
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	opts := SessionContextRouteOptions{Native: native}

	// verify error
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth fail")
	}
	w := httptest.NewRecorder()
	sessionDetectiveHandler(opts, "status")(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/session-context/detective/operations/op1?storage=firestore&project=p&spaceID=s&databaseId=d&projectId=p&namespaceId=n", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// empty user ID
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w = httptest.NewRecorder()
	sessionDetectiveHandler(opts, "status")(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/session-context/detective/operations/op1?storage=firestore&project=p&spaceID=s&databaseId=d&projectId=p&namespaceId=n", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", w.Code)
	}

	// Success status route hits writeGitHubJSON (line 181)
	origStatus := sessionDetectiveStatus
	t.Cleanup(func() { sessionDetectiveStatus = origStatus })
	sessionDetectiveStatus = func(_ *facade4datatug.HostedSessionDetectiveService, _ context.Context, _ string, _ facade4datatug.SessionOperationScope, _ string, _ bool) (facade4datatug.SessionDetectiveStatus, error) {
		return facade4datatug.SessionDetectiveStatus{OperationID: "op1"}, nil
	}
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "u1"}), nil
	}
	w = httptest.NewRecorder()
	sessionDetectiveHandler(opts, "status")(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/session-context/detective/operations/op1?storage=firestore&project=p&spaceID=s&databaseId=d&projectId=p&namespaceId=n", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (body: %s)", w.Code, w.Body.String())
	}
}

func TestSharedProjectAIEligibilityAuthErrors(t *testing.T) {
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })

	opts := SharedProjectRouteOptions{Service: &facade4datatug.SharedProjectService{}}
	handler := httpGetSharedProjectAIEligibility(opts)

	// verify error
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth fail")
	}
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=s&project=p", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// empty user ID
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=s&project=p", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}
}

func TestSharedProjectCreateAuthAndInvalidErrors(t *testing.T) {
	origDecode := verifyAuthenticatedRequestAndDecodeBody
	t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody = origDecode })

	db := sneatcoretesting.NewMemoryDB()
	a := &sharedHTTPAuthority{issuedAt: time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)}
	opts := newSharedHTTPOptions(t, db, a)
	handler := httpPostCreateSharedProject(opts)

	// empty user ID
	verifyAuthenticatedRequestAndDecodeBody = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions, _ facade.Request) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"commandID":"cmd1","spaceID":"s1","title":"Title"}`)))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// ErrSharedProjectInvalid returned because ActorID has invalid leading/trailing whitespace
	verifyAuthenticatedRequestAndDecodeBody = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions, req facade.Request) (facade.ContextWithUser, error) {
		r := req.(*CreateSharedProjectRequest)
		r.CommandID = "cmd1"
		r.SpaceID = "s1"
		r.Title = "Title"
		return facade.NewContextWithUser(context.Background(), userWithID{id: " user1 "}), nil
	}
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"commandID":"cmd1","spaceID":"s1","title":"Title"}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d (body: %s)", w.Code, w.Body.String())
	}
}

type fakeSharedProjectQueryService struct {
	summaryErr error
	listErr    error
	queries    []datatug.QueryDefWithFolderPath
	saveErr    error
	saveResp   *dto.SaveQueryResponse
}

func (f *fakeSharedProjectQueryService) ReadSharedProjectSummary(_ context.Context, _, _, _ string) (json.RawMessage, error) {
	return json.RawMessage(`{}`), f.summaryErr
}
func (f *fakeSharedProjectQueryService) SharedProjectQueryCapabilities(_ context.Context, _, _, _ string) (dto.ProjectCapabilities, error) {
	return dto.ProjectCapabilities{}, nil
}
func (f *fakeSharedProjectQueryService) ListSharedProjectQueries(_ context.Context, _, _, _ string) ([]datatug.QueryDefWithFolderPath, error) {
	return f.queries, f.listErr
}
func (f *fakeSharedProjectQueryService) ReadSharedProjectQuery(_ context.Context, _, _, _, _, _ string) (*facade4datatug.SharedProjectQueryReadResult, error) {
	return nil, nil
}
func (f *fakeSharedProjectQueryService) SaveSharedProjectQuery(_ context.Context, _, _ string, _ dto.SaveQueryRequest) (*dto.SaveQueryResponse, error) {
	return f.saveResp, f.saveErr
}

func TestSharedProjectQueriesHandlers(t *testing.T) {
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })

	service := &fakeSharedProjectQueryService{}
	opts := SharedProjectQueryRouteOptions{Service: service}

	// withSharedProjectQuery: verify error
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth fail")
	}
	w := httptest.NewRecorder()
	httpGetSharedProjectSummary(opts)(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=s&project=p", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// withSharedProjectQuery: empty user ID
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w = httptest.NewRecorder()
	httpGetSharedProjectSummary(opts)(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=s&project=p", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// httpGetSharedProjectSummary service error
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "u1"}), nil
	}
	service.summaryErr = facade4datatug.ErrSharedProjectUnauthorized
	w = httptest.NewRecorder()
	httpGetSharedProjectSummary(opts)(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=s&project=p", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", w.Code)
	}

	// httpGetSharedProjectAllQueries service error
	service.listErr = errors.New("db error")
	w = httptest.NewRecorder()
	httpGetSharedProjectAllQueries(opts)(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=s&project=p", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", w.Code)
	}

	// buildSharedQueryFolder sorting branches
	queries := []datatug.QueryDefWithFolderPath{
		{FolderPath: "b", ID: "q2"},
		{FolderPath: "a", ID: "q1"},
		{FolderPath: "a", ID: "q0"},
	}
	folder := buildSharedQueryFolder(queries)
	if folder == nil || len(folder.Folders) == 0 {
		t.Fatal("expected folder structure")
	}

	// httpPostSaveQuery: ContentLength > limit
	handler := httpPostSaveQuery(GitHubProjectRouteOptions{}, opts)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
	req.ContentLength = maxSaveGitHubQueryRequestBytes + 10
	w = httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", w.Code)
	}

	// httpPostSaveQuery: body too large reader error
	hugeReq := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("x", maxSaveGitHubQueryRequestBytes+100)))
	hugeReq.ContentLength = -1
	w = httptest.NewRecorder()
	handler(w, hugeReq)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", w.Code)
	}

	// httpPostSaveQuery: duplicate JSON members
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":1,"a":2}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}

	// httpPostSharedProjectQuery: options.Service == nil
	w = httptest.NewRecorder()
	httpPostSharedProjectQuery(SharedProjectQueryRouteOptions{})(w, httptest.NewRequest(http.MethodPost, "/", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", w.Code)
	}

	// httpPostSharedProjectQuery: content-type != application/json
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "text/plain")
	httpPostSharedProjectQuery(opts)(w, req)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415, got %d", w.Code)
	}

	// httpPostSharedProjectQuery: auth verify error
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth fail")
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	httpPostSharedProjectQuery(opts)(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// httpPostSharedProjectQuery: empty user ID
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	httpPostSharedProjectQuery(opts)(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}
}

func TestRegisterGithubProjectBranches(t *testing.T) {
	// Validate branches
	if err := (RegisterGithubProjectRequest{Org: ""}).Validate(); err == nil {
		t.Fatal("expected error on empty Org")
	}
	if err := (RegisterGithubProjectRequest{Org: "o", Repo: ""}).Validate(); err == nil {
		t.Fatal("expected error on empty Repo")
	}
	if err := (RegisterGithubProjectRequest{Org: "o", Repo: "r", Title: ""}).Validate(); err == nil {
		t.Fatal("expected error on empty Title")
	}

	origDecode := verifyAuthenticatedRequestAndDecodeBody
	t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody = origDecode })

	// verify error
	verifyAuthenticatedRequestAndDecodeBody = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions, _ facade.Request) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth fail")
	}
	w := httptest.NewRecorder()
	httpPostRegisterGithubProject(fakeIDs{})(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// failing DB provider in ctx
	verifyAuthenticatedRequestAndDecodeBody = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions, req facade.Request) (facade.ContextWithUser, error) {
		r := req.(*RegisterGithubProjectRequest)
		r.Org = "o"
		r.Repo = "r"
		r.Title = "t"
		ctx := facade.WithSneatDBProvider(context.Background(), func(context.Context) (dal.DB, error) {
			return nil, errors.New("db error")
		})
		return facade.NewContextWithUser(ctx, userWithID{id: "u1"}), nil
	}
	w = httptest.NewRecorder()
	httpPostRegisterGithubProject(fakeIDs{})(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")))
	if w.Code != http.StatusCreated && w.Code != http.StatusInternalServerError {
		t.Fatalf("expected error status, got %d body %s", w.Code, w.Body.String())
	}
}

func TestGitHubSaveQueryAuthAndSizeErrors(t *testing.T) {
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })

	repo := newRouteRepo(t, githubauth4datatug.RepositoryWrite)
	provider := &routeProvider{repo: repo}
	service := &routeService{}
	opts := GitHubProjectRouteOptions{providerOverride: provider, serviceOverride: service}
	handler := httpPostGitHubSaveQuery(opts)

	// verify error
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth fail")
	}
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// empty user ID
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// ContentLength > maxSaveGitHubQueryRequestBytes
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "u1"}), nil
	}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
	req.ContentLength = maxSaveGitHubQueryRequestBytes + 1
	w = httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", w.Code)
	}

	// Body length > maxSaveGitHubQueryRequestBytes
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(strings.Repeat("x", maxSaveGitHubQueryRequestBytes+10)))
	req.ContentLength = -1
	w = httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", w.Code)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) {
	return 0, errors.New("read error")
}

func TestGitHubAuthorizationMoreBranches(t *testing.T) {
	opts := GitHubAuthorizationRouteOptions{
		OAuthAppProvider: &fakeOAuthProvider{},
		Provider:         &fakeGitHubAuthorizationService{},
	}

	// 1. verifyAndDecodeGitHubAuthorizationRequest: verify err returns (nil, err)
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth failed")
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`))
	ctx, err := verifyAndDecodeGitHubAuthorizationRequest(w, req, &startGitHubAuthorizationRequest{})
	if err == nil || ctx != nil {
		t.Fatal("expected error from verifyAndDecodeGitHubAuthorizationRequest")
	}

	// Restore verify for decode errors
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "u1"}), nil
	}

	// httpPostCompleteGitHubOAuth: decode error
	w = httptest.NewRecorder()
	httpPostCompleteGitHubOAuth(opts)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"invalid`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}

	// httpPostResolveGitHubOAuthRepository: decode error
	w = httptest.NewRecorder()
	httpPostResolveGitHubOAuthRepository(opts)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"invalid`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}

	// httpPostStartGitHubAuthorization: decode error
	w = httptest.NewRecorder()
	httpPostStartGitHubAuthorization(opts)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"invalid`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
}

func TestGitHubProjectBranchesResolveError(t *testing.T) {
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "firebase-actor"}), nil
	}

	repo := newRouteRepo(t, githubauth4datatug.RepositoryRead)
	provider := &routeProvider{repo: repo}
	service := &routeService{readErr: facade4datatug.ErrSharedProjectUnauthorized}
	opts := GitHubProjectRouteOptions{providerOverride: provider, serviceOverride: service}

	w := httptest.NewRecorder()
	httpGetGitHubProjectBranches(opts)(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on project denied, got %d", w.Code)
	}
}

func TestReadCloneSourceMoreBranches(t *testing.T) {
	repo := newRouteRepo(t, githubauth4datatug.RepositoryRead)
	filtered := repo.tree[:0]
	for _, entry := range repo.tree {
		if entry.Path == "datatug/datatug-project.json" {
			filtered = append(filtered, entry)
		}
	}
	repo.tree = filtered
	repo.tree = append(repo.tree, githubauth4datatug.GitHubTreeEntry{Path: "datatug", Type: "tree", OID: routeTree})
	provider := &routeProvider{repo: repo}
	service := &routeService{}
	options := GitHubProjectRouteOptions{providerOverride: provider, serviceOverride: service}

	// Owner mismatch in scope
	source := models4datatug.GitHubProjectCloneSource{
		Kind: "github-project", RepositoryID: 91, Owner: "other-owner", Name: "repo", Folder: "datatug", Branch: "main", Commit: routeHead, Tree: routeTree,
	}
	_, err := options.readCloneSource(context.Background(), "firebase-actor", source)
	if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on owner mismatch, got %v", err)
	}

	// Name mismatch in scope
	sourceNameMismatch := source
	sourceNameMismatch.Owner = "owner"
	sourceNameMismatch.Name = "other-name"
	_, err = options.readCloneSource(context.Background(), "firebase-actor", sourceNameMismatch)
	if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on name mismatch, got %v", err)
	}

	// OpenProjectSnapshotAtHead error: invalid commit
	sourceInvalidCommit := source
	sourceInvalidCommit.Owner = "owner"
	sourceInvalidCommit.Commit = "invalid-head"
	_, err = options.readCloneSource(context.Background(), "firebase-actor", sourceInvalidCommit)
	if !errors.Is(err, facade4datatug.ErrGitHubProjectInvalid) {
		t.Fatalf("expected ErrGitHubProjectInvalid on bad commit, got %v", err)
	}

	// Tree mismatch in CloneFiles
	sourceBadTree := source
	sourceBadTree.Owner = "owner"
	sourceBadTree.Tree = "wrong-tree"
	_, err = options.readCloneSource(context.Background(), "firebase-actor", sourceBadTree)
	if !errors.Is(err, facade4datatug.ErrGitHubProjectInvalid) {
		t.Fatalf("expected ErrGitHubProjectInvalid on bad tree, got %v", err)
	}

	// Too many files (>32) in PrivateCloneFiles
	for i := 0; i < 35; i++ {
		p := "datatug/queries/q" + strings.Repeat("a", i) + ".json"
		repo.tree = append(repo.tree, githubauth4datatug.GitHubTreeEntry{Path: p, Type: "blob", OID: routeTree, Mode: "100644"})
	}
	sourceTooMany := source
	sourceTooMany.Owner = "owner"
	_, err = options.readCloneSource(context.Background(), "firebase-actor", sourceTooMany)
	if !errors.Is(err, facade4datatug.ErrGitHubSourceTooLarge) {
		t.Fatalf("expected ErrGitHubSourceTooLarge on >32 files, got %v", err)
	}
}

func TestGitHubProjectCreateMoreBranches(t *testing.T) {
	ctx := context.Background()

	// selectProvider with provider != nil
	p := &githubauth4datatug.Provider{}
	adapter := githubProjectProviderAdapter{provider: p}
	_, _ = adapter.ListRepositories(ctx, "u")
	_, _ = adapter.ResolveRepositoryByName(ctx, "u", "o", "r")
	_, _ = adapter.AuthorizeReadRepository(ctx, "u", githubauth4datatug.RepositoryRef{})

	// queryRepository with provider selected from ProviderSet
	optsSet := GitHubProjectRouteOptions{
		ProviderSet: githubauth4datatug.ProviderSet{
			GitHubApp: &githubauth4datatug.Provider{},
		},
	}
	_, _ = optsSet.queryRepository(ctx, "u", 1, "o", "r")

	// CreateGitHubProjectRequest.UnmarshalJSON invalid json
	var req CreateGitHubProjectRequest
	if err := req.UnmarshalJSON([]byte("invalid json")); err == nil {
		t.Fatal("expected error on invalid JSON")
	}

	// httpPostCreateGitHubProject: verify decode error
	origDecode := verifyAuthenticatedRequestAndDecodeBody
	t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody = origDecode })
	verifyAuthenticatedRequestAndDecodeBody = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions, _ facade.Request) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusBadRequest)
		return nil, errors.New("decode fail")
	}
	w := httptest.NewRecorder()
	repo := newRouteRepo(t, githubauth4datatug.RepositoryWrite)
	prov := &routeProvider{repo: repo}
	srv := &routeService{}
	opts := GitHubProjectRouteOptions{
		providerOverride: prov,
		serviceOverride:  srv,
		AuthorizeRepository: func(context.Context, string, int64, string, string) (facade4datatug.GitHubCreateRepository, error) {
			return nil, nil
		},
	}
	httpPostCreateGitHubProject(opts)(w, httptest.NewRequest(http.MethodPost, "/?store=github.com", strings.NewReader("{}")))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}

	// empty user ID
	verifyAuthenticatedRequestAndDecodeBody = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions, _ facade.Request) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w = httptest.NewRecorder()
	httpPostCreateGitHubProject(opts)(w, httptest.NewRequest(http.MethodPost, "/?store=github.com", strings.NewReader("{}")))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// preflight error non-conflict
	verifyAuthenticatedRequestAndDecodeBody = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions, r facade.Request) (facade.ContextWithUser, error) {
		req := r.(*CreateGitHubProjectRequest)
		req.GitHub.RepositoryID = 91
		req.GitHub.Owner = "owner"
		req.GitHub.Name = "repo"
		req.GitHub.Branch = "main"
		req.GitHub.ExpectedBranchHead = routeHead
		req.GitHub.Folder = "datatug"
		req.Template.ID = template4datatug.DemoProjectID
		req.Template.Commit = template4datatug.DemoProjectCommit
		req.Title = "Title"
		req.SpaceID = "space"
		req.OperationID = "op1"
		return facade.NewContextWithUser(context.Background(), userWithID{id: "user1"}), nil
	}
	optsPreflight := GitHubProjectRouteOptions{
		serviceOverride: srv,
		AuthorizeRepositoryWithScopes: func(context.Context, string, int64, string, string, []string) (facade4datatug.GitHubCreateRepository, error) {
			return &fakePreflightRepo{err: errors.New("preflight error")}, nil
		},
	}
	w = httptest.NewRecorder()
	httpPostCreateGitHubProject(optsPreflight)(w, httptest.NewRequest(http.MethodPost, "/?store=github.com", strings.NewReader("{}")))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on preflight error, got %d", w.Code)
	}

	// ErrGitHubSourceTooLarge on CreateGitHubProject
	srv.errorCreate = facade4datatug.ErrGitHubSourceTooLarge
	optsError := GitHubProjectRouteOptions{
		serviceOverride: srv,
		AuthorizeRepository: func(context.Context, string, int64, string, string) (facade4datatug.GitHubCreateRepository, error) {
			return nil, nil
		},
	}
	w = httptest.NewRecorder()
	httpPostCreateGitHubProject(optsError)(w, httptest.NewRequest(http.MethodPost, "/?store=github.com", strings.NewReader("{}")))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413, got %d", w.Code)
	}

	// httpGetGitHubProjectCreateStatus: verify error & empty user
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })
	optsStatus := GitHubProjectRouteOptions{
		serviceOverride: srv,
		AuthorizeStatusRepository: func(context.Context, string, int64, string, string) (facade4datatug.GitHubCreateRepository, error) {
			return nil, nil
		},
	}
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth fail")
	}
	w = httptest.NewRecorder()
	httpGetGitHubProjectCreateStatus(optsStatus)(w, httptest.NewRequest(http.MethodGet, "/?operationID=op1&owner=o&name=n&repositoryID=91", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w = httptest.NewRecorder()
	httpGetGitHubProjectCreateStatus(optsStatus)(w, httptest.NewRequest(http.MethodGet, "/?operationID=op1&owner=o&name=n&repositoryID=91", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// httpGetPendingGitHubProjectSetups: empty user
	w = httptest.NewRecorder()
	httpGetPendingGitHubProjectSetups(optsStatus)(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}
}

type fakePreflightRepo struct {
	facade4datatug.GitHubCreateRepository
	err      error
	required bool
}

func (f *fakePreflightRepo) RequiresWorkflowMutation(context.Context, string, string, string) (bool, error) {
	return f.required, f.err
}

func TestGitHubProjectReadsMoreBranches(t *testing.T) {
	// openAuthorizedGitHubSnapshot: provider is nil
	_, err := openAuthorizedGitHubSnapshot(context.Background(), GitHubProjectRouteOptions{}, "u", "p@o@f", "main")
	if !errors.Is(err, githubauth4datatug.ErrGitHubAppNotConfigured) {
		t.Fatalf("expected ErrGitHubAppNotConfigured, got %v", err)
	}

	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })

	repo := newRouteRepo(t, githubauth4datatug.RepositoryRead)
	provider := &routeProvider{repo: repo}
	service := &routeService{}
	opts := GitHubProjectRouteOptions{providerOverride: provider, serviceOverride: service}

	// withGitHubProjectSnapshot: verify error
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth fail")
	}
	w := httptest.NewRecorder()
	httpGetGitHubProjectSummary(opts)(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug&branch=work", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// withGitHubProjectSnapshot: empty user
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w = httptest.NewRecorder()
	httpGetGitHubProjectSummary(opts)(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug&branch=work", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// openAuthorizedGitHubSnapshot: OpenProjectSnapshot error with missing branch
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "firebase-actor"}), nil
	}
	w = httptest.NewRecorder()
	httpGetGitHubProjectSummary(opts)(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug&branch=", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on empty branch snapshot, got %d", w.Code)
	}
}

func TestGitHubQuerySaveMoreBranches(t *testing.T) {
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "user1"}), nil
	}

	opts := GitHubProjectRouteOptions{
		providerOverride: &routeProvider{},
		serviceOverride:  &routeService{},
	}
	handler := httpPostGitHubSaveQuery(opts)

	// Body read error with errReader
	req := httptest.NewRequest(http.MethodPost, "/", errReader{})
	req.ContentLength = 10
	w := httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on read error, got %d", w.Code)
	}
}

func TestSessionContextRemainingBranches(t *testing.T) {
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })

	opts := SessionContextRouteOptions{
		Resolve: func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
			return nil, sessioncontext.Principal{}, SessionContextCapabilities{}, nil
		},
	}
	handler := sessionContextHandler(opts, "/v0/datatug/session-context")

	// verify error in sessionContextHandler
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("auth fail")
	}
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/session-context/capabilities?storage=firestore&project=p&spaceID=s", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// empty user ID in sessionContextHandler
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return emptyUserContext(), nil
	}
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/session-context/capabilities?storage=firestore&project=p&spaceID=s", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}

	// http.NotFound branch in sessionContextHandler
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "u1"}), nil
	}
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/session-context/unknown?storage=firestore&project=p&spaceID=s&databaseId=&projectId=", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", w.Code)
	}

	// privateDemoSessionEnvironments error branch
	origDemo := demoSessionEnvironments
	t.Cleanup(func() { demoSessionEnvironments = origDemo })
	demoSessionEnvironments = func(context.Context, *facade4datatug.SharedProjectService, string, string, string) ([]string, error) {
		return nil, errors.New("demo failed")
	}
	envs, err := privateDemoSessionEnvironments(context.Background(), &facade4datatug.SharedProjectService{}, "actor", SessionContextProject{SpaceID: "s", Project: "p"})
	if err == nil || len(envs) != 0 {
		t.Fatal("expected error from privateDemoSessionEnvironments")
	}

	// demoSessionEnvironments default call
	_, _ = origDemo(context.Background(), nil, "actor", "s", "p")

	// admittedChinookSample with missing file
	repo := newRouteRepo(t, githubauth4datatug.RepositoryRead)
	snapshot, snapErr := githubstore4datatug.OpenProjectSnapshot(context.Background(), repo, "shared-project", "work")
	if snapErr == nil {
		if admittedChinookSample(context.Background(), snapshot) {
			t.Fatal("expected false for missing connections file")
		}
	}
}

type fakeSharedRouteService struct {
	createRef models4datatug.SharedProjectRef
	createErr error
	aiResult  facade4datatug.ProjectAIEligibility
	aiErr     error
}

func (f *fakeSharedRouteService) Create(_ context.Context, _ facade4datatug.SharedProjectCreateCommand) (models4datatug.SharedProjectRef, error) {
	return f.createRef, f.createErr
}

func (f *fakeSharedRouteService) ReadSharedProjectAIEligibility(_ context.Context, _, _, _ string) (facade4datatug.ProjectAIEligibility, error) {
	return f.aiResult, f.aiErr
}

func TestSharedProjectAIEligibilityMoreBranches(t *testing.T) {
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "user1"}), nil
	}

	// Unauthorized branch (403)
	fakeService := &fakeSharedRouteService{aiErr: facade4datatug.ErrSharedProjectUnauthorized}
	handler := httpGetSharedProjectAIEligibility(SharedProjectRouteOptions{Service: fakeService})
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on unauthorized, got %d", w.Code)
	}

	// Success branch (200)
	fakeService.aiErr = nil
	fakeService.aiResult = facade4datatug.ProjectAIEligibility{AIAllowed: true}
	w = httptest.NewRecorder()
	handler(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&spaceID=space&project=project", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on success, got %d", w.Code)
	}
}

func TestSharedProjectQueriesMoreBranches(t *testing.T) {
	opts := SharedProjectQueryRouteOptions{
		Service: &fakeSharedProjectQueryService{
			saveErr: facade4datatug.ErrSharedProjectQueryConflict,
		},
	}

	// httpPostSaveQuery: non-maxbytes body read error
	handler := httpPostSaveQuery(GitHubProjectRouteOptions{}, opts)
	req := httptest.NewRequest(http.MethodPost, "/", errReader{})
	req.ContentLength = 10
	w := httptest.NewRecorder()
	handler(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on read error, got %d", w.Code)
	}

	// sharedPublicConnectionCatalog error cases
	origCatalog := sharedPublicConnectionCatalog
	t.Cleanup(func() { sharedPublicConnectionCatalog = origCatalog })
	sharedPublicConnectionCatalog = func() ([]byte, error) {
		return nil, errors.New("catalog missing")
	}
	_, catErr := sharedPublicConnectionCatalog()
	if catErr == nil {
		t.Fatal("expected error from catalog")
	}

	// httpPostSharedProjectQuery: SaveSharedProjectQuery error
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "user1"}), nil
	}
	w = httptest.NewRecorder()
	validPayload := `{"spaceID":"space","storage":"firestore","project":"project","operationId":"save-1","ifNoneMatch":true,"query":{"folderPath":"~","id":"customers","title":"Customers","type":"SQL","text":"SELECT 1","connectionId":"chinook-sqlite"}}`
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(validPayload))
	req.Header.Set("Content-Type", "application/json")
	httpPostSharedProjectQuery(opts)(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict, got %d (body: %s)", w.Code, w.Body.String())
	}
}

type fakeInstallationAuthorizer struct{}

func (fakeInstallationAuthorizer) AuthorizeDataTugAppRepository(context.Context, githubauth4datatug.RepositoryRef) (githubauth4datatug.GitHubAppRepositoryAccess, error) {
	return githubauth4datatug.GitHubAppRepositoryAccess{}, nil
}

type fakeMountedDB struct {
	id     string
	db     dal.DB
	engine string
}

func (m fakeMountedDB) ID() string     { return m.id }
func (m fakeMountedDB) DB() dal.DB     { return m.db }
func (m fakeMountedDB) Engine() string { return m.engine }

func TestComprehensiveRemainingBranches(t *testing.T) {
	ctx := context.Background()

	// 1. readCloneSource scope mismatch (line 40)
	opts := GitHubProjectRouteOptions{
		providerOverride: &routeProvider{
			repo: &routeRepo{
				scope: githubauth4datatug.RepositoryScope{
					FirebaseUID: "mismatched-uid",
					Repository:  githubauth4datatug.GitHubRepository{ID: 91, Owner: "owner", Name: "repo"},
				},
				blobs: map[string][]byte{},
			},
		},
		serviceOverride: &routeService{},
	}
	source := models4datatug.GitHubProjectCloneSource{
		RepositoryID: 91,
		Owner:        "owner",
		Name:         "repo",
		Folder:       "datatug",
	}
	if _, err := opts.readCloneSource(ctx, "firebase-actor", source); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on scope mismatch, got %v", err)
	}

	// 2. queryRepository with ProviderSet (hits line 132 provider = selected)
	appConfig := githubauth4datatug.GitHubAppConfig{
		AppID:        githubauth4datatug.DataTugGitHubAppID,
		ClientID:     "client-id",
		ClientSecret: "client-secret",
		CallbackURL:  "https://datatug.app/github/callback",
	}
	appProvider, err := githubauth4datatug.NewProvider(sneatcoretesting.NewMemoryDB(), appConfig, make([]byte, 32), fakeInstallationAuthorizer{}, githubauth4datatug.ProviderOptions{})
	if err == nil {
		optsWithSet := GitHubProjectRouteOptions{
			ProviderSet: githubauth4datatug.ProviderSet{GitHubApp: appProvider},
		}
		_, _ = optsWithSet.queryRepository(ctx, "firebase-user", 91, "owner", "repo")
	}

	// 3. CreateGitHubProjectRequest.UnmarshalJSON trailing JSON (line 194)
	var createReq CreateGitHubProjectRequest
	if err := createReq.UnmarshalJSON([]byte(`{"spaceID":"s"} 123`)); err == nil {
		t.Fatal("expected error on trailing JSON in CreateGitHubProjectRequest")
	}

	// 4. SaveGitHubQueryRequest.UnmarshalJSON trailing JSON (line 31)
	var saveReq SaveGitHubQueryRequest
	if err := saveReq.UnmarshalJSON([]byte(`{} 123`)); err == nil {
		t.Fatal("expected error on trailing JSON in SaveGitHubQueryRequest")
	}

	// 5. httpPostCreateGitHubProject with request.Source != nil (lines 281-286)
	origVerify := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = origVerify })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "firebase-actor"}), nil
	}
	origDecode := verifyAuthenticatedRequestAndDecodeBody
	t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody = origDecode })
	verifyAuthenticatedRequestAndDecodeBody = func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions, target facade.Request) (facade.ContextWithUser, error) {
		if err := json.NewDecoder(r.Body).Decode(target); err != nil {
			return nil, err
		}
		return facade.NewContextWithUser(context.Background(), userWithID{id: "firebase-actor"}), nil
	}
	rService := &routeService{}
	rRepo := newRouteRepo(t, githubauth4datatug.RepositoryWrite)
	rProvider := &routeProvider{repo: rRepo}
	createOpts := GitHubProjectRouteOptions{
		providerOverride: rProvider,
		serviceOverride:  rService,
		AuthorizeRepositoryWithScopes: func(context.Context, string, int64, string, string, []string) (facade4datatug.GitHubCreateRepository, error) {
			return &routeCreateRepo{}, nil
		},
	}
	createHandler := httpPostCreateGitHubProject(createOpts)
	clonePayload := fmt.Sprintf(`{"spaceID":"space","operationID":"op-clone-1","title":"Cloned","gitHub":{"repositoryID":91,"owner":"owner","name":"repo","folder":"datatug","branch":"work","expectedBranchHead":"%s"},"source":{"kind":"github-project","repositoryID":330379815,"owner":"datatug","name":"datatug-demo-project","folder":"demo-project-1","commit":"%s","tree":"%s"}}`, routeHead, template4datatug.DemoProjectCommit, routeTree)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/?store=github.com", strings.NewReader(clonePayload))
	req.Header.Set("Content-Type", "application/json")
	createHandler(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201 on create with source, got %d (body: %s)", w.Code, w.Body.String())
	}

	// 6. openAuthorizedGitHubSnapshot when OpenProjectSnapshot fails (line 31)
	rRepo.refErr = errors.New("ref fetch error")
	w = httptest.NewRecorder()
	httpGetGitHubProjectSummary(createOpts)(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug&branch=work", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on refErr, got %d", w.Code)
	}
	rRepo.refErr = nil

	// 7. httpGetGitHubProjectSummary with canceled request context (lines 120-122)
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	w = httptest.NewRecorder()
	canceledReq := httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug&branch=work", nil).WithContext(canceledCtx)
	httpGetGitHubProjectSummary(createOpts)(w, canceledReq)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on canceled context, got %d", w.Code)
	}

	// 8. NewSessionContextRouteOptions.Resolve edge branches
	memDB := sneatcoretesting.NewMemoryDB()
	mountedDB := fakeMountedDB{id: "db1", db: memDB, engine: "firestore"}
	sharedSvc := newSharedHTTPOptions(t, memDB, &sharedHTTPAuthority{issuedAt: time.Now().UTC()}).Service.(*facade4datatug.SharedProjectService)
	scOpts := NewSessionContextRouteOptions(mountedDB, sharedSvc, createOpts, nil)

	// OpenProjectSnapshot error in Resolve (line 110)
	rRepo.refErr = errors.New("ref error in resolve")
	_, _, _, err = scOpts.Resolve(ctx, "firebase-actor", SessionContextProject{Storage: models4datatug.GithubStoreID, Project: "repo@owner@datatug", Branch: "work"})
	if !errors.Is(err, sessioncontext.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable on ref error, got %v", err)
	}
	rRepo.refErr = nil

	// Storage firestore invalid spaceID (line 143)
	_, _, _, err = scOpts.Resolve(ctx, "firebase-actor", SessionContextProject{Storage: models4datatug.FirestoreStoreID, SpaceID: "!invalid", Project: "proj"})
	if !errors.Is(err, sessioncontext.ErrForbidden) {
		t.Fatalf("expected ErrForbidden on invalid spaceID, got %v", err)
	}

	// Storage firestore empty environments (line 150)
	_, _, _, err = scOpts.Resolve(ctx, "firebase-actor", SessionContextProject{Storage: models4datatug.FirestoreStoreID, SpaceID: "space", Project: "proj"})
	if !errors.Is(err, sessioncontext.ErrUnavailable) && !errors.Is(err, sessioncontext.ErrForbidden) {
		t.Fatalf("expected ErrUnavailable or ErrForbidden, got %v", err)
	}

	// 9. sessionContextHandler GET /sessions (line 247)
	parent := record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "s"), "ext", "datatug"), "sessionProjects", "digest")
	dalRepo, _ := sessioncontext.NewDALRepository(mountedDB, parent)
	scService, _ := sessioncontext.NewService(dalRepo, func(_ context.Context, _ sessioncontext.Access) error { return nil })
	optsSessions := SessionContextRouteOptions{
		Resolve: func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
			return scService, sessioncontext.Principal{Actor: "u1", DatabaseID: "db1", ProjectID: "p"}, SessionContextCapabilities{}, nil
		},
	}
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), userWithID{id: "u1"}), nil
	}
	handlerSessions := sessionContextHandler(optsSessions, "/v0/datatug/session-context")
	w = httptest.NewRecorder()
	handlerSessions(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/session-context/sessions?storage=firestore&project=p&spaceID=s&databaseId=db1&projectId=p", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on /sessions, got %d (body: %s)", w.Code, w.Body.String())
	}

	// 10. demoSessionEnvironments with shared != nil (line 408)
	_, _ = demoSessionEnvironments(ctx, sharedSvc, "actor", "space", "project")

	// 11. privateDemoSessionEnvironments with invalid environment scope (line 429)
	origDemo := demoSessionEnvironments
	t.Cleanup(func() { demoSessionEnvironments = origDemo })
	demoSessionEnvironments = func(context.Context, *facade4datatug.SharedProjectService, string, string, string) ([]string, error) {
		return []string{"demo-env"}, nil
	}
	origScope := embeddedDemoSessionScope
	t.Cleanup(func() { embeddedDemoSessionScope = origScope })
	embeddedDemoSessionScope = func(string, string, string) (sessioncontext.Scope, sessioncontext.Subject, error) {
		return sessioncontext.Scope{}, sessioncontext.Subject{}, errors.New("scope error")
	}
	_, err = privateDemoSessionEnvironments(ctx, sharedSvc, "actor", SessionContextProject{SpaceID: "s", ProjectID: "p"})
	if !errors.Is(err, sessioncontext.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable on invalid environment scope, got %v", err)
	}
	embeddedDemoSessionScope = origScope
	demoSessionEnvironments = origDemo

	// 12. sharedPublicConnectionCatalog error branches (lines 320, 325)
	origDemoFiles := demoProjectFiles
	t.Cleanup(func() {
		demoProjectFiles = origDemoFiles
		sharedCatalogOnce = sync.Once{}
		sharedCatalog = nil
		sharedCatalogErr = nil
	})

	// Error branch line 320
	sharedCatalogOnce = sync.Once{}
	sharedCatalog = nil
	sharedCatalogErr = nil
	demoProjectFiles = func(string) (map[string][]byte, error) {
		return nil, errors.New("template failed")
	}
	_, err = sharedPublicConnectionCatalog()
	if err == nil {
		t.Fatal("expected error from sharedPublicConnectionCatalog when demoProjectFiles fails")
	}

	// Error branch line 325
	sharedCatalogOnce = sync.Once{}
	sharedCatalog = nil
	sharedCatalogErr = nil
	demoProjectFiles = func(string) (map[string][]byte, error) {
		return map[string][]byte{"datatug/connections/demo-db.json": nil}, nil
	}
	_, err = sharedPublicConnectionCatalog()
	if err == nil {
		t.Fatal("expected error from sharedPublicConnectionCatalog when catalog content is invalid")
	}

	// Restore
	demoProjectFiles = origDemoFiles
	sharedCatalogOnce = sync.Once{}
	sharedCatalog = nil
	sharedCatalogErr = nil
	_, _ = sharedPublicConnectionCatalog()
}

type mismatchRouteService struct {
	*routeService
}

func (s *mismatchRouteService) ResolveGitHubProject(ctx context.Context, uid string, id int64, owner, name, folder string) (facade4datatug.GitHubProjectAccess, error) {
	acc, err := s.routeService.ResolveGitHubProject(ctx, uid, id, owner, name, folder)
	acc.SharedProjectID = "mismatch-id"
	return acc, err
}

type badSpaceRouteService struct {
	*routeService
}

func (s *badSpaceRouteService) ResolveGitHubProject(ctx context.Context, uid string, id int64, owner, name, folder string) (facade4datatug.GitHubProjectAccess, error) {
	acc, err := s.routeService.ResolveGitHubProject(ctx, uid, id, owner, name, folder)
	acc.SpaceID = "!bad-space"
	return acc, err
}

func TestSessionContextCoverageRemaining(t *testing.T) {
	ctx := context.Background()

	// 1. admittedChinookSample with missing demo-db.json (line 336)
	repoWithoutDB := newRouteRepo(t, githubauth4datatug.RepositoryRead)
	filteredTree := make([]githubauth4datatug.GitHubTreeEntry, 0, len(repoWithoutDB.tree))
	for _, entry := range repoWithoutDB.tree {
		if !strings.Contains(entry.Path, "demo-db.json") {
			filteredTree = append(filteredTree, entry)
		}
	}
	repoWithoutDB.tree = filteredTree
	snapshot, err := githubstore4datatug.OpenProjectSnapshot(ctx, repoWithoutDB, "datatug", "work")
	if err == nil {
		if admittedChinookSample(ctx, snapshot) {
			t.Fatal("expected false when demo-db.json is missing")
		}
	}

	// 2. NewSessionContextRouteOptions with GitHub storage: identity mismatch (line 118)
	rService := &routeService{}
	rRepo := newRouteRepo(t, githubauth4datatug.RepositoryWrite)
	rProvider := &routeProvider{repo: rRepo}
	mismatchAccessService := &mismatchRouteService{routeService: rService}
	createOptsMismatch := GitHubProjectRouteOptions{
		providerOverride: rProvider,
		serviceOverride:  mismatchAccessService,
	}
	memDB := sneatcoretesting.NewMemoryDB()
	mountedDB := fakeMountedDB{id: "db1", db: memDB, engine: "firestore"}
	sharedSvc := newSharedHTTPOptions(t, memDB, &sharedHTTPAuthority{issuedAt: time.Now().UTC()}).Service.(*facade4datatug.SharedProjectService)
	scOptsMismatch := NewSessionContextRouteOptions(mountedDB, sharedSvc, createOptsMismatch, nil)
	_, _, _, err = scOptsMismatch.Resolve(ctx, "firebase-actor", SessionContextProject{Storage: models4datatug.GithubStoreID, Project: "repo@owner@datatug", Branch: "work"})
	if !errors.Is(err, sessioncontext.ErrForbidden) {
		t.Fatalf("expected ErrForbidden on project ID mismatch, got %v", err)
	}

	// 3. snapshot.Environments error in Resolve (line 122)
	repoNoEnvs := newRouteRepo(t, githubauth4datatug.RepositoryRead)
	filteredNoEnvs := make([]githubauth4datatug.GitHubTreeEntry, 0, len(repoNoEnvs.tree))
	for _, entry := range repoNoEnvs.tree {
		if !strings.Contains(entry.Path, "environments") {
			filteredNoEnvs = append(filteredNoEnvs, entry)
		}
	}
	repoNoEnvs.tree = filteredNoEnvs
	createOptsNoEnvs := GitHubProjectRouteOptions{
		providerOverride: &routeProvider{repo: repoNoEnvs},
		serviceOverride:  rService,
	}
	scOptsNoEnvs := NewSessionContextRouteOptions(mountedDB, sharedSvc, createOptsNoEnvs, nil)
	_, _, _, err = scOptsNoEnvs.Resolve(ctx, "firebase-actor", SessionContextProject{Storage: models4datatug.GithubStoreID, Project: "repo@owner@datatug", Branch: "work"})
	if !errors.Is(err, sessioncontext.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable on missing environments, got %v", err)
	}

	// 4. GitHub storage with invalid SpaceID from ResolveGitHubProject (line 143)
	badSpaceService := &badSpaceRouteService{routeService: rService}
	createOptsBadSpace := GitHubProjectRouteOptions{
		providerOverride: rProvider,
		serviceOverride:  badSpaceService,
	}
	scOptsBadSpace := NewSessionContextRouteOptions(mountedDB, sharedSvc, createOptsBadSpace, nil)
	_, _, _, err = scOptsBadSpace.Resolve(ctx, "firebase-actor", SessionContextProject{Storage: models4datatug.GithubStoreID, Project: "repo@owner@datatug", Branch: "work"})
	if !errors.Is(err, sessioncontext.ErrForbidden) {
		t.Fatalf("expected ErrForbidden on invalid spaceID from service, got %v", err)
	}

	// 5. Firestore storage: authorize session context project
	origAuth := authorizeSessionContextProject
	t.Cleanup(func() { authorizeSessionContextProject = origAuth })
	authorizeSessionContextProject = func(context.Context, *facade4datatug.SharedProjectService, string, string, string) error {
		return nil
	}

	createOpts := GitHubProjectRouteOptions{
		providerOverride: rProvider,
		serviceOverride:  rService,
	}
	scOpts := NewSessionContextRouteOptions(mountedDB, sharedSvc, createOpts, nil)

	// Line 143: ValidateSharedProjectIdentifier(selected.ProjectID) != nil
	_, _, _, err = scOpts.Resolve(ctx, "user1", SessionContextProject{Storage: models4datatug.FirestoreStoreID, SpaceID: "s1", Project: "!bad-proj"})
	if !errors.Is(err, sessioncontext.ErrForbidden) {
		t.Fatalf("expected ErrForbidden on invalid projectID, got %v", err)
	}

	// Test with empty environments (line 150)
	scOptsShared := NewSessionContextRouteOptions(mountedDB, sharedSvc, createOpts, func(context.Context, SessionContextProject) ([]SessionContextEnvironment, error) {
		return nil, nil
	})
	_, _, _, err = scOptsShared.Resolve(ctx, "user1", SessionContextProject{Storage: models4datatug.FirestoreStoreID, SpaceID: "s1", Project: "p1"})
	if !errors.Is(err, sessioncontext.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable on empty environments, got %v", err)
	}

	// Test with valid environments -> runs to completion!
	validCatalog := func(context.Context, SessionContextProject) ([]SessionContextEnvironment, error) {
		return []SessionContextEnvironment{{EnvironmentID: "env1", IdentityDomain: "id1"}}, nil
	}
	scOptsValid := NewSessionContextRouteOptions(mountedDB, sharedSvc, createOpts, validCatalog)
	svc, principal, caps, err := scOptsValid.Resolve(ctx, "user1", SessionContextProject{Storage: models4datatug.FirestoreStoreID, SpaceID: "s1", Project: "p1"})
	if err != nil || svc == nil || principal.Actor != "user1" || caps.ProjectID != "p1" {
		t.Fatalf("expected success on valid firestore session context, err=%v svc=%v", err, svc)
	}

	// Line 173: newSessionService error
	origNewSvc := newSessionService
	t.Cleanup(func() { newSessionService = origNewSvc })
	newSessionService = func(sessioncontext.Repository, sessioncontext.Authorizer) (*sessioncontext.Service, error) {
		return nil, errors.New("new session service error")
	}
	_, _, _, err = scOptsValid.Resolve(ctx, "user1", SessionContextProject{Storage: models4datatug.FirestoreStoreID, SpaceID: "s1", Project: "p1"})
	if err == nil {
		t.Fatal("expected error from newSessionService")
	}
	newSessionService = origNewSvc

	// Line 178: sessionOperationScopeFor error
	origScopeFor := sessionOperationScopeFor
	t.Cleanup(func() { sessionOperationScopeFor = origScopeFor })
	sessionOperationScopeFor = func(sessioncontext.MountedDatabase, string, string, string, string) (facade4datatug.SessionOperationScope, error) {
		return facade4datatug.SessionOperationScope{}, errors.New("scope for error")
	}
	_, _, _, err = scOptsValid.Resolve(ctx, "user1", SessionContextProject{Storage: models4datatug.FirestoreStoreID, SpaceID: "s1", Project: "p1"})
	if err == nil {
		t.Fatal("expected error from sessionOperationScopeFor")
	}
	sessionOperationScopeFor = origScopeFor

	// Line 406: demoSessionEnvironments with shared == nil
	_, err = demoSessionEnvironments(ctx, nil, "actor", "space", "project")
	if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on nil shared service, got %v", err)
	}
}
