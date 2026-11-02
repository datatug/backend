package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

// Binding this optional port requires a provider that has proved complete
// retained usage and shared admission for every reference-bearing writer.
// Ordinary CRUD/Meanings services are not substitutes; unbound hosts fail closed.
type ProjectLifecycleRouteOptions struct{ Service datatug.ProjectLifecycleStore }

type projectLifecycleScopeRequest struct {
	Storage     string `json:"storage"`
	SpaceID     string `json:"spaceID,omitempty"`
	Project     string `json:"project"`
	Branch      string `json:"branch,omitempty"`
	ProjectAPI  string `json:"projectApi,omitempty"`
	Environment string `json:"environment,omitempty"`
}
type projectLifecycleWriteRequest struct {
	projectLifecycleScopeRequest
	datatug.ProjectLifecycleWrite
}

func (r projectLifecycleScopeRequest) scope(actor string) (datatug.ProjectLifecycleScope, error) {
	scope := datatug.ProjectLifecycleScope{ActorID: actor, Storage: r.Storage, SpaceID: r.SpaceID, Project: r.Project, Branch: r.Branch, Environment: r.Environment}
	if len(r.Environment) > 128 || strings.TrimSpace(r.Environment) != r.Environment || strings.ContainsAny(r.Environment, "/\\\x00\r\n") || r.Environment == "." || r.Environment == ".." {
		return scope, datatug.ErrProjectLifecycleInvalid
	}
	switch r.Storage {
	case models4datatug.FirestoreStoreID:
		if models4datatug.ValidateSharedProjectIdentifier(r.SpaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(r.Project) != nil || r.Branch != "" || r.ProjectAPI != "" {
			return scope, datatug.ErrProjectLifecycleInvalid
		}
	case models4datatug.GithubStoreID:
		_, _, _, valid := parseGitHubProjectKey(r.Project)
		if !valid || r.SpaceID != "" || r.Branch == "" || len(r.Branch) > 256 || strings.TrimSpace(r.Branch) != r.Branch || strings.ContainsAny(r.Branch, "\x00\r\n") || (r.ProjectAPI != "" && r.ProjectAPI != "cloud") {
			return scope, datatug.ErrProjectLifecycleInvalid
		}
	default:
		return scope, datatug.ErrProjectLifecycleInvalid
	}
	return scope, nil
}
func lifecycleQueryScope(r *http.Request, extra ...string) (projectLifecycleScopeRequest, error) {
	var out projectLifecycleScopeRequest
	allowed := map[string]bool{"storage": true, "spaceID": true, "project": true, "branch": true, "projectApi": true, "environment": true}
	for _, key := range extra {
		allowed[key] = true
	}
	q := r.URL.Query()
	for key, values := range q {
		if !allowed[key] || len(values) != 1 {
			return out, datatug.ErrProjectLifecycleInvalid
		}
	}
	out = projectLifecycleScopeRequest{Storage: q.Get("storage"), SpaceID: q.Get("spaceID"), Project: q.Get("project"), Branch: q.Get("branch"), ProjectAPI: q.Get("projectApi")}
	out.Environment = q.Get("environment")
	return out, nil
}
func projectLifecycleHTTPError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, dto.ErrUnsupportedCapability):
		sharedProjectError(w, http.StatusNotImplemented, "project_visibility_scope_unsupported")
	case errors.Is(err, datatug.ErrProjectUsageIncomplete):
		sharedProjectError(w, http.StatusServiceUnavailable, "references_incomplete")
	case errors.Is(err, datatug.ErrProjectObjectReferenced):
		sharedProjectError(w, http.StatusConflict, "item_referenced")
	case errors.Is(err, datatug.ErrProjectLifecycleConflict):
		sharedProjectError(w, http.StatusConflict, "lifecycle_conflict")
	case errors.Is(err, datatug.ErrProjectLifecycleInvalid):
		sharedProjectError(w, http.StatusBadRequest, "invalid_request")
	case errors.Is(err, facade4datatug.ErrSharedProjectQueryUnavailable):
		sharedProjectError(w, http.StatusServiceUnavailable, "lifecycle_unavailable")
	default:
		writeSharedProjectQueryError(w, err)
	}
}
func lifecycleActor(w http.ResponseWriter, r *http.Request, options verify.RequestOptions) (context.Context, string, bool) {
	ctx, ok := assetVerifiedActor(w, r, options)
	if !ok {
		return nil, "", false
	}
	actor, err := verifiedFirebaseUID(ctx)
	if err != nil {
		sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
		return nil, "", false
	}
	return ctx, actor, true
}
func writeProjectLifecycleJSON(w http.ResponseWriter, result any) {
	body, err := json.Marshal(result)
	if err != nil || len(body) > 4<<20 {
		projectLifecycleHTTPError(w, datatug.ErrProjectUsageIncomplete)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(body, '\n'))
}
func httpGetProjectLifecycle(options ProjectLifecycleRouteOptions, catalog bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-transform")
		if options.Service == nil {
			projectLifecycleHTTPError(w, datatug.ErrProjectUsageIncomplete)
			return
		}
		ctx, actor, ok := lifecycleActor(w, r, verify.NoContentAuthRequired)
		if !ok {
			return
		}
		extra := []string{"kind", "id", "environment"}
		if catalog {
			extra = []string{"archived"}
		}
		selection, err := lifecycleQueryScope(r, extra...)
		if err != nil {
			projectLifecycleHTTPError(w, err)
			return
		}
		scope, err := selection.scope(actor)
		if err != nil {
			projectLifecycleHTTPError(w, err)
			return
		}
		if catalog {
			archived := r.URL.Query().Get("archived")
			if archived != "" && archived != "true" && archived != "false" {
				projectLifecycleHTTPError(w, datatug.ErrProjectLifecycleInvalid)
				return
			}
			out, err := options.Service.ListProjectLifecycle(ctx, scope, archived == "true")
			if err != nil {
				projectLifecycleHTTPError(w, err)
				return
			}
			writeProjectLifecycleJSON(w, out)
			return
		}
		object := datatug.ProjectObjectRef{Kind: r.URL.Query().Get("kind"), ID: r.URL.Query().Get("id")}
		if err = object.Validate(); err != nil {
			projectLifecycleHTTPError(w, err)
			return
		}
		out, err := options.Service.ReviewProjectLifecycle(ctx, scope, object)
		if err != nil {
			projectLifecycleHTTPError(w, err)
			return
		}
		if out.Target.Ref != object || out.Revision == "" || len(out.Revision) > 512 || len(out.Incoming) > 10000 {
			projectLifecycleHTTPError(w, datatug.ErrProjectUsageIncomplete)
			return
		}
		if !out.Complete {
			out.CanDelete = false
			if !out.ArchiveSupported {
				out.CanArchive, out.CanRestore = false, false
			}
		}
		writeProjectLifecycleJSON(w, out)
	}
}
func httpPostProjectLifecycle(options ProjectLifecycleRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store, no-transform")
		if options.Service == nil {
			projectLifecycleHTTPError(w, datatug.ErrProjectUsageIncomplete)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" || r.URL.RawQuery != "" {
			projectLifecycleHTTPError(w, datatug.ErrProjectLifecycleInvalid)
			return
		}
		ctx, actor, ok := lifecycleActor(w, r, verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(32<<10)))
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
		body, err := io.ReadAll(r.Body)
		var request projectLifecycleWriteRequest
		if err != nil || validateUniqueJSONMembers(body) != nil || strictMeaningBody(body, &request) != nil || request.Validate() != nil {
			projectLifecycleHTTPError(w, datatug.ErrProjectLifecycleInvalid)
			return
		}
		scope, err := request.scope(actor)
		if err != nil {
			projectLifecycleHTTPError(w, err)
			return
		}
		out, err := options.Service.ChangeProjectLifecycle(ctx, scope, request.ProjectLifecycleWrite)
		if err != nil {
			projectLifecycleHTTPError(w, err)
			return
		}
		if out.OperationID != request.OperationID || out.Change != request.Change || out.Revision == "" || len(out.Revision) > 512 {
			sharedProjectError(w, http.StatusConflict, "outcome_uncertain")
			return
		}
		writeProjectLifecycleJSON(w, out)
	}
}
