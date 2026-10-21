package api4datatug

import (
	"context"
	"net/http"
	"strconv"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

type shippingRetainedRouteService interface {
	ReadShippingCheckRun(context.Context, string, string, string, string, incidents.CheckRunRef) (facade4datatug.ShippingCheckRunOpenResponse, error)
	ReadShippingExecution(context.Context, string, string, string, string, apicontract.ExecutionRef) (facade4datatug.ShippingEvidenceOpenResponse, error)
}

func httpGetShippingRetained(options ShippingRouteOptions, check bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		service, ok := options.Service.(shippingRetainedRouteService)
		if !ok || service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		keys := []string{"storage", "spaceID", "project", "environment", "executionId"}
		if check {
			keys = []string{"storage", "spaceID", "project", "environment", "checkId", "checkVersion", "runId"}
		}
		q, err := sharedProjectQueryScope(r, keys...)
		if err != nil || !singleQueryValue(q, "environment") {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		ctx, ok := assetVerifiedActor(w, r, verify.NoContentAuthRequired)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		// No cache hit bypass: current authorization always precedes the response,
		// including requests carrying If-None-Match from an earlier grant.
		if check {
			version, err := strconv.ParseUint(q.Get("checkVersion"), 10, 64)
			if err != nil || strconv.FormatUint(version, 10) != q.Get("checkVersion") || version == 0 || !singleQueryValue(q, "checkId") || !singleQueryValue(q, "runId") {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			out, err := service.ReadShippingCheckRun(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"), incidents.CheckRunRef{StoreID: "firestore", ProjectID: q.Get("project"), Environment: q.Get("environment"), CheckID: q.Get("checkId"), CheckVersion: version, RunID: q.Get("runId")})
			if err != nil {
				detectiveHTTPError(w, err)
				return
			}
			writeGitHubJSON(w, http.StatusOK, out)
			return
		}
		if !singleQueryValue(q, "executionId") {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		out, err := service.ReadShippingExecution(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"), apicontract.ExecutionRef{StoreID: "firestore", ProjectID: q.Get("project"), ExecutionID: q.Get("executionId")})
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, out)
	}
}
