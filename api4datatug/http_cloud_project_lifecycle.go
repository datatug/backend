package api4datatug

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/strongo/validation"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
)

// CloudProjectLifecycleRequest names the DataTug project a lifecycle call acts
// on. The store travels as `?store=firestore`, as for create_project. A
// request with a spaceID acts on the Space-backed project
// spaces/{spaceID}/ext/datatug/projects/{project}; without one, on the
// personal project ext/datatug/projects/{project}.
type CloudProjectLifecycleRequest struct {
	StoreID string `json:"-"`
	SpaceID string `json:"spaceID,omitempty"`
	Project string `json:"project"`
	Branch  string `json:"branch,omitempty"`
	// Archived is required by archive_project (true archives, false restores), so
	// a body that omits it can never silently restore a project.
	Archived *bool `json:"archived,omitempty"`
	// ConfirmTitle must equal the project title for a Space project's delete.
	ConfirmTitle string `json:"confirmTitle,omitempty"`
}

// Validate validates the request.
func (v CloudProjectLifecycleRequest) Validate() error {
	if v.StoreID == models4datatug.GithubStoreID {
		if _, _, _, ok := parseGitHubProjectKey(v.Project); !ok || v.SpaceID != "" || len(v.Branch) > 256 || strings.TrimSpace(v.Branch) != v.Branch || strings.ContainsAny(v.Branch, "\x00\r\n") {
			return validation.NewErrBadRequestFieldValue("project", "invalid GitHub project scope")
		}
		return nil
	}
	if v.StoreID != models4datatug.FirestoreStoreID {
		return validation.NewErrBadRequestFieldValue("store",
			fmt.Sprintf("only the %s store is served by this API", models4datatug.FirestoreStoreID))
	}
	if v.Branch != "" {
		return validation.NewErrBadRequestFieldValue("branch", "Cloud projects have no branch")
	}
	if models4datatug.ValidateSharedProjectIdentifier(v.Project) != nil {
		return validation.NewErrBadRequestFieldValue("project", "invalid project id")
	}
	if v.SpaceID != "" && models4datatug.ValidateSharedProjectIdentifier(v.SpaceID) != nil {
		return validation.NewErrBadRequestFieldValue("spaceID", "invalid space id")
	}
	return nil
}

// CloudProjectLifecycleRouteService serves the Space path of archive_project
// and delete_project (first-cloud-project-endpoints REQ
// space-project-delete-archive). *facade4datatug.SharedProjectService
// implements it.
type CloudProjectLifecycleRouteService interface {
	SetCloudProjectArchived(context.Context, string, facade4datatug.CloudProjectArchiveCommand) error
	DeleteCloudProject(facade.ContextWithUser, facade4datatug.CloudProjectDeleteCommand) (facade4datatug.CloudProjectDeleteResult, error)
}

var _ CloudProjectLifecycleRouteService = (*facade4datatug.SharedProjectService)(nil)

// CloudProjectLifecycleRouteOptions bind the Space path of the lifecycle
// routes. Unbound, a request with a spaceID answers 503. Personal project
// deletion remains unavailable until its retained-reference inventory is verified.
type CloudProjectLifecycleRouteOptions struct {
	Service CloudProjectLifecycleRouteService
}

var errArchivedRequired = errors.New("archived is required")

// httpPostDeleteProject deletes a DataTug cloud project.
//
// Request:  POST /v0/datatug/projects/delete_project?store=firestore
//
//	Authorization: Bearer <firebase-id-token>   (auth REQUIRED)
//	Body: {"project":"<projectID>"}   (personal project)
//	Body: {"spaceID":"<spaceID>","project":"<projectID>","confirmTitle":"<title>"}   (Space project)
//
// Personal response: 503 {"error":{"code":"references_incomplete"}}. Immediate
// child collections do not prove the absence of retained history or favorites.
// This path must remain unavailable until a verified inventory is bound.
//
// Space response: 200 {"spaceDeleted":bool,"spaceKept":bool,"purgePending":bool,"invitesRevokePending":bool,"membersRemovePending":bool,"spaceDeletePending":bool};
// 400 confirm_title_mismatch; 404 not_found for a missing project or a
// non-member; 403 not_owner for a member who is not the owner; 503
// unavailable when the host has not bound the Space path. Calling it again
// after a delete resumes any pending step; the server also resumes it.
func httpPostDeleteProject(options CloudProjectLifecycleRouteOptions) http.HandlerFunc {
	return cloudProjectLifecycleHandler(options, nil, func(w http.ResponseWriter, service CloudProjectLifecycleRouteService, ctx facade.ContextWithUser, request CloudProjectLifecycleRequest) error {
		result, err := service.DeleteCloudProject(ctx, facade4datatug.CloudProjectDeleteCommand{SpaceID: request.SpaceID, ProjectID: request.Project, ConfirmTitle: request.ConfirmTitle})
		if err == nil {
			writeGitHubJSON(w, http.StatusOK, result)
		}
		return err
	})
}

