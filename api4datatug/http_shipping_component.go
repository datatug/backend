package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"io"
	"mime"
	"net/http"
	"net/url"
)

type ShippingComponentRouteService interface {
	ReadShippingComponent(context.Context, string, string, string, string, string) (models4datatug.ShippingComponentState, error)
	InstallShippingComponent(context.Context, string, models4datatug.ShippingComponentInstallRequest) (models4datatug.ShippingComponentInstallation, error)
}

func httpGetShippingComponent(options ShippingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		service, ok := options.Service.(ShippingComponentRouteService)
		if !ok || service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 5 || q.Get("storage") != models4datatug.FirestoreStoreID || r.ContentLength != 0 {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		for _, key := range []string{"storage", "spaceID", "project", "sourceId", "environment"} {
			if len(q[key]) != 1 || q.Get(key) == "" {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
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
		out, err := service.ReadShippingComponent(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("sourceId"), q.Get("environment"))
		if err != nil {
			assetHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, out)
	}
}
func httpPostShippingComponent(options ShippingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		service, ok := options.Service.(ShippingComponentRouteService)
		if !ok || service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" || r.URL.RawQuery != "" {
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
		var request models4datatug.ShippingComponentInstallRequest
		if err != nil || decodeShippingComponentInstall(body, &request) != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		out, err := service.InstallShippingComponent(ctx, actor, request)
		if err != nil {
			assetHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, out)
	}
}
func decodeShippingComponentInstall(body []byte, out *models4datatug.ShippingComponentInstallRequest) error {
	var members map[string]json.RawMessage
	if validateUniqueJSONMembers(body) != nil || json.Unmarshal(body, &members) != nil || members == nil || len(members) != 8 {
		return facade4datatug.ErrDetectiveInvalid
	}
	for _, key := range []string{"spaceID", "projectId", "sourceId", "environment", "operationId", "componentId", "version", "componentDigest"} {
		raw, found := members[key]
		if !found || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return facade4datatug.ErrDetectiveInvalid
		}
	}
	return apicontract.DecodeStrict(body, out)
}
