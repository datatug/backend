package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/extension"
)

type CloudWatchRouteOptions struct {
	Service *facade4datatug.CloudWatchService
}

const cloudWatchPrefix = "/v0/datatug/watch/:spaceID/:project/:environment/v1/watch/"

func registerCloudWatchRoutes(handle extension.HTTPHandleFunc, options CloudWatchRouteOptions) {
	paths := []string{"identity", "definitions", "definition", "delete", "subscription", "lifecycle", "reset", "subscriptions", "runs", "event", "events", "status", "inbox", "read", "deliveries", "retry", "telegram/status", "telegram/connect", "telegram/disconnect", "enrollments", "enrollments/revoke", "enrollments/rotate", "sources", "runner/register", "runner/claim", "runner/heartbeat", "runner/complete", "runner/bundle", "runner/telegram/poll", "runner/telegram/renew", "runner/telegram/defer", "runner/telegram/advance", "runner/telegram/link", "runner/telegram/claim", "runner/telegram/complete"}
	for _, path := range paths {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodOptions} {
			handle(method, cloudWatchPrefix+path, httpCloudWatch(options))
		}
	}
}
func watchRequestScope(r *http.Request) (facade4datatug.WatchCloudScope, string, error) {
	var scope facade4datatug.WatchCloudScope
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v0/datatug/watch/"), "/")
	if len(parts) < 6 || parts[3] != "v1" || parts[4] != "watch" {
		return scope, "", watch.ErrInvalid
	}
	scope = facade4datatug.WatchCloudScope{SpaceID: parts[0], ProjectID: parts[1], Environment: parts[2]}
	if scope.Validate() != nil {
		return scope, "", watch.ErrInvalid
	}
	return scope, strings.Join(parts[5:], "/"), nil
}
func watchResponse(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func watchError(w http.ResponseWriter, err error) {
	status, code := http.StatusServiceUnavailable, "UNAVAILABLE"
	switch {
	case errors.Is(err, watch.ErrForbidden):
		status, code = http.StatusForbidden, "FORBIDDEN"
	case errors.Is(err, watch.ErrNotFound):
		status, code = http.StatusNotFound, "NOT_FOUND"
	case errors.Is(err, watch.ErrInvalid):
		status, code = http.StatusBadRequest, "INVALID_REQUEST"
	case errors.Is(err, watch.ErrConflict), errors.Is(err, watch.ErrStaleLease):
		status, code = http.StatusConflict, "CONFLICT"
	case errors.Is(err, watch.ErrCapacity):
		status, code = http.StatusTooManyRequests, "CAPACITY"
	}
	watchResponse(w, status, map[string]any{"error": map[string]string{"code": code, "message": "Watch request could not be completed."}})
}
func decodeWatchRequest(w http.ResponseWriter, r *http.Request, value any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(value) != nil || decoder.Decode(new(any)) != io.EOF {
		return watch.ErrInvalid
	}
	return nil
}
func watchBearer(r *http.Request) string {
	scheme, value, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(value) != value {
		return ""
	}
	return value
}
func httpCloudWatch(options CloudWatchRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			watchError(w, errors.New("watch unconfigured"))
			return
		}
		if r.Method == http.MethodOptions {
			options.Service.Preflight(w, r)
			return
		}
		scope, path, err := watchRequestScope(r)
		if err != nil {
			watchError(w, err)
			return
		}
		if strings.HasPrefix(path, "runner/") {
			token := watchBearer(r)
			if token == "" {
				watchResponse(w, http.StatusUnauthorized, map[string]string{"error": "UNAUTHENTICATED"})
				return
			}
			if path == "runner/bundle" {
				if r.Method != http.MethodPost {
					watchError(w, watch.ErrInvalid)
					return
				}
				var input facade4datatug.WatchBundleRequest
				if err = decodeWatchRequest(w, r, &input); err != nil {
					watchError(w, err)
					return
				}
				bundle, err := options.Service.RunnerBundle(r.Context(), scope, token, input)
				if err != nil {
					watchError(w, err)
					return
				}
				watchResponse(w, http.StatusOK, map[string]any{"bundle": bundle})
				return
			}
			server, _, err := options.Service.ForRunner(r.Context(), token, scope)
			if err != nil {
				watchError(w, err)
				return
			}
			clone := r.Clone(r.Context())
			clone.URL.Path = "/v1/watch/" + path
			server.ServeHTTP(w, clone)
			return
		}
		requestOptions := verify.NoContentAuthRequired
		if r.Method == http.MethodPost {
			// Authenticate browser mutations without rejecting their JSON body.
			// Unknown lengths remain bounded by each route's strict decoder.
			requestOptions = verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(256<<10))
		}
		ctx, err := verifyAuthenticatedRequest(w, r, requestOptions)
		if err != nil {
			return
		}
		user, err := verifiedFirebaseUID(ctx)
		if err != nil {
			watchError(w, watch.ErrForbidden)
			return
		}
		if handleWatchEnrollment(w, r.WithContext(ctx), options.Service, user, scope, path) {
			return
		}
		server, err := options.Service.ForUser(ctx, user, scope)
		if err != nil {
			watchError(w, err)
			return
		}
		clone := r.Clone(ctx)
		clone.URL.Path = "/v1/watch/" + path
		server.ServeHTTP(w, clone)
		if r.Method == http.MethodPost {
			// The durable event already committed with the mutation. Publication is a
			// bounded latency improvement; catchup recovers an unavailable queue.
			publishCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			_, _ = options.Service.PublishChanges(publishCtx, 2)
		}
	}
}
func handleWatchEnrollment(w http.ResponseWriter, r *http.Request, service *facade4datatug.CloudWatchService, user string, scope facade4datatug.WatchCloudScope, path string) bool {
	switch path {
	case "sources":
		if r.Method != http.MethodGet {
			watchError(w, watch.ErrInvalid)
			return true
		}
		sources, err := service.Sources(r.Context(), user, scope)
		if err != nil {
			watchError(w, err)
		} else {
			watchResponse(w, http.StatusOK, map[string]any{"sources": sources})
		}
		return true
	case "enrollments":
		if r.Method == http.MethodGet {
			page, err := service.ListEnrollments(r.Context(), user, scope, r.URL.Query().Get("after"))
			if err != nil {
				watchError(w, err)
			} else {
				watchResponse(w, http.StatusOK, page)
			}
			return true
		}
		if r.Method != http.MethodPost {
			watchError(w, watch.ErrInvalid)
			return true
		}
		var input facade4datatug.WatchEnrollmentRequest
		if err := decodeWatchRequest(w, r, &input); err != nil {
			watchError(w, err)
			return true
		}
		result, err := service.EnrollRunner(r.Context(), user, scope, input)
		if err != nil {
			watchError(w, err)
		} else {
			watchResponse(w, http.StatusOK, result)
		}
		return true
	case "enrollments/revoke", "enrollments/rotate":
		if r.Method != http.MethodPost {
			watchError(w, watch.ErrInvalid)
			return true
		}
		var input facade4datatug.WatchEnrollmentMutation
		if err := decodeWatchRequest(w, r, &input); err != nil {
			watchError(w, err)
			return true
		}
		result, err := service.ChangeEnrollment(r.Context(), user, scope, input, path == "enrollments/revoke")
		if err != nil {
			watchError(w, err)
		} else {
			watchResponse(w, http.StatusOK, result)
		}
		return true
	}
	return false
}
