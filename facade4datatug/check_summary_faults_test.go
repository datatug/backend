package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
)

type summaryFaultDB struct {
	dal.DB
	failWrite int
	queryErr  error
	rows      dal.RecordsReader
}
type summaryFaultTx struct {
	dal.ReadwriteTransaction
	db     summaryFaultDB
	writes int
}

func (db summaryFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, o ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, &summaryFaultTx{ReadwriteTransaction: tx, db: db})
	}, o...)
}
func (tx *summaryFaultTx) write() error {
	tx.writes++
	if tx.writes == tx.db.failWrite {
		return errors.New("summary owning write failed")
	}
	return nil
}
func (tx *summaryFaultTx) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	if e := tx.write(); e != nil {
		return e
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, o...)
}
func (tx *summaryFaultTx) Set(ctx context.Context, r record.Record) error {
	if e := tx.write(); e != nil {
		return e
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}
func (tx *summaryFaultTx) Delete(ctx context.Context, k *record.Key) error {
	if e := tx.write(); e != nil {
		return e
	}
	return tx.ReadwriteTransaction.Delete(ctx, k)
}
func (tx *summaryFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.writes > 0 {
		return errors.New("read after write")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx *summaryFaultTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if tx.db.queryErr != nil {
		return nil, tx.db.queryErr
	}
	if tx.db.rows != nil {
		return tx.db.rows, nil
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

type summaryRows struct {
	rows              []record.Record
	nextErr, closeErr error
}

func (r *summaryRows) Cursor() (string, error) { return "", nil }
func (r *summaryRows) Close() error            { return r.closeErr }
func (r *summaryRows) Next() (record.Record, error) {
	if len(r.rows) > 0 {
		row := r.rows[0]
		r.rows = r.rows[1:]
		return row, nil
	}
	if r.nextErr != nil {
		return nil, r.nextErr
	}
	return nil, io.EOF
}

func TestCheckSummaryStorageReadsAndAtomicWriteFailures(t *testing.T) {
	ctx := context.Background()
	t.Run("every-read", func(t *testing.T) {
		s, r := summaryFixture(t)
		nativeCoverageEveryRead(t, s, func() (any, error) { return s.ReportCheckSummary(ctx, "actor", r) })
		first, e := s.ReportCheckSummary(ctx, "actor", r)
		assetAssert.NoError(t, e)
		nativeCoverageEveryRead(t, s, func() (any, error) { return summaryRead(ctx, s, r, first.SummaryID) })
	})
	for _, collection := range []string{models4datatug.CheckSummaryReceiptsCollection, models4datatug.CheckSummaryQuotaCollection} {
		t.Run(collection, func(t *testing.T) {
			s, r := summaryFixture(t)
			s.project.db = componentFaultDB{DB: s.project.db, readCollection: collection}
			out, e := s.ReportCheckSummary(ctx, "actor", r)
			assetAssert.Error(t, e)
			assetAssert.Equal(t, models4datatug.CheckSummary{}, out)
		})
	}
	for fail := 1; fail <= 3; fail++ {
		t.Run(fmt.Sprintf("write-%d", fail), func(t *testing.T) {
			s, r := summaryFixture(t)
			base := s.project.db
			s.project.db = summaryFaultDB{DB: base, failWrite: fail}
			out, e := s.ReportCheckSummary(ctx, "actor", r)
			assetAssert.Error(t, e)
			assetAssert.Equal(t, models4datatug.CheckSummary{}, out)
			s.project.db = base
			// A clean retry must consume the first and only quota unit.
			first, e := s.ReportCheckSummary(ctx, "actor", r)
			assetAssert.NoError(t, e)
			var quota checkSummaryQuota
			rec := record.NewRecordWithData(models4datatug.NewDetectiveDocumentKey(r.SpaceID, r.Project, models4datatug.CheckSummaryQuotaCollection, s.now().Format("2006-01-02")), &quota)
			assetAssert.NoError(t, base.Get(ctx, rec))
			assetAssert.Equal(t, 1, quota.Count)
			if first.SummaryID == "" {
				t.Fatal("retry failed")
			}
		})
	}
	t.Run("lost-completion", func(t *testing.T) {
		s, r := summaryFixture(t)
		base := s.project.db
		fault := errors.New("completion lost")
		s.project.db = shippingCompletionFailureDB{DB: base, failure: fault}
		out, e := s.ReportCheckSummary(ctx, "actor", r)
		assetAssert.ErrorIs(t, e, fault)
		assetAssert.Equal(t, models4datatug.CheckSummary{}, out)
		s.project.db = base
		first, e := s.ReportCheckSummary(ctx, "actor", r)
		assetAssert.NoError(t, e)
		s.project.db = shippingCompletionFailureDB{DB: base, failure: fault}
		out, e = summaryRead(ctx, s, r, first.SummaryID)
		assetAssert.ErrorIs(t, e, fault)
		assetAssert.Equal(t, models4datatug.CheckSummary{}, out)
	})
}

func TestCheckSummaryCorruptTechnicalRecordsAndRevokedGrant(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"receipt-expiry", "receipt-created", "quota-count", "quota-expiry", "revoked"} {
		t.Run(kind, func(t *testing.T) {
			s, r := summaryFixture(t)
			first, e := s.ReportCheckSummary(ctx, "actor", r)
			assetAssert.NoError(t, e)
			assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				switch kind {
				case "receipt-expiry", "receipt-created":
					var value checkSummaryReceipt
					rec, e := shippingGet(ctx, tx, models4datatug.NewDetectiveDocumentKey(r.SpaceID, r.Project, models4datatug.CheckSummaryReceiptsCollection, checkSummaryReceiptID("actor", r.OperationID)), &value)
					if e != nil {
						return e
					}
					if kind == "receipt-expiry" {
						value.ExpiresAt = first.CreatedAt
					} else {
						value.CreatedAt = first.CreatedAt.Add(-time.Minute)
						value.ExpiresAt = value.CreatedAt.Add(models4datatug.CheckSummaryRetention)
					}
					return tx.Set(ctx, rec)
				case "quota-count", "quota-expiry":
					var value checkSummaryQuota
					rec, e := shippingGet(ctx, tx, models4datatug.NewDetectiveDocumentKey(r.SpaceID, r.Project, models4datatug.CheckSummaryQuotaCollection, s.now().Format("2006-01-02")), &value)
					if e != nil {
						return e
					}
					if kind == "quota-count" {
						value.Count = 0
					} else {
						value.ExpiresAt = time.Time{}
					}
					return tx.Set(ctx, rec)
				default:
					rec, v := models4datatug.NewSharedLinkedProjectRecord(r.SpaceID, r.Project)
					if e := tx.Get(ctx, rec); e != nil {
						return e
					}
					v.Access = models4datatug.AccessPrivate
					return tx.Set(ctx, rec)
				}
			}))
			if kind == "quota-count" || kind == "quota-expiry" {
				r.OperationID = summaryOperation(s.now(), 2)
			}
			out, e := s.ReportCheckSummary(ctx, "actor", r)
			assetAssert.Error(t, e)
			assetAssert.Equal(t, models4datatug.CheckSummary{}, out)
			if kind == "revoked" {
				out, e = summaryRead(ctx, s, r, first.SummaryID)
				assetAssert.ErrorIs(t, e, ErrDetectiveUnauthorized)
				assetAssert.Equal(t, models4datatug.CheckSummary{}, out)
				_, e = s.DeleteExpiredCheckSummaries(ctx, "actor", r.SpaceID, r.Project, 100)
				assetAssert.Error(t, e)
			}
		})
	}
}

