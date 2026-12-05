// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

type dbGetFaultWrapper struct {
	dal.DB
	failKey *record.Key
	failErr error
}

func (w *dbGetFaultWrapper) Get(ctx context.Context, r record.Record) error {
	if w.failKey != nil && r != nil && r.Key() != nil && r.Key().String() == w.failKey.String() {
		return w.failErr
	}
	return w.DB.Get(ctx, r)
}

type txFaultDB struct {
	dal.DB
	txErr error
}

func (t *txFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, options ...dal.TransactionOption) error {
	if t.txErr != nil {
		return t.txErr
	}
	return t.DB.RunReadwriteTransaction(ctx, f, options...)
}

func createPendingGitHubProjectFixture(t *testing.T) (dal.DB, *SharedProjectService, *fakeGitHubSetupPRRepo) {
	t.Helper()
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	command := githubCommand()
	command.Source.CIEnabled = false
	result, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil || result.Status != models4datatug.GitHubProjectPendingMerge || result.SetupPR == nil {
		t.Fatalf("create failed: %v", err)
	}
	return db, service, repo
}

func TestListPendingGitHubProjectSetups_CorruptReceiptAndProduct(t *testing.T) {
	ctx := context.Background()
	_, service, _ := createPendingGitHubProjectFixture(t)
	opRec, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := service.db.Get(ctx, opRec); err != nil {
		t.Fatal(err)
	}
	receiptRec, receipt := models4datatug.NewSharedProjectCreateReceiptRecord(op.SpaceID, op.OperationID)
	if err := service.db.Get(ctx, receiptRec); err != nil {
		t.Fatal(err)
	}

	// 1. Receipt with mismatching ProjectID
	receipt.ProjectID = "mismatch-project"
	if err := service.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, receiptRec)
	}); err != nil {
		t.Fatal(err)
	}

	listDB := &pendingSetupQueryDB{DB: service.db, records: []record.Record{opRec}}
	service.db = listDB
	if _, err := service.ListPendingGitHubProjectSetups(ctx, "actor"); !errors.Is(err, ErrGitHubOutcomeUncertain) {
		t.Fatalf("expected ErrGitHubOutcomeUncertain on corrupt receipt, got %v", err)
	}

}

func TestGetGitHubProjectCreateStatus_DbAndAuthErrors(t *testing.T) {
	ctx := context.Background()
	_, service, repo := createPendingGitHubProjectFixture(t)

	// 1. Database error (not ErrNotFound) when fetching opRecord
	opRecord, _ := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op-dberr")
	dbErr := errors.New("underlying db error")
	service.db = &dbGetFaultWrapper{DB: service.db, failKey: opRecord.Key(), failErr: dbErr}
	if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op-dberr", repo); !errors.Is(err, dbErr) {
		t.Fatalf("expected dbErr, got %v", err)
	}

	// Reset DB
	_, service, repo = createPendingGitHubProjectFixture(t)
	// 2. OpRecord actor mismatch (op.ActorID != actorID)
	opRec, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := service.db.Get(ctx, opRec); err != nil {
		t.Fatal(err)
	}
	op.ActorID = "different-actor"
	if err := service.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, opRec)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op", repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on actor mismatch, got %v", err)
	}
}

func TestGetGitHubProjectCreateStatus_MarkNeedsReviewFailures(t *testing.T) {
	ctx := context.Background()

	// 1. markGitHubCreateNeedsReview fails during digest mismatch on merged PR
	t.Run("merged digest mismatch tx failure", func(t *testing.T) {
		_, service, _ := createPendingGitHubProjectFixture(t)
		repo := &fakeGitHubSetupPRRepo{
			fakeGitHubCreateRepo: githubRepo(),
			state:                "closed",
			merged:               true,
			mergeSHA:             createNewHead,
		}
		// Tamper setup files digest so it mismatches
		opRec, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
		if err := service.db.Get(ctx, opRec); err != nil {
			t.Fatal(err)
		}
		op.SetupDigest = "tampered-digest"
		if err := service.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(txCtx, opRec)
		}); err != nil {
			t.Fatal(err)
		}
		// Wrap with txFaultDB
		service.db = &txFaultDB{DB: service.db, txErr: errors.New("mark needs review tx failed")}
		if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op", repo); err == nil {
			t.Fatal("expected error when markGitHubCreateNeedsReview fails")
		}
	})

	// 2. markGitHubCreateNeedsReview fails on open_modified
	t.Run("open_modified tx failure", func(t *testing.T) {
		_, service, _ := createPendingGitHubProjectFixture(t)
		repo := &fakeGitHubSetupPRRepo{
			fakeGitHubCreateRepo: githubRepo(),
			state:                "open_modified",
			merged:               false,
		}
		service.db = &txFaultDB{DB: service.db, txErr: errors.New("tx open_modified failure")}
		if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op", repo); err == nil {
			t.Fatal("expected error on open_modified tx failure")
		}
	})

	// 3. markGitHubCreateNeedsReview fails on non-repair VerifySetupFiles mismatch
	t.Run("verify setup files non-repair mismatch tx failure", func(t *testing.T) {
		_, service, _ := createPendingGitHubProjectFixture(t)
		baseRepo := &fakeGitHubSetupPRRepo{
			fakeGitHubCreateRepo: githubRepo(),
			state:                "closed",
			merged:               true,
			mergeSHA:             createNewHead,
			verifyErr:            ErrGitHubSetupFilesMismatch,
		}
		statusOnly := fakeGitHubStatusOnlyRepo{base: baseRepo}
		service.db = &txFaultDB{DB: service.db, txErr: errors.New("tx verify mismatch failure")}
		if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op", statusOnly); err == nil {
			t.Fatal("expected error on verify setup files mismatch tx failure")
		}
	})

	// 4. markGitHubCreateNeedsReview fails on repair repo VerifySetupFiles mismatch
	t.Run("verify setup files repair mismatch tx failure", func(t *testing.T) {
		_, service, _ := createPendingGitHubProjectFixture(t)
		repairRepo := &fakeGitHubSetupPRRepo{
			fakeGitHubCreateRepo: githubRepo(),
			state:                "closed",
			merged:               true,
			mergeSHA:             createNewHead,
			verifyErr:            ErrGitHubSetupFilesMismatch,
			repairErr:            ErrGitHubSetupFilesMismatch,
		}
		service.db = &txFaultDB{DB: service.db, txErr: errors.New("tx repair mismatch failure")}
		if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op", repairRepo); err == nil {
			t.Fatal("expected error on repair mismatch tx failure")
		}
	})
}

