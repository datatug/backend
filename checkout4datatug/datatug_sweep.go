// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/subscriptions"
)

const (
	accountSweepPageSize    = 20
	accountSweepMaxPages    = 5
	businessRefreshMaxPages = 5
	businessRefreshTimeout  = 2 * time.Minute
)

// ErrAccountSweepRetry reports that the sweep left work behind that is still
// resolving (an open or not-yet-readable checkout session). It is expected
// next-tick work, so it implements Retryable() and the cron host logs it as a
// warning instead of an error.
var ErrAccountSweepRetry error = sweepRetryError("DataTug account reconciliation has retryable work")

// ErrAccountSweepFailed reports reconciliation work that failed for a reason
// other than a still-resolving checkout. It stays an error-level outcome.
var ErrAccountSweepFailed = errors.New("DataTug account reconciliation failed")

type sweepRetryError string

func (e sweepRetryError) Error() string { return string(e) }
func (sweepRetryError) Retryable() bool { return true }

// AccountSweepReport counts what one account-reconciliation sweep scanned,
// attempted and left retryable. It is the JSON result of the cron route.
type AccountSweepReport struct {
	ConfiguredModes          int                                          `json:"configuredModes"`
	ScannedPages             int                                          `json:"scannedPages"`
	Attempted                int                                          `json:"attempted"`
	Retryable                int                                          `json:"retryable"`
	Failed                   int                                          `json:"failed"`
	BusinessRefreshPages     int                                          `json:"businessRefreshPages"`
	BusinessRefreshAttempted int                                          `json:"businessRefreshAttempted"`
	BusinessRefreshRetryable int                                          `json:"businessRefreshRetryable"`
	BusinessUsage            *facade4datatug.BusinessUsageLifecycleResult `json:"businessUsage,omitempty"`
}

// AccountSweep carries only an opaque, process-local scan cursor. The durable
// Paymentus collections remain the source of work after a restart.
type AccountSweep struct {
	mu     sync.Mutex
	cursor map[subscriptions.Mode]string
}

var datatugAccountSweep AccountSweep

// reconcileAccountWork is a test seam for the per-item reconciliation call.
var reconcileAccountWork = subscriptions.ReconcileAccountWork

type currentServiceRefreshAuthority interface {
	ListDueCurrentSpaceServiceRefresh(context.Context, string, int) ([]subscriptions.CurrentSpaceServiceRefreshWork, string, error)
	RefreshCurrentSpaceService(context.Context, subscriptions.ServicePurchaseScope) (subscriptions.CurrentSpaceServiceRefreshResult, error)
}

type businessRefreshSweep struct {
	mu     sync.Mutex
	cursor string
}

var datatugBusinessRefreshSweep businessRefreshSweep

func (s *businessRefreshSweep) run(ctx context.Context, authority currentServiceRefreshAuthority) (pages, attempted, retryable int, err error) {
	return s.runWithTimeout(ctx, authority, businessRefreshTimeout)
}

var contextWithTimeout = context.WithTimeout

func (s *businessRefreshSweep) runWithTimeout(ctx context.Context, authority currentServiceRefreshAuthority, timeout time.Duration) (pages, attempted, retryable int, err error) {
	if ctx == nil || authority == nil || timeout <= 0 {
		return 0, 0, 0, subscriptions.ErrCurrentSpaceServiceUnavailable
	}
	ctx, cancel := contextWithTimeout(ctx, timeout)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	for page := 0; page < businessRefreshMaxPages; page++ {
		if err := ctx.Err(); err != nil {
			return pages, attempted, retryable, err
		}
		work, next, listErr := authority.ListDueCurrentSpaceServiceRefresh(ctx, s.cursor, accountSweepPageSize)
		if listErr != nil {
			return pages, attempted, retryable, errors.Join(listErr, ctx.Err())
		}
		if err := ctx.Err(); err != nil {
			return pages, attempted, retryable, err
		}
		pages++
		for _, item := range work {
			if err := ctx.Err(); err != nil {
				return pages, attempted, retryable, err
			}
			attempted++
			result, refreshErr := authority.RefreshCurrentSpaceService(ctx, item.Scope)
			if refreshErr != nil || result.Status == subscriptions.CurrentSpaceServiceRefreshTransient || result.Status == subscriptions.CurrentSpaceServiceRefreshConflict {
				retryable++
			}
			if err := ctx.Err(); err != nil {
				return pages, attempted, retryable, errors.Join(refreshErr, err)
			}
		}
		if err := ctx.Err(); err != nil {
			return pages, attempted, retryable, err
		}
		s.cursor = next
		if next == "" {
			break
		}
	}
	if retryable > 0 {
		return pages, attempted, retryable, errBusinessRefreshRetry
	}
	return pages, attempted, retryable, nil
}

var errBusinessRefreshRetry = errors.New("DataTug Business current-service refresh has retryable work")

