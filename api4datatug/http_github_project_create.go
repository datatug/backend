package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/strongo/validation"
)

// GitHubProjectRouteOptions are injected by the host after configuring the
// dedicated DataTug GitHub App and paid Space service. A missing port is 503.
// AuthorizeRepository must freshly bind the Firebase UID to the current
// GitHub user, selected installation, immutable repository and write grant.
type GitHubProjectRouteOptions struct {
	Service                       *facade4datatug.SharedProjectService
	Provider                      *githubauth4datatug.Provider
	ProviderSet                   githubauth4datatug.ProviderSet
	AuthorizeRepository           func(context.Context, string, int64, string, string) (facade4datatug.GitHubCreateRepository, error)
	AuthorizeRepositoryWithScopes func(context.Context, string, int64, string, string, []string) (facade4datatug.GitHubCreateRepository, error)
	AuthorizeStatusRepository     func(context.Context, string, int64, string, string) (facade4datatug.GitHubCreateRepository, error)
	// These package-private ports make the transport testable without exposing
	// a production route option that could bypass the dedicated GitHub App.
	serviceOverride         githubProjectService
	providerOverride        githubProjectProvider
	queryRepositoryOverride func(context.Context, string, int64, string, string) (facade4datatug.GitHubQueryRepository, error)
}

type githubProjectService interface {
	CreateGitHubProject(context.Context, facade4datatug.GitHubProjectCreateCommand, facade4datatug.GitHubCreateRepository) (facade4datatug.GitHubProjectCreateResult, error)
	GetGitHubProjectCreateStatus(context.Context, string, string, facade4datatug.GitHubCreateRepository) (facade4datatug.GitHubProjectCreateStatus, error)
	ListPendingGitHubProjectSetups(context.Context, string) (facade4datatug.PendingGitHubProjectSetups, error)
	ResolveGitHubProject(context.Context, string, int64, string, string, string) (facade4datatug.GitHubProjectAccess, error)
	ReadGitHubProjectAIEligibility(context.Context, string, int64, string, string, string) (facade4datatug.ProjectAIEligibility, error)
	AuthorizeGitHubProjectWrite(context.Context, string, int64, string, string, string) (facade4datatug.GitHubProjectAccess, error)
	SaveGitHubQuery(context.Context, string, int64, string, string, string, dto.SaveQueryRequest, facade4datatug.GitHubQueryRepository) (*dto.SaveQueryResponse, error)
}

type githubProjectReadRepository interface {
	Scope() githubauth4datatug.RepositoryScope
	ListBranches(context.Context) ([]githubauth4datatug.GitHubBranch, error)
	GetRef(context.Context, string) (githubauth4datatug.GitHubRef, error)
	GetCommit(context.Context, string) (githubauth4datatug.GitHubCommit, error)
	GetTree(context.Context, string) ([]githubauth4datatug.GitHubTreeEntry, error)
	GetBlob(context.Context, string) ([]byte, error)
}
type githubProjectProvider interface {
	ListRepositories(context.Context, string) ([]githubauth4datatug.GitHubRepository, error)
	ResolveRepositoryByName(context.Context, string, string, string) (githubauth4datatug.GitHubRepository, error)
	AuthorizeReadRepository(context.Context, string, githubauth4datatug.RepositoryRef) (githubProjectReadRepository, error)
}
type githubProjectProviderAdapter struct {
	provider    *githubauth4datatug.Provider
	providerSet *githubauth4datatug.ProviderSet
}

func (a githubProjectProviderAdapter) selectProvider(ctx context.Context, uid string) (*githubauth4datatug.Provider, error) {
	if a.providerSet != nil {
		return a.providerSet.ForUser(ctx, uid)
	}
	if a.provider == nil {
		return nil, githubauth4datatug.ErrCredentialMissing
	}
	return a.provider, nil
}