func TestMarkGitHubCreateNeedsReview_AlreadyNeedsReviewAndConflict(t *testing.T) {
	ctx := context.Background()
	_, service, _ := createPendingGitHubProjectFixture(t)

	opRec, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := service.db.Get(ctx, opRec); err != nil {
		t.Fatal(err)
	}

	// 1. Conflict on wrong setupPR
	wrongOp := *op
	wrongOp.SetupPR.Number = 99999
	if err := service.markGitHubCreateNeedsReview(ctx, wrongOp); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on wrong SetupPR, got %v", err)
	}

	// 2. Already NeedsReview returns nil (idempotent)
	if err := service.markGitHubCreateNeedsReview(ctx, *op); err != nil {
		t.Fatal(err)
	}
	// Call it again when it is already in NeedsReview status
	if err := service.markGitHubCreateNeedsReview(ctx, *op); err != nil {
		t.Fatalf("expected nil on idempotent markGitHubCreateNeedsReview, got %v", err)
	}
}

func TestMarkGitHubCreateClosed_ConflictBranches(t *testing.T) {
	ctx := context.Background()

	// 1. Wrong setupPR in operation
	t.Run("wrong setupPR", func(t *testing.T) {
		_, service, _ := createPendingGitHubProjectFixture(t)
		opRec, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
		if err := service.db.Get(ctx, opRec); err != nil {
			t.Fatal(err)
		}
		wrongOp := *op
		wrongOp.SetupPR.Number = 99999
		if err := service.markGitHubCreateClosed(ctx, wrongOp); !errors.Is(err, ErrGitHubProjectConflict) {
			t.Fatalf("expected ErrGitHubProjectConflict, got %v", err)
		}
	})

	// 2. ProjectRecord missing or wrong status
	t.Run("project wrong status", func(t *testing.T) {
		_, service, _ := createPendingGitHubProjectFixture(t)
		opRec, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
		if err := service.db.Get(ctx, opRec); err != nil {
			t.Fatal(err)
		}
		projRec, proj := models4datatug.NewSharedLinkedProjectRecord("space", op.ProjectID)
		if err := service.db.Get(ctx, projRec); err != nil {
			t.Fatal(err)
		}
		proj.Status = models4datatug.GitHubProjectReady
		if err := service.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(txCtx, projRec)
		}); err != nil {
			t.Fatal(err)
		}
		if err := service.markGitHubCreateClosed(ctx, *op); !errors.Is(err, ErrGitHubProjectConflict) {
			t.Fatalf("expected ErrGitHubProjectConflict on project wrong status, got %v", err)
		}
	})

	// 3. LocatorRecord wrong status
	t.Run("locator wrong status", func(t *testing.T) {
		_, service, _ := createPendingGitHubProjectFixture(t)
		opRec, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
		if err := service.db.Get(ctx, opRec); err != nil {
			t.Fatal(err)
		}
		locRec, loc := models4datatug.NewGitHubProjectLocatorRecord(op.Binding.RepositoryID, op.Binding.Folder)
		if err := service.db.Get(ctx, locRec); err != nil {
			t.Fatal(err)
		}
		loc.Status = models4datatug.GitHubProjectReady
		if err := service.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(txCtx, locRec)
		}); err != nil {
			t.Fatal(err)
		}
		if err := service.markGitHubCreateClosed(ctx, *op); !errors.Is(err, ErrGitHubProjectConflict) {
			t.Fatalf("expected ErrGitHubProjectConflict on locator wrong status, got %v", err)
		}
	})

	// 4. Admission record actor mismatch
	t.Run("admission actor mismatch", func(t *testing.T) {
		_, service, _ := createPendingGitHubProjectFixture(t)
		opRec, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
		if err := service.db.Get(ctx, opRec); err != nil {
			t.Fatal(err)
		}
		admRec, adm := models4datatug.NewProjectAdmissionRecord(op.SpaceID, op.ProjectID)
		if err := service.db.Get(ctx, admRec); err != nil {
			t.Fatal(err)
		}
		adm.ActorID = "other-actor"
		if err := service.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(txCtx, admRec)
		}); err != nil {
			t.Fatal(err)
		}
		if err := service.markGitHubCreateClosed(ctx, *op); !errors.Is(err, ErrGitHubProjectConflict) {
			t.Fatalf("expected ErrGitHubProjectConflict on admission actor mismatch, got %v", err)
		}
	})

	// 5. ContactGraph missing
	t.Run("contact graph missing", func(t *testing.T) {
		_, service, _ := createPendingGitHubProjectFixture(t)
		opRec, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
		if err := service.db.Get(ctx, opRec); err != nil {
			t.Fatal(err)
		}
		admRec, adm := models4datatug.NewProjectAdmissionRecord(op.SpaceID, op.ProjectID)
		if err := service.db.Get(ctx, admRec); err != nil {
			t.Fatal(err)
		}
		contactRec, _ := models4datatug.NewProjectContactLinkageRecord(adm.OwnerContact.Contact)
		if err := service.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(txCtx, contactRec.Key())
		}); err != nil {
			t.Fatal(err)
		}
		if err := service.markGitHubCreateClosed(ctx, *op); !errors.Is(err, ErrGitHubProjectConflict) {
			t.Fatalf("expected ErrGitHubProjectConflict on missing contact, got %v", err)
		}
	})

	// 6. Quota allocated <= 0
	t.Run("quota allocated zero", func(t *testing.T) {
		_, service, _ := createPendingGitHubProjectFixture(t)
		opRec, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
		if err := service.db.Get(ctx, opRec); err != nil {
			t.Fatal(err)
		}
		admRec, adm := models4datatug.NewProjectAdmissionRecord(op.SpaceID, op.ProjectID)
		if err := service.db.Get(ctx, admRec); err != nil {
			t.Fatal(err)
		}
		quotaRec, quota := models4datatug.NewProtectedProjectQuotaRecord(adm.Mode, adm.Product, adm.PayerID)
		if err := service.db.Get(ctx, quotaRec); err != nil {
			t.Fatal(err)
		}
		quota.Allocated = 0
		if err := service.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(txCtx, quotaRec)
		}); err != nil {
			t.Fatal(err)
		}
		if err := service.markGitHubCreateClosed(ctx, *op); !errors.Is(err, ErrProtectedProjectQuota) {
			t.Fatalf("expected ErrProtectedProjectQuota on zero allocated quota, got %v", err)
		}
	})

	// 7. Remove role fails in contact linkage. The newer core linkage accepts
	// any role ID being removed, so the failure is injected through the project
	// item reference: after the owner contact is read, the operation's project
	// ID gains an empty "@" space suffix, which the linkage command validation
	// refuses. A stored operation can never carry such an ID (its own
	// validation forbids it), hence the in-transaction wrapper.
	t.Run("remove role fails", func(t *testing.T) {
		_, service, _ := createPendingGitHubProjectFixture(t)
		opRec, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
		if err := service.db.Get(ctx, opRec); err != nil {
			t.Fatal(err)
		}
		service.db = badProjectRefAfterContactDB{DB: service.db}
		if err := service.markGitHubCreateClosed(ctx, *op); !errors.Is(err, ErrGitHubProjectConflict) {
			t.Fatalf("expected ErrGitHubProjectConflict on role removal failure, got %v", err)
		}
	})
}

// badProjectRefAfterContactDB corrupts the operation's project ID in memory
// once the owner contact's linkage has been read in a transaction.
type badProjectRefAfterContactDB struct{ dal.DB }

func (d badProjectRefAfterContactDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &badProjectRefTx{ReadwriteTransaction: tx})
	}, options...)
}

type badProjectRefTx struct {
	dal.ReadwriteTransaction
	op *models4datatug.GitHubProjectCreateOperation
}

func (t *badProjectRefTx) Get(ctx context.Context, rec record.Record) error {
	if err := t.ReadwriteTransaction.Get(ctx, rec); err != nil {
		return err
	}
	switch data := rec.Data().(type) {
	case *models4datatug.GitHubProjectCreateOperation:
		t.op = data
	case *contract4linkage.WithRelatedAndIDs:
		if t.op != nil {
			t.op.ProjectID += "@"
		}
	}
	return nil
}
