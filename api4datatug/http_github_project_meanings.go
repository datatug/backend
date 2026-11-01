package api4datatug

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

func httpGetGitHubProjectMeanings(options GitHubProjectRouteOptions) http.HandlerFunc {
	return httpGetGitHubMeaningProjection(options, false)
}

func httpGetGitHubMeaningProjection(options GitHubProjectRouteOptions, discovery bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-transform")
		if options.provider() == nil || options.service() == nil {
			githubReadError(w, facade4datatug.ErrSharedProjectUnavailable)
			return
		}
		if discovery && options.Service == nil {
			githubReadError(w, facade4datatug.ErrSharedProjectUnavailable)
			return
		}
		values, err := strictActivityQuery(r, "storage", "project", "branch")
		if err != nil || !singleQueryValue(values, "storage") || values.Get("storage") != models4datatug.GithubStoreID || !singleQueryValue(values, "project") || !singleQueryValue(values, "branch") || values.Get("branch") == "" {
			meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryInvalid)
			return
		}
		ctx, ok := assetVerifiedActor(w, r, verify.NoContentAuthRequired)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		repo, owner, folder, valid := parseGitHubProjectKey(values.Get("project"))
		if !valid {
			meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryInvalid)
			return
		}
		selected, client, access, err := authorizeRegisteredGitHubProject(ctx, options, actor, repo, owner, folder)
		if err != nil {
			githubReadError(w, err)
			return
		}
		snapshot, err := githubstore4datatug.OpenProjectSnapshot(ctx, client, folder, values.Get("branch"))
		if err != nil {
			githubReadError(w, err)
			return
		}
		summary, err := snapshot.ProjectSummary(ctx)
		if err != nil || !meaningManifestIdentity(summary, access.SharedProjectID) {
			githubReadError(w, githubstore4datatug.ErrInvalidProjectSnapshot)
			return
		}
		writable := false
		if _, err := options.service().AuthorizeGitHubProjectWrite(ctx, actor, selected.ID, owner, repo, folder); err == nil {
			repository, err := options.queryRepository(ctx, actor, selected.ID, owner, repo)
			if err == nil {
				_, supported := repository.(facade4datatug.GitHubMeaningRepository)
				scope := repository.Scope()
				writable = supported && scope.ActorID == actor && scope.RepositoryID == selected.ID && scope.Permission == "write"
			}
		}
		_, catalog, err := snapshot.ProjectMeanings(ctx, values.Get("project"), writable)
		if err != nil {
			githubReadError(w, err)
			return
		}
		if discovery {
			archived, archiveErr := options.Service.ReadGitHubArchivedItems(ctx, actor, access, values.Get("project"), values.Get("branch"))
			if archiveErr != nil {
				githubReadError(w, archiveErr)
				return
			}
			catalog = facade4datatug.ProjectMeaningDiscoveryProjection(catalog, archived)
		}
		if err := ctx.Err(); err != nil {
			githubReadError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, catalog)
	}
}
func postGitHubProjectMeanings(w http.ResponseWriter, r *http.Request, options GitHubProjectRouteOptions, actor string, request sharedProjectMeaningWrite) {
	if options.provider() == nil || options.service() == nil {
		githubReadError(w, facade4datatug.ErrSharedProjectUnavailable)
		return
	}
	repo, owner, folder, valid := parseGitHubProjectKey(request.Project)
	if !valid || request.Branch == "" || request.SpaceID != "" {
		meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryInvalid)
		return
	}
	selected, err := options.provider().ResolveRepositoryByName(r.Context(), actor, owner, repo)
	if err != nil {
		githubReadError(w, err)
		return
	}
	authorized, err := options.queryRepository(r.Context(), actor, selected.ID, owner, repo)
	if err != nil {
		githubReadError(w, err)
		return
	}
	repository, ok := authorized.(facade4datatug.GitHubMeaningRepository)
	if !ok {
		githubReadError(w, facade4datatug.ErrSharedProjectUnavailable)
		return
	}
	result, err := facade4datatug.ChangeGitHubProjectMeanings(r.Context(), options.service(), actor, selected.ID, owner, repo, folder, request.Branch, request.ProjectMeaningWrite, repository)
	if err != nil {
		meaningGitHubWriteError(w, err)
		return
	}
	writeGitHubJSON(w, http.StatusOK, result)
}

func meaningManifestIdentity(body []byte, wanted string) bool {
	var value struct {
		ID string `json:"id"`
	}
	return json.Unmarshal(body, &value) == nil && value.ID == wanted
}
func meaningGitHubWriteError(w http.ResponseWriter, err error) {
	if errors.Is(err, datatug.ErrMeaningConflict) || errors.Is(err, datatug.ErrMeaningOperationConflict) || errors.Is(err, datatug.ErrMeaningReferenced) || errors.Is(err, datatug.ErrMeaningIncomplete) || errors.Is(err, datatug.ErrMeaningReadOnly) {
		meaningHTTPError(w, err)
		return
	}
	if errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryInvalid)
		return
	}
	githubReadError(w, err)
}
