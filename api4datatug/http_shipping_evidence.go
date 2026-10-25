package api4datatug

import (
	"context"
	"encoding/json"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

type shippingEvidenceRouteService interface {
	OpenShippingEvidence(context.Context, string, facade4datatug.ShippingEvidenceOpenRequest) (facade4datatug.ShippingEvidenceOpenResponse, error)
	ShippingContextScope(context.Context, string, string, string, string) (sessioncontext.Scope, sessioncontext.Subject, error)
}

func httpPostShippingEvidenceOpen(options ShippingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		service, ok := options.Service.(shippingEvidenceRouteService)
		if !ok || service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request facade4datatug.ShippingEvidenceOpenRequest
		ctx, ok := detectivePostBody(w, r, &request)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		out, err := service.OpenShippingEvidence(ctx, actor, request)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		body, err := json.Marshal(out)
		if err != nil || len(body) > 512<<10 {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}
}
func httpGetShippingContextScope(options ShippingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		service, ok := options.Service.(shippingEvidenceRouteService)
		if !ok || service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		q, err := sharedProjectQueryScope(r, "storage", "spaceID", "project", "environment")
		if err != nil || !singleQueryValue(q, "environment") {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		// All rights checks happen before any conditional response. This small
		// mutable grant response deliberately has no client cache/304 path.
		ctx, ok := assetVerifiedActor(w, r, verify.NoContentAuthRequired)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		scope, subject, err := service.ShippingContextScope(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"))
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, struct {
			Scope   sessioncontext.Scope   `json:"scope"`
			Subject sessioncontext.Subject `json:"subject"`
		}{scope, subject})
	}
}
