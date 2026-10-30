// Copyright 2026 Sneat.co
package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/extension"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/strongo/validation"
)

// CloudProjectSharingRouteService serves first-cloud-project-endpoints REQ
// share-and-join. *facade4datatug.SharedProjectService implements it once the
// host calls EnableCloudProjectSharing.
type CloudProjectSharingRouteService interface {
	CreateCloudProjectInvite(facade.ContextWithUser, facade4datatug.CloudProjectInviteCommand) (facade4datatug.CloudProjectInviteResult, error)
	CloudProjectJoinEligibility(context.Context, string, facade4datatug.CloudProjectJoinCommand) (facade4datatug.CloudProjectJoinEligibility, error)
	JoinCloudProject(facade.ContextWithUser, facade4datatug.CloudProjectJoinCommand) (facade4datatug.CloudProjectJoinResult, error)
	ReadCloudProjectAccess(context.Context, string, string, string) (facade4datatug.CloudProjectAccess, error)
}

// CloudProjectSharingRouteOptions binds the share-and-join routes. An unbound
// service answers 503 before authentication.
type CloudProjectSharingRouteOptions struct {
	Service CloudProjectSharingRouteService
}

func registerCloudProjectSharingRoutes(handle extension.HTTPHandleFunc, options CloudProjectSharingRouteOptions) {
	handle(http.MethodPost, "/v0/datatug/projects/create_invite", httpPostCreateCloudProjectInvite(options))
	// POST only: the pin travels in the body, never in a logged query string.
	handle(http.MethodPost, "/v0/datatug/projects/join_eligibility", httpPostCloudProjectJoinEligibility(options))
	handle(http.MethodPost, "/v0/datatug/projects/join_project", httpPostJoinCloudProject(options))
	handle(http.MethodGet, "/v0/datatug/projects/project_access", httpGetCloudProjectAccess(options))
}

// CreateCloudProjectInviteRequest is the create_invite body.
type CreateCloudProjectInviteRequest struct {
	Storage     string `json:"storage"`
	SpaceID     string `json:"spaceID"`
	Project     string `json:"project"`
	OperationID string `json:"operationId"`
	Role        string `json:"role,omitempty"`
	Channel     string `json:"channel,omitempty"`
	Email       string `json:"email,omitempty"`
}

func (r *CreateCloudProjectInviteRequest) Validate() error {
	if r.Storage != models4datatug.FirestoreStoreID {
		return validation.NewErrBadRequestFieldValue("storage", "must be firestore")
	}
	for _, field := range []struct{ name, value string }{{"spaceID", r.SpaceID}, {"project", r.Project}, {"operationId", r.OperationID}} {
		if err := models4datatug.ValidateSharedProjectIdentifier(field.value); err != nil {
			return validation.NewErrBadRequestFieldValue(field.name, err.Error())
		}
	}
	return nil
}

// JoinCloudProjectRequest is the join_project body.
type JoinCloudProjectRequest struct {
	Storage  string `json:"storage"`
	SpaceID  string `json:"spaceID"`
	Project  string `json:"project"`
	InviteID string `json:"inviteID"`
	Pin      string `json:"pin"`
}

func (r *JoinCloudProjectRequest) Validate() error { return r.validate(true) }

// CloudProjectJoinEligibilityRequest is the join_eligibility body, the same
// as join_project's. Without a valid pin the response carries no title.
type CloudProjectJoinEligibilityRequest struct {
	JoinCloudProjectRequest
}

func (r *CloudProjectJoinEligibilityRequest) Validate() error { return r.validate(false) }

func (r *JoinCloudProjectRequest) validate(requirePin bool) error {
	if r.Storage != models4datatug.FirestoreStoreID {
		return validation.NewErrBadRequestFieldValue("storage", "must be firestore")
	}
	for _, field := range []struct{ name, value string }{{"spaceID", r.SpaceID}, {"project", r.Project}, {"inviteID", r.InviteID}} {
		if err := models4datatug.ValidateSharedProjectIdentifier(field.value); err != nil {
			return validation.NewErrBadRequestFieldValue(field.name, err.Error())
		}
	}
	if requirePin && r.Pin == "" {
		return validation.NewErrRecordIsMissingRequiredField("pin")
	}
	return nil
}

