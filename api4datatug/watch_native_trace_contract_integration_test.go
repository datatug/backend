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
	"github.com/dal-go/record/update"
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

func TestWatchNativeKeyDiagnosticsKeepHashedIntervalsAcrossFinishOrder(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprint(reverse), func(t *testing.T) {
			m := &watchNativeTxMetrics{}
			m.fixturePhase.Store(3)
			db := watchNativeObservedDB{t: t, metrics: m}
			registration := &watchNativeRegistrationAttempt{correlation: strings.Repeat("a", 64)}
			completion := &watchNativeCompletionAttempt{correlation: strings.Repeat("b", 64)}
			a := newWatchNativeTxTrace(context.WithValue(context.Background(), watchNativeRegistrationContext{}, registration), db, "readwrite")
			b := newWatchNativeTxTrace(context.WithValue(context.Background(), watchNativeCompletionContext{}, completion), db, "readwrite")
			start := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
			a.started, b.started = start, start.Add(time.Second)
			a.clock = func() time.Time { return start.Add(4 * time.Second) }
			b.clock = func() time.Time { return start.Add(3 * time.Second) }
			key := record.NewKeyWithID("dt_watch_runners", "PRIVATE-token-SQL-row")
			a.footprint(key, 1)
			b.footprint(key, 1)
			if a.keyTrace.keys[0] != b.keyTrace.keys[0] || a.keyTrace.keys[0].Access != 1 {
				t.Fatal("read/read observations changed identity or gained write credit")
			}
			b.footprint(key, 2)
			if b.keyTrace.keys[0].Access != 3 || a.keyTrace.keys[0].KeyHash != b.keyTrace.keys[0].KeyHash || len(a.keyTrace.keys[0].KeyHash) != 64 {
				t.Fatal("shared hashed key/access did not survive overlapping traces")
			}
			a.footprint(record.NewKeyWithID("PRIVATE-collection", "PRIVATE-path"), 1)
			lineA, lineB := a.keyDiagnostic(start.Add(4*time.Second)), b.keyDiagnostic(start.Add(3*time.Second))
			for _, line := range []string{lineA, lineB} {
				for _, secret := range []string{"PRIVATE", "token", "SQL", "PRIVATE-path"} {
					if strings.Contains(line, secret) {
						t.Fatal("raw key material entered diagnostic output")
					}
				}
				if !strings.Contains(line, "fixturePhase=replay") || !strings.Contains(line, "startUnixNS=") || !strings.Contains(line, "endUnixNS=") {
					t.Fatal("fixed phase or interval missing")
				}
			}
			if a.keyTrace.keys[1].Table != "other" {
				t.Fatal("dynamic collection name retained")
			}
			first, second := a, b
			if reverse {
				first, second = b, a
			}
			first.finish(nil)
			if second.keyTrace == nil || m.keyTraces != 1 {
				t.Fatal("one finish discarded another active interval")
			}
			second.finish(nil)
			if m.keyTraces != 0 || m.diagnosticEvents != 2 || registration.commitBoundary.Load() || completion.finishBoundary.Load() || registration.deadline.Load() != 0 || completion.deadline.Load() != 0 {
				t.Fatal("diagnostics leaked slots or altered recovery proof")
			}
		})
	}
}

func TestWatchNativeKeyDiagnosticLoggingCannotExtendSDKInterval(t *testing.T) {
	m := &watchNativeTxMetrics{}
	m.fixturePhase.Store(3)
	trace := newWatchNativeTxTrace(context.Background(), watchNativeObservedDB{t: t, metrics: m}, "readwrite")
	start := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
	sdkReturned := start.Add(time.Second)
	trace.started, trace.callbackEnd = start, start
	trace.footprint(record.NewKeyWithID("dt_watch_runs", "private-key"), 2)
	calls := 0
	trace.clock = func() time.Time {
		calls++
		if calls == 1 {
			return sdkReturned
		}
		// Model time advancing while the pre-existing timing log is written.
		return sdkReturned.Add(5 * time.Second)
	}
	formatter := *trace
	trace.finish(context.DeadlineExceeded)
	line := formatter.keyDiagnostic(sdkReturned)
	if !strings.Contains(line, fmt.Sprintf("endUnixNS=%d ", sdkReturned.UnixNano())) || strings.Contains(line, fmt.Sprint(sdkReturned.Add(5*time.Second).UnixNano())) || trace.sdkBeforeFirstMS != 1000 {
		t.Fatal("formatting extended the endpoint beyond the timing record's SDK return")
	}
	if calls != 1 {
		t.Fatalf("diagnostic logging resampled the SDK endpoint: clock calls=%d", calls)
	}
	if m.keyTraces != 0 || m.diagnosticEvents != 1 {
		t.Fatal("endpoint control changed diagnostic cleanup or emission")
	}
}

