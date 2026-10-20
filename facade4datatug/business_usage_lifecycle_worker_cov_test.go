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

type workerFaultTx struct {
	dal.ReadwriteTransaction
	failGetRecord func(r record.Record) error
	failSetRecord func(r record.Record) error
	failInsert    func(r record.Record) error
}

func (tx *workerFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.failGetRecord != nil {
		if err := tx.failGetRecord(r); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx *workerFaultTx) Set(ctx context.Context, r record.Record) error {
	if tx.failSetRecord != nil {
		if err := tx.failSetRecord(r); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}

func (tx *workerFaultTx) Insert(ctx context.Context, r record.Record, opts ...dal.InsertOption) error {
	if tx.failInsert != nil {
		if err := tx.failInsert(r); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, opts...)
}

func TestBusinessUsageLifecycleWorker_ResumeOpeningRefMismatch(t *testing.T) {
	ctx := context.Background()
	f := newBusinessOpeningRecoveryFixture(t, true, false)
	checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(f.period.Ref)
	if err := f.db.Get(ctx, checkpointRecord); err != nil || checkpoint.Validate() != nil {
		t.Fatalf("read source checkpoint: %+v / %v", checkpoint, err)
	}

	differentRef := f.period.Ref
	differentRef.PeriodID = "different-period"

	worker := &BusinessUsageLifecycleWorker{
		mode: contract4paymentus.ModeLive,
		now:  func() time.Time { return time.Now() },
		resumeOpeningHook: func(ctx context.Context, ref contract4paymentus.UsagePeriodRef) (contract4paymentus.UsagePeriodSnapshot, error) {
			return contract4paymentus.UsagePeriodSnapshot{Ref: differentRef}, nil
		},
	}

	result := BusinessUsageLifecycleResult{}
	err := worker.processCheckpoint(ctx, f.period.Ref.Scope.SpaceID, *checkpoint, 10, &result, map[string]bool{})
	if !errors.Is(err, ErrBusinessUsageLifecycleUnavailable) {
		t.Fatalf("expected ErrBusinessUsageLifecycleUnavailable, got %v", err)
	}
}

func TestBusinessUsageLifecycleWorker_CloseDueRefMismatch(t *testing.T) {
	ctx := context.Background()
	f := newBusinessOpeningRecoveryFixture(t, true, false)
	checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(f.period.Ref)
	if err := f.db.Get(ctx, checkpointRecord); err != nil || checkpoint.Validate() != nil {
		t.Fatalf("read source checkpoint: %+v / %v", checkpoint, err)
	}
	checkpoint.State = models4datatug.QueryActivityCheckpointReady
	if err := checkpoint.Validate(); err != nil {
		t.Fatal(err)
	}

	differentRef := f.period.Ref
	differentRef.PeriodID = "different-period"

	worker := &BusinessUsageLifecycleWorker{
		mode: contract4paymentus.ModeLive,
		now:  func() time.Time { return f.period.EndUTC.Add(BusinessUsageCloseGrace + time.Hour) },
		closeDueHook: func(ctx context.Context, ref contract4paymentus.UsagePeriodRef) (contract4paymentus.UsagePeriodClose, error) {
			return contract4paymentus.UsagePeriodClose{
				Period: contract4paymentus.UsagePeriodSnapshot{Ref: differentRef},
			}, nil
		},
	}

	result := BusinessUsageLifecycleResult{}
	err := worker.processCheckpoint(ctx, f.period.Ref.Scope.SpaceID, *checkpoint, 10, &result, map[string]bool{})
	if !errors.Is(err, ErrBusinessUsageLifecycleUnavailable) {
		t.Fatalf("expected ErrBusinessUsageLifecycleUnavailable, got %v", err)
	}
}

func TestBusinessUsageLifecycleWorker_SaveWorkerCursorFailures(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()

	worker := &BusinessUsageLifecycleWorker{
		mode: contract4paymentus.ModeLive,
		db:   db,
		now:  func() time.Time { return time.Now() },
	}

	// 1. tx.Get failure (line 342)
	injectedErr := errors.New("simulated state tx.Get failure")
	faultDB := sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &workerFaultTx{
				ReadwriteTransaction: tx,
				failGetRecord: func(r record.Record) error {
					if strings.Contains(r.Key().String(), "datatugBusinessUsageWorkerStates") {
						return injectedErr
					}
					return nil
				},
			}
		},
	}
	worker.db = faultDB
	if err := worker.saveWorkerCursor(ctx, true, "spaces/s1/ext/datatug/queryActivityPeriodCheckpoints/c1"); !errors.Is(err, injectedErr) {
		t.Fatalf("expected injectedErr, got %v", err)
	}

	// 2. Corrupt existing state mode (line 349)
	worker.db = db
	stateRecord, state := models4datatug.NewBusinessUsageWorkerStateRecord(contract4paymentus.ModeTest)
	state.Version = 1
	state.Mode = contract4paymentus.ModeTest
	state.UpdatedAtUTC = models4datatug.CanonicalQueryActivityTime(time.Now())
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, stateRecord)
	}); err != nil {
		t.Fatal(err)
	}

	// Overwrite record in live mode's path with test mode state
	liveRecord, liveState := models4datatug.NewBusinessUsageWorkerStateRecord(contract4paymentus.ModeLive)
	*liveState = *state
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, liveRecord)
	}); err != nil {
		t.Fatal(err)
	}

	if err := worker.saveWorkerCursor(ctx, true, "spaces/s1/ext/datatug/queryActivityPeriodCheckpoints/c1"); !errors.Is(err, ErrBusinessUsageLifecycleUnavailable) {
		t.Fatalf("expected ErrBusinessUsageLifecycleUnavailable, got %v", err)
	}
}

