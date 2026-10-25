//go:build integration

package api4datatug

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func nativeTraceFixture(t *testing.T) (*watchNativeTxTrace, *watchNativeTxMetrics, *time.Time) {
	t.Helper()
	metrics := &watchNativeTxMetrics{}
	trace := newWatchNativeTxTrace(context.Background(), watchNativeObservedDB{t: t, metrics: metrics}, "readwrite")
	now := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	trace.started, trace.callbackEnd = now, now
	trace.clock = func() time.Time { return now }
	return trace, metrics, &now
}

func TestWatchNativeTraceAttemptTimingKeepsEarlierRetries(t *testing.T) {
	trace, metrics, now := nativeTraceFixture(t)
	*now = now.Add(3 * time.Millisecond)
	trace.beginAttempt()
	*now = now.Add(7 * time.Millisecond)
	trace.endAttempt(status.Error(codes.Aborted, "sensitive provider details"))
	*now = now.Add(2000 * time.Millisecond)
	trace.beginAttempt()
	for range 20 {
		if err := trace.step("get", "users", func() error { *now = now.Add(time.Millisecond); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	trace.endAttempt(nil)
	*now = now.Add(11 * time.Millisecond)
	trace.finish(nil)
	want := []watchNativeAttemptTiming{{Attempt: 1, SDKGapBeforeMS: 3, CallbackMS: 7, Code: codes.Aborted}, {Attempt: 2, SDKGapBeforeMS: 2000, CallbackMS: 20, Code: codes.OK}}
	if !reflect.DeepEqual(trace.timings[:2], want) || trace.sdkBeforeFirstMS != 3 || trace.sdkBetweenMS != 2000 || trace.sdkAfterLastMS != 11 || trace.phase != "sdk_commit_or_retry" {
		t.Fatalf("retry timing lost: %+v", trace.timings[:2])
	}
	if trace.stagesTruncated != 4 || metrics.stagesTruncated.Load() != 4 || len(trace.stages) != watchNativeTraceStageLimit {
		t.Fatal("operation buffer or truncation count changed")
	}
	if metrics.classifications.Load() != 0 || metrics.details.Load() != 1 {
		t.Fatal("fast reads classified callers, or slow transaction timing missing")
	}
}

func TestWatchNativeTraceBoundsPrivacyAndFastPath(t *testing.T) {
	trace, metrics, now := nativeTraceFixture(t)
	for range watchNativeTraceAttemptLimit + 2 {
		trace.beginAttempt()
		if err := trace.step("secret-operation", "recipient@example.test", func() error { return record.ErrRecordNotFound }); err != record.ErrRecordNotFound {
			t.Fatal("not-found identity changed")
		}
		if err := trace.step("get", "users", func() error { return dal.ErrNoMoreRecords }); err != dal.ErrNoMoreRecords {
			t.Fatal("reader sentinel identity changed")
		}
		trace.endAttempt(nil)
	}
	trace.finish(nil)
	if metrics.classifications.Load() != 0 || metrics.details.Load() != 0 || trace.attemptsTruncated != 2 || metrics.attemptsTruncated.Load() != 2 {
		t.Fatal("fast expected reads must not classify frames or log details; attempts stay bounded")
	}
	if strings.Contains(strings.Join(trace.stages, " "), "secret") || strings.Contains(strings.Join(trace.stages, " "), "@") {
		t.Fatal("dynamic operation/table entered trace")
	}
	failure := status.Error(codes.PermissionDenied, "secret-token and SQL SELECT private")
	if got := trace.step("get", "secret-record", func() error { return failure }); got != failure {
		t.Fatal("error identity changed")
	}
	if err := trace.step("exists", "spaces", func() error { *now = now.Add(time.Second); return nil }); err != nil {
		t.Fatal(err)
	}
	if metrics.classifications.Load() != 2 || metrics.maxStageMS.Load() != 1000 {
		t.Fatal("only unexpected/slow stages should classify callers")
	}
	if strings.Contains(strings.Join(trace.stages, " "), "secret") || strings.Contains(strings.Join(trace.stages, " "), "SELECT") {
		t.Fatal("provider error text entered trace")
	}
	// A transaction that never enters its SDK callback still reports only timing.
	trace, _, now = nativeTraceFixture(t)
	*now = now.Add(time.Second)
	trace.finish(context.DeadlineExceeded)
	metrics.report(t)
}

func TestWatchNativeTraceCallerPrecedenceAndUnknownFrames(t *testing.T) {
	prefix := "github.com/datatug/backend/facade4datatug.(*CloudWatchService)."
	for _, tc := range []struct {
		names []string
		want  string
	}{
		{nil, "unknown"},
		{[]string{"secret-token", "SELECT private", "evil.runnerInTx"}, "unknown"},
		{[]string{prefix + "runnerInTx"}, "runner_authorize"},
		{[]string{prefix + "admitWatchDefinition", prefix + "runnerInTx"}, "source_admission"},
		{[]string{prefix + "runnerInTx", prefix + "bundleInTx", prefix + "admittedRunner"}, "runner_admission"},
		{[]string{prefix + "admittedRunner", prefix + "admitWatchRecipient", prefix + "bundleInTx"}, "recipient_admission"},
	} {
		if got := watchNativeTraceCallerNames(tc.names); got != tc.want {
			t.Fatalf("caller enum=%s want=%s", got, tc.want)
		}
	}
	names := make([]string, watchNativeTraceFrameLimit+1)
	names[watchNativeTraceFrameLimit] = prefix + "admitWatchRecipient"
	if watchNativeTraceCallerNames(names) != "unknown" {
		t.Fatal("unbounded caller frame scan")
	}
}

func TestWatchNativeTraceCorrelationNeverWritesProof(t *testing.T) {
	completion := &watchNativeCompletionAttempt{correlation: strings.Repeat("a", 64)}
	registration := &watchNativeRegistrationAttempt{correlation: strings.Repeat("b", 64)}
	ctx := context.WithValue(context.WithValue(context.Background(), watchNativeCompletionContext{}, completion), watchNativeRegistrationContext{}, registration)
	trace := newWatchNativeTxTrace(ctx, watchNativeObservedDB{t: t, metrics: &watchNativeTxMetrics{}}, "readonly")
	if trace.completion != completion.correlation || trace.registration != registration.correlation {
		t.Fatal("trusted correlation missing")
	}
	trace.beginAttempt()
	trace.endAttempt(context.DeadlineExceeded)
	trace.finish(context.DeadlineExceeded)
	if completion.finishBoundary.Load() || completion.deadline.Load() != 0 || registration.commitBoundary.Load() || registration.deadline.Load() != 0 {
		t.Fatal("diagnostic trace changed recovery proof state")
	}
	for _, value := range []string{"", "secret", strings.Repeat("A", 64), strings.Repeat("a", 63) + "/"} {
		if watchNativeTraceHash(value) != "none" {
			t.Fatal("non-hash correlation leaked")
		}
	}
}

func TestWatchNativeTraceFixtureBudgetAndIDsConcurrent(t *testing.T) {
	metrics := &watchNativeTxMetrics{}
	var wg sync.WaitGroup
	ids := make(chan int64, watchNativeTraceDetailLimit+32)
	for range cap(ids) {
		wg.Go(func() {
			trace := newWatchNativeTxTrace(context.Background(), watchNativeObservedDB{t: t, metrics: metrics}, "readonly")
			ids <- trace.id
			if err := trace.step("get", "users", func() error { return context.Canceled }); err != context.Canceled {
				t.Error("cancel identity changed")
			}
			trace.finish(context.Canceled)
		})
	}
	wg.Wait()
	close(ids)
	seen := map[int64]bool{}
	for id := range ids {
		if seen[id] || id < 1 {
			t.Fatal("transaction sequence collision")
		}
		seen[id] = true
	}
	if metrics.details.Load() != watchNativeTraceDetailLimit || metrics.suppressed.Load() != int64(cap(ids)*2-watchNativeTraceDetailLimit) || metrics.classifications.Load() > watchNativeTraceDetailLimit {
		t.Fatal("fixture detail budget exceeded, or suppression counters missing")
	}
}

type nativeTraceContractDB struct {
	dal.DB
	ctx      context.Context
	tx       *nativeTraceContractTX
	options  []dal.TransactionOption
	attempts int
	seen     []error
}

func (db *nativeTraceContractDB) invoke(ctx context.Context, fn func(context.Context) error, opts []dal.TransactionOption) error {
	if ctx != db.ctx || len(opts) != len(db.options) {
		panic("wrapper changed outer context or options")
	}
	for i := range opts {
		if reflect.ValueOf(opts[i]).Pointer() != reflect.ValueOf(db.options[i]).Pointer() {
			panic("wrapper replaced transaction option")
		}
	}
	for range db.attempts {
		db.seen = append(db.seen, fn(ctx))
	}
	return db.seen[len(db.seen)-1]
}
func (db *nativeTraceContractDB) RunReadonlyTransaction(ctx context.Context, fn dal.ROTxWorker, opts ...dal.TransactionOption) error {
	return db.invoke(ctx, func(ctx context.Context) error { return fn(ctx, db.tx) }, opts)
}
func (db *nativeTraceContractDB) RunReadwriteTransaction(ctx context.Context, fn dal.RWTxWorker, opts ...dal.TransactionOption) error {
	return db.invoke(ctx, func(ctx context.Context) error { return fn(ctx, db.tx) }, opts)
}

type nativeTraceContractTX struct {
	dal.ReadwriteTransaction
	ctx    context.Context
	row    record.Record
	query  dal.Query
	reader *nativeTraceContractReader
	calls  []string
	err    error
}

func (tx *nativeTraceContractTX) check(ctx context.Context, name string) {
	if ctx != tx.ctx {
		panic("wrapper changed SDK callback context")
	}
	tx.calls = append(tx.calls, name)
}
func (tx *nativeTraceContractTX) Get(ctx context.Context, row record.Record) error {
	tx.check(ctx, "get")
	if row != tx.row {
		panic("record identity changed")
	}
	row.Data().(map[string]any)["value"] = 42
	return tx.err
}
func (tx *nativeTraceContractTX) GetMulti(ctx context.Context, rows []record.Record) error {
	tx.check(ctx, "get_multi")
	if len(rows) != 1 || rows[0] != tx.row {
		panic("records changed")
	}
	return tx.err
}
func (tx *nativeTraceContractTX) Exists(ctx context.Context, key *record.Key) (bool, error) {
	tx.check(ctx, "exists")
	if key != tx.row.Key() {
		panic("key identity changed")
	}
	return true, tx.err
}
func (tx *nativeTraceContractTX) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	tx.check(ctx, "query")
	if !reflect.DeepEqual(q, tx.query) {
		panic("query identity changed")
	}
	return tx.reader, tx.err
}

type nativeTraceContractReader struct {
	dal.RecordsReader
	row   record.Record
	err   error
	calls *[]string
}

func (r *nativeTraceContractReader) Next() (record.Record, error) {
	*r.calls = append(*r.calls, "next")
	return r.row, r.err
}
func (r *nativeTraceContractReader) Close() error {
	*r.calls = append(*r.calls, "close")
	return r.err
}

func TestWatchNativeTraceWrappersPreserveContractAndRetryErrors(t *testing.T) {
	for _, readwrite := range []bool{false, true} {
		t.Run(fmt.Sprint(readwrite), func(t *testing.T) {
			ctx := context.WithValue(context.Background(), watchNativeCompletionContext{}, &watchNativeCompletionAttempt{})
			err := errors.New("exact callback failure")
			row := record.NewRecordWithData(record.NewKeyWithID("users", "private-key"), map[string]any{})
			tx := &nativeTraceContractTX{ctx: ctx, row: row, query: dal.From(dal.NewRootCollectionRef("users", "")).NewQuery().SelectColumns()}
			tx.reader = &nativeTraceContractReader{row: row, calls: &tx.calls}
			opts := []dal.TransactionOption{dal.TxWithAttempts(3)}
			raw := &nativeTraceContractDB{ctx: ctx, tx: tx, attempts: 2, options: opts}
			metrics := &watchNativeTxMetrics{}
			db := watchNativeObservedDB{DB: raw, t: t, metrics: metrics}
			worker := func(ctx context.Context, reader dal.ReadTransaction) error {
				if e := reader.Get(ctx, row); e != nil || row.Data().(map[string]any)["value"] != 42 {
					t.Fatal("read value changed")
				}
				if e := reader.GetMulti(ctx, []record.Record{row}); e != nil {
					t.Fatal(e)
				}
				if exists, e := reader.Exists(ctx, row.Key()); !exists || e != nil {
					t.Fatal("exists changed")
				}
				r, e := reader.ExecuteQueryToRecordsReader(ctx, tx.query)
				if e != nil {
					t.Fatal(e)
				}
				if got, e := r.Next(); got != row || e != nil {
					t.Fatal("reader value changed")
				}
				if e = r.Close(); e != nil {
					t.Fatal(e)
				}
				return err
			}
			var got error
			if readwrite {
				got = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return worker(ctx, tx) }, opts...)
			} else {
				got = db.RunReadonlyTransaction(ctx, worker, opts...)
			}
			want := []string{"get", "get_multi", "exists", "query", "next", "close", "get", "get_multi", "exists", "query", "next", "close"}
			if got != err || len(raw.seen) != 2 || raw.seen[0] != err || raw.seen[1] != err || !reflect.DeepEqual(tx.calls, want) || metrics.attempts.Load() != 2 || metrics.transactions.Load() != 1 || metrics.classifications.Load() != 0 {
				t.Fatal("wrapper changed order, errors, attempts, or fast-read behavior")
			}
			// Provider errors preserve both values and exact error identity.
			tx.err, tx.reader.err = err, err
			trace := newWatchNativeTxTrace(ctx, db, "readonly")
			reader := watchNativeTraceRead{ReadTransaction: tx, trace: trace}
			if e := reader.Get(ctx, row); e != err {
				t.Fatal("Get error changed")
			}
			if e := reader.GetMulti(ctx, []record.Record{row}); e != err {
				t.Fatal("GetMulti error changed")
			}
			if ok, e := reader.Exists(ctx, row.Key()); !ok || e != err {
				t.Fatal("Exists value/error changed")
			}
			if r, e := reader.ExecuteQueryToRecordsReader(ctx, tx.query); r != tx.reader || e != err {
				t.Fatal("query result/error changed")
			}
			r := watchNativeTraceReader{RecordsReader: tx.reader, trace: trace, table: "users"}
			if v, e := r.Next(); v != row || e != err {
				t.Fatal("Next value/error changed")
			}
			if e := r.Close(); e != err {
				t.Fatal("Close error changed")
			}
		})
	}
}
