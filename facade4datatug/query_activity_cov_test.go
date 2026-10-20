// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
)

type qaHookDB struct {
	dal.DB
	onGet       func(key *record.Key) error
	onGetRecord func(r record.Record) error
	onInsert    func(key *record.Key) error
	onSet       func(key *record.Key) error
	onUpdate    func(key *record.Key) error
}

func (db qaHookDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(txCtx, qaHookTx{ReadwriteTransaction: tx, hook: db})
	}, options...)
}

type qaHookTx struct {
	dal.ReadwriteTransaction
	hook qaHookDB
}

func (tx qaHookTx) Get(ctx context.Context, r record.Record) error {
	if tx.hook.onGet != nil && r != nil && r.Key() != nil {
		if err := tx.hook.onGet(r.Key()); err != nil {
			return err
		}
	}
	if err := tx.ReadwriteTransaction.Get(ctx, r); err != nil {
		return err
	}
	if tx.hook.onGetRecord != nil && r != nil {
		return tx.hook.onGetRecord(r)
	}
	return nil
}

func (tx qaHookTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	if tx.hook.onInsert != nil && r != nil && r.Key() != nil {
		if err := tx.hook.onInsert(r.Key()); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, options...)
}

func (tx qaHookTx) Set(ctx context.Context, r record.Record) error {
	if tx.hook.onSet != nil && r != nil && r.Key() != nil {
		if err := tx.hook.onSet(r.Key()); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}

func (tx qaHookTx) Update(ctx context.Context, key *record.Key, values []update.Update, preconditions ...dal.Precondition) error {
	if tx.hook.onUpdate != nil && key != nil {
		if err := tx.hook.onUpdate(key); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Update(ctx, key, values, preconditions...)
}

type qaMockBindingReader struct {
	fn func(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string, at time.Time) (BusinessActivityBinding, error)
}

func (m qaMockBindingReader) ReadCurrentBusinessActivityBinding(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string, at time.Time) (BusinessActivityBinding, error) {
	return m.fn(ctx, tx, actorID, spaceID, projectID, at)
}

type qaMockLedger struct {
	contract4paymentus.UsageLedger
	admitFn func(ctx context.Context, activity contract4paymentus.UsageActivity) (contract4paymentus.UsageAdmission, error)
}

func (m qaMockLedger) Admit(ctx context.Context, activity contract4paymentus.UsageActivity) (contract4paymentus.UsageAdmission, error) {
	if m.admitFn != nil {
		return m.admitFn(ctx, activity)
	}
	return m.UsageLedger.Admit(ctx, activity)
}

type qaMockInbox struct {
	contract4paymentus.UsageCorrectionInbox
	recordLateFn func(ctx context.Context, activity contract4paymentus.UsageActivity) (contract4paymentus.UsageLateReceipt, error)
}

func (m qaMockInbox) RecordLate(ctx context.Context, activity contract4paymentus.UsageActivity) (contract4paymentus.UsageLateReceipt, error) {
	if m.recordLateFn != nil {
		return m.recordLateFn(ctx, activity)
	}
	return m.UsageCorrectionInbox.RecordLate(ctx, activity)
}

func TestQueryActivityDeliveryProofDigest_Coverage(t *testing.T) {
	if got := queryActivityDeliveryProofDigest(nil); got != "" {
		t.Fatalf("expected empty string for nil proof, got %q", got)
	}
	if got := queryActivityDeliveryProofDigest(func() {}); got != "" {
		t.Fatalf("expected empty string for unmarshalable proof, got %q", got)
	}
	if got := queryActivityDeliveryProofDigest("valid-proof"); got == "" {
		t.Fatal("expected non-empty digest for valid proof")
	}
}

func TestQueryActivity_IssueContextCoverage(t *testing.T) {
	f := newQueryActivityFixture(t)
	actorID := "actor-cov"
	projectID := "proj-cov"

	// 1. Validation error branches
	if _, err := (*QueryActivityService)(nil).IssueContext(f.ctx, actorID, "business-space", projectID); !errors.Is(err, ErrQueryActivityInvalid) {
		t.Fatalf("expected ErrQueryActivityInvalid for nil service, got %v", err)
	}
	if _, err := f.service.IssueContext(f.ctx, "", "business-space", projectID); !errors.Is(err, ErrQueryActivityInvalid) {
		t.Fatalf("expected ErrQueryActivityInvalid for empty actorID, got %v", err)
	}
	if _, err := f.service.IssueContext(f.ctx, actorID, "", projectID); !errors.Is(err, ErrQueryActivityInvalid) {
		t.Fatalf("expected ErrQueryActivityInvalid for empty spaceID, got %v", err)
	}
	if _, err := f.service.IssueContext(f.ctx, actorID, "business-space", ""); !errors.Is(err, ErrQueryActivityInvalid) {
		t.Fatalf("expected ErrQueryActivityInvalid for empty projectID, got %v", err)
	}
	sBadMode := *f.service
	sBadMode.mode = "invalid-mode"
	if _, err := sBadMode.IssueContext(f.ctx, actorID, "business-space", projectID); !errors.Is(err, ErrQueryActivityInvalid) {
		t.Fatalf("expected ErrQueryActivityInvalid for bad mode, got %v", err)
	}

	// 2. observedAt invalid time (lines 92-93)
	sBadTime := *f.service
	sBadTime.now = func() time.Time { return time.Time{} }
	if _, err := sBadTime.IssueContext(f.ctx, actorID, "business-space", projectID); !errors.Is(err, ErrQueryActivityUnavailable) {
		t.Fatalf("expected ErrQueryActivityUnavailable for bad time, got %v", err)
	}

	// 3. readActivityBinding error (lines 96-97)
	if _, err := f.service.IssueContext(f.ctx, "unseeded-actor", "business-space", projectID); err == nil {
		t.Fatal("expected error for unseeded grant")
	}

	// Seed valid grant
	f.seedGrant(actorID, projectID, true, true)

	// 4. tx.Get on contextRecord error (lines 106-107)
	sCtxGetErr := *f.service
	sCtxGetErr.db = qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityContextsCollection {
			return errors.New("context get fault")
		}
		return nil
	}}
	if _, err := sCtxGetErr.IssueContext(f.ctx, actorID, "business-space", projectID); err == nil {
		t.Fatal("expected error on context get failure")
	}

	// 5. tx.Get on quotaRecord error (lines 110-111)
	sQuotaGetErr := *f.service
	sQuotaGetErr.db = qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityContextQuotasCollection {
			return errors.New("quota get fault")
		}
		return nil
	}}
	if _, err := sQuotaGetErr.IssueContext(f.ctx, actorID, "business-space", projectID); err == nil {
		t.Fatal("expected error on quota get failure")
	}

	// 6. tx.Insert error on contextRecord (lines 167-168)
	sCtxInsErr := *f.service
	sCtxInsErr.db = qaHookDB{DB: f.db, onInsert: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityContextsCollection {
			return errors.New("context insert fault")
		}
		return nil
	}}
	if _, err := sCtxInsErr.IssueContext(f.ctx, actorID, "business-space", projectID); err == nil {
		t.Fatal("expected error on context insert failure")
	}

	// 7. tx.Insert error on quotaRecord (lines 177-178)
	sQuotaInsErr := *f.service
	sQuotaInsErr.db = qaHookDB{DB: f.db, onInsert: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityContextQuotasCollection {
			return errors.New("quota insert fault")
		}
		return nil
	}}
	if _, err := sQuotaInsErr.IssueContext(f.ctx, actorID, "business-space", projectID); err == nil {
		t.Fatal("expected error on quota insert failure")
	}

	// 8. Successful issue
	res, err := f.service.IssueContext(f.ctx, actorID, "business-space", projectID)
	if err != nil {
		t.Fatalf("successful issue failed: %v", err)
	}
	if res.ContextID == "" {
		t.Fatal("expected non-empty contextID")
	}

	// 9. Replay update: tx.Set on contextRecord error (lines 170-171)
	sCtxSetErr := *f.service
	sCtxSetErr.db = qaHookDB{DB: f.db, onSet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityContextsCollection {
			return errors.New("context set fault")
		}
		return nil
	}}
	if _, err := sCtxSetErr.IssueContext(f.ctx, actorID, "business-space", projectID); err == nil {
		t.Fatal("expected error on context set failure during replay")
	}

	// 10. Replay update: tx.Set on quotaRecord error (lines 174-175)
	sQuotaSetErr := *f.service
	sQuotaSetErr.db = qaHookDB{DB: f.db, onSet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityContextQuotasCollection {
			return errors.New("quota set fault")
		}
		return nil
	}}
	if _, err := sQuotaSetErr.IssueContext(f.ctx, actorID, "business-space", projectID); err == nil {
		t.Fatal("expected error on quota set failure during replay")
	}

	// 11. Replay with contextRecord mismatch (lines 131-132)
	ctxRec, _ := models4datatug.NewQueryActivityContextRecord("business-space", res.ContextID)
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, ctxRec.Key(), []update.Update{update.ByFieldPath([]string{"spaceID"}, "other-space")})
	})
	if _, err := f.service.IssueContext(f.ctx, actorID, "business-space", projectID); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict on context mismatch, got %v", err)
	}
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, ctxRec.Key(), []update.Update{update.ByFieldPath([]string{"spaceID"}, "business-space")})
	})

	// 12. Quota mismatch (lines 114-115)
	qRec, _ := models4datatug.NewQueryActivityContextQuotaRecord(actorID, f.period.Ref)
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, qRec.Key(), []update.Update{update.ByFieldPath([]string{"actorID"}, "other-actor")})
	})
	if _, err := f.service.IssueContext(f.ctx, actorID, "business-space", projectID); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict on quota mismatch, got %v", err)
	}
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, qRec.Key(), []update.Update{update.ByFieldPath([]string{"actorID"}, actorID)})
	})

	// 13. at.Before(activityContext.ExpiresAtUTC) false (lines 145-146)
	callsTime := 0
	sExpired := *f.service
	sExpired.now = func() time.Time {
		callsTime++
		if callsTime >= 3 {
			return f.now.Add(-time.Hour)
		}
		return f.now
	}
	if _, err := sExpired.IssueContext(f.ctx, actorID, "business-space", projectID); !errors.Is(err, ErrQueryActivityUnauthorized) {
		t.Fatalf("expected ErrQueryActivityUnauthorized on expired context, got %v", err)
	}
}

