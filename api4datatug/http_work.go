package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/extension"
	"github.com/sneat-co/sneat-go-core/facade"
)

type WorkRouteService interface {
	List(context.Context, string, string, string, facade4datatug.WorkFilter) (m.WorkPage, error)
	Get(context.Context, string, string, string, string) (m.WorkDetail, error)
	Context(context.Context, string, string, string, string) (sessioncontext.Snapshot, error)
	Action(context.Context, string, m.WorkAction) (m.WorkDetail, error)
}

func registerWorkRoutes(handle extension.HTTPHandleFunc, service WorkRouteService) {
	for _, path := range []string{"items", "item", "context", "activity", "artifact-links"} {
		handle(http.MethodGet, "/v0/datatug/work/"+path, workHandler(service, path))
	}
	handle(http.MethodPost, "/v0/datatug/work/actions", workHandler(service, "actions"))
	handle(http.MethodGet, "/v0/datatug/work/watch-events", workWatchHandler(service, false))
	handle(http.MethodPost, "/v0/datatug/work/watch-actions", workWatchHandler(service, true))
	handle(http.MethodPost, "/v0/datatug/work/watch-coordination", workWatchCoordinationHandler(service))
}

type workWatchCoordinationRequest struct {
	SpaceID   string `json:"spaceID"`
	ProjectID string `json:"projectID"`
}

func (v *workWatchCoordinationRequest) UnmarshalJSON(body []byte) error {
	members, e := shippingCanonicalMembers(body, "spaceID", "projectID")
	if e != nil || members == nil {
		return facade4datatug.ErrDetectiveInvalid
	}
	type wire workWatchCoordinationRequest
	var value wire
	if apicontract.DecodeStrict(body, &value) != nil {
		return facade4datatug.ErrDetectiveInvalid
	}
	*v = workWatchCoordinationRequest(value)
	return nil
}

