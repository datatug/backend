package api4datatug

import (
	"context"
	"errors"
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

func httpGetProjectServerDiscoveryRefs(options SharedProjectQueryRouteOptions, github GitHubProjectRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-transform")
		isGitHub := r.URL.Query().Get("storage") == models4datatug.GithubStoreID
		keys := []string{"storage", "spaceID", "project"}
		if isGitHub {
			keys = []string{"storage", "project", "branch"}
		}
		query, err := strictActivityQuery(r, keys...)
		if err != nil || !singleQueryValue(query, "storage") || !singleQueryValue(query, "project") || query.Get("project") == "" {
			meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryInvalid)
			return
		}
		if isGitHub {
			if !singleQueryValue(query, "branch") || query.Get("branch") == "" {
				meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryInvalid)
				return
			}
		} else if query.Get("storage") != models4datatug.FirestoreStoreID || !singleQueryValue(query, "spaceID") || models4datatug.ValidateSharedProjectIdentifier(query.Get("spaceID")) != nil || models4datatug.ValidateSharedProjectIdentifier(query.Get("project")) != nil {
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
		var refs []datatug.ProjectObjectRef
		if isGitHub {
			// A missing lifecycle binding is not proof that all files are active.
			if github.Service == nil {
				githubReadError(w, facade4datatug.ErrSharedProjectUnavailable)
				return
			}
			snapshot, readErr := openAuthorizedGitHubSnapshot(ctx, github, actor, query.Get("project"), query.Get("branch"))
			if readErr != nil {
				githubReadError(w, readErr)
				return
			}
			refs, err = snapshot.ServerDiscoveryRefs(ctx)
		} else {
			reader, supported := options.Service.(interface {
				ReadProjectServerDiscoveryRefs(context.Context, string, string, string) ([]datatug.ProjectObjectRef, error)
			})
			if !supported {
				meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryUnavailable)
				return
			}
			refs, err = reader.ReadProjectServerDiscoveryRefs(ctx, actor, query.Get("spaceID"), query.Get("project"))
		}
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			if errors.Is(err, dto.ErrUnsupportedCapability) {
				sharedProjectError(w, http.StatusNotImplemented, "server_discovery_scope_unsupported")
			} else if isGitHub {
				githubReadError(w, err)
			} else {
				meaningHTTPError(w, err)
			}
			return
		}
		writeGitHubJSON(w, http.StatusOK, refs)
	}
}