func TestQueryActivity_ReportCoverage(t *testing.T) {
	f := newQueryActivityFixture(t)
	actorID := "actor-rep-cov"
	projectID := "proj-rep-cov"
	f.seedGrant(actorID, projectID, true, true)
	issued := f.issue(actorID, projectID)

	validReport := QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit}

	// 1. Validation errors (lines 191-194)
	if _, err := (*QueryActivityService)(nil).Report(f.ctx, actorID, "business-space", validReport); !errors.Is(err, ErrQueryActivityInvalid) {
		t.Fatalf("expected ErrQueryActivityInvalid for nil service, got %v", err)
	}
	if _, err := f.service.Report(f.ctx, "", "business-space", validReport); !errors.Is(err, ErrQueryActivityInvalid) {
		t.Fatalf("expected ErrQueryActivityInvalid for empty actorID, got %v", err)
	}
	if _, err := f.service.Report(f.ctx, actorID, "", validReport); !errors.Is(err, ErrQueryActivityInvalid) {
		t.Fatalf("expected ErrQueryActivityInvalid for empty spaceID, got %v", err)
	}
	badReport := validReport
	badReport.ContextID = ""
	if _, err := f.service.Report(f.ctx, actorID, "business-space", badReport); !errors.Is(err, ErrQueryActivityInvalid) {
		t.Fatalf("expected ErrQueryActivityInvalid for empty contextID, got %v", err)
	}
	badReport = validReport
	badReport.OperationID = ""
	if _, err := f.service.Report(f.ctx, actorID, "business-space", badReport); !errors.Is(err, ErrQueryActivityInvalid) {
		t.Fatalf("expected ErrQueryActivityInvalid for empty opID, got %v", err)
	}
	badReport = validReport
	badReport.Kind = "invalid-kind"
	if _, err := f.service.Report(f.ctx, actorID, "business-space", badReport); !errors.Is(err, ErrQueryActivityInvalid) {
		t.Fatalf("expected ErrQueryActivityInvalid for invalid kind, got %v", err)
	}

	// 2. observedAt invalid (lines 198-199)
	sBadTime := *f.service
	sBadTime.now = func() time.Time { return time.Time{} }
	if _, err := sBadTime.Report(f.ctx, actorID, "business-space", validReport); !errors.Is(err, ErrQueryActivityUnavailable) {
		t.Fatalf("expected ErrQueryActivityUnavailable for bad time, got %v", err)
	}

	// 3. tx.Get on contextRecord non-notFound error (lines 206)
	sCtxGetErr := *f.service
	sCtxGetErr.db = qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityContextsCollection {
			return errors.New("ctx get err")
		}
		return nil
	}}
	if _, err := sCtxGetErr.Report(f.ctx, actorID, "business-space", validReport); err == nil {
		t.Fatal("expected error on context get failure")
	}

	// 4. tx.Get on receiptRecord error (lines 230-231)
	sRecGetErr := *f.service
	sRecGetErr.db = qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityReceiptsCollection {
			return errors.New("receipt get err")
		}
		return nil
	}}
	if _, err := sRecGetErr.Report(f.ctx, actorID, "business-space", validReport); err == nil {
		t.Fatal("expected error on receipt get failure")
	}

	// 5. tx.Get on quotaRecord error (lines 234-235)
	sQuotaGetErr := *f.service
	sQuotaGetErr.db = qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityContextQuotasCollection {
			return errors.New("quota get err")
		}
		return nil
	}}
	if _, err := sQuotaGetErr.Report(f.ctx, actorID, "business-space", validReport); err == nil {
		t.Fatal("expected error on quota get failure")
	}

	// 6. tx.Get on sequenceRecord non-notFound error (line 295)
	sSeqGetErr := *f.service
	sSeqGetErr.db = qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityPeriodSequencesCollection {
			return errors.New("seq get err")
		}
		return nil
	}}
	if _, err := sSeqGetErr.Report(f.ctx, actorID, "business-space", validReport); err == nil {
		t.Fatal("expected error on sequence get failure")
	}

	// 7. sequenceRecord already exists (lines 297-298)
	seqRec, seqVal := models4datatug.NewQueryActivityPeriodSequenceRecord(f.period.Ref, 1)
	*seqVal = models4datatug.QueryActivityPeriodSequence{
		Version: 1, Period: f.period.Ref, Sequence: 1, ReceiptID: "rec-1", ActivityDigest: strings.Repeat("a", 64), DeliveryState: models4datatug.QueryActivitySequencePending,
	}
	if err := f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, seqRec)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Report(f.ctx, actorID, "business-space", validReport); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict when sequence exists, got %v", err)
	}
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, seqRec.Key())
	})

	// 8. tx.Insert errors on receipt/pending/sequence and tx.Set on checkpoint/quota (lines 318-335)
	sRecInsErr := *f.service
	sRecInsErr.db = qaHookDB{DB: f.db, onInsert: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityReceiptsCollection {
			return errors.New("receipt insert err")
		}
		return nil
	}}
	if _, err := sRecInsErr.Report(f.ctx, actorID, "business-space", validReport); err == nil {
		t.Fatal("expected error on receipt insert failure")
	}

	sPendingInsErr := *f.service
	sPendingInsErr.db = qaHookDB{DB: f.db, onInsert: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityPendingCollection {
			return errors.New("pending insert err")
		}
		return nil
	}}
	if _, err := sPendingInsErr.Report(f.ctx, actorID, "business-space", validReport); err == nil {
		t.Fatal("expected error on pending insert failure")
	}

	sSeqInsErr := *f.service
	sSeqInsErr.db = qaHookDB{DB: f.db, onInsert: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityPeriodSequencesCollection {
			return errors.New("seq insert err")
		}
		return nil
	}}
	if _, err := sSeqInsErr.Report(f.ctx, actorID, "business-space", validReport); err == nil {
		t.Fatal("expected error on sequence insert failure")
	}

	sChkSetErr := *f.service
	sChkSetErr.db = qaHookDB{DB: f.db, onSet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityPeriodCheckpointsCollection {
			return errors.New("checkpoint set err")
		}
		return nil
	}}
	if _, err := sChkSetErr.Report(f.ctx, actorID, "business-space", validReport); err == nil {
		t.Fatal("expected error on checkpoint set failure")
	}

	// 9. Successful report
	if _, err := f.service.Report(f.ctx, actorID, "business-space", validReport); err != nil {
		t.Fatalf("successful report failed: %v", err)
	}

	// 10. Replay with operationID match but contextID mismatch (lines 257-258)
	projectID2 := "proj-rep-cov-2"
	f.seedGrant(actorID, projectID2, true, true)
	issued2 := f.issue(actorID, projectID2)
	diffContextReport := validReport
	diffContextReport.ContextID = issued2.ContextID
	if _, err := f.service.Report(f.ctx, actorID, "business-space", diffContextReport); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict on context mismatch replay, got %v", err)
	}
	diffKindReport := validReport
	diffKindReport.Kind = models4datatug.QueryActivityExecutionDispatched
	if _, err := f.service.Report(f.ctx, actorID, "business-space", diffKindReport); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict on kind mismatch replay, got %v", err)
	}

	// 11. Replay with receipt.ActorID mismatch (line 254)
	recRec, _ := models4datatug.NewQueryActivityReceiptRecord(actorID, f.period.Ref)
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, recRec.Key(), []update.Update{update.ByFieldPath([]string{"actorID"}, "mismatched")})
	})
	if _, err := f.service.Report(f.ctx, actorID, "business-space", validReport); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict on receipt actor mismatch, got %v", err)
	}
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, recRec.Key(), []update.Update{update.ByFieldPath([]string{"actorID"}, actorID)})
	})

	// 12. Checkpoint acceptedCount max int (lines 289-290)
	chkRec, _ := models4datatug.NewQueryActivityPeriodCheckpointRecord(f.period.Ref)
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, chkRec.Key(), []update.Update{update.ByFieldPath([]string{"acceptedCount"}, int64(math.MaxInt64))})
	})
	report2 := QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-max", Kind: models4datatug.QueryActivityEdit}
	// Need fresh actor to avoid receiptExists branch
	actorMax := "actor-max"
	f.seedGrant(actorMax, projectID, true, true)
	issuedMax := f.issue(actorMax, projectID)
	reportMax := QueryActivityReport{ContextID: issuedMax.ContextID, OperationID: "op-max", Kind: models4datatug.QueryActivityEdit}
	if _, err := f.service.Report(f.ctx, actorMax, "business-space", reportMax); !errors.Is(err, ErrQueryActivityUnavailable) {
		t.Fatalf("expected ErrQueryActivityUnavailable on max accepted count, got %v", err)
	}
	_ = report2
}

