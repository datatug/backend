package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

type ShippingSourceRouteService interface {
	PublishShippingSource(context.Context, string, models4datatug.ShippingPublicationRequest) (models4datatug.ShippingPublication, error)
}

func httpPostShippingPublication(options ShippingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		service, ok := options.Service.(ShippingSourceRouteService)
		if !ok || service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" || len(r.URL.Query()) != 0 {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		ctx, ok := assetVerifiedActor(w, r, verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(4096)))
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		var request models4datatug.ShippingPublicationRequest
		if err != nil || decodeShippingPublication(body, &request) != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		out, err := service.PublishShippingSource(ctx, actor, request)
		if err != nil {
			assetHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, out)
	}
}
func decodeShippingPublication(body []byte, out *models4datatug.ShippingPublicationRequest) error {
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil || members == nil {
		return facade4datatug.ErrDetectiveInvalid
	}
	if validateUniqueJSONMembers(body) != nil {
		return facade4datatug.ErrDetectiveInvalid
	}
	for _, key := range []string{"spaceID", "projectId", "sourceId", "environment", "operationId", "expectedRevision", "enabled"} {
		raw, found := members[key]
		if !found || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return facade4datatug.ErrDetectiveInvalid
		}
	}
	for key := range members {
		switch key {
		case "spaceID", "projectId", "sourceId", "environment", "operationId", "expectedRevision", "enabled":
		default:
			return facade4datatug.ErrDetectiveInvalid
		}
	}
	return apicontract.DecodeStrict(body, out)
}

type shippingPublicationReader interface {
	ReadShippingPublication(context.Context, string, string, string, string, string) (models4datatug.ShippingPublicationState, error)
}

func httpGetShippingPublication(options ShippingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		service, ok := options.Service.(shippingPublicationReader)
		if !ok || service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		q, err := sharedProjectQueryScope(r, "storage", "spaceID", "project", "sourceId", "environment")
		if err != nil || !singleQueryValue(q, "sourceId") || !singleQueryValue(q, "environment") {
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
		out, err := service.ReadShippingPublication(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("sourceId"), q.Get("environment"))
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, out)
	}
}