// Accepted effects can finish without a provider key. Other work remains
// durable and retryable until a mode-scoped provider client is configured.
type unavailableProvider struct{}

func (unavailableProvider) PriceIDByLookupKey(context.Context, string) (string, error) {
	return "", subscriptions.ErrUntrustedFact
}
func (unavailableProvider) CreateEmbeddedSubscriptionSession(context.Context, stripeplumbing.EmbeddedSubscriptionSessionRequest) (stripeplumbing.EmbeddedSubscriptionSession, error) {
	return stripeplumbing.EmbeddedSubscriptionSession{}, subscriptions.ErrUntrustedFact
}
func (unavailableProvider) GetCheckoutSession(context.Context, string) (stripeplumbing.RetrievedSession, error) {
	return stripeplumbing.RetrievedSession{}, subscriptions.ErrUntrustedFact
}

var (
	configuredBusinessCurrentAuthorityFunc func(db dal.DB, cfg subscriptions.Config) (currentServiceRefreshAuthority, error) = func(db dal.DB, cfg subscriptions.Config) (currentServiceRefreshAuthority, error) {
		auth, err := configuredBusinessCurrentAuthority(db, cfg)
		if auth == nil {
			return nil, err
		}
		return auth, err
	}
	businessUsageRuntimeFunc = BusinessUsageRuntime
)

// Sweep retries bounded DataTug checkout work for the given database and the
// checkout configuration the host built for its HTTP route, so the sweep and
// the route share one composition. It constructs a provider client but makes
// no provider request unless a configured mode has durable work to reconcile.
func Sweep(ctx context.Context, now time.Time, db dal.DB, cfg subscriptions.Config) (any, error) {
	report, accountErr := datatugAccountSweep.Run(ctx, now, db, cfg, func(_ subscriptions.Mode, keys subscriptions.Keys) subscriptions.StripeGateway {
		return subscriptions.NewStripeGateway(keys)
	})
	if authority, authorityErr := configuredBusinessCurrentAuthorityFunc(db, cfg); authorityErr != nil {
		return report, errors.Join(accountErr, authorityErr)
	} else if authority != nil {
		pages, attempted, retryable, refreshErr := datatugBusinessRefreshSweep.run(ctx, authority)
		report.BusinessRefreshPages = pages
		report.BusinessRefreshAttempted = attempted
		report.BusinessRefreshRetryable = retryable
		accountErr = errors.Join(accountErr, refreshErr)
	}
	usage, usageErr := businessUsageRuntimeFunc(db)
	if usageErr != nil {
		return report, errors.Join(accountErr, usageErr)
	}
	if usage != nil {
		result, runErr := usage.Worker.Run(ctx, accountSweepPageSize)
		report.BusinessUsage = &result
		accountErr = errors.Join(accountErr, runErr)
	}
	return report, accountErr
}

// Run scans the durable Paymentus reconciliation work of each mode and tries
// to finish it with the gateway that gatewayFor returns for the mode; a nil
// gateway leaves provider-reading work retryable.
func (s *AccountSweep) Run(ctx context.Context, now time.Time, db dal.DB, cfg subscriptions.Config, gateway func(subscriptions.Mode, subscriptions.Keys) subscriptions.StripeGateway) (AccountSweepReport, error) {
	var report AccountSweepReport
	if now.IsZero() || db == nil || gateway == nil {
		return report, subscriptions.ErrUntrustedFact
	}
	if cfg.AccountReconciliation == nil {
		return report, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cursor == nil {
		s.cursor = map[subscriptions.Mode]string{}
	}
	for _, mode := range []struct {
		id   subscriptions.Mode
		keys subscriptions.Keys
	}{{subscriptions.ModeTest, cfg.Test}, {subscriptions.ModeLive, cfg.Live}} {
		provider := gateway(mode.id, mode.keys)
		if provider == nil {
			provider = unavailableProvider{}
		} else {
			report.ConfiguredModes++
		}
		for page := 0; page < accountSweepMaxPages; page++ {
			work, next, err := subscriptions.ScanAccountReconciliationWork(ctx, db, mode.id, "datatug", s.cursor[mode.id], accountSweepPageSize)
			if err != nil {
				return report, err
			}
			report.ScannedPages++
			for _, item := range work {
				report.Attempted++
				if err := reconcileAccountWork(ctx, cfg.AccountReconciliation, provider, item, now); err != nil {
					report.Retryable++
					if !errors.Is(err, subscriptions.ErrCheckoutResolving) {
						report.Failed++
					}
				}
			}
			s.cursor[mode.id] = next
			if next == "" {
				break
			}
		}
	}
	if report.Failed != 0 {
		return report, errors.Join(ErrAccountSweepRetry, ErrAccountSweepFailed)
	}
	if report.Retryable != 0 {
		return report, ErrAccountSweepRetry
	}
	return report, nil
}