func TestQueryActivity_DeliverCoverage(t *testing.T) {
	f := newQueryActivityFixture(t)
	actorID := "actor-del-cov"
	projectID := "proj-del-cov"
	f.seedGrant(actorID, projectID, true, true)
	issued := f.issue(actorID, projectID)

	rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-del", Kind: models4datatug.QueryActivityEdit})
	if err != nil {
		t.Fatalf("report failed: %v", err)
	}
	receiptID := rep.ReceiptID

	// 1. Validation errors (lines 347-350)
	if err := (*QueryActivityService)(nil).Deliver(f.ctx, "business-space", receiptID); !errors.Is(err, ErrQueryActivityUnavailable) {
		t.Fatalf("expected ErrQueryActivityUnavailable for nil service, got %v", err)
	}
	if err := f.service.Deliver(f.ctx, "", receiptID); !errors.Is(err, ErrQueryActivityUnavailable) {
		t.Fatalf("expected ErrQueryActivityUnavailable for empty spaceID, got %v", err)
	}
	if err := f.service.Deliver(f.ctx, "business-space", ""); !errors.Is(err, ErrQueryActivityUnavailable) {
		t.Fatalf("expected ErrQueryActivityUnavailable for empty receiptID, got %v", err)
	}

	// 2. tx.Get on pendingRecord non-notFound error (line 359)
	sPendingGetErr := *f.service
	sPendingGetErr.db = qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityPendingCollection {
			return errors.New("pending get err")
		}
		return nil
	}}
	if err := sPendingGetErr.Deliver(f.ctx, "business-space", receiptID); err == nil {
		t.Fatal("expected error on pending get failure")
	}

	// 3. stored.SpaceID mismatch (line 362)
	pendingRec, _ := models4datatug.NewQueryActivityPendingRecord("business-space", receiptID)
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, pendingRec.Key(), []update.Update{update.ByFieldPath([]string{"spaceID"}, "other-space")})
	})
	if err := f.service.Deliver(f.ctx, "business-space", receiptID); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict on stored space mismatch, got %v", err)
	}
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, pendingRec.Key(), []update.Update{update.ByFieldPath([]string{"spaceID"}, "business-space")})
	})

	// 4. checkpoint missing/error (line 368)
	sChkGetErr := *f.service
	sChkGetErr.db = qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityPeriodCheckpointsCollection {
			return errors.New("checkpoint get err")
		}
		return nil
	}}
	if err := sChkGetErr.Deliver(f.ctx, "business-space", receiptID); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict on checkpoint get error, got %v", err)
	}

	// 5. sequence missing/error (line 373)
	sSeqGetErr := *f.service
	sSeqGetErr.db = qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityPeriodSequencesCollection {
			return errors.New("sequence get err")
		}
		return nil
	}}
	if err := sSeqGetErr.Deliver(f.ctx, "business-space", receiptID); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict on sequence get error, got %v", err)
	}

	// 6. tx.Get on receiptRecord error (line 388)
	sRecGetErr := *f.service
	sRecGetErr.db = qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityReceiptsCollection {
			return errors.New("receipt get err")
		}
		return nil
	}}
	if err := sRecGetErr.Deliver(f.ctx, "business-space", receiptID); err == nil {
		t.Fatal("expected error on receipt get failure")
	}

	// 7. checkpoint.State != Ready (line 384)
	chkRec, _ := models4datatug.NewQueryActivityPeriodCheckpointRecord(f.period.Ref)
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, chkRec.Key(), []update.Update{update.ByFieldPath([]string{"state"}, models4datatug.QueryActivityCheckpointClosed)})
	})
	if err := f.service.Deliver(f.ctx, "business-space", receiptID); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict when checkpoint is closed, got %v", err)
	}
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, chkRec.Key(), []update.Update{update.ByFieldPath([]string{"state"}, models4datatug.QueryActivityCheckpointReady)})
	})

	// 8. receipt.Validate() != nil || receipt.Activity != stored.Activity (line 391)
	recRec, _ := models4datatug.NewQueryActivityReceiptRecord(actorID, f.period.Ref)
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, recRec.Key(), []update.Update{update.ByFieldPath([]string{"spaceID"}, "other-space")})
	})
	if err := f.service.Deliver(f.ctx, "business-space", receiptID); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict on receipt space mismatch, got %v", err)
	}
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, recRec.Key(), []update.Update{update.ByFieldPath([]string{"spaceID"}, "business-space")})
	})

	// 9. sequence.DeliveryState != Pending (line 394)
	seqRec, _ := models4datatug.NewQueryActivityPeriodSequenceRecord(f.period.Ref, 1)
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, seqRec.Key(), []update.Update{update.ByFieldPath([]string{"deliveryState"}, models4datatug.QueryActivitySequenceDelivered)})
	})
	if err := f.service.Deliver(f.ctx, "business-space", receiptID); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict on sequence deliveryState mismatch, got %v", err)
	}
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, seqRec.Key(), []update.Update{update.ByFieldPath([]string{"deliveryState"}, models4datatug.QueryActivitySequencePending)})
	})

	// 10. stored.Attempts == math.MaxInt64 (lines 397)
	sMaxAttempts := *f.service
	sMaxAttempts.db = qaHookDB{DB: f.db, onGetRecord: func(r record.Record) error {
		if r.Key().Collection() == models4datatug.QueryActivityPendingCollection {
			p := r.Data().(*models4datatug.QueryActivityPending)
			p.Attempts = math.MaxInt64
		}
		return nil
	}}
	if err := sMaxAttempts.Deliver(f.ctx, "business-space", receiptID); !errors.Is(err, ErrQueryActivityUnavailable) {
		t.Fatalf("expected ErrQueryActivityUnavailable on max attempts, got %v", err)
	}

	// 11. Second tx errors: tx.Set on pending/sequence/checkpoint (lines 503-508)
	callsSet := 0
	sSetErr := *f.service
	sSetErr.db = qaHookDB{DB: f.db, onSet: func(k *record.Key) error {
		// First tx sets pendingRecord once (line 405). Fail on second tx sets!
		callsSet++
		if callsSet > 1 {
			return errors.New("second tx set fault")
		}
		return nil
	}}
	if err := sSetErr.Deliver(f.ctx, "business-space", receiptID); err == nil {
		t.Fatal("expected error when second tx set fails")
	}

	// 12. Successful deliver
	if err := f.service.Deliver(f.ctx, "business-space", receiptID); err != nil {
		t.Fatalf("successful deliver failed: %v", err)
	}

	// 13. Replay already delivered (lines 410-412)
	if err := f.service.Deliver(f.ctx, "business-space", receiptID); err != nil {
		t.Fatalf("idempotent deliver replay failed: %v", err)
	}

	// 14. Replay with sequence mismatch when stored is delivered (line 377)
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, seqRec.Key(), []update.Update{update.ByFieldPath([]string{"deliveryState"}, models4datatug.QueryActivitySequencePending)})
	})
	if err := f.service.Deliver(f.ctx, "business-space", receiptID); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict on delivered sequence mismatch, got %v", err)
	}
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, seqRec.Key(), []update.Update{update.ByFieldPath([]string{"deliveryState"}, models4datatug.QueryActivitySequenceDelivered)})
	})
}

