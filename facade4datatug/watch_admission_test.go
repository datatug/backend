package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-cli/pkg/watch"
)

type watchCountingReadTx struct {
	dal.ReadTransaction
	calls int
}

func (tx *watchCountingReadTx) Get(context.Context, record.Record) error { tx.calls++; return nil }
func (tx *watchCountingReadTx) Exists(context.Context, *record.Key) (bool, error) {
	tx.calls++
	return true, nil
}
func (tx *watchCountingReadTx) GetMulti(_ context.Context, rows []record.Record) error {
	tx.calls += len(rows)
	return nil
}
func TestWatchAdmissionEnforcesRawSourceAndSharedRecipientBudgets(t *testing.T) {
	ctx := newWatchAdmissionContext(context.Background())
	raw := &watchCountingReadTx{}
	tx := watchBoundReads(ctx, raw, watchSourceReads, true)
	row := record.NewRecordWithData(record.NewKeyWithID("source", "id"), map[string]any{})
	for range watchSourceReads {
		if e := tx.Get(ctx, row); e != nil {
			t.Fatal(e)
		}
	}
	if e := tx.Get(ctx, row); !errors.Is(e, errWatchSourceBudget) || raw.calls != watchSourceReads {
		t.Fatalf("unbounded source reads=%d error%v", raw.calls, e)
	}
	ctx = newWatchAdmissionContext(context.Background())
	raw.calls = 0
	for range 50 {
		recipient := watchBoundReads(ctx, raw, watchRecipientReads, false)
		for range watchRecipientReads {
			if e := recipient.Get(ctx, row); e != nil {
				t.Fatal(e)
			}
		}
		if _, e := recipient.Exists(ctx, row.Key()); !errors.Is(e, watch.ErrCapacity) {
			t.Fatal(e)
		}
	}
	if raw.calls != 3200 {
		t.Fatalf("fanout budget unexpected: %d", raw.calls)
	}
	remaining := watchBoundReads(ctx, raw, watchAdmissionReads, false)
	for range watchAdmissionReads - 3200 {
		if e := remaining.Get(ctx, row); e != nil {
			t.Fatal(e)
		}
	}
	if e := remaining.GetMulti(ctx, []record.Record{row}); !errors.Is(e, watch.ErrCapacity) || raw.calls != watchAdmissionReads {
		t.Fatalf("global budget bypass: %d %v", raw.calls, e)
	}
}

type watchRetryContextDB struct{ dal.DB }

func (watchRetryContextDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, _ ...dal.TransactionOption) error {
	for range 2 {
		if err := worker(ctx, &watchCountingReadTx{}); err != nil {
			return err
		}
	}
	return nil
}
func (watchRetryContextDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, _ ...dal.TransactionOption) error {
	for range 2 {
		if err := worker(ctx, nil); err != nil {
			return err
		}
	}
	return nil
}
func TestWatchAdmissionAttemptContextNeverReusesBudgetOrBundleCache(t *testing.T) {
	db := watchAdmissionDB{watchRetryContextDB{}}
	check := func(ctx context.Context) error {
		state := watchAdmission(ctx)
		if state == nil || state.reads != 0 || len(state.bundles) != 0 {
			t.Fatalf("retry reused mutable admission data: %+v", state)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("admission has no bounded transaction duration")
		}
		state.reads = watchAdmissionReads
		state.bundles["old"] = WatchExecutionBundle{SourceRevision: "obsolete"}
		return nil
	}
	if e := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, _ dal.ReadTransaction) error { return check(ctx) }); e != nil {
		t.Fatal(e)
	}
	if e := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, _ dal.ReadwriteTransaction) error { return check(ctx) }); e != nil {
		t.Fatal(e)
	}
}