// httpPostArchiveProject archives, or with "archived":false restores, a
// DataTug cloud project, or a GitHub project in the caller's existing index.
// GitHub archive never changes the repository or other members' indexes.
//
// Request:  POST /v0/datatug/projects/archive_project?store=firestore
//
//	Authorization: Bearer <firebase-id-token>   (auth REQUIRED)
//	Body: {"project":"<projectID>","archived":true}   (personal project)
//	Body: {"spaceID":"<spaceID>","project":"<projectID>","archived":true}   (Space project)
//
// GitHub: POST .../archive_project?store=github.com
// Body: {"project":"repo@owner@folder","branch":"main","archived":true}
// The branch must match the caller's existing registered brief.
//
// Response: 204 No Content; 400 archived_required; 404 {"error":{"code":"not_found"}};
// on the Space path also 403 not_owner for a member who is not the owner.
func httpPostArchiveProject(options CloudProjectLifecycleRouteOptions) http.HandlerFunc {
	return cloudProjectLifecycleHandler(options, func(f facade4datatug.Facade, ctx facade.ContextWithUser, request CloudProjectLifecycleRequest) error {
		if request.Archived == nil {
			return errArchivedRequired
		}
		if request.StoreID == models4datatug.GithubStoreID {
			return f.SetGitHubProjectArchived(ctx, ctx.User().GetUserID(), request.Project, request.Branch, *request.Archived)
		}
		return f.SetProjectArchived(ctx, ctx.User().GetUserID(), request.Project, *request.Archived)
	}, func(w http.ResponseWriter, service CloudProjectLifecycleRouteService, ctx facade.ContextWithUser, request CloudProjectLifecycleRequest) error {
		if request.Archived == nil {
			return errArchivedRequired
		}
		err := service.SetCloudProjectArchived(ctx, ctx.User().GetUserID(), facade4datatug.CloudProjectArchiveCommand{SpaceID: request.SpaceID, ProjectID: request.Project, Archived: *request.Archived})
		if err == nil {
			w.WriteHeader(http.StatusNoContent)
		}
		return err
	})
}

func cloudProjectLifecycleHandler(
	options CloudProjectLifecycleRouteOptions,
	personal func(facade4datatug.Facade, facade.ContextWithUser, CloudProjectLifecycleRequest) error,
	space func(http.ResponseWriter, CloudProjectLifecycleRouteService, facade.ContextWithUser, CloudProjectLifecycleRequest) error,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var request CloudProjectLifecycleRequest
		request.StoreID = r.URL.Query().Get("store")
		ctx, err := verifyAuthenticatedRequestAndDecodeBody(w, r, verify.DefaultJsonWithAuthRequired, &request)
		if err != nil {
			return
		}
		if request.SpaceID != "" {
			if options.Service == nil {
				sharedProjectError(w, http.StatusServiceUnavailable, "unavailable")
				return
			}
			writeCloudProjectLifecycleError(ctx, w, r, space(w, options.Service, ctx, request))
			return
		}
		if personal == nil {
			sharedProjectError(w, http.StatusServiceUnavailable, "references_incomplete")
			return
		}
		db, err := facade.GetSneatDB(ctx)
		if err != nil {
			apicore.ReturnError(ctx, w, r, fmt.Errorf("failed to get a database: %w", err))
			return
		}
		err = personal(facade4datatug.NewFacade(db, nil), ctx, request)
		if err == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeCloudProjectLifecycleError(ctx, w, r, err)
	}
}

func writeCloudProjectLifecycleError(ctx context.Context, w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case err == nil:
	case errors.Is(err, facade4datatug.ErrProjectNotFound):
		sharedProjectError(w, http.StatusNotFound, "not_found")
	case errors.Is(err, facade4datatug.ErrCloudProjectNotOwner):
		sharedProjectError(w, http.StatusForbidden, "not_owner")
	case errors.Is(err, facade4datatug.ErrCloudProjectConfirmTitleMismatch):
		sharedProjectError(w, http.StatusBadRequest, "confirm_title_mismatch")
	case errors.Is(err, facade4datatug.ErrProjectNotEmpty):
		sharedProjectError(w, http.StatusConflict, "project_not_empty")
	case errors.Is(err, errArchivedRequired):
		sharedProjectError(w, http.StatusBadRequest, "archived_required")
	case errors.Is(err, facade4datatug.ErrSharedProjectInvalid):
		sharedProjectError(w, http.StatusBadRequest, "invalid")
	case errors.Is(err, facade4datatug.ErrSharedProjectConflict):
		sharedProjectError(w, http.StatusConflict, "conflict")
	case errors.Is(err, facade4datatug.ErrSharedProjectUnavailable):
		sharedProjectError(w, http.StatusServiceUnavailable, "unavailable")
	default:
		apicore.ReturnError(ctx, w, r, err)
	}
}