func TestBusinessUsageLifecycleWorker_RunCursorResetFailures(t *testing.T) {
	ctx := context.Background()

	// Line 125: len(checkpoints) == 0 && state.CheckpointAfterPath != "" and saveWorkerCursor fails
	f := newBusinessOpeningRecoveryFixture(t, true, false)
	workerStateRecord, workerState := models4datatug.NewBusinessUsageWorkerStateRecord(contract4paymentus.ModeLive)
	workerState.Version = 1
	workerState.Mode = contract4paymentus.ModeLive
	workerState.CheckpointAfterPath = "spaces/recovery-space/ext/datatug/" + models4datatug.QueryActivityPeriodCheckpointsCollection + "/checkpoint"
	workerState.UpdatedAtUTC = models4datatug.CanonicalQueryActivityTime(time.Now())
	if err := f.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, workerStateRecord)
	}); err != nil {
		t.Fatal(err)
	}

	injectedErr := errors.New("simulated saveWorkerCursor failure on reset")
	f.worker.db = sharedFaultDB{
		DB: f.db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &workerFaultTx{
				ReadwriteTransaction: tx,
				failSetRecord: func(r record.Record) error {
					if strings.Contains(r.Key().String(), "datatugBusinessUsageWorkerStates") {
						return injectedErr
					}
					return nil
				},
			}
		},
	}
	// Query returns 0 checkpoints
	f.worker.query = &lifecycleSequencedQueryExecutor{pages: [][]record.Record{nil}}
	if _, err := f.worker.Run(ctx, 10); !errors.Is(err, injectedErr) {
		t.Fatalf("expected injectedErr on checkpoint cursor reset, got %v", err)
	}

	// Line 132: state, err = w.readWorkerState(ctx) fails
	getInjectedErr := errors.New("simulated readWorkerState failure")
	readCount := 0
	f.worker.db = sharedFaultDB{
		DB: f.db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &workerFaultTx{
				ReadwriteTransaction: tx,
				failGetRecord: func(r record.Record) error {
					if strings.Contains(r.Key().String(), "datatugBusinessUsageWorkerStates") {
						readCount++
						if readCount == 2 {
							return getInjectedErr
						}
					}
					return nil
				},
			}
		},
	}
	f.worker.query = &lifecycleSequencedQueryExecutor{pages: [][]record.Record{nil}}
	// To avoid triggering line 125, clean workerState CheckpointAfterPath
	workerState.CheckpointAfterPath = ""
	_ = f.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, workerStateRecord)
	})
	if _, err := f.worker.Run(ctx, 10); !errors.Is(err, getInjectedErr) {
		t.Fatalf("expected getInjectedErr on readWorkerState, got %v", err)
	}

	// Line 172: len(pending) > 0 and saveWorkerCursor fails
	userID := "actor-a"
	activity := contract4paymentus.UsageActivity{
		Ref: f.period.Ref, SourceID: models4datatug.QueryActivitySourceID, EventID: "event-" + userID,
		UserID: userID, EvidenceDigest: strings.Repeat("b", 64), OccurredAtUTC: f.period.AnchorUTC.Add(time.Hour),
	}
	id := models4datatug.NewQueryActivityReceiptID(userID, f.period.Ref)
	pendingRecord, pending := models4datatug.NewQueryActivityPendingRecord(f.period.Ref.Scope.SpaceID, id)
	*pending = models4datatug.QueryActivityPending{
		Version:       1,
		ReceiptID:     id,
		SpaceID:       f.period.Ref.Scope.SpaceID,
		Period:        f.period.Ref,
		Activity:      activity,
		Sequence:      1,
		DeliveryState: models4datatug.QueryActivityPendingStatePending,
		UpdatedAtUTC:  f.period.AnchorUTC.Add(time.Hour),
	}
	f.worker.db = sharedFaultDB{
		DB: f.db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &workerFaultTx{
				ReadwriteTransaction: tx,
				failSetRecord: func(r record.Record) error {
					if strings.Contains(r.Key().String(), "datatugBusinessUsageWorkerStates") {
						return injectedErr
					}
					return nil
				},
			}
		},
	}
	f.worker.query = &lifecycleSequencedQueryExecutor{pages: [][]record.Record{
		nil,             // checkpoints
		{pendingRecord}, // pending
	}}
	if _, err := f.worker.Run(ctx, 10); !errors.Is(err, injectedErr) {
		t.Fatalf("expected injectedErr on pending cursor save, got %v", err)
	}

	// Line 177: len(pending) == 0 && state.PendingAfterPath != "" and saveWorkerCursor fails
	workerState.PendingAfterPath = "spaces/recovery-space/ext/datatug/" + models4datatug.QueryActivityPendingCollection + "/pending"
	_ = f.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, workerStateRecord)
	})
	f.worker.query = &lifecycleSequencedQueryExecutor{pages: [][]record.Record{
		nil, // checkpoints
		nil, // pending
	}}
	if _, err := f.worker.Run(ctx, 10); !errors.Is(err, injectedErr) {
		t.Fatalf("expected injectedErr on pending cursor reset, got %v", err)
	}
}

