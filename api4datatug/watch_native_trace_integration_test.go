//go:build integration

package api4datatug

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"google.golang.org/grpc/status"
)

// Test-only timing observes the actual DALGO/SDK calls without changing their
// contexts, options, ordering, results or transaction attempts. Keys, values,
// predicates, provider messages and record counts never enter the trace.
type watchNativeTxMetrics struct {
	publications *watchNativePublications
	transactions atomic.Int64
	attempts     atomic.Int64
	stages       atomic.Int64
	errors       atomic.Int64
	maxStageMS   atomic.Int64
}

func (m *watchNativeTxMetrics) report(t *testing.T) {
	t.Logf("WATCH_NATIVE_TX_SUMMARY transactions=%d attempts=%d stages=%d errors=%d maxStageMS=%d", m.transactions.Load(), m.attempts.Load(), m.stages.Load(), m.errors.Load(), m.maxStageMS.Load())
}

type watchNativeTxTrace struct {
	publication *watchNativePublicationAttempt
	db          watchNativeObservedDB
	mode        string
	started     time.Time
	attempt     int
	phase       string
	stages      []string
}

func newWatchNativeTxTrace(db watchNativeObservedDB, mode string) *watchNativeTxTrace {
	db.metrics.transactions.Add(1)
	return &watchNativeTxTrace{db: db, mode: mode, started: time.Now(), phase: "sdk_begin"}
}

func (trace *watchNativeTxTrace) beginAttempt() {
	trace.attempt++
	trace.db.metrics.attempts.Add(1)
	trace.phase = "callback"
}

func (trace *watchNativeTxTrace) endAttempt(err error) {
	trace.phase = "sdk_commit_or_retry"
	if err != nil {
		trace.phase = "sdk_after_callback_error"
	}
}

func (trace *watchNativeTxTrace) step(operation, table string, fn func() error) error {
	started := time.Now()
	err := fn()
	elapsed := time.Since(started).Milliseconds()
	trace.db.metrics.stages.Add(1)
	for old := trace.db.metrics.maxStageMS.Load(); elapsed > old; old = trace.db.metrics.maxStageMS.Load() {
		if trace.db.metrics.maxStageMS.CompareAndSwap(old, elapsed) {
			break
		}
	}
	table = watchNativeTraceTable(table)
	stage := fmt.Sprintf("%d:%s:%s:%dms:%s", trace.attempt, operation, table, elapsed, status.Code(err))
	// Retain only the last 16 scalar diagnostics per transaction. Slow and
	// failing operations are also printed when they complete, before eviction.
	if len(trace.stages) == 16 {
		copy(trace.stages, trace.stages[1:])
		trace.stages = trace.stages[:15]
	}
	trace.stages = append(trace.stages, stage)
	unexpected := err != nil && !errors.Is(err, dal.ErrNoMoreRecords) && !record.IsNotFound(err)
	if unexpected || elapsed >= 1000 {
		trace.db.t.Logf("WATCH_NATIVE_TX_STAGE mode=%s attempt=%d operation=%s table=%s durationMS=%d grpc=%s", trace.mode, trace.attempt, operation, table, elapsed, status.Code(err))
	}
	return err
}

func (trace *watchNativeTxTrace) finish(err error) {
	if err != nil {
		trace.db.metrics.errors.Add(1)
	}
	elapsed := time.Since(trace.started).Milliseconds()
	if err != nil || elapsed >= 1000 {
		trace.db.t.Logf("WATCH_NATIVE_TX_TIMING mode=%s phase=%s durationMS=%d attempts=%d grpc=%s stages=%v", trace.mode, trace.phase, elapsed, trace.attempt, status.Code(err), trace.stages)
	}
}

// Only literals describing known tables may be logged. An unexpected or
// dynamic collection name is reduced to other rather than exposing its text.
func watchNativeTraceTable(table string) string {
	switch table {
	case "dt_watch_definitions", "dt_watch_observations", "dt_watch_runs", "dt_watch_runners", "dt_watch_subscriptions", "dt_watch_inbox", "dt_watch_outbox", "dt_watch_audit", "dt_watch_operations", "dt_watch_events", "dt_watch_quotas", "watchCoordinators", "watchAccountNamespaces", "watchRunnerEnrollments", "watchChanges", "watchScopes", "watchControl", "watchSourceManifests", "watchSourceBindings", "projectLifecycle", "users", "spaces", "projects", "detectiveProjects", "detectiveChecks", "detectiveQueries", "queries", "projectMeanings", "environments", "shippingSources", "shippingGenerations", "shippingApplicationBlobs", "shippingRevisions", "none", "multiple":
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
	table := "multiple"
	if len(rows) != 0 {
		table = rows[0].Key().Collection()
		for _, row := range rows[1:] {
			if row.Key().Collection() != table {
				table = "multiple"
				break
			}
		}
	}
	return tx.trace.step("get_multi", table, func() error { return tx.ReadTransaction.GetMulti(ctx, rows) })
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