func TestQueryActivity_AdvanceDeliveryWatermarkCoverage(t *testing.T) {
	f := newQueryActivityFixture(t)

	// 1. Checkpoint not found (line 518)
	badPeriod := f.period.Ref
	badPeriod.PeriodID = "non-existent"
	if err := f.service.advanceDeliveryWatermark(f.ctx, badPeriod); !errors.Is(err, ErrQueryActivityConflict) {
		t.Fatalf("expected ErrQueryActivityConflict for bad checkpoint, got %v", err)
	}

	// 2. Checkpoint Closed and deliveredThrough == acceptedCount (line 522-523)
	chkRec, chkVal := models4datatug.NewQueryActivityPeriodCheckpointRecord(f.period.Ref)
	if err := f.db.Get(f.ctx, chkRec); err != nil {
		t.Fatal(err)
	}
	chkVal.State = models4datatug.QueryActivityCheckpointClosed
	chkVal.AcceptedCount = 5
	chkVal.DeliveredThrough = 5
	chkVal.CloseRequest = contract4paymentus.UsageCloseRequest{
		Ref:       f.period.Ref,
		CloseID:   "close-1",
		BaseEvent: contract4paymentus.UsageBaseNone,
		Capacity: contract4paymentus.UsageCapacityEvidence{
			Revision: "rev-1",
			Digest:   strings.Repeat("b", 64),
		},
	}
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, chkRec)
	})
	if err := f.service.advanceDeliveryWatermark(f.ctx, f.period.Ref); err != nil {
		t.Fatalf("expected nil when closed and fully delivered, got %v", err)
	}

	// 3. Restore checkpoint to Ready
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		chkVal.State = models4datatug.QueryActivityCheckpointReady
		chkVal.AcceptedCount = 0
		chkVal.DeliveredThrough = 0
		chkVal.CloseRequest = contract4paymentus.UsageCloseRequest{}
		return tx.Set(txCtx, chkRec)
	})
}

