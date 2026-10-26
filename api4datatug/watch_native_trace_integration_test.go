//go:build integration

package api4datatug

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Test-only timing observes the actual DALGO/SDK calls without changing their
// contexts, options, ordering, results or transaction attempts. Keys, values,
// predicates, provider messages and record counts never enter the trace.
const (
	watchNativeTraceStageLimit   = 16
	watchNativeTraceAttemptLimit = 8
	watchNativeTraceDetailLimit  = 256
	watchNativeTraceFrameLimit   = 32
)

type watchNativeTxMetrics struct {
	publications      *watchNativePublications
	transactions      atomic.Int64 // Also the fixture-local transaction sequence.
	attempts          atomic.Int64
	stages            atomic.Int64
	errors            atomic.Int64
	maxStageMS        atomic.Int64
	classifications   atomic.Int64
	details           atomic.Int64
	suppressed        atomic.Int64
	stagesTruncated   atomic.Int64
	attemptsTruncated atomic.Int64
}

func (m *watchNativeTxMetrics) report(t *testing.T) {
	t.Logf("WATCH_NATIVE_TX_SUMMARY transactions=%d attempts=%d stages=%d errors=%d maxStageMS=%d classifications=%d details=%d suppressed=%d stagesTruncated=%d attemptsTruncated=%d", m.transactions.Load(), m.attempts.Load(), m.stages.Load(), m.errors.Load(), m.maxStageMS.Load(), m.classifications.Load(), m.details.Load(), m.suppressed.Load(), m.stagesTruncated.Load(), m.attemptsTruncated.Load())
}

