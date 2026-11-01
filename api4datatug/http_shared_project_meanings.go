package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

type SharedProjectMeaningRouteOptions struct {
	Service SharedProjectMeaningRouteService
}
type SharedProjectMeaningRouteService interface {
	ReadProjectMeanings(context.Context, string, string, string) (datatug.ProjectMeaningsCatalog, error)
	ChangeProjectMeanings(context.Context, string, string, string, datatug.ProjectMeaningWrite) (datatug.ProjectMeaningAck, error)
}
type sharedProjectMeaningWrite struct {
	Storage string `json:"storage"`
	SpaceID string `json:"spaceID"`
	Project string `json:"project"`
	Branch  string `json:"branch,omitempty"`
	datatug.ProjectMeaningWrite
}

func meaningHTTPError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, datatug.ErrProjectUsageIncomplete), errors.Is(err, datatug.ErrProjectObjectReferenced):
		projectLifecycleHTTPError(w, err)
	case errors.Is(err, datatug.ErrMeaningConflict), errors.Is(err, datatug.ErrMeaningOperationConflict):
		sharedProjectError(w, http.StatusConflict, "meaning_conflict")
	case errors.Is(err, datatug.ErrMeaningReferenced):
		sharedProjectError(w, http.StatusConflict, "meaning_referenced")
	case errors.Is(err, datatug.ErrMeaningIncomplete):
		sharedProjectError(w, http.StatusServiceUnavailable, "meaning_references_incomplete")
	case errors.Is(err, datatug.ErrMeaningReadOnly):
		sharedProjectError(w, http.StatusForbidden, "meaning_read_only")
	default:
		writeSharedProjectQueryError(w, err)
	}
}
func httpGetProjectMeanings(options SharedProjectMeaningRouteOptions, github ...GitHubProjectRouteOptions) http.HandlerFunc {
	return httpGetProjectMeaningProjection(options, false, github...)
}

func httpGetProjectMeaningDiscovery(options SharedProjectMeaningRouteOptions, github ...GitHubProjectRouteOptions) http.HandlerFunc {
	return httpGetProjectMeaningProjection(options, true, github...)
}

func httpGetProjectMeaningProjection(options SharedProjectMeaningRouteOptions, discovery bool, github ...GitHubProjectRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-transform")
		if r.URL.Query().Get("storage") == models4datatug.GithubStoreID && len(github) > 0 {
			httpGetGitHubMeaningProjection(github[0], discovery)(w, r)
			return
		}
		if options.Service == nil {
			meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryUnavailable)
			return
		}
		scope, err := sharedProjectQueryScope(r, "storage", "spaceID", "project")
		if err != nil {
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
		var result datatug.ProjectMeaningsCatalog
		if discovery {
			reader, supported := options.Service.(interface {
				ReadProjectMeaningDiscovery(context.Context, string, string, string) (datatug.ProjectMeaningsCatalog, error)
			})
			if !supported {
				meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryUnavailable)
				return
			}
			result, err = reader.ReadProjectMeaningDiscovery(ctx, actor, scope.Get("spaceID"), scope.Get("project"))
		} else {
			result, err = options.Service.ReadProjectMeanings(ctx, actor, scope.Get("spaceID"), scope.Get("project"))
		}
		if err != nil {
			meaningHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}
func httpPostProjectMeanings(options SharedProjectMeaningRouteOptions, github ...GitHubProjectRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-transform")
		if options.Service == nil && (len(github) == 0 || github[0].provider() == nil || github[0].service() == nil) {
			meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryUnavailable)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" || len(r.URL.Query()) != 0 {
			meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryInvalid)
			return
		}
		ctx, ok := assetVerifiedActor(w, r, verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(32<<10)))
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
		body, err := io.ReadAll(r.Body)
		if err != nil || validateUniqueJSONMembers(body) != nil {
			meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryInvalid)
			return
		}
		var request sharedProjectMeaningWrite
		if strictMeaningBody(body, &request) != nil || (request.Storage != models4datatug.FirestoreStoreID && request.Storage != models4datatug.GithubStoreID) {
			meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryInvalid)
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if request.Storage == models4datatug.GithubStoreID && len(github) > 0 {
			postGitHubProjectMeanings(w, r.WithContext(ctx), github[0], actor, request)
			return
		}
		if options.Service == nil {
			meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryUnavailable)
			return
		}
		if request.Storage != models4datatug.FirestoreStoreID || request.Branch != "" || models4datatug.ValidateSharedProjectIdentifier(request.SpaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(request.Project) != nil {
			meaningHTTPError(w, facade4datatug.ErrSharedProjectQueryInvalid)
			return
		}
		result, err := options.Service.ChangeProjectMeanings(ctx, actor, request.SpaceID, request.Project, request.ProjectMeaningWrite)
		if err != nil {
			meaningHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func strictMeaningBody(body []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	return ensureJSONEnd(decoder)
}
