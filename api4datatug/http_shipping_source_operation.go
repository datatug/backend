package api4datatug

import (
	"context"
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

type shippingSourceOperationRouteService interface {
	ShippingSourceOperations(context.Context, string, string, string, string) (facade4datatug.ShippingSourceOperationsResponse, error)
	OpenShippingSourceOperation(context.Context, string, facade4datatug.ShippingSourceOperationOpenRequest) (facade4datatug.ShippingSourceOperationOpenResponse, error)
}

func httpGetShippingSourceOperations(options ShippingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		service, ok := options.Service.(shippingSourceOperationRouteService)
		if !ok || service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		q, err := sharedProjectQueryScope(r, "storage", "spaceID", "project", "environment")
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
		out, err := service.ShippingSourceOperations(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"))
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, out)
	}
}
func httpPostShippingSourceOperationOpen(options ShippingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		service, ok := options.Service.(shippingSourceOperationRouteService)
		if !ok || service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request facade4datatug.ShippingSourceOperationOpenRequest
		ctx, ok := detectivePostBody(w, r, &request)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		out, err := service.OpenShippingSourceOperation(ctx, actor, request)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, out)
	}
}