func httpPostCreateCloudProjectInvite(options CloudProjectSharingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			sharedProjectError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		var request CreateCloudProjectInviteRequest
		ctx, err := verifyAuthenticatedRequestAndDecodeBody(w, r, verify.DefaultJsonWithAuthRequired, &request)
		if err != nil {
			return
		}
		if _, err := verifiedFirebaseUID(ctx); err != nil {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		result, err := options.Service.CreateCloudProjectInvite(ctx, facade4datatug.CloudProjectInviteCommand{
			SpaceID: request.SpaceID, ProjectID: request.Project, OperationID: request.OperationID,
			Role: request.Role, Channel: request.Channel, Email: request.Email,
		})
		if err != nil {
			cloudProjectSharingError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusCreated, result)
	}
}

func httpPostCloudProjectJoinEligibility(options CloudProjectSharingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			sharedProjectError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		var request CloudProjectJoinEligibilityRequest
		ctx, err := verifyAuthenticatedRequestAndDecodeBody(w, r, verify.DefaultJsonWithAuthRequired, &request)
		if err != nil {
			return
		}
		actorID, err := verifiedFirebaseUID(ctx)
		if err != nil {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		result, err := options.Service.CloudProjectJoinEligibility(ctx, actorID, facade4datatug.CloudProjectJoinCommand{SpaceID: request.SpaceID, ProjectID: request.Project, InviteID: request.InviteID, Pin: request.Pin})
		if err != nil {
			cloudProjectSharingError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func httpPostJoinCloudProject(options CloudProjectSharingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			sharedProjectError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		var request JoinCloudProjectRequest
		ctx, err := verifyAuthenticatedRequestAndDecodeBody(w, r, verify.DefaultJsonWithAuthRequired, &request)
		if err != nil {
			return
		}
		if _, err := verifiedFirebaseUID(ctx); err != nil {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		result, err := options.Service.JoinCloudProject(ctx, facade4datatug.CloudProjectJoinCommand{SpaceID: request.SpaceID, ProjectID: request.Project, InviteID: request.InviteID, Pin: request.Pin})
		if err != nil {
			cloudProjectSharingError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func httpGetCloudProjectAccess(options CloudProjectSharingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			sharedProjectError(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		query := r.URL.Query()
		spaceID, projectID := query.Get("spaceID"), query.Get("project")
		if code := cloudProjectLocatorError(query.Get("storage"), spaceID, projectID); code != "" {
			sharedProjectError(w, http.StatusBadRequest, code)
			return
		}
		ctx, err := verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
		if err != nil {
			return
		}
		actorID, err := verifiedFirebaseUID(ctx)
		if err != nil {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		result, err := options.Service.ReadCloudProjectAccess(ctx, actorID, spaceID, projectID)
		if err != nil {
			cloudProjectSharingError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func cloudProjectLocatorError(storage, spaceID, projectID string) string {
	if storage != models4datatug.FirestoreStoreID {
		return "invalid_store"
	}
	if models4datatug.ValidateSharedProjectIdentifier(spaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(projectID) != nil {
		return "invalid_project"
	}
	return ""
}

// cloudProjectSharingError maps share-and-join failures to stable codes. A
// plan refusal also carries reason and upgradeUrl at the top level.
func cloudProjectSharingError(w http.ResponseWriter, err error) {
	var planRequired *facade4datatug.CloudProjectPlanRequiredError
	if errors.As(err, &planRequired) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "plan_required"}, "reason": "plan_required", "upgradeUrl": planRequired.UpgradeURL})
		return
	}
	status, code := http.StatusServiceUnavailable, "unavailable"
	switch {
	case errors.Is(err, facade4datatug.ErrCloudProjectSharingInvalid):
		status, code = http.StatusBadRequest, "invalid"
	case errors.Is(err, facade4datatug.ErrCloudProjectEmailInvitesUnavailable):
		status, code = http.StatusNotImplemented, "email_invites_unavailable"
	case errors.Is(err, facade4datatug.ErrCloudProjectUnavailable):
		status, code = http.StatusGone, "project_unavailable"
	case errors.Is(err, facade4datatug.ErrCloudProjectInviteInvalid):
		status, code = http.StatusForbidden, "invite_invalid"
	case errors.Is(err, facade4datatug.ErrCloudProjectInviteAttemptsExceeded):
		status, code = http.StatusTooManyRequests, "invite_attempts_exceeded"
	case errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized):
		status, code = http.StatusForbidden, "project_denied"
	case errors.Is(err, facade4datatug.ErrSharedProjectConflict):
		status, code = http.StatusConflict, "conflict"
	}
	sharedProjectError(w, status, code)
}