func (m *watchNativeTxMetrics) detail() bool {
	for {
		n := m.details.Load()
		if n >= watchNativeTraceDetailLimit {
			m.suppressed.Add(1)
			return false
		}
		if m.details.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

type watchNativeAttemptTiming struct {
	Attempt, SDKGapBeforeMS, CallbackMS int64
	Code                                codes.Code
}

type watchNativeTxTrace struct {
	publication                                    *watchNativePublicationAttempt
	db                                             watchNativeObservedDB
	id                                             int64
	completion, registration                       string
	mode                                           string
	clock                                          func() time.Time
	started, callbackStarted, callbackEnd          time.Time
	attempt                                        int
	phase                                          string // Existing proof-boundary input; diagnostics never change it.
	stages                                         []string
	stagesTruncated, attemptsTruncated             int
	timings                                        [watchNativeTraceAttemptLimit]watchNativeAttemptTiming
	sdkBeforeFirstMS, sdkBetweenMS, sdkAfterLastMS int64
}

func newWatchNativeTxTrace(ctx context.Context, db watchNativeObservedDB, mode string) *watchNativeTxTrace {
	started := time.Now()
	trace := &watchNativeTxTrace{db: db, id: db.metrics.transactions.Add(1), mode: mode, clock: time.Now, started: started, callbackEnd: started, phase: "sdk_begin", completion: "none", registration: "none"}
	// Only trusted fixture contexts contribute hashes; no new transport input or
	// proof classifier is consulted, and no proof state is written here.
	if a, ok := ctx.Value(watchNativeCompletionContext{}).(*watchNativeCompletionAttempt); ok && a != nil {
		trace.completion = watchNativeTraceHash(a.correlation)
	}
	if a, ok := ctx.Value(watchNativeRegistrationContext{}).(*watchNativeRegistrationAttempt); ok && a != nil {
		trace.registration = watchNativeTraceHash(a.correlation)
	}
	return trace
}

func watchNativeTraceHash(value string) string {
	if len(value) != 64 {
		return "none"
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "none"
		}
	}
	return value
}

func (trace *watchNativeTxTrace) beginAttempt() {
	now := trace.clock()
	gap := now.Sub(trace.callbackEnd).Milliseconds()
	if trace.attempt == 0 {
		trace.sdkBeforeFirstMS = gap
	} else {
		trace.sdkBetweenMS += gap
	}
	trace.attempt++
	trace.db.metrics.attempts.Add(1)
	trace.callbackStarted = now
	if trace.attempt <= len(trace.timings) {
		trace.timings[trace.attempt-1] = watchNativeAttemptTiming{Attempt: int64(trace.attempt), SDKGapBeforeMS: gap}
	} else {
		trace.attemptsTruncated++
		trace.db.metrics.attemptsTruncated.Add(1)
	}
	trace.phase = "callback"
}

func (trace *watchNativeTxTrace) endAttempt(err error) {
	trace.callbackEnd = trace.clock()
	if trace.attempt <= len(trace.timings) {
		v := &trace.timings[trace.attempt-1]
		v.CallbackMS = trace.callbackEnd.Sub(trace.callbackStarted).Milliseconds()
		v.Code = status.Code(err)
	}
	trace.phase = "sdk_commit_or_retry"
	if err != nil {
		trace.phase = "sdk_after_callback_error"
	}
}

// The nearest semantic admission role wins by fixed precedence, independently
// of unknown frame names: recipient > runner admission > source > runner auth.
func watchNativeTraceCallerNames(names []string) string {
	rank := 0
	for _, name := range names[:min(len(names), watchNativeTraceFrameLimit)] {
		switch name {
		case "github.com/datatug/backend/facade4datatug.(*CloudWatchService).runnerInTx":
			rank = max(rank, 1)
		case "github.com/datatug/backend/facade4datatug.(*CloudWatchService).admitWatchDefinition", "github.com/datatug/backend/facade4datatug.(*CloudWatchService).bundleInTx":
			rank = max(rank, 2)
		case "github.com/datatug/backend/facade4datatug.(*CloudWatchService).admittedRunner":
			rank = max(rank, 3)
		case "github.com/datatug/backend/facade4datatug.(*CloudWatchService).admitWatchRecipient":
			rank = 4
		}
	}
	return [...]string{"unknown", "runner_authorize", "source_admission", "runner_admission", "recipient_admission"}[rank]
}

func (trace *watchNativeTxTrace) caller() string {
	trace.db.metrics.classifications.Add(1)
	var pcs [watchNativeTraceFrameLimit]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var names [watchNativeTraceFrameLimit]string
	count := 0
	for count < len(names) {
		frame, more := frames.Next()
		names[count] = frame.Function
		count++
		if !more {
			break
		}
	}
	return watchNativeTraceCallerNames(names[:count])
}

func watchNativeTraceOperation(operation string) string {
	switch operation {
	case "get", "get_multi", "exists", "query", "query_next":
		return operation
	default:
		return "unknown"
	}
}

func (trace *watchNativeTxTrace) step(operation, table string, fn func() error) error {
	started := trace.clock()
	err := fn()
	elapsed := trace.clock().Sub(started).Milliseconds()
	trace.db.metrics.stages.Add(1)
	for old := trace.db.metrics.maxStageMS.Load(); elapsed > old; old = trace.db.metrics.maxStageMS.Load() {
		if trace.db.metrics.maxStageMS.CompareAndSwap(old, elapsed) {
			break
		}
	}
	operation, table = watchNativeTraceOperation(operation), watchNativeTraceTable(table)
	caller := "unknown"
	unexpected := err != nil && !errors.Is(err, dal.ErrNoMoreRecords) && !record.IsNotFound(err)
	if unexpected || elapsed >= 1000 {
		// Fast successful reads never walk caller frames, including when their
		// transaction later retries. Suppressed details need no stack either.
		if trace.db.metrics.detail() {
			caller = trace.caller()
			trace.db.t.Logf("WATCH_NATIVE_TX_STAGE tx=%d completion=%s registration=%s mode=%s attempt=%d operation=%s table=%s durationMS=%d grpc=%s caller=%s", trace.id, trace.completion, trace.registration, trace.mode, trace.attempt, operation, table, elapsed, status.Code(err), caller)
		}
	}
	stage := fmt.Sprintf("%d:%s:%s:%dms:%s:%s", trace.attempt, operation, table, elapsed, status.Code(err), caller)
	if len(trace.stages) == watchNativeTraceStageLimit {
		copy(trace.stages, trace.stages[1:])
		trace.stages = trace.stages[:watchNativeTraceStageLimit-1]
		trace.stagesTruncated++
		trace.db.metrics.stagesTruncated.Add(1)
	}
	trace.stages = append(trace.stages, stage)
	return err
}

func (trace *watchNativeTxTrace) finish(err error) {
	if err != nil {
		trace.db.metrics.errors.Add(1)
	}
	now := trace.clock()
	elapsed := now.Sub(trace.started).Milliseconds()
	trace.sdkAfterLastMS = now.Sub(trace.callbackEnd).Milliseconds()
	if trace.attempt == 0 {
		trace.sdkBeforeFirstMS, trace.sdkAfterLastMS = elapsed, 0
	}
	if err != nil || elapsed >= 1000 {
		if trace.db.metrics.detail() {
			// Gaps include SDK begin/commit/rollback/retry/backoff overhead; they
			// are deliberately not described as isolated commit latency.
			trace.db.t.Logf("WATCH_NATIVE_TX_TIMING tx=%d completion=%s registration=%s mode=%s phase=%s durationMS=%d attempts=%d grpc=%s sdkBeforeFirstMS=%d sdkBetweenMS=%d sdkAfterLastMS=%d attemptFields=attempt/gapBeforeMS/callbackMS/grpc callbackTimings=%v attemptsTruncated=%d stagesTruncated=%d stages=%v", trace.id, trace.completion, trace.registration, trace.mode, trace.phase, elapsed, trace.attempt, status.Code(err), trace.sdkBeforeFirstMS, trace.sdkBetweenMS, trace.sdkAfterLastMS, trace.timings[:min(trace.attempt, len(trace.timings))], trace.attemptsTruncated, trace.stagesTruncated, trace.stages)
		}
	}
}

// Only literals describing known tables may be logged. An unexpected or
// dynamic collection name is reduced to other rather than exposing its text.
func watchNativeTraceTable(table string) string {
	switch table {
	case "dt_watch_definitions", "dt_watch_observations", "dt_watch_runs", "dt_watch_runners", "dt_watch_subscriptions", "dt_watch_inbox", "dt_watch_outbox", "dt_watch_audit", "dt_watch_operations", "dt_watch_events", "dt_watch_quotas", "watchCoordinators", "watchAccountNamespaces", "watchRunnerEnrollments", "watchChanges", "watchScopes", "watchControl", "users", "spaces", "projects", "detectiveProjects", "detectiveChecks", "detectiveQueries", "queries", "projectMeanings", "environments", "shippingSources", "shippingGenerations", "shippingApplicationBlobs", "shippingRevisions", "none", "multiple":
		return table
	default:
		return "other"
	}
}

type watchNativeTraceRead struct {
	dal.ReadTransaction
	trace *watchNativeTxTrace
}

func (tx watchNativeTraceRead) Get(ctx context.Context, row record.Record) error {
	tx.trace.publication.readKey(row.Key())
	return tx.trace.step("get", row.Key().Collection(), func() error { return tx.ReadTransaction.Get(ctx, row) })
}

func (tx watchNativeTraceRead) GetMulti(ctx context.Context, rows []record.Record) error {
	if tx.trace.publication != nil {
		tx.trace.publication.invalid = true
	}
	return tx.trace.step("get_multi", "multiple", func() error { return tx.ReadTransaction.GetMulti(ctx, rows) })
}

func (tx watchNativeTraceRead) Exists(ctx context.Context, key *record.Key) (exists bool, err error) {
	if tx.trace.publication != nil {
		tx.trace.publication.invalid = true
	}
	err = tx.trace.step("exists", key.Collection(), func() error {
		var callErr error
		exists, callErr = tx.ReadTransaction.Exists(ctx, key)
		return callErr
	})
	return
}

func (tx watchNativeTraceRead) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (reader dal.RecordsReader, err error) {
	if tx.trace.publication != nil {
		tx.trace.publication.invalid = true
	}
	table := "other"
	if q, ok := query.(dal.StructuredQuery); ok {
		table = q.From().Base().Name()
	}
	err = tx.trace.step("query", table, func() error {
		var callErr error
		reader, callErr = tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, query)
		return callErr
	})
	if err == nil {
		reader = watchNativeTraceReader{RecordsReader: reader, trace: tx.trace, table: table}
	}
	return
}

