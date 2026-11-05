// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestReadPeriod_ReadyStateClosedNative(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()
	anchor := time.Date(2026, 10, 1, 7, 0, 0, 0, time.UTC)
	scope := contract4paymentus.UsageScope{
		Mode: contract4paymentus.ModeTest, SpaceID: "space-a", ProductID: BusinessProjectProductID,
		PayerID: "space-a", ServiceID: BusinessProjectServiceID,
	}
	snapshot := validBusinessUsageTestSnapshot(t, contract4paymentus.DataTugBusinessUsagePricing(), anchor, anchor.AddDate(0, 1, 0))
	snapshot.Ref.Scope = scope
	initial := contract4paymentus.ServiceInitialServiceStart{
		Version: 1, Scope: contract4paymentus.ServicePurchaseScope{Mode: contract4paymentus.ModeTest, SpaceID: "space-a", ServiceID: BusinessProjectServiceID},
		PayerID: "space-a", InitiatingActorID: "buyer", LineageID: "original-lineage",
		QuoteID: "original-quote", QuoteFingerprint: "original-fingerprint", ProviderAccountID: "provider",
		CustomerID: "original-customer", SessionID: "original-session", SubscriptionID: "original-subscription",
		InvoiceID: "original-invoice", InvoiceLineID: "original-line", PaymentID: "original-payment",
		PriceID: "business-price", Currency: "eur", PaymentType: "new_subscription", ExecutionGeneration: 1,
		CashMinor: 19900, CashConfirmed: true, RefundsKnown: true, NoRefunds: true, DisputeResolved: true,
		AnchorUTC: anchor, InitialPeriodEndUTC: anchor.AddDate(0, 1, 0), ObservedAtUTC: anchor.Add(time.Minute),
	}
	initialReader := initialServiceStartReaderFunc(func(_ context.Context, _ dal.ReadTransaction, _ contract4paymentus.ServicePurchaseScope) (contract4paymentus.ServiceInitialServiceStart, error) {
		return initial, nil
	})
	periods := &businessUsagePeriodStateReader{states: map[contract4paymentus.UsagePeriodRef]contract4paymentus.UsagePeriodState{
		snapshot.Ref: {Snapshot: snapshot, DistinctMAU: 8, Closed: true},
	}}
	authority := &NativeBusinessUsagePeriodAuthority{mode: contract4paymentus.ModeTest, initialStarts: initialReader, periods: periods}
	service := &BusinessUsagePeriodService{db: db, authority: authority, periods: periods}

	checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(snapshot.Ref)
	*checkpoint = models4datatug.QueryActivityPeriodCheckpoint{
		Version: 1, Period: snapshot.Ref, Snapshot: snapshot, AnchorUTC: models4datatug.CanonicalQueryActivityTime(anchor),
		AnchorProofDigest: businessInitialStartDigest(initial), State: models4datatug.QueryActivityCheckpointReady,
		AcceptedCount: 8, DeliveredThrough: 8, UpdatedAtUTC: models4datatug.CanonicalQueryActivityTime(anchor.Add(time.Hour)),
	}
	if err := checkpoint.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, checkpointRecord)
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := service.readPeriod(ctx, snapshot.Ref); !errors.Is(err, ErrBusinessUsagePeriodUnavailable) {
		t.Fatalf("expected ErrBusinessUsagePeriodUnavailable for Closed state on Ready checkpoint, got %v", err)
	}
}

