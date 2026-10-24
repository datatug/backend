package api4datatug

import (
	"context"
	"net/http"
	"net/url"

	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/extension"
	"github.com/sneat-co/sneat-go-core/facade"
)

type WorkMigrationRouteService interface {
	PlanMigration(context.Context, string, string, string) (facade4datatug.WorkMigrationReport, error)
	MigrateLegacy(context.Context, string, string, string, string) (facade4datatug.WorkMigrationReport, error)
}

type workMigrationRequest struct {
	SpaceID   string `json:"spaceID"`
	ProjectID string `json:"projectID"`
	Digest    string `json:"digest"`
}

func registerWorkMigrationRoutes(handle extension.HTTPHandleFunc, service WorkRouteService) {
	migration, _ := service.(WorkMigrationRouteService)
	handle(http.MethodGet, "/v0/datatug/work/migration/plan", workMigrationHandler(migration, true))
	handle(http.MethodPost, "/v0/datatug/work/migration", workMigrationHandler(migration, false))
}

func workMigrationHandler(service WorkMigrationRouteService, plan bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if service == nil {
			workError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request workMigrationRequest
		var ctx facade.ContextWithUser
		var err error
		if plan {
			ctx, err = verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
			if err != nil {
				return
			}
			var q url.Values
			q, err = url.ParseQuery(r.URL.RawQuery)
			if err != nil || len(q) != 2 || len(q["spaceID"]) != 1 || len(q["projectID"]) != 1 || q.Get("spaceID") == "" || q.Get("projectID") == "" {
				workError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			request.SpaceID, request.ProjectID = q.Get("spaceID"), q.Get("projectID")
		} else {
			var ok bool
			ctx, ok = detectivePostBody(w, r, &request)
			if !ok {
				return
			}
			if r.URL.RawQuery != "" {
				workError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			workError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		var report facade4datatug.WorkMigrationReport
		if plan {
			report, err = service.PlanMigration(ctx, actor, request.SpaceID, request.ProjectID)
		} else {
			report, err = service.MigrateLegacy(ctx, actor, request.SpaceID, request.ProjectID, request.Digest)
		}
		if err != nil {
			workError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, report)
	}
}