type watchNativeTraceReader struct {
	dal.RecordsReader
	trace *watchNativeTxTrace
	table string
}

func (reader watchNativeTraceReader) Next() (row record.Record, err error) {
	err = reader.trace.step("query_next", reader.table, func() error {
		var callErr error
		row, callErr = reader.RecordsReader.Next()
		return callErr
	})
	return
}

type watchNativeTraceWrite struct {
	dal.ReadwriteTransaction
	read watchNativeTraceRead
}

func (tx watchNativeTraceWrite) Get(ctx context.Context, row record.Record) error {
	return tx.read.Get(ctx, row)
}
func (tx watchNativeTraceWrite) GetMulti(ctx context.Context, rows []record.Record) error {
	return tx.read.GetMulti(ctx, rows)
}
func (tx watchNativeTraceWrite) Exists(ctx context.Context, key *record.Key) (bool, error) {
	return tx.read.Exists(ctx, key)
}
func (tx watchNativeTraceWrite) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	return tx.read.ExecuteQueryToRecordsReader(ctx, query)
}

func TestWatchNativeTraceTableDoesNotLogDynamicNames(t *testing.T) {
	for _, name := range []string{"dt_watch_inbox", "watchCoordinators", "watchChanges", "watchScopes", "watchControl", "users", "other", "dt_watch_private-value", "projects/sensitive-id", "recipient@example.test"} {
		got := watchNativeTraceTable(name)
		if name == "dt_watch_inbox" || name == "watchCoordinators" || name == "watchChanges" || name == "watchScopes" || name == "watchControl" || name == "users" {
			if got != name {
				t.Fatal("known table was not classified")
			}
		} else if got != "other" {
			t.Fatal("dynamic collection text entered diagnostic output")
		}
	}
}