func TestWatchNativeKeyDiagnosticsHaveGlobalMemoryAndByteBudgets(t *testing.T) {
	m := &watchNativeTxMetrics{}
	m.fixturePhase.Store(1)
	db := watchNativeObservedDB{t: t, metrics: m}
	traces := make([]*watchNativeTxTrace, watchNativeKeyTraceLimit+1)
	for i := range traces {
		traces[i] = newWatchNativeTxTrace(context.Background(), db, "readwrite")
	}
	if traces[len(traces)-1].keyTrace != nil || m.keyTraces != watchNativeKeyTraceLimit {
		t.Fatal("global retained footprint budget exceeded")
	}
	for i := 0; i < watchNativeKeyLimit+1; i++ {
		traces[0].footprint(record.NewKeyWithID("users", fmt.Sprint(i)), 1)
	}
	if traces[0].keyTrace.used != watchNativeKeyLimit || !traces[0].keyTrace.truncated || m.diagnosticTruncated.Load() != 2 {
		t.Fatal("key/active truncation was not bounded and recorded")
	}
	for _, trace := range traces {
		trace.finish(nil)
	}
	if m.keyTraces != 0 {
		t.Fatal("global key slots were not released")
	}
	line := strings.Repeat("x", 1024)
	var wg sync.WaitGroup
	for i := range 128 {
		wg.Go(func() { m.takeDiagnostic(uint8(min(i%4, 2)), line) })
	}
	wg.Wait()
	if m.diagnosticBytes != watchNativeDiagnosticByteLimit || m.diagnosticEvents != 64 || m.takeDiagnostic(2, "x") {
		t.Fatal("global byte budget exceeded or not accounted")
	}
	n := &watchNativeTxMetrics{}
	for i := range watchNativeDiagnosticEventLimit {
		if !n.takeDiagnostic(uint8(min(i%4, 2)), "x") {
			t.Fatal("event budget ended early")
		}
	}
	if n.takeDiagnostic(2, "x") || n.diagnosticEvents != watchNativeDiagnosticEventLimit || n.diagnosticTruncated.Load() != 1 {
		t.Fatal("global event truncation was not recorded")
	}
	if watchNativeFixturePhase(99) != "other" || watchNativeGate("PRIVATE-gate") != "other" || watchNativeGate("real replay accepted by all owners") != "replay_acceptance" {
		t.Fatal("dynamic phase/gate entered diagnostics")
	}
}

type nativeTraceWriteContractTX struct {
	nativeTraceContractTX
	insertOption dal.InsertOption
	updates      []update.Update
	conditions   []dal.Precondition
}

