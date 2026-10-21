package api4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"io"
	"mime"
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

// ShippingRouteOptions binds only trusted fixture mutations and metadata reads.
// It does not publish an SQL source or expose application byte downloads.
type ShippingRouteOptions struct{ Service ShippingRouteService }
type ShippingRouteService interface {
	ShippingAction(context.Context, string, models4datatug.ShippingAction) (models4datatug.ShippingActionResponse, error)
	ReadShippingRevision(context.Context, string, string, string, string, *models4datatug.ShippingPointer) (models4datatug.ShippingRevision, []byte, error)
}

func httpPostShippingAction(options ShippingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if len(r.URL.Query()) != 0 || err != nil || media != "application/json" {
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
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if err != nil || validateUniqueJSONMembers(b) != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		var request models4datatug.ShippingAction
		if decodeStrictShipping(b, &request) != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		out, err := options.Service.ShippingAction(ctx, actor, request)
		if err != nil {
			assetHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, out)
	}
}
func httpGetShippingRevision(options ShippingRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		q, err := sharedProjectQueryScope(r, "storage", "spaceID", "project", "sourceId")
		if err != nil || !singleQueryValue(q, "sourceId") || q.Get("sourceId") != models4datatug.ShippingSourceID {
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
		out, _, err := options.Service.ReadShippingRevision(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("sourceId"), nil)
		if err != nil {
			assetHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, out)
	}
}

// The transport has two typed objects. Require their exact JSON names before
// Core's typed decoder rejects semantic duplicates, unknown fields, malformed
// values and trailing input. encoding/json alone accepts case aliases.
func decodeStrictShipping(b []byte, target *models4datatug.ShippingAction) error {
	members, err := shippingCanonicalMembers(b, "spaceID", "projectId", "sourceId", "operationId", "action", "expected", "orderId")
	if err != nil {
		return err
	}
	if members == nil {
		return fmt.Errorf("shipping action must be an object")
	}
	if expected, ok := members["expected"]; ok {
		if _, err = shippingCanonicalMembers(expected, "generation", "revision", "sha256"); err != nil {
			return err
		}
	}
	return apicontract.DecodeStrict(b, target)
}
func shippingCanonicalMembers(b []byte, allowed ...string) (map[string]json.RawMessage, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(b, &members); err != nil {
		return nil, err
	}
	for name := range members {
		known := false
		for _, canonical := range allowed {
			if name == canonical {
				known = true
				break
			}
		}
		if !known {
			return nil, fmt.Errorf("noncanonical shipping member %q", name)
		}
	}
	return members, nil
}
