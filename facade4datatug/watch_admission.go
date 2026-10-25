package facade4datatug

import (
	"context"
	"fmt"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo/recordset"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-cli/pkg/watch"
)

const watchAdmissionReads = 4096
const watchSourceReads = 256
const watchRecipientReads = 64

var errWatchSourceBudget = fmt.Errorf("%w: cloud Watch source graph exceeds its read budget", watch.ErrCapacity)

type watchAdmissionContextKey struct{}
type watchAdmissionState struct {
	reads   int
	bundles map[string]WatchExecutionBundle
}

// The wrapper borrows the same database/client. Context is fresh inside each
// actual SDK attempt, so a retry cannot reuse source data or an exhausted budget.
type watchAdmissionDB struct{ dal.DB }

func (db watchAdmissionDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(newWatchAdmissionContext(ctx), tx)
	}, options...)
}
func (db watchAdmissionDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(newWatchAdmissionContext(ctx), tx)
	}, options...)
}
func newWatchAdmissionContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, watchAdmissionContextKey{}, &watchAdmissionState{bundles: map[string]WatchExecutionBundle{}})
}
func watchAdmission(ctx context.Context) *watchAdmissionState {
	state, _ := ctx.Value(watchAdmissionContextKey{}).(*watchAdmissionState)
	return state
}

type watchAdmissionTx struct {
	dal.ReadTransaction
	state      *watchAdmissionState
	reads, max int
	source     bool
}

func watchBoundReads(ctx context.Context, tx dal.ReadTransaction, max int, source bool) dal.ReadTransaction {
	if _, ok := tx.(*watchAdmissionTx); ok {
		return tx
	}
	state := watchAdmission(ctx)
	if state == nil {
		state = &watchAdmissionState{bundles: map[string]WatchExecutionBundle{}}
	}
	return &watchAdmissionTx{ReadTransaction: tx, state: state, max: max, source: source}
}
func (tx *watchAdmissionTx) charge(n int) error {
	if n < 0 || tx.state.reads+n > watchAdmissionReads {
		return watch.ErrCapacity
	}
	if tx.reads+n > tx.max {
		if tx.source {
			return errWatchSourceBudget
		}
		return watch.ErrCapacity
	}
	tx.state.reads += n
	tx.reads += n
	return nil
}
func (tx *watchAdmissionTx) Get(ctx context.Context, row record.Record) error {
	if err := tx.charge(1); err != nil {
		return err
	}
	return tx.ReadTransaction.Get(ctx, row)
}
func (tx *watchAdmissionTx) Exists(ctx context.Context, key *record.Key) (bool, error) {
	if err := tx.charge(1); err != nil {
		return false, err
	}
	return tx.ReadTransaction.Exists(ctx, key)
}
func (tx *watchAdmissionTx) GetMulti(ctx context.Context, rows []record.Record) error {
	if err := tx.charge(len(rows)); err != nil {
		return err
	}
	return tx.ReadTransaction.GetMulti(ctx, rows)
}
func (tx *watchAdmissionTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if err := tx.charge(1); err != nil {
		return nil, err
	}
	reader, err := tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
	if err != nil {
		return nil, err
	}
	return &watchAdmissionReader{RecordsReader: reader, tx: tx}, nil
}

type watchAdmissionReader struct {
	dal.RecordsReader
	tx *watchAdmissionTx
}

func (r *watchAdmissionReader) Next() (record.Record, error) {
	if err := r.tx.charge(1); err != nil {
		return nil, err
	}
	return r.RecordsReader.Next()
}

func (tx *watchAdmissionTx) ExecuteQueryToRecordsetReader(context.Context, dal.Query, ...recordset.Option) (dal.RecordsetReader, error) {
	return nil, dal.ErrNotSupported
}
