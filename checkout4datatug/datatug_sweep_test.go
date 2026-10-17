// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/host4datatug"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type fakeCurrentRefreshAuthority struct {
	cursors      []string
	limits       []int
	work         subscriptions.CurrentSpaceServiceRefreshWork
	blockRefresh bool
}

func (f *fakeCurrentRefreshAuthority) ListDueCurrentSpaceServiceRefresh(_ context.Context, cursor string, limit int) ([]subscriptions.CurrentSpaceServiceRefreshWork, string, error) {
	f.cursors = append(f.cursors, cursor)
	f.limits = append(f.limits, limit)
	return []subscriptions.CurrentSpaceServiceRefreshWork{f.work}, "next", nil
}

func (f *fakeCurrentRefreshAuthority) RefreshCurrentSpaceService(ctx context.Context, _ subscriptions.ServicePurchaseScope) (subscriptions.CurrentSpaceServiceRefreshResult, error) {
	if f.blockRefresh {
		<-ctx.Done()
		return subscriptions.CurrentSpaceServiceRefreshResult{}, ctx.Err()
	}
	return subscriptions.CurrentSpaceServiceRefreshResult{Status: subscriptions.CurrentSpaceServiceRefreshNotDue}, nil
}

type checkoutQueryFaultDB struct{ dal.DB }

func (checkoutQueryFaultDB) ExecuteQueryToRecordsReader(context.Context, dal.Query) (dal.RecordsReader, error) {
	return nil, errors.New("fake collection query unavailable")
}

func TestAccountSweepBoundsWorkAndKeepsFailedScanCursor(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	now := time.Now().UTC()
	s := &AccountSweep{}
	if _, err := s.Run(context.Background(), time.Time{}, db, subscriptions.Config{}, nil); !errors.Is(err, subscriptions.ErrUntrustedFact) {
		t.Fatalf("invalid sweep admitted: %v", err)
	}
	if report, err := s.Run(context.Background(), now, db, subscriptions.Config{}, func(subscriptions.Mode, subscriptions.Keys) subscriptions.StripeGateway { return unavailableProvider{} }); err != nil || report.ScannedPages != 0 {
		t.Fatalf("unbound reconciliation scanned: %+v %v", report, err)
	}
	cfg := subscriptions.Config{AccountReconciliation: &subscriptions.AccountReconciliationConfig{}}
	if _, err := s.Run(context.Background(), now, checkoutQueryFaultDB{DB: db}, cfg, func(subscriptions.Mode, subscriptions.Keys) subscriptions.StripeGateway { return unavailableProvider{} }); err == nil || s.cursor[subscriptions.ModeTest] != "" {
		t.Fatalf("failed bounded scan advanced past durable work: %v cursor=%v", err, s.cursor)
	}
	if report, err := s.Run(context.Background(), now, db, cfg, func(subscriptions.Mode, subscriptions.Keys) subscriptions.StripeGateway { return nil }); err != nil || report.ScannedPages != 10 || report.Attempted != 0 || report.ConfiguredModes != 0 {
		t.Fatalf("empty mode-isolated scan: %+v %v", report, err)
	}
	if _, err := (unavailableProvider{}).PriceIDByLookupKey(context.Background(), "k"); !errors.Is(err, subscriptions.ErrUntrustedFact) {
		t.Fatal(err)
	}
	if _, err := (unavailableProvider{}).CreateEmbeddedSubscriptionSession(context.Background(), stripeplumbing.EmbeddedSubscriptionSessionRequest{}); !errors.Is(err, subscriptions.ErrUntrustedFact) {
		t.Fatal(err)
	}
	if _, err := (unavailableProvider{}).GetCheckoutSession(context.Background(), "s"); !errors.Is(err, subscriptions.ErrUntrustedFact) {
		t.Fatal(err)
	}
}

func TestAccountSweepUsesGivenDatabaseAndNoProviderWhenUnarmed(t *testing.T) {
	t.Setenv(host4datatug.PlanSettingsEnv, "")
	t.Setenv(AccountCheckoutArmEnv, "")
	db := sneatcoretesting.NewMemoryDB()
	result, err := Sweep(context.Background(), time.Now().UTC(), db, configuredCheckout(db))
	report, ok := result.(AccountSweepReport)
	if err != nil || !ok || report.ConfiguredModes != 0 || report.Attempted != 0 {
		t.Fatalf("unarmed sweep: %+v %v", result, err)
	}
}

func TestBusinessRefreshSweepUsesBoundedCursorPages(t *testing.T) {
	scope := subscriptions.ServicePurchaseScope{Mode: subscriptions.ModeLive, SpaceID: "space-1", ServiceID: "datatug"}
	authority := &fakeCurrentRefreshAuthority{work: subscriptions.CurrentSpaceServiceRefreshWork{Scope: scope}}
	sweep := &businessRefreshSweep{}
	pages, attempted, retryable, err := sweep.run(context.Background(), authority)
	if err != nil || pages != businessRefreshMaxPages || attempted != businessRefreshMaxPages || retryable != 0 {
		t.Fatalf("bounded refresh: pages=%d attempted=%d retryable=%d err=%v", pages, attempted, retryable, err)
	}
	if len(authority.cursors) != businessRefreshMaxPages || authority.cursors[0] != "" || authority.cursors[1] != "next" || sweep.cursor != "next" {
		t.Fatalf("refresh cursor progression=%v saved=%q", authority.cursors, sweep.cursor)
	}
	for _, limit := range authority.limits {
		if limit != accountSweepPageSize || limit > 100 {
			t.Fatalf("unbounded refresh page size %d", limit)
		}
	}
}

func TestBusinessRefreshSweepTimeoutKeepsInterruptedPageCursorRetryable(t *testing.T) {
	scope := subscriptions.ServicePurchaseScope{Mode: subscriptions.ModeLive, SpaceID: "space-1", ServiceID: "datatug"}
	authority := &fakeCurrentRefreshAuthority{
		work:         subscriptions.CurrentSpaceServiceRefreshWork{Scope: scope},
		blockRefresh: true,
	}
	sweep := &businessRefreshSweep{}
	started := time.Now()
	pages, attempted, retryable, err := sweep.runWithTimeout(context.Background(), authority, 25*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || pages != 1 || attempted != 1 || retryable != 1 {
		t.Fatalf("timed refresh: pages=%d attempted=%d retryable=%d err=%v", pages, attempted, retryable, err)
	}
	if time.Since(started) > time.Second {
		t.Fatalf("refresh timeout did not bound the stalled authority: elapsed=%s", time.Since(started))
	}
	if sweep.cursor != "" || len(authority.cursors) != 1 || authority.cursors[0] != "" {
		t.Fatalf("interrupted page advanced durable work cursor: calls=%v saved=%q", authority.cursors, sweep.cursor)
	}

	// The same page is fetched again on the next sweep, so interrupted durable
	// work remains discoverable and the cursor progresses only after completion.
	authority.blockRefresh = false
	pages, attempted, retryable, err = sweep.runWithTimeout(context.Background(), authority, time.Second)
	if err != nil || pages != businessRefreshMaxPages || attempted != businessRefreshMaxPages || retryable != 0 {
		t.Fatalf("retry after timeout: pages=%d attempted=%d retryable=%d err=%v", pages, attempted, retryable, err)
	}
	if len(authority.cursors) != 1+businessRefreshMaxPages || authority.cursors[1] != "" || sweep.cursor != "next" {
		t.Fatalf("retry cursor sequence=%v saved=%q", authority.cursors, sweep.cursor)
	}
}
