// Copyright 2026 https://datatug.io/

package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/datatug/backend/githubauth4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/strongo/validation"
)

// GitHubAuthorizationRouteOptions opts the host into actor-bound GitHub App
// OAuth routes. A nil provider keeps the routes fail-closed with 503.
type GitHubAuthorizationRouteOptions struct {
	Provider         GitHubAuthorizationService
	OAuthAppProvider GitHubOAuthAuthorizationService
	ProviderSet      githubauth4datatug.ProviderSet
}

type GitHubOAuthAuthorizationService interface {
	BeginProjectAuthorization(context.Context, string, string, []string) (string, error)
	CompleteProjectAuthorization(context.Context, string, string, string, string) error
	CurrentActorScopes(context.Context, string) (githubauth4datatug.GitHubActor, []string, error)
	ResolveRepositoryByName(context.Context, string, string, string) (githubauth4datatug.GitHubRepository, error)
	ListRepositories(context.Context, string) ([]githubauth4datatug.GitHubRepository, error)
}

// GitHubAuthorizationService is the API layer's narrow host-composition port.
type GitHubAuthorizationService interface {
	BeginAuthorization(context.Context, string) (string, error)
	CompleteAuthorization(context.Context, string, string, string) error
	ListRepositories(context.Context, string) ([]githubauth4datatug.GitHubRepository, error)
}

const maxGitHubAuthorizationRequestBytes = 4 << 10

type startGitHubAuthorizationRequest struct{}

func (startGitHubAuthorizationRequest) Validate() error { return nil }

type StartGitHubAuthorizationResponse struct {
	AuthorizationURL string `json:"authorizationURL"`
}

type StartGitHubOAuthRequest struct {
	OperationID    string   `json:"operationID"`
	Owner          string   `json:"owner,omitempty"`
	Repository     string   `json:"repository,omitempty"`
	RequiredScopes []string `json:"requiredScopes"`
}

func (r StartGitHubOAuthRequest) Validate() error {
	if r.OperationID == "" || len(r.OperationID) > 128 {
		return errors.New("operationID is required")
	}
	if (r.Owner != "" && !validGitHubOwnerRepoName(r.Owner)) || (r.Repository != "" && !validGitHubOwnerRepoName(r.Repository)) {
		return errors.New("owner and repository must be simple GitHub names")
	}
	if len(r.RequiredScopes) == 0 || len(r.RequiredScopes) > 2 {
		return errors.New("requiredScopes is required")
	}
	for _, scope := range r.RequiredScopes {
		if scope != "repo" && scope != "workflow" {
			return errors.New("unsupported OAuth scope")
		}
	}
	return nil
}

type CompleteGitHubOAuthRequest struct {
	OperationID string `json:"operationID"`
	Code        string `json:"code"`
	State       string `json:"state"`
}

func (r CompleteGitHubOAuthRequest) Validate() error {
	if r.OperationID == "" || r.Code == "" || r.State == "" {
		return validation.NewErrRequestIsMissingRequiredField("operationID/code/state")
	}
	return nil
}

type ResolveGitHubOAuthRepositoryRequest struct {
	Owner      string `json:"owner"`
	Repository string `json:"repository"`
}

func (r ResolveGitHubOAuthRepositoryRequest) Validate() error {
	if !validGitHubOwnerRepoName(r.Owner) || !validGitHubOwnerRepoName(r.Repository) {
		return validation.NewErrRequestIsMissingRequiredField("owner/repository")
	}
	return nil
}

type CompleteGitHubOAuthResponse struct {
	Connected bool     `json:"connected"`
	ActorID   int64    `json:"actorID"`
	Login     string   `json:"login"`
	Scopes    []string `json:"scopes"`
}
type ResolveGitHubOAuthRepositoryResponse = GitHubRepositoryOption