// Activation publishes only the server-configured descriptor. A caller can
// select a project, never a coordinator endpoint, credential or runtime file.
func workWatchCoordinationHandler(service WorkRouteService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		publisher, ok := service.(interface {
			PublishWatchCoordination(context.Context, string, string, string) error
		})
		if !ok {
			workError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request workWatchCoordinationRequest
		ctx, valid := detectivePostBody(w, r, &request)
		if !valid {
			return
		}
		if r.URL.RawQuery != "" || m.ValidateSharedProjectIdentifier(request.SpaceID) != nil || m.ValidateSharedProjectIdentifier(request.ProjectID) != nil {
			workError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		actor, e := verifiedFirebaseUID(ctx)
		if e != nil {
			workError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		// PublishWatchCoordination rechecks current manager, project and write
		// eligibility in the DALGO mutation transaction. No manifest precondition
		// is imposed here: this route establishes the first descriptor.
		if e = publisher.PublishWatchCoordination(ctx, actor, request.SpaceID, request.ProjectID); e != nil {
			workError(w, e)
			return
		}
		writeGitHubJSON(w, http.StatusOK, map[string]bool{"configured": true})
	}
}

func workHandler(service WorkRouteService, mode string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if service == nil {
			workError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request m.WorkAction
		var ctx facade.ContextWithUser
		if mode == "actions" {
			var ok bool
			ctx, ok = detectivePostBody(w, r, &request)
			if !ok {
				return
			}
		} else {
			var e error
			ctx, e = verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
			if e != nil {
				return
			}
		}
		actor, e := verifiedFirebaseUID(ctx)
		if e != nil {
			workError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		var result any
		if mode == "actions" {
			if r.URL.RawQuery != "" {
				workError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			result, e = service.Action(ctx, actor, request)
		} else {
			q, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || !workQuery(q, mode) {
				workError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			switch mode {
			case "items":
				limit := 0
				if q.Get("limit") != "" {
					limit, err = strconv.Atoi(q.Get("limit"))
					if err != nil {
						workError(w, facade4datatug.ErrDetectiveInvalid)
						return
					}
				}
				result, e = service.List(ctx, actor, q.Get("spaceID"), q.Get("projectID"), facade4datatug.WorkFilter{Type: q.Get("type"), Owner: q.Get("owner"), Assignee: q.Get("assignee"), Status: q.Get("status"), Priority: q.Get("priority"), Due: q.Get("due"), Search: q.Get("search"), Parent: q.Get("parent"), Postmortem: q.Get("postmortem"), Cursor: q.Get("cursor"), Limit: limit})
			case "item":
				result, e = service.Get(ctx, actor, q.Get("spaceID"), q.Get("projectID"), q.Get("id"))
			case "artifact-links":
				if q.Get("kind") == "watch" {
					watches, ok := service.(interface {
						WatchArtifactLinks(context.Context, string, string, string, string, string) (m.WorkArtifactLinks, error)
					})
					if !ok {
						e = facade4datatug.ErrDetectiveUnavailable
					} else {
						result, e = watches.WatchArtifactLinks(ctx, actor, q.Get("spaceID"), q.Get("projectID"), q.Get("environment"), q.Get("id"))
					}
					break
				}
				if q.Get("environment") != "" {
					e = facade4datatug.ErrDetectiveInvalid
					break
				}
				artifacts, ok := service.(interface {
					ArtifactLinks(context.Context, string, string, string, string, string, string) (m.WorkArtifactLinks, error)
				})
				if !ok {
					e = facade4datatug.ErrDetectiveUnavailable
				} else {
					result, e = artifacts.ArtifactLinks(ctx, actor, q.Get("spaceID"), q.Get("projectID"), q.Get("kind"), q.Get("id"), q.Get("folder"))
				}
			case "activity":
				activity, ok := service.(interface {
					Activity(context.Context, string, string, string, string, string) (m.WorkActivityPage, error)
				})
				if !ok {
					e = facade4datatug.ErrDetectiveUnavailable
				} else {
					result, e = activity.Activity(ctx, actor, q.Get("spaceID"), q.Get("projectID"), q.Get("id"), q.Get("cursor"))
				}
			case "context":
				result, e = service.Context(ctx, actor, q.Get("spaceID"), q.Get("projectID"), q.Get("id"))
			}
		}
		if e != nil {
			workError(w, e)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func workQuery(q url.Values, mode string) bool {
	if q.Get("spaceID") == "" || q.Get("projectID") == "" {
		return false
	}
	for key, values := range q {
		if len(values) != 1 {
			return false
		}
		switch key {
		case "spaceID", "projectID":
		case "id":
			if mode == "items" {
				return false
			}
		case "kind", "folder", "environment":
			if mode != "artifact-links" {
				return false
			}
		case "cursor":
			if mode != "items" && mode != "activity" {
				return false
			}
		case "type", "owner", "assignee", "status", "priority", "due", "search", "parent", "postmortem", "limit":
			if mode != "items" {
				return false
			}
		default:
			return false
		}
	}
	return mode == "items" || q.Get("id") != ""
}
func workError(w http.ResponseWriter, err error) {
	status, code := http.StatusServiceUnavailable, "work_unavailable"
	switch {
	case errors.Is(err, m.ErrInvalidWork), errors.Is(err, facade4datatug.ErrDetectiveInvalid), errors.Is(err, sessioncontext.ErrInvalid), errors.Is(err, watch.ErrInvalid), errors.Is(err, detective.ErrInvalid):
		status, code = http.StatusBadRequest, "invalid_request"
	case errors.Is(err, facade4datatug.ErrPostmortemUnconfirmed):
		status, code = http.StatusConflict, "promotion_unconfirmed"
	case errors.Is(err, facade4datatug.ErrWorkMigrationRequired):
		status, code = http.StatusConflict, "work_migration_required"
	case errors.Is(err, m.ErrWorkTransition), errors.Is(err, facade4datatug.ErrDetectiveConflict), errors.Is(err, sessioncontext.ErrConflict), errors.Is(err, sessioncontext.ErrReadOnly), errors.Is(err, watch.ErrConflict), errors.Is(err, watch.ErrStaleLease), errors.Is(err, detective.ErrConflict):
		status, code = http.StatusConflict, "work_conflict"
	case errors.Is(err, facade4datatug.ErrBusinessServiceEnded), errors.Is(err, facade4datatug.ErrBusinessServiceUnproved), errors.Is(err, facade4datatug.ErrPlanEffectUnproved), errors.Is(err, facade4datatug.ErrDetectiveUnauthorized), errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized), errors.Is(err, sessioncontext.ErrForbidden), errors.Is(err, watch.ErrForbidden):
		status, code = http.StatusForbidden, "access_denied"
	case errors.Is(err, facade4datatug.ErrWorkNotFound), errors.Is(err, sessioncontext.ErrNotFound), errors.Is(err, watch.ErrNotFound), errors.Is(err, detective.ErrNotFound):
		status, code = http.StatusNotFound, "work_not_found"
	case errors.Is(err, facade4datatug.ErrDetectiveCapacity), errors.Is(err, watch.ErrCapacity), errors.Is(err, detective.ErrCapacity):
		status, code = http.StatusRequestEntityTooLarge, "work_capacity"
	}
	sharedProjectError(w, status, code)
}

func newSessionWorkService(mounted sessioncontext.MountedDatabase, shared *facade4datatug.SharedProjectService, resolve func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error)) WorkRouteService {
	service, e := facade4datatug.NewWorkService(shared, mounted, func(ctx context.Context, actor, space, project string) ([]m.WorkEnvironment, error) {
		_, _, caps, e := resolve(ctx, actor, SessionContextProject{Storage: "firestore", SpaceID: space, Project: project})
		if e != nil {
			return nil, e
		}
		out := make([]m.WorkEnvironment, 0, len(caps.Environments))
		for _, env := range caps.Environments {
			v := m.WorkEnvironment{EnvironmentID: env.EnvironmentID, IdentityDomain: env.IdentityDomain, Title: env.Title, Subjects: []m.WorkSubject{}}
			for _, sub := range env.Subjects {
				v.Subjects = append(v.Subjects, m.WorkSubject{ID: sub.ID, Label: sub.Label, Subject: sub.Subject, Type: string(sub.Type), Shape: sub.Shape})
			}
			out = append(out, v)
		}
		return out, nil
	})
	if e != nil {
		return nil
	}
	if path := os.Getenv("DATATUG_WORK_WATCH_CONFIG"); path != "" {
		// A bad optional bridge configuration must not disable ordinary Work.
		// ConfigureWatchFile leaves the bridge absent on validation failure.
		_ = service.ConfigureWatchFile(path)
	}
	return service
}

func workWatchHandler(service WorkRouteService, mutation bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		bridge, ok := service.(interface {
			WatchEvents(context.Context, string, string, string, string) (m.WorkWatchView, error)
			WatchAction(context.Context, string, m.WorkWatchAction) (m.WorkDetail, error)
		})
		if !ok {
			workError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var ctx facade.ContextWithUser
		var request m.WorkWatchAction
		if mutation {
			var valid bool
			ctx, valid = detectivePostBody(w, r, &request)
			if !valid {
				return
			}
			if r.URL.RawQuery != "" {
				workError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
		} else {
			var e error
			ctx, e = verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
			if e != nil {
				return
			}
		}
		actor, e := verifiedFirebaseUID(ctx)
		if e != nil {
			workError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		var result any
		if mutation {
			result, e = bridge.WatchAction(ctx, actor, request)
		} else {
			q, err := url.ParseQuery(r.URL.RawQuery)
			if err != nil || q.Get("spaceID") == "" || q.Get("projectID") == "" {
				workError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			for key, values := range q {
				if len(values) != 1 || key != "spaceID" && key != "projectID" && key != "watchId" {
					workError(w, facade4datatug.ErrDetectiveInvalid)
					return
				}
			}
			result, e = bridge.WatchEvents(ctx, actor, q.Get("spaceID"), q.Get("projectID"), q.Get("watchId"))
		}
		if e != nil {
			workError(w, e)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}
