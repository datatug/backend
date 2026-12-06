// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
)

const (
	// BusinessServicePrefix is the path prefix, under the checkout mount, of the
	// Business checkout surface (returning "coming soon" until Phase R, lane R-DB).
	BusinessServicePrefix = "/space-service"
	// BusinessUsageEnabledEnv is the legacy Business usage runtime flag kept as
	// an env-name constant for host startup guards until Phase R (lane R-DB).
	BusinessUsageEnabledEnv = "DATATUG_BUSINESS_USAGE_ENABLED"
)

// ErrBusinessComingSoon reports that DataTug Business checkout is switched off
// until Phase R (lane R-DB) rebuilds it on generic G7 + G10 capabilities.
var ErrBusinessComingSoon = errors.New("datatug business checkout is coming soon")

// BusinessCheckoutHandler returns an HTTP handler that answers every DataTug
// Business checkout request with 503 "coming_soon" until Phase R (lane R-DB).
func BusinessCheckoutHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"code":    "coming_soon",
			"message": "DataTug Business is coming soon.",
		})
	})
}

// BusinessProjectAccessOptions returns empty Business access options until
// Phase R (lane R-DB), leaving personal DataTug Pro selected cleanly.
func BusinessProjectAccessOptions(dal.DB) (facade4datatug.BusinessSharedProjectOptions, error) {
	return facade4datatug.BusinessSharedProjectOptions{}, nil
}