func TestQueryActivity_AdvanceDeliveredSequenceBranches(t *testing.T) {
	f := newQueryActivityFixture(t)
	chk := &models4datatug.QueryActivityPeriodCheckpoint{
		Period: f.period.Ref, AcceptedCount: 2, DeliveredThrough: 0,
	}

	// 1. tx.Get(sequenceRecord) returns isNotFound (line 553)
	err := f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		through, err := advanceDeliveredQueryActivitySequence(txCtx, tx, chk, nil, nil)
		if err != nil || through != 0 {
			t.Fatalf("expected through=0, nil error; got %d, %v", through, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 2. tx.Get(sequenceRecord) returns non-notFound error (line 555)
	sHook := qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityPeriodSequencesCollection {
			return errors.New("seq get fault")
		}
		return nil
	}}
	err = sHook.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := advanceDeliveredQueryActivitySequence(txCtx, tx, chk, nil, nil)
		if err == nil {
			t.Fatal("expected error on sequence get fault")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed sequenceRecord 1 with invalid data to hit line 559
	seqRec, seqVal := models4datatug.NewQueryActivityPeriodSequenceRecord(f.period.Ref, 1)
	*seqVal = models4datatug.QueryActivityPeriodSequence{
		Version:        1,
		Period:         f.period.Ref,
		Sequence:       99, // sequence != next
		ReceiptID:      "rec-1",
		ActivityDigest: strings.Repeat("a", 64),
		DeliveryState:  models4datatug.QueryActivitySequencePending,
	}
	_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, seqRec)
	})
	err = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := advanceDeliveredQueryActivitySequence(txCtx, tx, chk, nil, nil)
		if !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on sequence mismatch, got %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed valid sequence 1, now pendingRecord isNotFound (line 564)
	seqVal.Sequence = 1
	seqVal.ReceiptID = "rec-1"
	seqVal.ActivityDigest = strings.Repeat("a", 64)
	seqVal.DeliveryState = models4datatug.QueryActivitySequenceDelivered
	seqVal.DeliveryProofDigest = strings.Repeat("b", 64)
	seqVal.DeliveredAtUTC = f.now
	if err := f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, seqRec)
	}); err != nil {
		t.Fatal(err)
	}
	err = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		through, err := advanceDeliveredQueryActivitySequence(txCtx, tx, chk, nil, nil)
		if err != nil || through != 0 {
			t.Fatalf("expected through=0 when pending is not found, got %d, %v", through, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// pendingRecord get returns non-notFound error (line 566)
	sPendingHook := qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.QueryActivityPendingCollection {
			return errors.New("pending get fault")
		}
		return nil
	}}
	err = sPendingHook.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := advanceDeliveredQueryActivitySequence(txCtx, tx, chk, nil, nil)
		if err == nil {
			t.Fatal("expected error on pending get fault")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestQueryActivity_EdgeBranches(t *testing.T) {
	// 1. IssueContext: activityContext.Validate() != nil (line 126)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-1"
		projectID := "proj-edge-1"
		f.seedGrant(actorID, projectID, true, true)
		sMockBinding := *f.service
		sMockBinding.binding = qaMockBindingReader{
			fn: func(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string, at time.Time) (BusinessActivityBinding, error) {
				b := f.binding()
				b.Period.PeriodID = "" // causes validActivityPeriod to fail in Validate()
				return b, nil
			},
		}
		if _, err := sMockBinding.IssueContext(f.ctx, actorID, "business-space", projectID); !errors.Is(err, ErrQueryActivityUnavailable) {
			t.Fatalf("expected ErrQueryActivityUnavailable on invalid context validation, got %v", err)
		}
	}

	// 2. IssueContext: existing context re-validate fails (line 141)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-2"
		projectID := "proj-edge-2"
		f.seedGrant(actorID, projectID, true, true)
		sFirst := *f.service
		t0 := f.period.StartUTC.Add(2 * time.Hour)
		sFirst.now = func() time.Time { return t0 }
		if _, err := sFirst.IssueContext(f.ctx, actorID, "business-space", projectID); err != nil {
			t.Fatal(err)
		}

		// Now second issue at earlier time t1, but grant PaidUntilUTC is between t1 and t0
		t1 := f.period.StartUTC.Add(30 * time.Minute)
		sSecond := *f.service
		sSecond.now = func() time.Time { return t1 }
		paidUntil := f.period.StartUTC.Add(time.Hour)
		key := queryActivityGrantKey(actorID, "business-space", projectID)
		grant := queryActivityGrantRecord{ActorID: actorID, SpaceID: "business-space", ProjectID: projectID, Active: true, QueryUseAllowed: true, Binding: f.binding()}
		grant.Binding.PaidUntilUTC = paidUntil
		if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, record.NewRecordWithData(key, &grant))
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := sSecond.IssueContext(f.ctx, actorID, "business-space", projectID); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on invalid context re-validation, got %v", err)
		}
	}

	// 3. IssueContext: quota.Validate() != nil (line 164)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-3"
		projectID := "proj-edge-3"
		f.seedGrant(actorID, projectID, true, true)
		if _, err := f.service.IssueContext(f.ctx, actorID, "business-space", projectID); err != nil {
			t.Fatal(err)
		}
		sQuotaErr := *f.service
		sQuotaErr.db = qaHookDB{DB: f.db, onGetRecord: func(r record.Record) error {
			if r.Key().Collection() == models4datatug.QueryActivityContextQuotasCollection {
				q := r.Data().(*models4datatug.QueryActivityContextQuota)
				q.ReportsInWindow = 1
				q.ReportWindowStartUTC = time.Time{}
			}
			return nil
		}}
		if _, err := sQuotaErr.IssueContext(f.ctx, actorID, "business-space", projectID); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on invalid quota, got %v", err)
		}
	}

	// 4. Report: finalActivityAt error (lines 217, 242)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-4"
		projectID := "proj-edge-4"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		validReport := QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit}

		// Line 217: finalActivityAt fails on 2nd call to s.now
		calls := 0
		sNowErr1 := *f.service
		sNowErr1.now = func() time.Time {
			calls++
			if calls == 2 {
				return f.now.Add(-time.Hour)
			}
			return f.now
		}
		if _, err := sNowErr1.Report(f.ctx, actorID, "business-space", validReport); !errors.Is(err, ErrQueryActivityUnauthorized) {
			t.Fatalf("expected ErrQueryActivityUnauthorized on finalActivityAt error (line 217), got %v", err)
		}

		// Line 242: finalActivityAt fails on 3rd call to s.now
		calls = 0
		sNowErr2 := *f.service
		sNowErr2.now = func() time.Time {
			calls++
			if calls == 3 {
				return f.now.Add(-time.Hour)
			}
			return f.now
		}
		if _, err := sNowErr2.Report(f.ctx, actorID, "business-space", validReport); !errors.Is(err, ErrQueryActivityUnauthorized) {
			t.Fatalf("expected ErrQueryActivityUnauthorized on finalActivityAt error (line 242), got %v", err)
		}
	}

	// 5. Report: quotaRecord.Exists() && quota.ActorID mismatch (line 238)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-5"
		projectID := "proj-edge-5"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		validReport := QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit}

		qRec, qVal := models4datatug.NewQueryActivityContextQuotaRecord(actorID, f.period.Ref)
		*qVal = models4datatug.QueryActivityContextQuota{
			Version: 1, ActorID: "wrong-actor", Period: f.period.Ref,
		}
		_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(txCtx, qRec)
		})
		if _, err := f.service.Report(f.ctx, actorID, "business-space", validReport); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on quota actor mismatch, got %v", err)
		}
	}

	// 6. Report: receiptRecord.Exists() but quota.Validate() fails (line 263) and tx.Insert quota (line 268)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-6"
		projectID := "proj-edge-6"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		validReport := QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit}
		_, err := f.service.Report(f.ctx, actorID, "business-space", validReport)
		if err != nil {
			t.Fatal(err)
		}

		// Line 268: delete quotaRecord, re-report with receipt existing -> hits tx.Insert(quotaRecord)
		qRec, _ := models4datatug.NewQueryActivityContextQuotaRecord(actorID, f.period.Ref)
		_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(txCtx, qRec.Key())
		})
		repRes, err := f.service.Report(f.ctx, actorID, "business-space", validReport)
		if err != nil || !repRes.Accepted {
			t.Fatalf("expected accepted report on quota insert, got %+v, %v", repRes, err)
		}

		// Line 263: set invalid ContextWindowStartUTC on quota with ContextsInWindow > 0
		_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Update(txCtx, qRec.Key(), []update.Update{
				update.ByFieldPath([]string{"contextsInWindow"}, int64(1)),
				update.ByFieldPath([]string{"contextWindowStartUTC"}, time.Time{}),
			})
		})
		if _, err := f.service.Report(f.ctx, actorID, "business-space", validReport); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on quota validate error, got %v", err)
		}
	}

	// 7. Report: checkpoint.AcceptedCount == math.MaxInt64 (line 290)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-7"
		projectID := "proj-edge-7"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		validReport := QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit}

		sMaxChk := *f.service
		sMaxChk.db = qaHookDB{DB: f.db, onGetRecord: func(r record.Record) error {
			if r.Key().Collection() == models4datatug.QueryActivityPeriodCheckpointsCollection {
				c := r.Data().(*models4datatug.QueryActivityPeriodCheckpoint)
				c.AcceptedCount = math.MaxInt64
			}
			return nil
		}}
		if _, err := sMaxChk.Report(f.ctx, actorID, "business-space", validReport); !errors.Is(err, ErrQueryActivityUnavailable) {
			t.Fatalf("expected ErrQueryActivityUnavailable on max checkpoint, got %v", err)
		}
	}

	// 8. Deliver: ledger.Admit error (line 435) and mismatched admission (line 430)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-8"
		projectID := "proj-edge-8"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}

		// Line 435: ledger.Admit returns generic error
		sAdmitErr := *f.service
		sAdmitErr.ledger = qaMockLedger{
			UsageLedger: f.ledger,
			admitFn: func(ctx context.Context, activity contract4paymentus.UsageActivity) (contract4paymentus.UsageAdmission, error) {
				return contract4paymentus.UsageAdmission{}, errors.New("admit fail")
			},
		}
		if err := sAdmitErr.Deliver(f.ctx, "business-space", rep.ReceiptID); err == nil {
			t.Fatal("expected error on admit failure")
		}

		// Line 430: ledger.Admit returns mismatched activity
		sAdmitMismatch := *f.service
		sAdmitMismatch.ledger = qaMockLedger{
			UsageLedger: f.ledger,
			admitFn: func(ctx context.Context, activity contract4paymentus.UsageActivity) (contract4paymentus.UsageAdmission, error) {
				return contract4paymentus.UsageAdmission{
					Activity:      contract4paymentus.UsageActivity{SourceID: "mismatched-source"},
					AcceptedAtUTC: f.now,
				}, nil
			},
		}
		if err := sAdmitMismatch.Deliver(f.ctx, "business-space", rep.ReceiptID); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on mismatched admission, got %v", err)
		}
	}

	// 9. Deliver: period closed with UsageLateAlreadyAdmitted (line 423) and invalid late (line 425)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-9"
		projectID := "proj-edge-9"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}

		// Line 425: invalid late receipt kind
		sLateInvalid := *f.service
		sLateInvalid.ledger = qaMockLedger{
			UsageLedger: f.ledger,
			admitFn: func(ctx context.Context, activity contract4paymentus.UsageActivity) (contract4paymentus.UsageAdmission, error) {
				return contract4paymentus.UsageAdmission{}, contract4paymentus.ErrUsagePeriodClosed
			},
		}
		sLateInvalid.corrections = qaMockInbox{
			UsageCorrectionInbox: f.service.corrections,
			recordLateFn: func(ctx context.Context, activity contract4paymentus.UsageActivity) (contract4paymentus.UsageLateReceipt, error) {
				return contract4paymentus.UsageLateReceipt{Kind: "unknown-kind"}, nil
			},
		}
		if err := sLateInvalid.Deliver(f.ctx, "business-space", rep.ReceiptID); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on invalid late kind, got %v", err)
		}

		// Line 423: UsageLateAlreadyAdmitted
		sLateAlready := *f.service
		sLateAlready.ledger = qaMockLedger{
			UsageLedger: f.ledger,
			admitFn: func(ctx context.Context, activity contract4paymentus.UsageActivity) (contract4paymentus.UsageAdmission, error) {
				return contract4paymentus.UsageAdmission{}, contract4paymentus.ErrUsagePeriodClosed
			},
		}
		sLateAlready.corrections = qaMockInbox{
			UsageCorrectionInbox: f.service.corrections,
			recordLateFn: func(ctx context.Context, activity contract4paymentus.UsageActivity) (contract4paymentus.UsageLateReceipt, error) {
				return contract4paymentus.UsageLateReceipt{
					Kind: contract4paymentus.UsageLateAlreadyAdmitted,
					Admission: contract4paymentus.UsageAdmission{
						Activity:      activity,
						AcceptedAtUTC: f.now,
					},
				}, nil
			},
		}
		if err := sLateAlready.Deliver(f.ctx, "business-space", rep.ReceiptID); err != nil {
			t.Fatalf("expected success with UsageLateAlreadyAdmitted, got %v", err)
		}
	}

	// 10. Deliver: second tx stored.SpaceID mismatch (line 447) and sequence.ReceiptID mismatch (line 458)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-10"
		projectID := "proj-edge-10"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}

		// Line 447: stored.SpaceID mismatch in second tx
		callsPendingGet := 0
		sTx2PendingMismatch := *f.service
		sTx2PendingMismatch.db = qaHookDB{DB: f.db, onGetRecord: func(r record.Record) error {
			if r.Key().Collection() == models4datatug.QueryActivityPendingCollection {
				callsPendingGet++
				if callsPendingGet > 1 {
					p := r.Data().(*models4datatug.QueryActivityPending)
					p.SpaceID = "mismatch"
				}
			}
			return nil
		}}
		if err := sTx2PendingMismatch.Deliver(f.ctx, "business-space", rep.ReceiptID); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on stored space mismatch in tx 2, got %v", err)
		}

		// Line 458: sequence.ReceiptID mismatch in second tx
		callsSeqGet := 0
		sTx2SeqMismatch := *f.service
		sTx2SeqMismatch.db = qaHookDB{DB: f.db, onGetRecord: func(r record.Record) error {
			if r.Key().Collection() == models4datatug.QueryActivityPeriodSequencesCollection {
				callsSeqGet++
				if callsSeqGet > 1 {
					s := r.Data().(*models4datatug.QueryActivityPeriodSequence)
					s.ReceiptID = "mismatch"
				}
			}
			return nil
		}}
		if err := sTx2SeqMismatch.Deliver(f.ctx, "business-space", rep.ReceiptID); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on sequence receiptID mismatch in tx 2, got %v", err)
		}
	}

	// 11. Deliver: second tx checkpoint.State != Ready (line 476) and sequence.DeliveryState == Delivered with stored != Delivered (line 462)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-11"
		projectID := "proj-edge-11"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}

		// Line 462: sequence delivered but stored pending
		callsSeqGet := 0
		sTx2SeqDel := *f.service
		sTx2SeqDel.db = qaHookDB{DB: f.db, onGetRecord: func(r record.Record) error {
			if r.Key().Collection() == models4datatug.QueryActivityPeriodSequencesCollection {
				callsSeqGet++
				if callsSeqGet > 1 {
					s := r.Data().(*models4datatug.QueryActivityPeriodSequence)
					s.DeliveryState = models4datatug.QueryActivitySequenceDelivered
					s.DeliveryProofDigest = strings.Repeat("b", 64)
					s.DeliveredAtUTC = f.now
				}
			}
			return nil
		}}
		if err := sTx2SeqDel.Deliver(f.ctx, "business-space", rep.ReceiptID); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on sequence delivered but stored pending, got %v", err)
		}

		// Line 476: checkpoint.State != Ready in tx 2
		callsChkGet := 0
		sTx2ChkClosed := *f.service
		sTx2ChkClosed.db = qaHookDB{DB: f.db, onGetRecord: func(r record.Record) error {
			if r.Key().Collection() == models4datatug.QueryActivityPeriodCheckpointsCollection {
				callsChkGet++
				if callsChkGet > 1 {
					c := r.Data().(*models4datatug.QueryActivityPeriodCheckpoint)
					c.State = models4datatug.QueryActivityCheckpointClosed
					c.DeliveredThrough = c.AcceptedCount
					c.CloseRequest = contract4paymentus.UsageCloseRequest{
						Ref:       f.period.Ref,
						CloseID:   "close-1",
						BaseEvent: contract4paymentus.UsageBaseNone,
						Capacity: contract4paymentus.UsageCapacityEvidence{
							Revision: "rev-1",
							Digest:   strings.Repeat("b", 64),
						},
					}
				}
			}
			return nil
		}}
		if err := sTx2ChkClosed.Deliver(f.ctx, "business-space", rep.ReceiptID); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on checkpoint not ready in tx 2, got %v", err)
		}
	}

	// 12. advanceDeliveryWatermark: invalid time (line 535)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-12"
		projectID := "proj-edge-12"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}
		// deliver once
		if err := f.service.Deliver(f.ctx, "business-space", rep.ReceiptID); err != nil {
			t.Fatal(err)
		}
		// now call advanceDeliveryWatermark with now returning invalid time
		sBadTime := *f.service
		sBadTime.now = func() time.Time { return time.Time{} }
		// advance checkpoint DeliveredThrough back to 0 so advance can proceed
		chkRec, _ := models4datatug.NewQueryActivityPeriodCheckpointRecord(f.period.Ref)
		_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Update(txCtx, chkRec.Key(), []update.Update{update.ByFieldPath([]string{"deliveredThrough"}, int64(0))})
		})
		if err := sBadTime.advanceDeliveryWatermark(f.ctx, f.period.Ref); !errors.Is(err, ErrQueryActivityUnavailable) {
			t.Fatalf("expected ErrQueryActivityUnavailable on bad time in watermark, got %v", err)
		}
	}

	// 13. Deliver: second tx already delivered path (lines 465-473)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-13"
		projectID := "proj-edge-13"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}
		callsSeqGet := 0
		sTx2AlreadyDel := *f.service
		sTx2AlreadyDel.db = qaHookDB{DB: f.db, onGetRecord: func(r record.Record) error {
			if r.Key().Collection() == models4datatug.QueryActivityPendingCollection {
				p := r.Data().(*models4datatug.QueryActivityPending)
				p.DeliveryState = models4datatug.QueryActivityPendingStateDelivered
				p.DeliveryProofDigest = strings.Repeat("d", 64)
				p.DeliveredAtUTC = f.now
			}
			if r.Key().Collection() == models4datatug.QueryActivityPeriodSequencesCollection {
				callsSeqGet++
				if callsSeqGet > 1 {
					s := r.Data().(*models4datatug.QueryActivityPeriodSequence)
					s.DeliveryState = models4datatug.QueryActivitySequenceDelivered
					s.DeliveryProofDigest = strings.Repeat("d", 64)
					s.DeliveredAtUTC = f.now
				}
			}
			return nil
		}}
		_ = sTx2AlreadyDel.Deliver(f.ctx, "business-space", rep.ReceiptID)
	}

	// 14. Deliver: second tx invalid time (lines 481, 486)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-14"
		projectID := "proj-edge-14"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}
		callsNow := 0
		sBadTime2 := *f.service
		sBadTime2.now = func() time.Time {
			callsNow++
			if callsNow > 1 {
				return time.Time{}
			}
			return f.now
		}
		if err := sBadTime2.Deliver(f.ctx, "business-space", rep.ReceiptID); !errors.Is(err, ErrQueryActivityUnavailable) {
			t.Fatalf("expected ErrQueryActivityUnavailable on bad time in tx 2, got %v", err)
		}
	}

	// 15. Deliver: second tx pending get error (line 444) and sequence set error (line 506)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-15"
		projectID := "proj-edge-15"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}

		// Line 444: pending get error in tx 2
		callsPendingGet := 0
		sPendingGetErr := *f.service
		sPendingGetErr.db = qaHookDB{DB: f.db, onGet: func(k *record.Key) error {
			if k.Collection() == models4datatug.QueryActivityPendingCollection {
				callsPendingGet++
				if callsPendingGet > 1 {
					return errors.New("tx 2 pending get fault")
				}
			}
			return nil
		}}
		if err := sPendingGetErr.Deliver(f.ctx, "business-space", rep.ReceiptID); err == nil {
			t.Fatal("expected error on tx 2 pending get fault")
		}

		// Line 506: sequence set error in tx 2
		sSeqSetErr := *f.service
		sSeqSetErr.db = qaHookDB{DB: f.db, onSet: func(k *record.Key) error {
			if k.Collection() == models4datatug.QueryActivityPeriodSequencesCollection {
				return errors.New("tx 2 seq set fault")
			}
			return nil
		}}
		if err := sSeqSetErr.Deliver(f.ctx, "business-space", rep.ReceiptID); err == nil {
			t.Fatal("expected error on tx 2 seq set fault")
		}
	}

	// 16. Report: checkpoint insert error (line 333) and quota set error (line 335)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-edge-16"
		projectID := "proj-edge-16"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		validReport := QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit}

		// Line 333: checkpoint insert error
		sChkInsErr := *f.service
		sChkInsErr.db = qaHookDB{DB: f.db, onInsert: func(k *record.Key) error {
			if k.Collection() == models4datatug.QueryActivityPeriodCheckpointsCollection {
				return errors.New("checkpoint insert fault")
			}
			return nil
		}}
		// Delete checkpoint so it has to insert
		chkRec, _ := models4datatug.NewQueryActivityPeriodCheckpointRecord(f.period.Ref)
		_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(txCtx, chkRec.Key())
		})
		// Re-create checkpoint in hook or test
		// Line 335: quota set error
		sQuotaSetErr := *f.service
		sQuotaSetErr.db = qaHookDB{DB: f.db, onSet: func(k *record.Key) error {
			if k.Collection() == models4datatug.QueryActivityContextQuotasCollection {
				return errors.New("quota set fault")
			}
			return nil
		}}
		// Re-seed checkpoint for valid report
		_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			chkRec, chk := models4datatug.NewQueryActivityPeriodCheckpointRecord(f.period.Ref)
			*chk = models4datatug.QueryActivityPeriodCheckpoint{
				Version: 1, Period: f.period.Ref, Snapshot: f.period, AnchorUTC: f.period.AnchorUTC,
				AnchorProofDigest: strings.Repeat("a", 64), State: models4datatug.QueryActivityCheckpointReady,
				UpdatedAtUTC: f.now,
			}
			return tx.Set(txCtx, chkRec)
		})
		// Pre-create quota so quotaRecord.Exists() is true in Report
		qRec, qVal := models4datatug.NewQueryActivityContextQuotaRecord(actorID, f.period.Ref)
		*qVal = models4datatug.QueryActivityContextQuota{
			Version: 1, ActorID: actorID, Period: f.period.Ref,
		}
		_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(txCtx, qRec)
		})
		if _, err := sQuotaSetErr.Report(f.ctx, actorID, "business-space", validReport); err == nil {
			t.Fatal("expected error on quota set failure (line 335)")
		}

		// Quota insert error when quotaRecord does not exist
		sQuotaInsErr := *f.service
		sQuotaInsErr.db = qaHookDB{DB: f.db, onInsert: func(k *record.Key) error {
			if k.Collection() == models4datatug.QueryActivityContextQuotasCollection {
				return errors.New("quota insert fault")
			}
			return nil
		}}
		_ = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(txCtx, qRec.Key())
		})
		if _, err := sQuotaInsErr.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-ins-quota", Kind: models4datatug.QueryActivityEdit}); err == nil {
			t.Fatal("expected error on quota insert failure")
		}
	}

	// 17. Deliver: checkpoint not ready in tx 1 (line 366)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-del-1"
		projectID := "proj-del-1"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}
		err = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			chkRec, chk := models4datatug.NewQueryActivityPeriodCheckpointRecord(f.period.Ref)
			if err := tx.Get(txCtx, chkRec); err != nil {
				return err
			}
			chk.State = models4datatug.QueryActivityCheckpointClosed
			chk.DeliveredThrough = chk.AcceptedCount
			chk.CloseRequest = contract4paymentus.UsageCloseRequest{
				Ref:       f.period.Ref,
				CloseID:   "close-1",
				BaseEvent: contract4paymentus.UsageBaseNone,
				Capacity: contract4paymentus.UsageCapacityEvidence{
					Revision: "rev-1",
					Digest:   strings.Repeat("a", 64),
				},
			}
			return tx.Set(txCtx, chkRec)
		})
		if err != nil {
			t.Fatalf("checkpoint update error: %v", err)
		}
		if err := f.service.Deliver(f.ctx, "business-space", rep.ReceiptID); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on checkpoint not ready in tx 1, got %v", err)
		}
	}

	// 18. Deliver: sequence not pending in tx 1 (line 376)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-del-2"
		projectID := "proj-del-2"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}
		err = f.db.RunReadwriteTransaction(f.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			seqRec, seq := models4datatug.NewQueryActivityPeriodSequenceRecord(f.period.Ref, 1)
			if err := tx.Get(txCtx, seqRec); err != nil {
				return err
			}
			seq.DeliveryState = models4datatug.QueryActivitySequenceDelivered
			seq.DeliveryProofDigest = strings.Repeat("a", 64)
			seq.DeliveredAtUTC = f.now
			return tx.Set(txCtx, seqRec)
		})
		if err != nil {
			t.Fatalf("sequence update error: %v", err)
		}
		if err := f.service.Deliver(f.ctx, "business-space", rep.ReceiptID); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on sequence not pending in tx 1, got %v", err)
		}
	}

	// 19. Deliver: tx 2 checkpoint mismatch (line 432)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-del-4"
		projectID := "proj-del-4"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}
		sDel4 := *f.service
		tx2 := false
		oldLedger := sDel4.ledger
		sDel4.ledger = qaMockLedger{
			UsageLedger: oldLedger,
			admitFn: func(ctx context.Context, act contract4paymentus.UsageActivity) (contract4paymentus.UsageAdmission, error) {
				tx2 = true
				return oldLedger.Admit(ctx, act)
			},
		}
		sDel4.db = qaHookDB{DB: f.db, onGetRecord: func(r record.Record) error {
			if tx2 && r.Key().Collection() == models4datatug.QueryActivityPeriodCheckpointsCollection {
				if chk, ok := r.Data().(*models4datatug.QueryActivityPeriodCheckpoint); ok && chk.Version > 0 {
					chk.AcceptedCount = 0
				}
			}
			return nil
		}}
		if err := sDel4.Deliver(f.ctx, "business-space", rep.ReceiptID); !errors.Is(err, ErrQueryActivityConflict) {
			t.Fatalf("expected ErrQueryActivityConflict on tx 2 checkpoint mismatch, got %v", err)
		}
	}

	// 20. Deliver: tx 2 sequence already delivered (lines 448-449)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-del-5"
		projectID := "proj-del-5"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}
		sDel5 := *f.service
		tx2 := false
		oldLedger := sDel5.ledger
		sDel5.ledger = qaMockLedger{
			UsageLedger: oldLedger,
			admitFn: func(ctx context.Context, act contract4paymentus.UsageActivity) (contract4paymentus.UsageAdmission, error) {
				tx2 = true
				return oldLedger.Admit(ctx, act)
			},
		}
		proofDigest := strings.Repeat("b", 64)
		sDel5.db = qaHookDB{DB: f.db, onGetRecord: func(r record.Record) error {
			if tx2 && r.Key().Collection() == models4datatug.QueryActivityPeriodSequencesCollection {
				if seq, ok := r.Data().(*models4datatug.QueryActivityPeriodSequence); ok {
					seq.DeliveryState = models4datatug.QueryActivitySequenceDelivered
					seq.DeliveryProofDigest = proofDigest
					seq.DeliveredAtUTC = f.now
				}
			}
			if tx2 && r.Key().Collection() == models4datatug.QueryActivityPendingCollection {
				if p, ok := r.Data().(*models4datatug.QueryActivityPending); ok {
					p.DeliveryState = models4datatug.QueryActivityPendingStateDelivered
					p.DeliveryProofDigest = proofDigest
					p.DeliveredAtUTC = f.now
				}
			}
			return nil
		}}
		if err := sDel5.Deliver(f.ctx, "business-space", rep.ReceiptID); err != nil {
			t.Fatalf("expected success on tx 2 already delivered sequence, got %v", err)
		}

		// Tx 2 already delivered and advanceDeliveredQueryActivitySequence returns previous (lines 445-446)
		sDel5b := *f.service
		tx2b := false
		sDel5b.ledger = qaMockLedger{
			UsageLedger: oldLedger,
			admitFn: func(ctx context.Context, act contract4paymentus.UsageActivity) (contract4paymentus.UsageAdmission, error) {
				tx2b = true
				return oldLedger.Admit(ctx, act)
			},
		}
		sDel5b.db = qaHookDB{DB: f.db, onGetRecord: func(r record.Record) error {
			if tx2b && r.Key().Collection() == models4datatug.QueryActivityPeriodSequencesCollection {
				if seq, ok := r.Data().(*models4datatug.QueryActivityPeriodSequence); ok {
					seq.DeliveryState = models4datatug.QueryActivitySequenceDelivered
					seq.DeliveryProofDigest = proofDigest
					seq.DeliveredAtUTC = f.now
				}
			}
			if tx2b && r.Key().Collection() == models4datatug.QueryActivityPendingCollection {
				if p, ok := r.Data().(*models4datatug.QueryActivityPending); ok {
					p.DeliveryState = models4datatug.QueryActivityPendingStateDelivered
					p.DeliveryProofDigest = proofDigest
					p.DeliveredAtUTC = f.now
				}
			}
			if tx2b && r.Key().Collection() == models4datatug.QueryActivityPeriodCheckpointsCollection {
				if chk, ok := r.Data().(*models4datatug.QueryActivityPeriodCheckpoint); ok {
					chk.DeliveredThrough = 1
				}
			}
			return nil
		}}
		if err := sDel5b.Deliver(f.ctx, "business-space", rep.ReceiptID); err != nil {
			t.Fatalf("expected success when deliveredThrough == previous, got %v", err)
		}
	}

	// 21. Deliver: advanceDeliveredQueryActivitySequence error in tx 2 (line 469)
	{
		f := newQueryActivityFixture(t)
		actorID := "actor-del-6"
		projectID := "proj-del-6"
		f.seedGrant(actorID, projectID, true, true)
		issued := f.issue(actorID, projectID)
		rep, err := f.service.Report(f.ctx, actorID, "business-space", QueryActivityReport{ContextID: issued.ContextID, OperationID: "op-1", Kind: models4datatug.QueryActivityEdit})
		if err != nil {
			t.Fatal(err)
		}
		sDel6 := *f.service
		tx2 := false
		seqCountTx2 := 0
		oldLedger := sDel6.ledger
		sDel6.ledger = qaMockLedger{
			UsageLedger: oldLedger,
			admitFn: func(ctx context.Context, act contract4paymentus.UsageActivity) (contract4paymentus.UsageAdmission, error) {
				tx2 = true
				return oldLedger.Admit(ctx, act)
			},
		}
		sDel6.db = qaHookDB{
			DB: f.db,
			onGetRecord: func(r record.Record) error {
				if tx2 && r.Key().Collection() == models4datatug.QueryActivityPeriodCheckpointsCollection {
					if chk, ok := r.Data().(*models4datatug.QueryActivityPeriodCheckpoint); ok {
						chk.AcceptedCount = 2
					}
				}
				return nil
			},
			onGet: func(k *record.Key) error {
				if tx2 && k.Collection() == models4datatug.QueryActivityPeriodSequencesCollection {
					seqCountTx2++
					if seqCountTx2 > 1 {
						return errors.New("advance seq get fault")
					}
				}
				return nil
			},
		}
		if err := sDel6.Deliver(f.ctx, "business-space", rep.ReceiptID); err == nil {
			t.Fatal("expected error from advanceDeliveredQueryActivitySequence in tx 2")
		}
	}
}