func (s *nativeTraceWriteContractTX) rowCall(ctx context.Context, name string, row record.Record) error {
	s.check(ctx, name)
	if row != s.row {
		panic("record identity changed")
	}
	return s.err
}
func (s *nativeTraceWriteContractTX) keyCall(ctx context.Context, name string, key *record.Key) error {
	s.check(ctx, name)
	if key != s.row.Key() {
		panic("key identity changed")
	}
	return s.err
}
func (s *nativeTraceWriteContractTX) Set(ctx context.Context, row record.Record) error {
	return s.rowCall(ctx, "set", row)
}
func (s *nativeTraceWriteContractTX) Insert(ctx context.Context, row record.Record, opts ...dal.InsertOption) error {
	if len(opts) != 1 || reflect.ValueOf(opts[0]).Pointer() != reflect.ValueOf(s.insertOption).Pointer() {
		panic("insert options changed")
	}
	return s.rowCall(ctx, "insert", row)
}
func (s *nativeTraceWriteContractTX) Delete(ctx context.Context, key *record.Key) error {
	return s.keyCall(ctx, "delete", key)
}
func (s *nativeTraceWriteContractTX) Update(ctx context.Context, key *record.Key, values []update.Update, pre ...dal.Precondition) error {
	if !reflect.DeepEqual(values, s.updates) || !reflect.DeepEqual(pre, s.conditions) {
		panic("updates/preconditions changed")
	}
	return s.keyCall(ctx, "update", key)
}
func (s *nativeTraceWriteContractTX) UpdateRecord(ctx context.Context, row record.Record, values []update.Update, pre ...dal.Precondition) error {
	if !reflect.DeepEqual(values, s.updates) || !reflect.DeepEqual(pre, s.conditions) {
		panic("record updates changed")
	}
	return s.rowCall(ctx, "update_record", row)
}
func (s *nativeTraceWriteContractTX) SetMulti(ctx context.Context, rows []record.Record) error {
	if len(rows) != 1 {
		panic("rows changed")
	}
	return s.rowCall(ctx, "set_multi", rows[0])
}
func (s *nativeTraceWriteContractTX) InsertMulti(ctx context.Context, rows []record.Record, opts ...dal.InsertOption) error {
	if len(rows) != 1 || len(opts) != 1 || reflect.ValueOf(opts[0]).Pointer() != reflect.ValueOf(s.insertOption).Pointer() {
		panic("multi insert arguments changed")
	}
	return s.rowCall(ctx, "insert_multi", rows[0])
}
func (s *nativeTraceWriteContractTX) DeleteMulti(ctx context.Context, keys []*record.Key) error {
	if len(keys) != 1 {
		panic("keys changed")
	}
	return s.keyCall(ctx, "delete_multi", keys[0])
}
func (s *nativeTraceWriteContractTX) UpdateMulti(ctx context.Context, keys []*record.Key, values []update.Update, pre ...dal.Precondition) error {
	if len(keys) != 1 || !reflect.DeepEqual(values, s.updates) || !reflect.DeepEqual(pre, s.conditions) {
		panic("multi updates changed")
	}
	return s.keyCall(ctx, "update_multi", keys[0])
}

func TestWatchNativeKeyWriteWrappersPreserveEveryArgumentAndError(t *testing.T) {
	ctx := context.WithValue(context.Background(), watchNativeRegistrationContext{}, &watchNativeRegistrationAttempt{})
	row := record.NewRecordWithData(record.NewKeyWithID("users", "PRIVATE-token"), map[string]any{"private": "SQL and rows"})
	want := errors.New("exact write failure")
	raw := &nativeTraceWriteContractTX{nativeTraceContractTX: nativeTraceContractTX{ctx: ctx, row: row, err: want}, insertOption: dal.WithAdapterGeneratedID(), updates: []update.Update{update.ByFieldName("private", "SQL")}, conditions: []dal.Precondition{dal.WithExistsPrecondition()}}
	metrics := &watchNativeTxMetrics{}
	metrics.fixturePhase.Store(1)
	trace := newWatchNativeTxTrace(context.Background(), watchNativeObservedDB{t: t, metrics: metrics}, "readwrite")
	defer trace.finish(nil)
	tx := watchNativeTraceWrite{ReadwriteTransaction: raw, read: watchNativeTraceRead{trace: trace}}
	for _, call := range []func() error{
		func() error { return tx.Set(ctx, row) }, func() error { return tx.Insert(ctx, row, raw.insertOption) }, func() error { return tx.Delete(ctx, row.Key()) },
		func() error { return tx.Update(ctx, row.Key(), raw.updates, raw.conditions...) }, func() error { return tx.UpdateRecord(ctx, row, raw.updates, raw.conditions...) }, func() error { return tx.SetMulti(ctx, []record.Record{row}) },
		func() error { return tx.InsertMulti(ctx, []record.Record{row}, raw.insertOption) }, func() error { return tx.DeleteMulti(ctx, []*record.Key{row.Key()}) }, func() error { return tx.UpdateMulti(ctx, []*record.Key{row.Key()}, raw.updates, raw.conditions...) },
	} {
		if call() != want {
			t.Fatal("write error identity changed")
		}
	}
	if !reflect.DeepEqual(raw.calls, []string{"set", "insert", "delete", "update", "update_record", "set_multi", "insert_multi", "delete_multi", "update_multi"}) || trace.keyTrace.used != 1 || trace.keyTrace.keys[0].Access != 2 {
		t.Fatal("write order or bounded access metadata changed")
	}
}
