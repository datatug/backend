package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type spaceAccessRouteService interface {
	PreviewSpaceAccess(context.Context, string, m.SpaceAccessRequest) (m.SpaceAccessPreview, error)
	CommitSpaceAccess(facade.ContextWithUser, string, m.TeamProjectRef, string, string) (m.SpaceAccessCommit, error)
	ReadSpaceAccess(context.Context, string, m.TeamProjectRef) (m.SpaceAccessView, error)
}
type spaceAccessHTTP struct {
	ExpectedActor  string                   `json:"expectedActor"`
	ProjectRef     m.TeamProjectRef         `json:"projectRef"`
	GranteeSpaceID string                   `json:"granteeSpaceID,omitempty"`
	Intent         m.SpaceAccessIntent      `json:"intent,omitempty"`
	Roles          []string                 `json:"roles,omitempty"`
	PreviewID      string                   `json:"previewID,omitempty"`
	OperationID    string                   `json:"operationID,omitempty"`
	ContactRef     *m.SpaceAccessContactRef `json:"contactRef,omitempty"`
}

func (v *spaceAccessHTTP) Validate() error {
	if v.ExpectedActor == "" {
		return errors.New("expectedActor required")
	}
	return nil
}
func (v *spaceAccessHTTP) UnmarshalJSON(b []byte) error {
	if validateUniqueJSONMembers(b) != nil {
		return errors.New("invalid duplicate JSON field")
	}
	type raw spaceAccessHTTP
	var value raw
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	if err := ensureJSONEnd(decoder); err != nil {
		return err
	}
	*v = spaceAccessHTTP(value)
	return nil
}

func httpSpaceAccess(options RouteOptions, operation string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		// The service guard is deliberately before body decoding: an
		// unconfigured deployment must fail closed with 503/no-store on every
		// space-access route, including admit, rather than surfacing a decode
		// error as a 400 for a route that cannot be served at all.
		service, ok := options.SharedProjectQueries.Service.(spaceAccessRouteService)
		if !ok {
			sharedProjectError(w, 503, "unavailable")
			return
		}
		var admitting interface {
			AdmitSpaceAccess(facade.ContextWithUser, string, m.TeamProjectRef, string) (string, error)
		}
		if operation == "admit" {
			admitting, ok = options.SharedProjectQueries.Service.(interface {
				AdmitSpaceAccess(facade.ContextWithUser, string, m.TeamProjectRef, string) (string, error)
			})
			if !ok {
				sharedProjectError(w, 503, "unavailable")
				return
			}
		}
		var request spaceAccessHTTP
		if r.Method == http.MethodGet {
			q := r.URL.Query()
			for key, values := range q {
				if len(values) != 1 || key != "expectedActor" && key != "spaceID" && key != "projectId" && key != "storeId" {
					sharedProjectError(w, 400, "invalid_request")
					return
				}
			}
			request.ExpectedActor = q.Get("expectedActor")
			request.ProjectRef = m.TeamProjectRef{StoreID: q.Get("storeId"), SpaceID: q.Get("spaceID"), ProjectID: q.Get("projectId")}
		}
		var ctx facade.ContextWithUser
		var err error
		if r.Method == http.MethodGet {
			ctx, err = verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
		} else {
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
			ctx, err = verifyAuthenticatedRequestAndDecodeBody(w, r, verify.DefaultJsonWithAuthRequired, &request)
		}
		if err != nil {
			return
		}
		if ctx == nil || ctx.User() == nil || ctx.User().GetUserID() == "" {
			sharedProjectError(w, 401, "unauthorized")
			return
		}
		actor := ctx.User().GetUserID()
		if request.ExpectedActor != actor {
			sharedProjectError(w, 409, "actor_changed")
			return
		}
		if request.ProjectRef.Validate() != nil || request.ProjectRef.SpaceID == "" || request.ProjectRef.StoreID != m.FirestoreStoreID {
			sharedProjectError(w, 400, "unsupported_ref")
			return
		}
		var result any
		switch operation {
		case "preview":
			result, err = service.PreviewSpaceAccess(ctx, actor, m.SpaceAccessRequest{ProjectRef: request.ProjectRef, GranteeSpaceID: request.GranteeSpaceID, Intent: request.Intent, Roles: request.Roles, ContactRef: request.ContactRef})
		case "commit":
			result, err = service.CommitSpaceAccess(ctx, actor, request.ProjectRef, request.PreviewID, request.OperationID)
		case "admit":
			var state string
			state, err = admitting.AdmitSpaceAccess(ctx, actor, request.ProjectRef, request.GranteeSpaceID)
			result = struct {
				State string `json:"state"`
			}{State: state}
		case "read":
			result, err = service.ReadSpaceAccess(ctx, actor, request.ProjectRef)
		}
		if err != nil {
			writeSpaceAccessError(w, err)
			return
		}
		writeGitHubJSON(w, 200, result)
	}
}
func writeSpaceAccessError(w http.ResponseWriter, err error) {
	status, code := 503, "unavailable"
	var access *facade4datatug.SpaceAccessError
	if errors.As(err, &access) {
		code = access.Code
		switch code {
		case "denied":
			status = 403
		case "unsupported_ref":
			status = 400
		case "conflict", "expired", "capacity_exceeded", "grant_map_limit", "cohort_too_large", "readmission_required", "typed_assignment_required":
			status = 409
		case "membership_unavailable", "entitlement_unavailable", "recovery_unavailable":
			status = 503
		}
	}
	sharedProjectError(w, status, code)
}