func TestCheckSummaryCleanupFailuresDoNotDeletePartialProjectData(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"query", "next", "close", "foreign-parent", "foreign-collection", "future-expiry", "wrong-type", "delete", "completion"} {
		t.Run(kind, func(t *testing.T) {
			s, r := summaryFixture(t)
			first, e := s.ReportCheckSummary(ctx, "actor", r)
			assetAssert.NoError(t, e)
			base := s.project.db
			at := first.ExpiresAt
			s.now = func() time.Time { return at }
			fault := errors.New("cleanup fault")
			parent := models4datatug.NewDetectiveDocumentKey(r.SpaceID, r.Project, models4datatug.CheckSummariesCollection, first.SummaryID)
			rows := &summaryRows{}
			switch kind {
			case "query":
				s.project.db = summaryFaultDB{DB: base, queryErr: fault}
			case "next":
				rows.nextErr = fault
				s.project.db = summaryFaultDB{DB: base, rows: rows}
			case "close":
				rows.closeErr = fault
				s.project.db = summaryFaultDB{DB: base, rows: rows}
			case "foreign-parent":
				rows.rows = []record.Record{record.NewRecordWithData(models4datatug.NewDetectiveDocumentKey("other", r.Project, models4datatug.CheckSummariesCollection, first.SummaryID), &checkSummaryQuota{ExpiresAt: at})}
				s.project.db = summaryFaultDB{DB: base, rows: rows}
			case "foreign-collection":
				rows.rows = []record.Record{record.NewRecordWithData(models4datatug.NewDetectiveDocumentKey(r.SpaceID, r.Project, models4datatug.DetectiveChecksCollection, first.SummaryID), &checkSummaryQuota{ExpiresAt: at})}
				s.project.db = summaryFaultDB{DB: base, rows: rows}
			case "future-expiry":
				rows.rows = []record.Record{record.NewRecordWithData(parent, &checkSummaryQuota{ExpiresAt: at.Add(time.Hour)})}
				s.project.db = summaryFaultDB{DB: base, rows: rows}
			case "wrong-type":
				rows.rows = []record.Record{record.NewRecordWithData(parent, new(models4datatug.CheckSummary))}
				s.project.db = summaryFaultDB{DB: base, rows: rows}
			case "delete":
				s.project.db = summaryFaultDB{DB: base, failWrite: 1}
			case "completion":
				s.project.db = shippingCompletionFailureDB{DB: base, failure: fault}
			}
			n, e := s.DeleteExpiredCheckSummaries(ctx, "actor", r.SpaceID, r.Project, 100)
			assetAssert.Error(t, e)
			assetAssert.Equal(t, 0, n)
			if kind != "completion" {
				rec := record.NewRecordWithData(parent, new(models4datatug.CheckSummary))
				assetAssert.NoError(t, base.Get(ctx, rec))
			}
		})
	}
}