func TestBusinessUsageLifecycleWorker_DrainSpaceFailures(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()

	// Line 249: tx.Get on cursorRecord returns non-notFound error
	injectedErr := errors.New("simulated drain cursor tx.Get error")
	faultDB := sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &workerFaultTx{
				ReadwriteTransaction: tx,
				failGetRecord: func(r record.Record) error {
					if strings.Contains(r.Key().String(), "queryActivityDrainCursors") {
						return injectedErr
					}
					return nil
				},
			}
		},
	}
	worker := &BusinessUsageLifecycleWorker{
		mode: contract4paymentus.ModeLive,
		db:   faultDB,
		now:  func() time.Time { return time.Now() },
	}
	result := BusinessUsageLifecycleResult{}
	if err := worker.drainSpace(ctx, "space-1", 10, &result); !errors.Is(err, injectedErr) {
		t.Fatalf("expected injectedErr, got %v", err)
	}

	// Line 270: activity.Drain returns context.Canceled, and saveSpaceDrainCursor fails
	cursorRecord, cursor := models4datatug.NewQueryActivityDrainCursorRecord(contract4paymentus.ModeLive, "space-1")
	cursor.Version = 1
	cursor.Mode = contract4paymentus.ModeLive
	cursor.SpaceID = "space-1"
	cursor.UpdatedAtUTC = models4datatug.CanonicalQueryActivityTime(time.Now())
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, cursorRecord)
	}); err != nil {
		t.Fatal(err)
	}

	saveInjectedErr := errors.New("simulated saveSpaceDrainCursor error")
	worker.db = sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &workerFaultTx{
				ReadwriteTransaction: tx,
				failSetRecord: func(r record.Record) error {
					if strings.Contains(r.Key().String(), "queryActivityDrainCursors") {
						return saveInjectedErr
					}
					return nil
				},
			}
		},
	}
	worker.drainHook = func(ctx context.Context, spaceID string, req QueryActivityDrainRequest) (QueryActivityDrainResult, error) {
		return QueryActivityDrainResult{NextAfterID: strings.Repeat("a", 64)}, context.Canceled
	}
	if err := worker.drainSpace(ctx, "space-1", 10, &result); !errors.Is(err, saveInjectedErr) {
		t.Fatalf("expected saveInjectedErr, got %v", err)
	}

	// Line 281: activity.Drain succeeds, and saveSpaceDrainCursor fails
	worker.drainHook = func(ctx context.Context, spaceID string, req QueryActivityDrainRequest) (QueryActivityDrainResult, error) {
		return QueryActivityDrainResult{NextAfterID: strings.Repeat("a", 64)}, nil
	}
	if err := worker.drainSpace(ctx, "space-1", 10, &result); !errors.Is(err, saveInjectedErr) {
		t.Fatalf("expected saveInjectedErr on successful drain, got %v", err)
	}
}

