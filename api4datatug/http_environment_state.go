package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

// EnvironmentRouteService is a project metadata authority, independent of the
// query save capability. Each operation rechecks current scoped permission.
type EnvironmentRouteService interface {
	ReadEnvironmentState(context.Context, string, dto.EnvironmentScope) (*dto.EnvironmentState, error)
	CreateEnvironment(context.Context, string, dto.CreateEnvironmentRequest) (*dto.EnvironmentOperationResult, error)
	SaveEnvironmentOrder(context.Context, string, dto.SaveEnvironmentOrderRequest) (*dto.EnvironmentOperationResult, error)
	EnvironmentOperationStatus(context.Context, string, dto.EnvironmentOperationStatusRequest) (*dto.EnvironmentOperationResult, error)
}
type EnvironmentRouteOptions struct{ Service EnvironmentRouteService }

func environmentError(w http.ResponseWriter, err error) {
	status, code := http.StatusServiceUnavailable, "TEMPORARILY_UNAVAILABLE"
	switch {
	case errors.Is(err, facade4datatug.ErrSharedProjectNotFound):
		status, code = 404, "PROJECT_NOT_FOUND"
	case errors.Is(err, facade4datatug.ErrEnvironmentInvalid):
		status, code = 400, "INVALID_REQUEST"
	case errors.Is(err, facade4datatug.ErrEnvironmentDuplicate):
		status, code = 400, "DUPLICATE_NAME"
	case errors.Is(err, facade4datatug.ErrEnvironmentConflict):
		status, code = 409, "ENVIRONMENT_REVISION_CONFLICT"
	case errors.Is(err, facade4datatug.ErrEnvironmentOperationConflict):
		status, code = 409, "OPERATION_CONFLICT"
	case errors.Is(err, facade4datatug.ErrEnvironmentUncertain):
		status, code = 409, "OUTCOME_UNCERTAIN"
	case errors.Is(err, facade4datatug.ErrEnvironmentExpired):
		status, code = 410, "OPERATION_EXPIRED"
	case errors.Is(err, githubauth4datatug.ErrGitHubRepositoryDenied), errors.Is(err, githubauth4datatug.ErrGitHubPermissionDenied), errors.Is(err, githubauth4datatug.ErrCredentialMissing), errors.Is(err, facade4datatug.ErrGitHubProjectNotRegistered), errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized), errors.Is(err, facade4datatug.ErrBusinessServiceEnded), errors.Is(err, facade4datatug.ErrBusinessServiceUnproved), errors.Is(err, facade4datatug.ErrPlanEffectUnproved):
		status, code = 403, "ACCESS_DENIED"
	}
	sharedProjectError(w, status, code)
}
func environmentBody(r *http.Request, value any) error {
	if r.URL.RawQuery != "" {
		return facade4datatug.ErrEnvironmentInvalid
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	if err != nil || len(data) > 64<<10 || validateUniqueJSONMembers(data) != nil || dto.ValidateEnvironmentJSONUnicode(data) != nil {
		return facade4datatug.ErrEnvironmentInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(value) != nil || ensureJSONEnd(decoder) != nil {
		return facade4datatug.ErrEnvironmentInvalid
	}
	return nil
}
func withEnvironmentAuthority(options EnvironmentRouteOptions, operation func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			environmentError(w, errors.New("environment service unavailable"))
			return
		}
		if r.Method == http.MethodGet && r.Header.Get("Authorization") == "" {
			if _, ok := options.Service.(interface {
				ReadPublicEnvironmentState(context.Context, dto.EnvironmentScope) (*dto.EnvironmentState, error)
			}); ok {
				operation(w, r, "")
				return
			}
		}
		ctx, err := verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
		if err != nil {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			sharedProjectError(w, 401, "UNAUTHENTICATED")
			return
		}
		operation(w, r.WithContext(ctx), actor)
	}
}
func httpGetEnvironmentState(options EnvironmentRouteOptions) http.HandlerFunc {
	return withEnvironmentAuthority(options, func(w http.ResponseWriter, r *http.Request, actor string) {
		q, err := strictActivityQuery(r, "storage", "project", "spaceID", "branch", "projectApi")
		if err != nil {
			environmentError(w, facade4datatug.ErrEnvironmentInvalid)
			return
		}
		for key, values := range q {
			if len(values) != 1 || values[0] == "" {
				_ = key
				environmentError(w, facade4datatug.ErrEnvironmentInvalid)
				return
			}
		}
		scope := dto.EnvironmentScope{StoreID: q.Get("storage"), ProjectID: q.Get("project")}
		if q.Has("spaceID") {
			v := q.Get("spaceID")
			scope.SpaceID = &v
		}
		if q.Has("branch") {
			v := q.Get("branch")
			scope.Branch = &v
		}
		if q.Has("projectApi") {
			v := q.Get("projectApi")
			scope.ProjectAPI = &v
		}
		var result *dto.EnvironmentState
		if actor == "" {
			public, ok := options.Service.(interface {
				ReadPublicEnvironmentState(context.Context, dto.EnvironmentScope) (*dto.EnvironmentState, error)
			})
			if !ok || scope.StoreID != "github.com" && scope.StoreID != "github" {
				sharedProjectError(w, 401, "UNAUTHENTICATED")
				return
			}
			result, err = public.ReadPublicEnvironmentState(r.Context(), scope)
		} else {
			result, err = options.Service.ReadEnvironmentState(r.Context(), actor, scope)
		}
		if err != nil {
			environmentError(w, err)
			return
		}
		writeGitHubJSON(w, 200, result)
	})
}
func httpPostEnvironmentCreate(options EnvironmentRouteOptions) http.HandlerFunc {
	return withEnvironmentAuthority(options, func(w http.ResponseWriter, r *http.Request, actor string) {
		var request dto.CreateEnvironmentRequest
		if err := environmentBody(r, &request); err != nil {
			environmentError(w, err)
			return
		}
		result, err := options.Service.CreateEnvironment(r.Context(), actor, request)
		if err != nil {
			environmentError(w, err)
			return
		}
		writeGitHubJSON(w, 200, result)
	})
}
func httpPostEnvironmentOrder(options EnvironmentRouteOptions) http.HandlerFunc {
	return withEnvironmentAuthority(options, func(w http.ResponseWriter, r *http.Request, actor string) {
		var request dto.SaveEnvironmentOrderRequest
		if err := environmentBody(r, &request); err != nil {
			environmentError(w, err)
			return
		}
		result, err := options.Service.SaveEnvironmentOrder(r.Context(), actor, request)
		if err != nil {
			environmentError(w, err)
			return
		}
		writeGitHubJSON(w, 200, result)
	})
}
func httpPostEnvironmentStatus(options EnvironmentRouteOptions) http.HandlerFunc {
	return withEnvironmentAuthority(options, func(w http.ResponseWriter, r *http.Request, actor string) {
		var request dto.EnvironmentOperationStatusRequest
		if err := environmentBody(r, &request); err != nil {
			environmentError(w, err)
			return
		}
		result, err := options.Service.EnvironmentOperationStatus(r.Context(), actor, request)
		if err != nil {
			environmentError(w, err)
			return
		}
		writeGitHubJSON(w, 200, result)
	})
}
