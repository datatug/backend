package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

// CheckSummaryRouteOptions is a separate, explicit host opt-in. Binding the
// existing Shipping service or upgrading this dependency never enables uploads.
type CheckSummaryRouteOptions struct{ Enabled bool }

type checkSummaryRouteService interface {
	ReportCheckSummary(context.Context, string, models4datatug.CheckSummaryRequest) (models4datatug.CheckSummary, error)
	ReadCheckSummary(context.Context, string, string, string, string, string) (models4datatug.CheckSummary, error)
}

func checkSummaryHTTPError(w http.ResponseWriter, err error) {
	status, code := http.StatusServiceUnavailable, "summary_unavailable"
	switch {
	case errors.Is(err, facade4datatug.ErrDetectiveInvalid), errors.Is(err, models4datatug.ErrInvalidCheckSummary):
		status, code = http.StatusBadRequest, "invalid_summary_request"
	case errors.Is(err, facade4datatug.ErrDetectiveUnauthorized), errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized):
		status = http.StatusForbidden
	case errors.Is(err, facade4datatug.ErrDetectiveConflict):
		status, code = http.StatusConflict, "summary_conflict"
	case errors.Is(err, facade4datatug.ErrDetectiveCapacity):
		status, code = http.StatusTooManyRequests, "summary_capacity"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		status = http.StatusRequestTimeout
	}
	sharedProjectError(w, status, code)
}

func decodeCheckSummary(body []byte, out *models4datatug.CheckSummaryRequest) error {
	if validateUniqueJSONMembers(body) != nil {
		return facade4datatug.ErrDetectiveInvalid
	}
	members, err := shippingRequiredMembers(body, "schemaVersion", "spaceID", "project", "environment", "operationId", "executedAt", "checks")
	if err != nil {
		return err
	}
	var checks []json.RawMessage
	if json.Unmarshal(members["checks"], &checks) != nil || len(checks) < 1 || len(checks) > 100 {
		return facade4datatug.ErrDetectiveInvalid
	}
	for _, entry := range checks {
		if _, err = shippingRequiredMembers(entry, "checkId", "checkVersion", "executionStatus", "outcome", "severity", "durationMs"); err != nil {
			return err
		}
	}
	return apicontract.DecodeStrict(body, out)
}

func httpCheckSummary(options ShippingRouteOptions, summaries CheckSummaryRouteOptions, post bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		service, ok := options.Service.(checkSummaryRouteService)
		if !summaries.Enabled || !ok || service == nil {
			checkSummaryHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		var request models4datatug.CheckSummaryRequest
		var q url.Values
		if post {
			media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || media != "application/json" || r.URL.RawQuery != "" {
				checkSummaryHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
		} else {
			var err error
			q, err = url.ParseQuery(r.URL.RawQuery)
			if err != nil || len(q) != 4 {
				checkSummaryHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			for _, name := range []string{"spaceID", "project", "environment", "summaryId"} {
				if len(q[name]) != 1 || q.Get(name) == "" {
					checkSummaryHTTPError(w, facade4datatug.ErrDetectiveInvalid)
					return
				}
			}
		}
		verified, ok := assetVerifiedActor(w, r, verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(models4datatug.CheckSummaryMaxBytes)))
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(verified)
		if err != nil {
			checkSummaryHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		var out models4datatug.CheckSummary
		if post {
			body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, models4datatug.CheckSummaryMaxBytes))
			if readErr != nil || decodeCheckSummary(body, &request) != nil {
				checkSummaryHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
			out, err = service.ReportCheckSummary(verified, actor, request)
		} else {
			out, err = service.ReadCheckSummary(verified, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"), q.Get("summaryId"))
		}
		if err != nil {
			checkSummaryHTTPError(w, err)
			return
		}
		encoded, encodeErr := json.Marshal(out)
		if encodeErr != nil || len(encoded) > models4datatug.CheckSummaryMaxBytes {
			checkSummaryHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(encoded)
	}
}
