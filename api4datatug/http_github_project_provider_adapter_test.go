package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestGitHubProjectProviderAdapterFailsClosedWithoutProvider(t *testing.T) {
	ctx := context.Background()
	adapter := githubProjectProviderAdapter{}
	if _, err := adapter.ListRepositories(ctx, "uid"); err == nil {
		t.Fatal("ListRepositories succeeded without a configured provider")
	}
	if _, err := adapter.ResolveRepositoryByName(ctx, "uid", "owner", "repo"); err == nil {
		t.Fatal("ResolveRepositoryByName succeeded without a configured provider")
	}
	if _, err := adapter.AuthorizeReadRepository(ctx, "uid", githubauth4datatug.RepositoryRef{ID: 1, Owner: "owner", Name: "repo"}); err == nil {
		t.Fatal("AuthorizeReadRepository succeeded without a configured provider")
	}
	if _, err := (githubProjectProviderAdapter{provider: nil}).selectProvider(ctx, "uid"); err == nil {
		t.Fatal("selectProvider succeeded without an app provider")
	}
}

func TestOAuthOnlyProjectProviderAndQueryRepositoryFailClosedWithoutConnection(t *testing.T) {
	ctx := context.Background()
	provider, err := githubauth4datatug.NewOAuthAppProvider(
		sneatcoretesting.NewMemoryDB(),
		githubauth4datatug.GitHubOAuthAppConfig{ClientID: "oauth-client", ClientSecret: "secret", CallbackURL: "https://datatug.app/github/callback"},
		[]byte("12345678901234567890123456789012"), githubauth4datatug.ProviderOptions{},
	)
	if err != nil {
		t.Fatal(err)
	}
	options := GitHubProjectRouteOptions{ProviderSet: githubauth4datatug.ProviderSet{OAuthApp: provider}}
	selected := options.provider()
	if selected == nil {
		t.Fatal("OAuth-only route options did not expose the configured actor-bound provider")
	}
	if _, err := selected.ListRepositories(ctx, "firebase-actor"); !errors.Is(err, githubauth4datatug.ErrCredentialMissing) {
		t.Fatalf("unconnected OAuth repository listing error=%v", err)
	}
	if _, err := options.queryRepository(ctx, "firebase-actor", 91, "owner", "repo"); !errors.Is(err, githubauth4datatug.ErrCredentialMissing) {
		t.Fatalf("unconnected OAuth query repository error=%v", err)
	}
	if _, err := (GitHubProjectRouteOptions{}).queryRepository(ctx, "firebase-actor", 91, "owner", "repo"); !errors.Is(err, githubauth4datatug.ErrGitHubAppNotConfigured) {
		t.Fatalf("missing provider query repository error=%v", err)
	}
}

func TestGitHubProjectCreateStatusMapsAuthorizationAndServiceErrors(t *testing.T) {
	old := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = old })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return githubTestUserContext(r), nil
	}
	path := "/datatug/projects/create_project/status?operationID=op-1&owner=owner&name=repo&repositoryID=91"
	for _, tc := range []struct {
		name         string
		serviceErr   error
		authorizeErr error
		want         int
	}{
		{name: "repository denied", authorizeErr: githubauth4datatug.ErrGitHubPermissionDenied, want: http.StatusForbidden},
		{name: "operation unauthorized", serviceErr: facade4datatug.ErrSharedProjectUnauthorized, want: http.StatusForbidden},
		{name: "operation missing", serviceErr: facade4datatug.ErrGitHubProjectInvalid, want: http.StatusNotFound},
		{name: "provider unavailable", serviceErr: errors.New("provider unavailable"), want: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := GitHubProjectRouteOptions{
				serviceOverride: &routeService{statusErr: tc.serviceErr},
				AuthorizeStatusRepository: func(context.Context, string, int64, string, string) (facade4datatug.GitHubCreateRepository, error) {
					if tc.authorizeErr != nil {
						return nil, tc.authorizeErr
					}
					return &routeCreateRepo{}, nil
				},
			}
			w := httptest.NewRecorder()
			httpGetGitHubProjectCreateStatus(options)(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != tc.want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d want=%d cache-control=%q body=%s", w.Code, tc.want, w.Header().Get("Cache-Control"), w.Body.String())
			}
		})
	}
}

