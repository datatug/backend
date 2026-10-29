package api4datatug

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/strongo/validation"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
)

// CloudProjectLifecycleRequest names the personal cloud project a lifecycle call acts
// on. The store travels as `?store=firestore`, as for create_project.
type CloudProjectLifecycleRequest struct {
	StoreID string `json:"-"`
	Project string `json:"project"`
	// Archived is required by archive_project (true archives, false restores), so
	// a body that omits it can never silently restore a project.
	Archived *bool `json:"archived,omitempty"`
}

// Validate validates the request.
func (v CloudProjectLifecycleRequest) Validate() error {
	if v.StoreID != models4datatug.FirestoreStoreID {
		return validation.NewErrBadRequestFieldValue("store",
			fmt.Sprintf("only the %s store is served by this API", models4datatug.FirestoreStoreID))
	}
	if models4datatug.ValidateSharedProjectIdentifier(v.Project) != nil {
		return validation.NewErrBadRequestFieldValue("project", "invalid project id")
	}
	return nil
}

var errArchivedRequired = errors.New("archived is required")

// httpPostDeleteProject deletes an empty personal DataTug cloud project.
//
// Request:  POST /v0/datatug/projects/delete_project?store=firestore
//
//	Authorization: Bearer <firebase-id-token>   (auth REQUIRED)
//	Body: {"project":"<projectID>"}
//
// Response: 204 No Content; 404 {"error":{"code":"not_found"}} for a project the
// caller is not a member of; 409 {"error":{"code":"project_not_empty"}} when the
// project holds queries or environments (archive it instead).
func httpPostDeleteProject() http.HandlerFunc {
	return cloudProjectLifecycleHandler(func(f facade4datatug.Facade, ctx facade.ContextWithUser, request CloudProjectLifecycleRequest) error {
		return f.DeleteEmptyProject(ctx, ctx.User().GetUserID(), request.Project)
	})
}

// httpPostArchiveProject archives, or with "archived":false restores, a personal
// DataTug cloud project.
//
// Request:  POST /v0/datatug/projects/archive_project?store=firestore
//
//	Authorization: Bearer <firebase-id-token>   (auth REQUIRED)
//	Body: {"project":"<projectID>","archived":true}
//
// Response: 204 No Content; 404 {"error":{"code":"not_found"}}.
func httpPostArchiveProject() http.HandlerFunc {
	return cloudProjectLifecycleHandler(func(f facade4datatug.Facade, ctx facade.ContextWithUser, request CloudProjectLifecycleRequest) error {
		if request.Archived == nil {
			return errArchivedRequired
		}
		return f.SetProjectArchived(ctx, ctx.User().GetUserID(), request.Project, *request.Archived)
	})
}

func cloudProjectLifecycleHandler(
	command func(facade4datatug.Facade, facade.ContextWithUser, CloudProjectLifecycleRequest) error,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var request CloudProjectLifecycleRequest
		request.StoreID = r.URL.Query().Get("store")
		ctx, err := verifyAuthenticatedRequestAndDecodeBody(w, r, verify.DefaultJsonWithAuthRequired, &request)
		if err != nil {
			return
		}
		db, err := facade.GetSneatDB(ctx)
		if err != nil {
			apicore.ReturnError(ctx, w, r, fmt.Errorf("failed to get a database: %w", err))
			return
		}
		err = command(facade4datatug.NewFacade(db, nil), ctx, request)
		switch {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, facade4datatug.ErrProjectNotFound):
			sharedProjectError(w, http.StatusNotFound, "not_found")
		case errors.Is(err, facade4datatug.ErrProjectNotEmpty):
			sharedProjectError(w, http.StatusConflict, "project_not_empty")
		case errors.Is(err, errArchivedRequired):
			sharedProjectError(w, http.StatusBadRequest, "archived_required")
		default:
			apicore.ReturnError(ctx, w, r, err)
		}
	}
}