func (a githubProjectProviderAdapter) ListRepositories(ctx context.Context, uid string) ([]githubauth4datatug.GitHubRepository, error) {
	p, err := a.selectProvider(ctx, uid)
	if err != nil {
		return nil, err
	}
	return p.ListRepositories(ctx, uid)
}
func (a githubProjectProviderAdapter) ResolveRepositoryByName(ctx context.Context, uid, owner, name string) (githubauth4datatug.GitHubRepository, error) {
	p, err := a.selectProvider(ctx, uid)
	if err != nil {
		return githubauth4datatug.GitHubRepository{}, err
	}
	return p.ResolveRepositoryByName(ctx, uid, owner, name)
}
func (a githubProjectProviderAdapter) AuthorizeReadRepository(ctx context.Context, uid string, ref githubauth4datatug.RepositoryRef) (githubProjectReadRepository, error) {
	p, err := a.selectProvider(ctx, uid)
	if err != nil {
		return nil, err
	}
	return p.AuthorizeRepository(ctx, uid, ref, githubauth4datatug.RepositoryRead)
}

func (o GitHubProjectRouteOptions) service() githubProjectService {
	if o.serviceOverride != nil {
		return o.serviceOverride
	}
	if o.Service == nil {
		return nil
	}
	return o.Service
}
func (o GitHubProjectRouteOptions) provider() githubProjectProvider {
	if o.providerOverride != nil {
		return o.providerOverride
	}
	if o.ProviderSet.GitHubApp != nil || o.ProviderSet.OAuthApp != nil {
		providerSet := o.ProviderSet
		return githubProjectProviderAdapter{providerSet: &providerSet}
	}
	if o.Provider != nil {
		return githubProjectProviderAdapter{provider: o.Provider}
	}
	return nil
}
func (o GitHubProjectRouteOptions) queryRepository(ctx context.Context, uid string, id int64, owner, name string) (facade4datatug.GitHubQueryRepository, error) {
	if o.queryRepositoryOverride != nil {
		return o.queryRepositoryOverride(ctx, uid, id, owner, name)
	}
	provider := o.Provider
	if o.ProviderSet.GitHubApp != nil || o.ProviderSet.OAuthApp != nil {
		selected, err := o.ProviderSet.ForUser(ctx, uid)
		if err != nil {
			return nil, err
		}
		provider = selected
	}
	return githubstore4datatug.AuthorizeQueryRepository(ctx, provider, uid, id, owner, name)
}

func httpPostCreateProjectByStore(ids facade4datatug.IDGenerator, github GitHubProjectRouteOptions) http.HandlerFunc {
	cloudHandler := httpPostCreateProject(ids)
	githubHandler := httpPostCreateGitHubProject(github)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("store") == models4datatug.GithubStoreID {
			githubHandler(w, r)
			return
		}
		cloudHandler(w, r)
	}
}

type CreateGitHubProjectRequest struct {
	Source        *models4datatug.GitHubProjectCloneSource  `json:"source,omitempty"`
	Title         string                                    `json:"title"`
	SpaceID       string                                    `json:"spaceID"`
	OperationID   string                                    `json:"operationID"`
	BillingIntent facade4datatug.SharedProjectBillingIntent `json:"billingIntent,omitempty"`
	CIEnabled     *bool                                     `json:"ciEnabled,omitempty"`
	GitHub        struct {
		RepositoryID       int64  `json:"repositoryID"`
		Owner              string `json:"owner"`
		Name               string `json:"name"`
		Folder             string `json:"folder"`
		Branch             string `json:"branch"`
		ExpectedBranchHead string `json:"expectedBranchHead"`
	} `json:"github"`
	Template struct {
		ID     string `json:"id"`
		Commit string `json:"commit"`
	} `json:"template"`
}

// UnmarshalJSON refuses unknown fields recursively. The common mutation API
// must never silently discard richer client metadata before computing a
// request digest or writing to GitHub.
func (v *CreateGitHubProjectRequest) UnmarshalJSON(data []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	if _, old := members["operationId"]; old {
		if _, current := members["operationID"]; current {
			return validation.NewErrBadRequestFieldValue("operationID", "must be specified once")
		}
		members["operationID"] = members["operationId"]
		delete(members, "operationId")
		data, _ = json.Marshal(members)
	}
	type raw CreateGitHubProjectRequest
	var parsed raw
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&parsed); err != nil {
		return err
	}
	*v = CreateGitHubProjectRequest(parsed)
	return nil
}