func TestPendingGitHubProjectSetupsIsActorBoundAndNotCacheable(t *testing.T) {
	old := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = old })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return githubTestUserContext(r), nil
	}
	service := &routeService{pendingSetups: facade4datatug.PendingGitHubProjectSetups{Setups: []facade4datatug.PendingGitHubProjectSetup{{OperationID: "op", Status: "pending_merge", Owner: "owner", Name: "repo", Folder: "datatug", Branch: "main"}}}}
	w := httptest.NewRecorder()
	httpGetPendingGitHubProjectSetups(GitHubProjectRouteOptions{serviceOverride: service})(w, httptest.NewRequest(http.MethodGet, "/v0/datatug/github/projects/pending-setups", nil))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), `"operationID":"op"`) || strings.Contains(w.Body.String(), "setupFiles") || strings.Contains(w.Body.String(), "setupDigest") {
		t.Fatalf("pending discovery status=%d cache=%q body=%s", w.Code, w.Header().Get("Cache-Control"), w.Body.String())
	}
}

func TestPendingGitHubProjectSetupsFailurePaths(t *testing.T) {
	old := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = old })
	path := "/v0/datatug/github/projects/pending-setups"
	t.Run("unavailable service", func(t *testing.T) {
		w := httptest.NewRecorder()
		httpGetPendingGitHubProjectSetups(GitHubProjectRouteOptions{})(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d cache=%q body=%s", w.Code, w.Header().Get("Cache-Control"), w.Body.String())
		}
	})
	t.Run("authentication rejected", func(t *testing.T) {
		verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return nil, errors.New("unauthorized")
		}
		w := httptest.NewRecorder()
		httpGetPendingGitHubProjectSetups(GitHubProjectRouteOptions{serviceOverride: &routeService{}})(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("authentication failure status=%d", w.Code)
		}
	})
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return githubTestUserContext(r), nil
	}
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{name: "unauthorized actor", err: facade4datatug.ErrSharedProjectUnauthorized, want: http.StatusUnauthorized},
		{name: "storage unavailable", err: errors.New("storage unavailable"), want: http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			service := &routeService{pendingErr: tc.err}
			httpGetPendingGitHubProjectSetups(GitHubProjectRouteOptions{serviceOverride: service})(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != tc.want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d want=%d cache=%q body=%s", w.Code, tc.want, w.Header().Get("Cache-Control"), w.Body.String())
			}
		})
	}
}