func TestReadPeriod_ClosingStateMismatchedClosure(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()
	anchor := time.Date(2026, 10, 1, 7, 0, 0, 0, time.UTC)
	scope := contract4paymentus.UsageScope{
		Mode: contract4paymentus.ModeTest, SpaceID: "space-a", ProductID: BusinessProjectProductID,
		PayerID: "space-a", ServiceID: BusinessProjectServiceID,
	}
	snapshot := validBusinessUsageTestSnapshot(t, contract4paymentus.DataTugBusinessUsagePricing(), anchor, anchor.AddDate(0, 1, 0))
	snapshot.Ref.Scope = scope
	initial := contract4paymentus.ServiceInitialServiceStart{
		Version: 1, Scope: contract4paymentus.ServicePurchaseScope{Mode: contract4paymentus.ModeTest, SpaceID: "space-a", ServiceID: BusinessProjectServiceID},
		PayerID: "space-a", InitiatingActorID: "buyer", LineageID: "original-lineage",
		QuoteID: "original-quote", QuoteFingerprint: "original-fingerprint", ProviderAccountID: "provider",
		CustomerID: "original-customer", SessionID: "original-session", SubscriptionID: "original-subscription",
		InvoiceID: "original-invoice", InvoiceLineID: "original-line", PaymentID: "original-payment",
		PriceID: "business-price", Currency: "eur", PaymentType: "new_subscription", ExecutionGeneration: 1,
		CashMinor: 19900, CashConfirmed: true, RefundsKnown: true, NoRefunds: true, DisputeResolved: true,
		AnchorUTC: anchor, InitialPeriodEndUTC: anchor.AddDate(0, 1, 0), ObservedAtUTC: anchor.Add(time.Minute),
	}
	initialReader := initialServiceStartReaderFunc(func(_ context.Context, _ dal.ReadTransaction, _ contract4paymentus.ServicePurchaseScope) (contract4paymentus.ServiceInitialServiceStart, error) {
		return initial, nil
	})
	closeReq := contract4paymentus.UsageCloseRequest{
		Ref: snapshot.Ref, CloseID: "req-1",
		Capacity:  contract4paymentus.UsageCapacityEvidence{Revision: "rev-1", Digest: strings.Repeat("c", 64)},
		BaseEvent: contract4paymentus.UsageBaseNone,
	}
	mismatchedClosure := contract4paymentus.UsagePeriodClose{
		Request: contract4paymentus.UsageCloseRequest{Ref: snapshot.Ref, CloseID: "req-mismatch"},
	}
	periods := &businessUsagePeriodStateReader{states: map[contract4paymentus.UsagePeriodRef]contract4paymentus.UsagePeriodState{
		snapshot.Ref: {Snapshot: snapshot, DistinctMAU: 8, Closed: true, Closure: mismatchedClosure},
	}}
	authority := &NativeBusinessUsagePeriodAuthority{mode: contract4paymentus.ModeTest, initialStarts: initialReader, periods: periods}
	service := &BusinessUsagePeriodService{db: db, authority: authority, periods: periods}

	checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(snapshot.Ref)
	*checkpoint = models4datatug.QueryActivityPeriodCheckpoint{
		Version: 1, Period: snapshot.Ref, Snapshot: snapshot, AnchorUTC: models4datatug.CanonicalQueryActivityTime(anchor),
		AnchorProofDigest: businessInitialStartDigest(initial), State: models4datatug.QueryActivityCheckpointClosing,
		CloseRequest: closeReq, AcceptedCount: 8, DeliveredThrough: 8,
		UpdatedAtUTC: models4datatug.CanonicalQueryActivityTime(anchor.Add(time.Hour)),
	}
	if err := checkpoint.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, checkpointRecord)
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := service.readPeriod(ctx, snapshot.Ref); !errors.Is(err, ErrBusinessUsagePeriodUnavailable) {
		t.Fatalf("expected ErrBusinessUsagePeriodUnavailable for mismatched closure on Closing checkpoint, got %v", err)
	}
}

func TestBusinessUsageCloseID_NilCheckpoint(t *testing.T) {
	if got := businessUsageCloseID(nil, contract4paymentus.UsageCloseRequest{}); got != "" {
		t.Fatalf("expected empty string for nil checkpoint, got %q", got)
	}
}

func TestPrepareClose_InvalidCloseIDInRequest(t *testing.T) {
	ctx := context.Background()
	f := newBusinessOpeningRecoveryFixture(t, true, false)
	checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(f.period.Ref)
	if err := f.db.Get(ctx, checkpointRecord); err != nil {
		t.Fatal(err)
	}
	checkpoint.State = models4datatug.QueryActivityCheckpointReady
	if err := f.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, checkpointRecord)
	}); err != nil {
		t.Fatal(err)
	}

	var terms BusinessUsageCloseTerms
	err := f.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		var readErr error
		terms, readErr = f.worker.periods.authority.closeTerms.ReadBusinessUsageCloseTerms(txCtx, tx, f.period)
		return readErr
	})
	if err != nil {
		t.Fatal(err)
	}
	req := contract4paymentus.UsageCloseRequest{
		Ref: f.period.Ref, Capacity: terms.Capacity, BaseEvent: terms.BaseEvent,
		BillMonthlyOverage: terms.BillMonthlyOverage, DiscountPercent: terms.DiscountPercent,
		CloseID: "invalid/close/id",
	}

	if err := f.worker.periods.prepareClose(ctx, req); !errors.Is(err, ErrBusinessUsagePeriodUnavailable) {
		t.Fatalf("expected ErrBusinessUsagePeriodUnavailable for invalid CloseID in prepareClose, got %v", err)
	}
}

func TestOpenCurrent_ConcurrentCheckpointMutation(t *testing.T) {
	ctx := context.Background()
	f := newBusinessOpeningRecoveryFixture(t, false, true)

	checkpointGetCount := 0
	f.worker.periods.db = sharedFaultDB{
		DB: f.db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &workerFaultTx{
				ReadwriteTransaction: tx,
				failGetRecord: func(r record.Record) error {
					if strings.Contains(r.Key().String(), models4datatug.QueryActivityPeriodCheckpointsCollection) {
						checkpointGetCount++
						if checkpointGetCount == 2 {
							return errors.New("simulated concurrent checkpoint read failure")
						}
					}
					return nil
				},
			}
		},
	}

	if _, err := f.worker.periods.OpenCurrent(ctx, f.period.Ref.Scope.SpaceID); !errors.Is(err, ErrBusinessUsagePeriodUnavailable) {
		t.Fatalf("expected ErrBusinessUsagePeriodUnavailable on concurrent checkpoint mutation, got %v", err)
	}
}