func (v CreateGitHubProjectRequest) Validate() error {
	if v.BillingIntent.Validate() != nil || models4datatug.ValidateSharedProjectTitle(v.Title) != nil || models4datatug.ValidateSharedProjectIdentifier(v.SpaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(v.OperationID) != nil || v.GitHub.RepositoryID < 1 || v.GitHub.Owner == "" || v.GitHub.Name == "" || template4datatug.ValidateFolder(v.GitHub.Folder) != nil || v.GitHub.Branch == "" || v.GitHub.ExpectedBranchHead == "" || (v.Source == nil && (v.Template.ID != template4datatug.DemoProjectID || v.Template.Commit != template4datatug.DemoProjectCommit)) || (v.Source != nil && (v.Source.Kind != "github-project" || v.Template.ID != "" || v.Template.Commit != "")) {
		return validation.NewErrBadRequestFieldValue("body", "invalid GitHub project create request")
	}
	return nil
}

func httpPostCreateGitHubProject(options GitHubProjectRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.service() == nil || (options.AuthorizeRepository == nil && options.AuthorizeRepositoryWithScopes == nil) {
			reportGitHubProjectCreateError(w, r, "configuration", http.StatusServiceUnavailable, "github_unavailable", facade4datatug.ErrSharedProjectUnavailable)
			sharedProjectError(w, http.StatusServiceUnavailable, "github_unavailable")
			return
		}
		if r.URL.Query().Get("store") != models4datatug.GithubStoreID {
			sharedProjectError(w, http.StatusBadRequest, "invalid_store")
			return
		}
		var request CreateGitHubProjectRequest
		ctx, err := verifyAuthenticatedRequestAndDecodeBody(w, r, verify.DefaultJsonWithAuthRequired, &request)
		if err != nil {
			return
		}
		if ctx == nil || ctx.User() == nil || ctx.User().GetUserID() == "" {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		actorID := ctx.User().GetUserID()
		ciEnabled := true
		if request.CIEnabled != nil {
			ciEnabled = *request.CIEnabled
		}
		var repo facade4datatug.GitHubCreateRepository
		if options.AuthorizeRepositoryWithScopes != nil {
			repo, err = options.AuthorizeRepositoryWithScopes(ctx, actorID, request.GitHub.RepositoryID, request.GitHub.Owner, request.GitHub.Name, []string{"repo"})
		} else {
			repo, err = options.AuthorizeRepository(ctx, actorID, request.GitHub.RepositoryID, request.GitHub.Owner, request.GitHub.Name)
		}
		if err != nil {
			status, code := githubAuthorizationStatus(err)
			reportGitHubProjectCreateError(w, r, "repository_authorization", status, code, err)
			sharedProjectError(w, status, code)
			return
		}
		if ciEnabled && options.AuthorizeRepositoryWithScopes != nil {
			if preflight, ok := repo.(interface {
				RequiresWorkflowMutation(context.Context, string, string, string) (bool, error)
			}); ok {
				required, preflightErr := preflight.RequiresWorkflowMutation(ctx, request.GitHub.Branch, request.GitHub.ExpectedBranchHead, request.GitHub.Folder)
				if preflightErr != nil {
					if errors.Is(githubauth4datatug.PublicError(preflightErr), facade4datatug.ErrGitHubProjectConflict) {
						reportGitHubProjectCreateError(w, r, "workflow_preflight", http.StatusConflict, "workflow_conflict", preflightErr)
						sharedProjectError(w, http.StatusConflict, "workflow_conflict")
						return
					}
					status, code := githubAuthorizationStatus(preflightErr)
					reportGitHubProjectCreateError(w, r, "workflow_preflight", status, code, preflightErr)
					sharedProjectError(w, status, code)
					return
				}
				if required {
					repo, err = options.AuthorizeRepositoryWithScopes(ctx, actorID, request.GitHub.RepositoryID, request.GitHub.Owner, request.GitHub.Name, []string{"repo", "workflow"})
					if err != nil {
						status, code := githubAuthorizationStatus(err)
						reportGitHubProjectCreateError(w, r, "workflow_authorization", status, code, err)
						sharedProjectError(w, status, code)
						return
					}
				}
			}
		}
		command := facade4datatug.GitHubProjectCreateCommand{
			ActorID: actorID, SpaceID: request.SpaceID, OperationID: request.OperationID, Title: request.Title,
			BillingIntent: request.BillingIntent,
			Source: models4datatug.GitHubCreateSource{
				Binding: models4datatug.GitHubProjectBinding{
					RepositoryID: request.GitHub.RepositoryID, Owner: request.GitHub.Owner, Name: request.GitHub.Name,
					Folder: request.GitHub.Folder, Branch: request.GitHub.Branch,
				},
				ExpectedHead: request.GitHub.ExpectedBranchHead, TemplateID: request.Template.ID, TemplateCommit: request.Template.Commit,
				CIEnabled: ciEnabled,
			},
		}

		if request.Source != nil {
			source := *request.Source
			command.Source.Project = &source
			command.Source.TemplateID, command.Source.TemplateCommit = "github-project", source.Commit
			command.ReadSource = func(readCtx context.Context) (map[string][]byte, error) {
				return options.readCloneSource(readCtx, actorID, source)
			}
		}
		response, err := options.service().CreateGitHubProject(ctx, command, repo)
		if err != nil {
			status, code := http.StatusServiceUnavailable, "github_unavailable"
			publicErr := facade4datatug.GitHubProjectCreatePublicError(err)
			switch {
			case errors.Is(publicErr, facade4datatug.ErrGitHubSourceTooLarge):
				status, code = http.StatusRequestEntityTooLarge, "source_too_large"
			case errors.Is(publicErr, facade4datatug.ErrGitHubProjectInvalid):
				status, code = http.StatusBadRequest, "invalid"
			case errors.Is(publicErr, facade4datatug.ErrSharedProjectUnauthorized):
				status, code = http.StatusForbidden, "unauthorized"
			case errors.Is(publicErr, facade4datatug.ErrGitHubProjectConflict), errors.Is(publicErr, facade4datatug.ErrSharedProjectConflict), errors.Is(publicErr, facade4datatug.ErrProtectedProjectQuota):
				status, code = http.StatusConflict, "conflict"
			case errors.Is(publicErr, facade4datatug.ErrGitHubOutcomeUncertain):
				status, code = http.StatusConflict, "outcome_uncertain"
			case errors.Is(publicErr, contract4paymentus.ErrCurrentSpaceServiceUnavailable):
				code = "service_evidence_unavailable"
			}
			reportGitHubProjectCreateError(w, r, "create", status, code, err)
			sharedProjectError(w, status, code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(response)
	}
}

func httpGetGitHubProjectCreateStatus(options GitHubProjectRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.service() == nil || options.AuthorizeStatusRepository == nil {
			sharedProjectError(w, http.StatusServiceUnavailable, "github_unavailable")
			return
		}
		operationID, owner, name := r.URL.Query().Get("operationID"), r.URL.Query().Get("owner"), r.URL.Query().Get("name")
		repositoryID, err := strconv.ParseInt(r.URL.Query().Get("repositoryID"), 10, 64)
		if operationID == "" || owner == "" || name == "" || err != nil || repositoryID <= 0 {
			sharedProjectError(w, http.StatusBadRequest, "invalid")
			return
		}
		ctx, err := verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
		if err != nil {
			return
		}
		if ctx == nil || ctx.User() == nil || ctx.User().GetUserID() == "" {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		uid := ctx.User().GetUserID()
		repo, err := options.AuthorizeStatusRepository(ctx, uid, repositoryID, owner, name)
		if err != nil {
			status, code := githubAuthorizationStatus(err)
			sharedProjectError(w, status, code)
			return
		}
		result, err := options.service().GetGitHubProjectCreateStatus(ctx, uid, operationID, repo)
		if err != nil {
			status, code := http.StatusServiceUnavailable, "github_unavailable"
			if errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
				status, code = http.StatusForbidden, "unauthorized"
			} else if errors.Is(err, facade4datatug.ErrGitHubProjectInvalid) {
				status, code = http.StatusNotFound, "not_found"
			}
			sharedProjectError(w, status, code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	}
}

func httpGetPendingGitHubProjectSetups(options GitHubProjectRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		service := options.service()
		if service == nil {
			sharedProjectError(w, http.StatusServiceUnavailable, "github_unavailable")
			return
		}
		ctx, err := verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
		if err != nil {
			return
		}
		if ctx == nil || ctx.User() == nil || ctx.User().GetUserID() == "" {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		result, err := service.ListPendingGitHubProjectSetups(ctx, ctx.User().GetUserID())
		if err != nil {
			if errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) || errors.Is(err, facade4datatug.ErrGitHubProjectInvalid) {
				sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			} else {
				sharedProjectError(w, http.StatusServiceUnavailable, "github_unavailable")
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	}
}