func TestGitHubProjectCreateStatusAuthenticatesAndAuthorizesRepository(t *testing.T) {
	old := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = old })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return githubTestUserContext(r), nil
	}
	service := &routeService{}
	authorized := 0
	options := GitHubProjectRouteOptions{
		serviceOverride: service,
		AuthorizeStatusRepository: func(_ context.Context, uid string, id int64, owner, name string) (facade4datatug.GitHubCreateRepository, error) {
			authorized++
			if uid != "firebase-actor" || id != 91 || owner != "owner" || name != "repo" {
				t.Fatalf("unexpected repository authorization request: uid=%q id=%d owner=%q name=%q", uid, id, owner, name)
			}
			return &routeCreateRepo{}, nil
		},
	}
	w := httptest.NewRecorder()
	path := "/datatug/projects/create_project/status?operationID=op-1&owner=owner&name=repo&repositoryID=91"
	httpGetGitHubProjectCreateStatus(options)(w, httptest.NewRequest(http.MethodGet, path, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"operationID":"op-1"`) || authorized != 1 {
		t.Fatalf("status=%d authorized=%d body=%s", w.Code, authorized, w.Body.String())
	}
}

func TestGitHubProjectCreateStatusUnavailableAndInvalid(t *testing.T) {
	t.Run("unavailable", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/datatug/projects/create_project/status?operationID=op&owner=o&name=n&repositoryID=1", nil)
		w := httptest.NewRecorder()
		httpGetGitHubProjectCreateStatus(GitHubProjectRouteOptions{})(w, r)
		if w.Code != 503 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d cache-control=%q body=%s", w.Code, w.Header().Get("Cache-Control"), w.Body.String())
		}
	})
	t.Run("invalid repository id", func(t *testing.T) {
		r := httptest.NewRequest("GET", "/datatug/projects/create_project/status?operationID=op&owner=o&name=n&repositoryID=-1", nil)
		w := httptest.NewRecorder()
		options := GitHubProjectRouteOptions{
			serviceOverride: &routeService{},
			AuthorizeStatusRepository: func(context.Context, string, int64, string, string) (facade4datatug.GitHubCreateRepository, error) {
				t.Fatal("invalid request reached repository authorization")
				return nil, nil
			},
		}
		httpGetGitHubProjectCreateStatus(options)(w, r)
		if w.Code != 400 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status=%d cache-control=%q body=%s", w.Code, w.Header().Get("Cache-Control"), w.Body.String())
		}
	})
}

func TestGitHubProjectRouteOptions_ServiceAndQueryRepositoryOverride(t *testing.T) {
	srv := &routeService{}
	opts := GitHubProjectRouteOptions{serviceOverride: srv}
	if opts.service() != srv {
		t.Fatal("expected serviceOverride")
	}

	realSrv := &facade4datatug.SharedProjectService{}
	optsWithService := GitHubProjectRouteOptions{Service: realSrv}
	if optsWithService.service() != realSrv {
		t.Fatal("expected Service")
	}

	called := false
	overrideOpts := GitHubProjectRouteOptions{
		queryRepositoryOverride: func(ctx context.Context, uid string, id int64, owner, name string) (facade4datatug.GitHubQueryRepository, error) {
			called = true
			return nil, errors.New("override called")
		},
	}
	_, err := overrideOpts.queryRepository(context.Background(), "u1", 1, "o", "n")
	if !called || err == nil {
		t.Fatalf("expected queryRepositoryOverride called, got called=%v err=%v", called, err)
	}

	// Provider set directly on options
	optsWithProvider := GitHubProjectRouteOptions{Provider: &githubauth4datatug.Provider{}}
	if optsWithProvider.provider() == nil {
		t.Fatal("expected adapter with Provider")
	}
}

func TestHttpPostCreateProjectByStore(t *testing.T) {
	old := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = old })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return githubTestUserContext(r), nil
	}

	oldDecode := verifyAuthenticatedRequestAndDecodeBody
	t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody = oldDecode })
	verifyAuthenticatedRequestAndDecodeBody = func(w http.ResponseWriter, r *http.Request, _ verify.RequestOptions, req facade.Request) (facade.ContextWithUser, error) {
		http.Error(w, "bad request", http.StatusBadRequest)
		return nil, errors.New("bad request")
	}

	handler := httpPostCreateProjectByStore(nil, GitHubProjectRouteOptions{})

	// store=github.com
	reqGH := httptest.NewRequest(http.MethodPost, "/v0/datatug/projects/create_project?store=github.com", strings.NewReader(`{}`))
	recGH := httptest.NewRecorder()
	handler(recGH, reqGH)
	if recGH.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 from githubHandler, got %d", recGH.Code)
	}

	// store=firestore (default)
	reqCloud := httptest.NewRequest(http.MethodPost, "/v0/datatug/projects/create_project", strings.NewReader(`invalid json`))
	recCloud := httptest.NewRecorder()
	handler(recCloud, reqCloud)
	if recCloud.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 from cloudHandler, got %d", recCloud.Code)
	}
}