func TestBusinessUsageLifecycleWorker_SaveSpaceDrainCursorFailures(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()

	// Line 291: tx.Get returns error other than not found
	injectedErr := errors.New("simulated save cursor tx.Get error")
	faultDB := sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &workerFaultTx{
				ReadwriteTransaction: tx,
				failGetRecord: func(r record.Record) error {
					if strings.Contains(r.Key().String(), "queryActivityDrainCursors") {
						return injectedErr
					}
					return nil
				},
			}
		},
	}
	worker := &BusinessUsageLifecycleWorker{
		mode: contract4paymentus.ModeLive,
		db:   faultDB,
		now:  func() time.Time { return time.Now() },
	}
	if err := worker.saveSpaceDrainCursor(ctx, "space-1", strings.Repeat("a", 64)); !errors.Is(err, injectedErr) {
		t.Fatalf("expected injectedErr, got %v", err)
	}

	// Line 301: Record exists but has mismatched SpaceID or Mode
	worker.db = db
	cursorRecord, cursor := models4datatug.NewQueryActivityDrainCursorRecord(contract4paymentus.ModeLive, "space-1")
	cursor.Version = 1
	cursor.Mode = contract4paymentus.ModeLive
	cursor.SpaceID = "other-space" // mismatch!
	cursor.UpdatedAtUTC = models4datatug.CanonicalQueryActivityTime(time.Now())
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, cursorRecord)
	}); err != nil {
		t.Fatal(err)
	}
	if err := worker.saveSpaceDrainCursor(ctx, "space-1", strings.Repeat("a", 64)); !errors.Is(err, ErrBusinessUsageLifecycleUnavailable) {
		t.Fatalf("expected ErrBusinessUsageLifecycleUnavailable, got %v", err)
	}
}

func TestBusinessUsageLifecycleWorker_ReadWorkerStateInsertFailure(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()

	// Line 329: tx.Insert returns error
	injectedErr := errors.New("simulated worker state tx.Insert error")
	faultDB := sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &workerFaultTx{
				ReadwriteTransaction: tx,
				failInsert: func(r record.Record) error {
					if strings.Contains(r.Key().String(), "datatugBusinessUsageWorkerStates") {
						return injectedErr
					}
					return nil
				},
			}
		},
	}
	worker := &BusinessUsageLifecycleWorker{
		mode: contract4paymentus.ModeLive,
		db:   faultDB,
		now:  func() time.Time { return time.Now() },
	}
	if _, err := worker.readWorkerState(ctx); !errors.Is(err, injectedErr) {
		t.Fatalf("expected injectedErr, got %v", err)
	}
}