func httpPostStartGitHubOAuth(options GitHubAuthorizationRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.OAuthAppProvider == nil {
			githubAuthorizationError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		var request StartGitHubOAuthRequest
		ctx, err := verifyAndDecodeGitHubAuthorizationRequest(w, r, &request)
		if err != nil {
			return
		}
		uid, err := verifiedFirebaseUID(ctx)
		if err != nil {
			githubAuthorizationError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		url, err := options.OAuthAppProvider.BeginProjectAuthorization(ctx, uid, request.OperationID, request.RequiredScopes)
		if err != nil {
			status, code := githubAuthorizationStatus(err)
			githubAuthorizationError(w, status, code)
			return
		}
		writeGitHubJSON(w, http.StatusOK, StartGitHubAuthorizationResponse{AuthorizationURL: url})
	}
}

func httpPostCompleteGitHubOAuth(options GitHubAuthorizationRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.OAuthAppProvider == nil {
			githubAuthorizationError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		var request CompleteGitHubOAuthRequest
		ctx, err := verifyAndDecodeGitHubAuthorizationRequest(w, r, &request)
		if err != nil {
			return
		}
		uid, err := verifiedFirebaseUID(ctx)
		if err != nil {
			githubAuthorizationError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if err = options.OAuthAppProvider.CompleteProjectAuthorization(ctx, uid, request.State, request.Code, request.OperationID); err != nil {
			status, code := githubAuthorizationStatus(err)
			githubAuthorizationError(w, status, code)
			return
		}
		actor, scopes, err := options.OAuthAppProvider.CurrentActorScopes(ctx, uid)
		if err != nil {
			status, code := githubAuthorizationStatus(err)
			githubAuthorizationError(w, status, code)
			return
		}
		writeGitHubJSON(w, http.StatusOK, CompleteGitHubOAuthResponse{Connected: true, ActorID: actor.ID, Login: actor.Login, Scopes: scopes})
	}
}

func httpPostResolveGitHubOAuthRepository(options GitHubAuthorizationRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.OAuthAppProvider == nil {
			githubAuthorizationError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		var request ResolveGitHubOAuthRepositoryRequest
		ctx, err := verifyAndDecodeGitHubAuthorizationRequest(w, r, &request)
		if err != nil {
			return
		}
		uid, err := verifiedFirebaseUID(ctx)
		if err != nil {
			githubAuthorizationError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		repo, err := options.OAuthAppProvider.ResolveRepositoryByName(ctx, uid, request.Owner, request.Repository)
		if err != nil {
			status, code := githubAuthorizationStatus(err)
			githubAuthorizationError(w, status, code)
			return
		}
		writeGitHubJSON(w, http.StatusOK, GitHubRepositoryOption{ID: repo.ID, Owner: repo.Owner, Name: repo.Name, DefaultBranch: repo.DefaultBranch, Permission: string(repo.EffectivePermission)})
	}
}

func httpGetGitHubOAuthRepositories(options GitHubAuthorizationRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.OAuthAppProvider == nil {
			githubAuthorizationError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		ctx, err := verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
		if err != nil {
			return
		}
		uid, err := verifiedFirebaseUID(ctx)
		if err != nil {
			githubAuthorizationError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		repositories, err := options.OAuthAppProvider.ListRepositories(ctx, uid)
		if err != nil {
			status, code := githubAuthorizationStatus(err)
			githubAuthorizationError(w, status, code)
			return
		}
		response := ListGitHubRepositoriesResponse{Repositories: make([]GitHubRepositoryOption, 0, len(repositories))}
		for _, repo := range repositories {
			response.Repositories = append(response.Repositories, GitHubRepositoryOption{ID: repo.ID, Owner: repo.Owner, Name: repo.Name, DefaultBranch: repo.DefaultBranch, Permission: string(repo.EffectivePermission)})
		}
		writeGitHubJSON(w, http.StatusOK, response)
	}
}

func validGitHubOwnerRepoName(value string) bool {
	if value == "" || value == "." || value == ".." {
		return false
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return true
}

type CompleteGitHubAuthorizationRequest struct {
	Code  string `json:"code"`
	State string `json:"state"`
}

func (r CompleteGitHubAuthorizationRequest) Validate() error {
	if r.Code == "" {
		return validation.NewErrRequestIsMissingRequiredField("code")
	}
	if r.State == "" {
		return validation.NewErrRequestIsMissingRequiredField("state")
	}
	return nil
}

type CompleteGitHubAuthorizationResponse struct {
	Connected bool `json:"connected"`
}

type GitHubRepositoryOption struct {
	ID            int64  `json:"id"`
	Owner         string `json:"owner"`
	Name          string `json:"name"`
	DefaultBranch string `json:"defaultBranch"`
	Permission    string `json:"permission"`
}

type ListGitHubRepositoriesResponse struct {
	Repositories []GitHubRepositoryOption `json:"repositories"`
}

func httpPostStartGitHubAuthorization(options GitHubAuthorizationRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Provider == nil {
			githubAuthorizationError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		var request startGitHubAuthorizationRequest
		ctx, err := verifyAndDecodeGitHubAuthorizationRequest(w, r, &request)
		if err != nil {
			return
		}
		firebaseUID, err := verifiedFirebaseUID(ctx)
		if err != nil {
			githubAuthorizationError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		authorizationURL, err := options.Provider.BeginAuthorization(ctx, firebaseUID)
		if err != nil {
			githubAuthorizationError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		writeGitHubJSON(w, http.StatusOK, StartGitHubAuthorizationResponse{AuthorizationURL: authorizationURL})
	}
}

func httpPostCompleteGitHubAuthorization(options GitHubAuthorizationRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Provider == nil {
			githubAuthorizationError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		var request CompleteGitHubAuthorizationRequest
		ctx, err := verifyAndDecodeGitHubAuthorizationRequest(w, r, &request)
		if err != nil {
			return
		}
		firebaseUID, err := verifiedFirebaseUID(ctx)
		if err != nil {
			githubAuthorizationError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if err = options.Provider.CompleteAuthorization(ctx, firebaseUID, request.State, request.Code); err != nil {
			status, code := githubAuthorizationStatus(err)
			githubAuthorizationError(w, status, code)
			return
		}
		writeGitHubJSON(w, http.StatusOK, CompleteGitHubAuthorizationResponse{Connected: true})
	}
}

func verifyAndDecodeGitHubAuthorizationRequest(w http.ResponseWriter, r *http.Request, request facade.Request) (facade.ContextWithUser, error) {
	ctx, err := verifyAuthenticatedRequest(w, r, verify.Request(
		verify.AuthenticationRequired(true),
		verify.MaximumContentLength(-1),
	))
	if err != nil {
		return nil, err
	}
	if r.Method != http.MethodPost || request == nil || r.Body == nil {
		githubAuthorizationError(w, http.StatusBadRequest, "invalid_request")
		return nil, errors.New("invalid GitHub authorization request")
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxGitHubAuthorizationRequestBytes))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(request); err != nil {
		githubAuthorizationError(w, http.StatusBadRequest, "invalid_request")
		return nil, errors.New("invalid GitHub authorization request")
	}
	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		githubAuthorizationError(w, http.StatusBadRequest, "invalid_request")
		return nil, errors.New("invalid GitHub authorization request")
	}
	if err = request.Validate(); err != nil {
		githubAuthorizationError(w, http.StatusBadRequest, "invalid_request")
		return nil, errors.New("invalid GitHub authorization request")
	}
	return ctx, nil
}

func httpGetGitHubRepositories(options GitHubAuthorizationRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Provider == nil {
			githubAuthorizationError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		ctx, err := verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
		if err != nil {
			return
		}
		firebaseUID, err := verifiedFirebaseUID(ctx)
		if err != nil {
			githubAuthorizationError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		repositories, err := options.Provider.ListRepositories(ctx, firebaseUID)
		if err != nil {
			status, code := githubAuthorizationStatus(err)
			githubAuthorizationError(w, status, code)
			return
		}
		response := ListGitHubRepositoriesResponse{Repositories: make([]GitHubRepositoryOption, 0, len(repositories))}
		for _, repo := range repositories {
			if repo.EffectivePermission != githubauth4datatug.RepositoryRead && repo.EffectivePermission != githubauth4datatug.RepositoryWrite {
				continue
			}
			response.Repositories = append(response.Repositories, GitHubRepositoryOption{
				ID: repo.ID, Owner: repo.Owner, Name: repo.Name,
				DefaultBranch: repo.DefaultBranch, Permission: string(repo.EffectivePermission),
			})
		}
		writeGitHubJSON(w, http.StatusOK, response)
	}
}

func verifiedFirebaseUID(ctx facade.ContextWithUser) (string, error) {
	if ctx == nil || ctx.User() == nil || ctx.User().GetUserID() == "" {
		return "", errors.New("authenticated Firebase user is missing")
	}
	return ctx.User().GetUserID(), nil
}

// githubAuthorizationStatus maps a GitHub authorization failure to an HTTP
// status and a stable public error code.
//
// Both 409 codes below mean "the user must go through GitHub authorization",
// but they are distinct app states:
//   - "github_not_connected": the user has never connected GitHub
//     (ErrCredentialMissing); the app should offer "Connect GitHub".
//   - "reauthorization_required": a previously granted connection expired or
//     was revoked (ErrReauthorizationRequired); the app should offer
//     "Reconnect GitHub".
//
// The diagnostic reasons "credential_missing" and "reauthorization_required"
// in http_github_project_diagnostic.go follow the same split.
func githubAuthorizationStatus(err error) (int, string) {
	err = githubauth4datatug.PublicError(err)
	switch {
	case errors.Is(err, githubauth4datatug.ErrGitHubScopesDenied):
		return http.StatusConflict, "workflow_scope_required"
	case errors.Is(err, githubauth4datatug.ErrOAuthStateInvalid):
		return http.StatusBadRequest, "invalid_state"
	case errors.Is(err, githubauth4datatug.ErrGitHubActorMismatch):
		return http.StatusForbidden, "actor_mismatch"
	case errors.Is(err, githubauth4datatug.ErrGitHubRepositoryDenied), errors.Is(err, githubauth4datatug.ErrGitHubPermissionDenied):
		return http.StatusForbidden, "repository_denied"
	case errors.Is(err, githubauth4datatug.ErrCredentialMissing):
		return http.StatusConflict, "github_not_connected"
	case errors.Is(err, githubauth4datatug.ErrReauthorizationRequired):
		return http.StatusConflict, "reauthorization_required"
	default:
		return http.StatusServiceUnavailable, "unavailable"
	}
}

func githubAuthorizationError(w http.ResponseWriter, status int, code string) {
	writeGitHubJSON(w, status, map[string]any{"error": map[string]string{"code": code}})
}

func writeGitHubJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
