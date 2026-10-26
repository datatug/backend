package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	core "github.com/datatug/datatug-core/pkg/detective"
)

type watchEventsDelivery struct {
	id    string
	delay time.Duration
}
type watchEventsFixture struct {
	watchAuthorityFixture
	at     *time.Time
	queued *[]watchEventsDelivery
}

func newWatchEventsFixture(t *testing.T) watchEventsFixture {
	t.Helper()
	f := newWatchAuthorityFixture(t)
	at := f.s.now()
	q := []watchEventsDelivery{}
	f.s.now = func() time.Time { return at }
	f.s.enqueue = func(_ context.Context, id string, delay time.Duration) error {
		q = append(q, watchEventsDelivery{id, delay})
		return nil
	}
	eventsClear(t, f.s)
	return watchEventsFixture{f, &at, &q}
}
func eventsClear(t *testing.T, s *CloudWatchService) {
	t.Helper()
	e := s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		q := dal.From(dal.NewCollectionRef(watchChangesCollection, "", watchGlobalRoot())).NewQuery().SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey(watchChangesCollection, reflect.String, new(WatchChange))
		})
		reader, e := tx.ExecuteQueryToRecordsReader(ctx, q)
		if e != nil {
			return e
		}
		defer func() { _ = reader.Close() }()
		keys := []*record.Key{}
		for {
			row, e := reader.Next()
			if errors.Is(e, dal.ErrNoMoreRecords) {
				break
			}
			if e != nil {
				return e
			}
			keys = append(keys, row.Key())
		}
		for _, key := range keys {
			if e = tx.Delete(ctx, key); e != nil {
				return e
			}
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
}
func eventsChange(t *testing.T, f watchEventsFixture, kind, id string, at time.Time) WatchChange {
	t.Helper()
	e := f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return writeWatchChange(ctx, tx, f.scope, kind, id, "1", at)
	})
	if e != nil {
		t.Fatal(e)
	}
	key := watchHash([]string{f.scope.SpaceID, f.scope.ProjectID, f.scope.Environment, kind, id, "1"})
	var change WatchChange
	if e = f.s.db.Get(context.Background(), watchChangeRecord(key, &change)); e != nil {
		t.Fatal(e)
	}
	return change
}
func eventsSave(t *testing.T, s *CloudWatchService, row record.Record) {
	t.Helper()
	if e := s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, row) }); e != nil {
		t.Fatal(e)
	}
}
func eventsRead(t *testing.T, f watchEventsFixture, id string) WatchChange {
	t.Helper()
	var v WatchChange
	if e := f.s.db.Get(context.Background(), watchChangeRecord(id, &v)); e != nil {
		t.Fatal(e)
	}
	return v
}
func eventsActive(t *testing.T, f watchEventsFixture) watchActiveScope {
	t.Helper()
	var v watchActiveScope
	if e := f.s.db.Get(context.Background(), watchScopeRecord(f.scope, &v)); e != nil {
		t.Fatal(e)
	}
	return v
}

func TestWatchEventsPublicationDelayRetryAndConsumption(t *testing.T) {
	f := newWatchEventsFixture(t)
	ctx := context.Background()
	past := eventsChange(t, f, "watch", "past", f.at.Add(-time.Second))
	future := eventsChange(t, f, "watch", "future", f.at.Add(time.Hour))
	result, e := f.s.PublishChanges(ctx, 20)
	if e != nil || result.Published != 2 || result.Examined != 2 {
		t.Fatal(result, e)
	}
	for _, sent := range *f.queued {
		expected := time.Duration(0)
		if sent.id == future.ID {
			expected = time.Hour
		}
		if sent.delay != expected {
			t.Fatal(sent, expected)
		}
	}
	if got := eventsRead(t, f, future.ID); got.State != "queued" || !got.RetryAt.Equal(future.NotBefore.Add(2*time.Minute)) {
		t.Fatal(got)
	}
	result, e = f.s.ProcessChange(ctx, past.ID)
	if e != nil || result.Processed != 1 {
		t.Fatal(result, e)
	}
	if row := eventsRead(t, f, past.ID); row.State != "done" || row.ExpiresAt == nil {
		t.Fatal(row)
	}
	if result, e = f.s.ProcessChange(ctx, past.ID); e != nil || result.Processed != 0 {
		t.Fatal("duplicate changed terminal state", result, e)
	}
	if _, e = f.s.ProcessChange(ctx, future.ID); !errors.Is(e, watch.ErrConflict) {
		t.Fatal(e)
	}
	*f.at = f.at.Add(time.Hour + 3*time.Minute)
	*f.queued = nil
	result, e = f.s.CatchUp(ctx)
	if e != nil || result.Published != 1 || len(*f.queued) != 1 || (*f.queued)[0].id != future.ID {
		t.Fatal(result, *f.queued, e)
	}
}
func TestWatchEventsLostPublishAndCompetingConsumerDoNotLoseWork(t *testing.T) {
	for _, mode := range []string{"enqueue-fails", "ack-fails", "consumer-wins"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchEventsFixture(t)
			ctx := context.Background()
			change := eventsChange(t, f, "watch", "race", *f.at)
			raw := f.s.db
			switch mode {
			case "enqueue-fails":
				f.s.enqueue = func(context.Context, string, time.Duration) error { return errWatchAuthority }
			case "ack-fails":
				f.s.db = watchAuthorityFaultDB{raw, &watchAuthorityFault{kind: "set", table: watchChangesCollection, at: 1}}
			case "consumer-wins":
				f.s.enqueue = func(ctx context.Context, id string, _ time.Duration) error {
					row := eventsRead(t, f, id)
					row.State = "done"
					eventsSave(t, f.s, watchChangeRecord(id, &row))
					return nil
				}
			}
			result, e := f.s.PublishChanges(ctx, 1)
			f.s.db = raw
			if mode == "consumer-wins" {
				if e != nil || result.Published != 1 || eventsRead(t, f, change.ID).State != "done" {
					t.Fatal(result, e)
				}
				return
			}
			if e == nil || result.Published != 0 || eventsRead(t, f, change.ID).State != "pending" {
				t.Fatal("failed publication lost pending event", result, e)
			}
			f.s.enqueue = func(_ context.Context, id string, d time.Duration) error {
				*f.queued = append(*f.queued, watchEventsDelivery{id, d})
				return nil
			}
			if result, e = f.s.PublishChanges(ctx, 1); e != nil || result.Published != 1 {
				t.Fatal(result, e)
			}
		})
	}
}
func TestWatchEventsTickCoalescingAndGenerationFences(t *testing.T) {
	f := newWatchEventsFixture(t)
	ctx := context.Background()
	first := eventsChange(t, f, "watch", "first", *f.at)
	if _, e := f.s.finishWatchChange(ctx, first, f.scope, 0, f.at.Add(time.Hour), true, false); e != nil {
		t.Fatal(e)
	}
	active := eventsActive(t, f)
	for i := 0; i < 25; i++ {
		event := eventsChange(t, f, "watch", fmt.Sprint("duplicate", i), *f.at)
		if _, e := f.s.finishWatchChange(ctx, event, f.scope, active.Generation, f.at.Add(2*time.Hour), true, false); e != nil {
			t.Fatal(e)
		}
	}
	if now := eventsActive(t, f); now.Generation != active.Generation || now.TickID != active.TickID {
		t.Fatal("edits forked tick chain", now, active)
	}
	urgent := eventsChange(t, f, "WatchOutboxReady", "result", *f.at)
	if _, e := f.s.finishWatchChange(ctx, urgent, f.scope, active.Generation, *f.at, true, false); e != nil {
		t.Fatal(e)
	}
	next := eventsActive(t, f)
	if next.Generation != active.Generation+1 || next.TickID == active.TickID || !next.NextTick.Equal(f.at.Add(time.Second)) {
		t.Fatal(next)
	}
	*f.at = f.at.Add(time.Hour + time.Second)
	obsolete := eventsRead(t, f, active.TickID)
	if report, e := f.s.ProcessChange(ctx, obsolete.ID); e != nil || report.Processed != 1 {
		t.Fatal(report, e)
	}
	if current := eventsActive(t, f); current.TickID != next.TickID || !current.Enabled {
		t.Fatal("stale tick disabled current chain", current)
	}
	noop := eventsChange(t, f, "watch", "no-work-stale", *f.at)
	if _, e := f.s.finishWatchChange(ctx, noop, f.scope, active.Generation, time.Time{}, false, false); e != nil {
		t.Fatal(e)
	}
	if !eventsActive(t, f).Enabled {
		t.Fatal("stale no-work ack disabled newer chain")
	}
	stop := eventsChange(t, f, "watch", "no-work-current", *f.at)
	if _, e := f.s.finishWatchChange(ctx, stop, f.scope, next.Generation, time.Time{}, false, false); e != nil {
		t.Fatal(e)
	}
	if current := eventsActive(t, f); current.Enabled || current.TickID != "" {
		t.Fatal(current)
	}
}
func TestWatchEventsDurableRegistryRecoversMissingAndTerminalTick(t *testing.T) {
	for _, mode := range []string{"missing", "done", "pending", "future", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchEventsFixture(t)
			ctx := context.Background()
			active := watchActiveScope{SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID, Environment: f.scope.Environment, Enabled: true, Generation: 1, TickID: watchHash("tick"), NextTick: f.at.Add(-time.Second)}
			if mode == "future" {
				active.NextTick = f.at.Add(time.Hour)
			}
			if mode == "disabled" {
				active.Enabled = false
			}
			eventsSave(t, f.s, watchScopeRecord(f.scope, &active))
			if mode == "done" || mode == "pending" {
				change := WatchChange{ID: active.TickID, State: mode}
				eventsSave(t, f.s, watchChangeRecord(change.ID, &change))
			}
			if e := f.s.recoverWatchTicks(ctx); e != nil {
				t.Fatal(e)
			}
			var got WatchChange
			e := f.s.db.Get(ctx, watchChangeRecord(active.TickID, &got))
			if mode == "future" || mode == "disabled" {
				if !record.IsNotFound(e) {
					t.Fatal(got, e)
				}
				return
			}
			if e != nil || got.State != "pending" {
				t.Fatal(got, e)
			}
			if mode != "pending" && (!got.NotBefore.Equal(active.NextTick) || got.Generation != active.Generation) {
				t.Fatal(got)
			}
		})
	}
}

func TestWatchEventsBoundedSourceContinuationAndIdleScope(t *testing.T) {
	f := newWatchEventsFixture(t)
	ctx := context.Background()
	h, e := f.s.ForUser(ctx, "actor", f.scope)
	if e != nil {
		t.Fatal(e)
	}
	store := h.(*watchdaemon.Server).Store.(*watch.Store)
	actor := watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}
	for i := 0; i < 12; i++ {
		d := f.definition
		d.ID = fmt.Sprint("source-", i)
		if _, e = store.PutDefinition(ctx, actor, d, fmt.Sprint("source-op-", i), 0); e != nil {
			t.Fatal(i, e)
		}
	}
	eventsClear(t, f.s)
	event := eventsChange(t, f, "check", "current-check", *f.at)
	if report, e := f.s.ProcessChange(ctx, event.ID); e != nil || report.Processed != 0 {
		t.Fatal(report, e)
	}
	continued := eventsRead(t, f, event.ID)
	if len(continued.SourceCursor) != 64 || continued.State != "queued" {
		t.Fatal("source pass not durably continued", continued)
	}
	if report, e := f.s.ProcessChange(ctx, event.ID); e != nil || report.Processed != 1 {
		t.Fatal(report, e)
	}
	if row := eventsRead(t, f, event.ID); row.State != "done" {
		t.Fatal(row)
	}
	active := eventsActive(t, f)
	if !active.Enabled || active.Generation != 1 || !active.NextTick.After(*f.at) {
		t.Fatal("work has no coalesced future tick", active)
	}
	// A separate source event with no routing environment uses only the existing
	// project registry's environment and revalidates each definition's own scope.
	eventsClear(t, f.s)
	event = eventsChange(t, f, "query", "all-env", *f.at)
	event.Environment = ""
	eventsSave(t, f.s, watchChangeRecord(event.ID, &event))
	if _, e = f.s.ProcessChange(ctx, event.ID); e != nil {
		t.Fatal(e)
	}
	idle := newWatchEventsFixture(t)
	event = eventsChange(t, idle, "check", "idle", *idle.at)
	event.Environment = ""
	eventsSave(t, idle.s, watchChangeRecord(event.ID, &event))
	if report, e := idle.s.ProcessChange(ctx, event.ID); e != nil || report.Processed != 1 {
		t.Fatal(report, e)
	}
}
func TestWatchEventsProjectAbsenceIsFreshlyProved(t *testing.T) {
	for _, mode := range []string{"source-missing", "project-missing", "project-outage"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchEventsFixture(t)
			ctx := context.Background()
			event := eventsChange(t, f, "watch", "failed-worker", *f.at)
			cause := watch.ErrNotFound
			if mode == "project-missing" {
				project, _ := models4datatug.NewSharedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
				if e := f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, project.Key()) }); e != nil {
					t.Fatal(e)
				}
			}
			if mode == "project-outage" {
				f.s.db = watchAuthorityFaultDB{f.s.db, &watchAuthorityFault{kind: "get", table: "projects", at: 1}}
			}
			report, e := f.s.watchWorkerFailure(ctx, event, f.scope, 0, cause)
			if mode == "project-missing" {
				if e != nil || report.Processed != 1 || eventsRead(t, f, event.ID).State != "done" {
					t.Fatal(report, e)
				}
				return
			}
			want := error(cause)
			if mode == "project-outage" {
				want = errWatchAuthority
			}
			requireWatchAuthorityError(t, e, want)
			if eventsRead(t, f, event.ID).State != "pending" {
				t.Fatal("source absence or outage was treated as deleted project")
			}
		})
	}
}
func TestWatchEventsRecoveryCursorVisitsLaterScopes(t *testing.T) {
	f := newWatchEventsFixture(t)
	ctx := context.Background()
	type entry struct {
		scope WatchCloudScope
		id    string
	}
	items := []entry{}
	for i := 0; i < 25; i++ {
		scope := WatchCloudScope{f.scope.SpaceID, fmt.Sprint("project-", i), "demo"}
		items = append(items, entry{scope, watchScopeRecord(scope, new(watchActiveScope)).Key().ID.(string)})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].id < items[j].id })
	for i, item := range items {
		active := watchActiveScope{SpaceID: item.scope.SpaceID, ProjectID: item.scope.ProjectID, Environment: item.scope.Environment, Enabled: i >= 20, NextTick: f.at.Add(-time.Second), Generation: 1, TickID: watchHash(item.id)}
		eventsSave(t, f.s, watchScopeRecord(item.scope, &active))
	}
	if e := f.s.recoverWatchTicks(ctx); e != nil {
		t.Fatal(e)
	}
	if e := f.s.recoverWatchTicks(ctx); e != nil {
		t.Fatal(e)
	}
	for _, item := range items[20:] {
		var tick WatchChange
		if e := f.s.db.Get(ctx, watchChangeRecord(watchHash(item.id), &tick)); e != nil || tick.State != "pending" {
			t.Fatal("first page starved later scope", tick, e)
		}
	}
}
func TestWatchEventsInvalidRequestsAndPoisonMetadata(t *testing.T) {
	f := newWatchEventsFixture(t)
	ctx := context.Background()
	var absent *CloudWatchService
	_, e := absent.PublishChanges(ctx, 1)
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = f.s.PublishChanges(ctx, 21)
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = absent.CatchUp(ctx)
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = absent.ProcessChange(ctx, "a")
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	if e = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return writeWatchChange(ctx, tx, WatchCloudScope{}, "watch", "id", "1", *f.at)
	}); !errors.Is(e, watch.ErrInvalid) {
		t.Fatal(e)
	}
	for _, mode := range []string{"change-id", "scope", "active-scope", "active-generation", "active-tick", "generation-overflow"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchEventsFixture(t)
			event := eventsChange(t, f, "watch", mode, *f.at)
			switch mode {
			case "change-id":
				event.ID = "wrong"
				eventsSave(t, f.s, watchChangeRecord(watchHash([]string{f.scope.SpaceID, f.scope.ProjectID, f.scope.Environment, "watch", mode, "1"}), &event))
				_, e := f.s.ProcessChange(ctx, watchHash([]string{f.scope.SpaceID, f.scope.ProjectID, f.scope.Environment, "watch", mode, "1"}))
				requireWatchAuthorityError(t, e, watch.ErrInvalid)
			case "scope":
				event.Environment = "../secret"
				eventsSave(t, f.s, watchChangeRecord(event.ID, &event))
				_, e := f.s.ProcessChange(ctx, event.ID)
				requireWatchAuthorityError(t, e, watch.ErrInvalid)
			default:
				active := watchActiveScope{SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID, Environment: f.scope.Environment, Enabled: true, NextTick: f.at.Add(-time.Second), Generation: 1, TickID: watchHash("active")}
				if mode == "active-scope" {
					active.Environment = "../secret"
				}
				if mode == "active-generation" {
					active.Generation = 0
				}
				if mode == "active-tick" {
					active.TickID = "../invalid"
				}
				if mode == "generation-overflow" {
					active.Generation = 1
					f.s.db = watchEventsGenerationDB{f.s.db}
				}
				eventsSave(t, f.s, watchScopeRecord(f.scope, &active))
				if mode == "generation-overflow" {
					_, e := f.s.finishWatchChange(ctx, event, f.scope, int64(^uint64(0)>>1), *f.at, true, false)
					requireWatchAuthorityError(t, e, watch.ErrCapacity)
				} else {
					requireWatchAuthorityError(t, f.s.recoverWatchTicks(ctx), watch.ErrInvalid)
				}
			}
		})
	}
}

type watchEventsGenerationDB struct{ dal.DB }

func (db watchEventsGenerationDB) RunReadwriteTransaction(ctx context.Context, fn dal.RWTxWorker, o ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return fn(ctx, watchEventsGenerationTx{tx})
	}, o...)
}

type watchEventsGenerationTx struct{ dal.ReadwriteTransaction }

func (tx watchEventsGenerationTx) Get(ctx context.Context, r record.Record) error {
	e := tx.ReadwriteTransaction.Get(ctx, r)
	if e == nil {
		if active, ok := r.Data().(*watchActiveScope); ok {
			active.Generation = int64(^uint64(0) >> 1)
		}
	}
	return e
}

func TestWatchEventsAdapterFailuresRetainDurableRetry(t *testing.T) {
	for _, phase := range []string{"finish", "recover", "catchup", "process", "publish"} {
		for _, kind := range []string{"get", "query", "next", "set", "insert", "transaction", "readonly"} {
			t.Run(phase+"/"+kind, func(t *testing.T) {
				makeAction := func() (watchEventsFixture, WatchChange, func() error) {
					f := newWatchEventsFixture(t)
					ctx := context.Background()
					event := eventsChange(t, f, "watch", "fault", *f.at)
					switch phase {
					case "finish":
						f.s.enqueue = nil
						return f, event, func() error {
							_, e := f.s.finishWatchChange(ctx, event, f.scope, 0, f.at.Add(time.Second), true, false)
							return e
						}
					case "recover":
						active := watchActiveScope{SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID, Environment: f.scope.Environment, Enabled: true, Generation: 1, NextTick: f.at.Add(-time.Second), TickID: watchHash("missing-tick")}
						eventsSave(t, f.s, watchScopeRecord(f.scope, &active))
						return f, event, func() error { return f.s.recoverWatchTicks(ctx) }
					case "catchup":
						event.State = "queued"
						event.RetryAt = *f.at
						eventsSave(t, f.s, watchChangeRecord(event.ID, &event))
						return f, event, func() error { _, e := f.s.CatchUp(ctx); return e }
					case "publish":
						return f, event, func() error { _, e := f.s.PublishChanges(ctx, 1); return e }
					default:
						return f, event, func() error { _, e := f.s.ProcessChange(ctx, event.ID); return e }
					}
				}
				f, _, action := makeAction()
				trace := &watchAuthorityFault{kind: kind}
				f.s.db = watchAuthorityFaultDB{f.s.db, trace}
				if e := action(); e != nil {
					t.Fatal("successful trace", e)
				}
				for n := 1; n <= trace.calls; n++ {
					f, event, action := makeAction()
					raw := f.s.db
					fault := &watchAuthorityFault{kind: kind, at: n}
					f.s.db = watchAuthorityFaultDB{raw, fault}
					e := action()
					f.s.db = raw
					if !fault.triggered || e == nil {
						t.Fatal("adapter failure swallowed", phase, kind, n, e)
					}
					row := eventsRead(t, f, event.ID)
					if phase == "finish" && row.State != "pending" {
						t.Fatal("failed atomic finish lost pending event", row)
					}
					if phase == "catchup" && row.State == "done" {
						t.Fatal("failed catchup silently consumed event", row)
					}
				}
			})
		}
	}
}
func TestWatchEventsWorkerFailureKeepsPendingSourceWork(t *testing.T) {
	for _, mode := range []string{"missing-project", "project-outage", "next-wakeup", "bad-config", "source-read"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchEventsFixture(t)
			ctx := context.Background()
			kind := "watch"
			if mode == "source-read" {
				h, e := f.s.ForUser(ctx, "actor", f.scope)
				if e != nil {
					t.Fatal(e)
				}
				store := h.(*watchdaemon.Server).Store.(*watch.Store)
				if _, e = store.PutDefinition(ctx, watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, f.definition, "source-fault", 0); e != nil {
					t.Fatal(e)
				}
				eventsClear(t, f.s)
				kind = "check"
			}
			event := eventsChange(t, f, kind, mode, *f.at)
			raw := f.s.db
			switch mode {
			case "missing-project":
				p, _ := models4datatug.NewSharedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
				if e := f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, p.Key()) }); e != nil {
					t.Fatal(e)
				}
			case "project-outage":
				f.s.db = watchAuthorityFaultDB{raw, &watchAuthorityFault{kind: "get", table: "projects", at: 1}}
			case "next-wakeup":
				f.s.db = watchAuthorityFaultDB{raw, &watchAuthorityFault{kind: "query", table: "dt_watch_observations", at: 2}}
			case "source-read":
				f.s.db = watchAuthorityFaultDB{raw, &watchAuthorityFault{kind: "get", table: "dt_watch_definitions", at: 1}}
			case "bad-config":
				f.s.limits.MinIntervalSeconds = 1
			}
			report, e := f.s.ProcessChange(ctx, event.ID)
			f.s.db = raw
			if mode == "missing-project" {
				if e != nil || report.Processed != 1 || eventsRead(t, f, event.ID).State != "done" {
					t.Fatal(report, e)
				}
				return
			}
			want := errWatchAuthority
			if mode == "bad-config" {
				want = watch.ErrInvalid
			}
			requireWatchAuthorityError(t, e, want)
			if eventsRead(t, f, event.ID).State != "pending" {
				t.Fatal("worker failure acknowledged event")
			}
		})
	}
}

type watchEventsRecordsDB struct {
	dal.DB
	table string
	rows  []record.Record
}

func (db watchEventsRecordsDB) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if q.(dal.StructuredQuery).From().Base().(dal.CollectionRef).Name() == db.table {
		return dal.NewRecordsReader(db.rows), nil
	}
	return db.DB.ExecuteQueryToRecordsReader(ctx, q)
}
func (db watchEventsRecordsDB) RunReadwriteTransaction(ctx context.Context, fn dal.RWTxWorker, o ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return fn(ctx, watchEventsRecordsTx{tx, db.table, db.rows})
	}, o...)
}

type watchEventsRecordsTx struct {
	dal.ReadwriteTransaction
	table string
	rows  []record.Record
}

func (tx watchEventsRecordsTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if q.(dal.StructuredQuery).From().Base().(dal.CollectionRef).Name() == tx.table {
		return dal.NewRecordsReader(tx.rows), nil
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}
func TestWatchEventsRejectsWrongProviderRowsAndCloseFailure(t *testing.T) {
	for _, phase := range []string{"publish", "catchup", "recover"} {
		t.Run(phase, func(t *testing.T) {
			f := newWatchEventsFixture(t)
			ctx := context.Background()
			table := watchChangesCollection
			if phase == "recover" {
				table = watchScopesCollection
			}
			f.s.db = watchEventsRecordsDB{f.s.db, table, []record.Record{record.NewRecordWithData(record.NewKeyWithID(table, "provider-row"), "wrong provider type")}}
			var e error
			switch phase {
			case "publish":
				_, e = f.s.PublishChanges(ctx, 20)
			case "catchup":
				_, e = f.s.CatchUp(ctx)
			case "recover":
				e = f.s.recoverWatchTicks(ctx)
			}
			requireWatchAuthorityError(t, e, watch.ErrInvalid)
		})
	}
	for _, phase := range []string{"catchup", "recover"} {
		t.Run("close/"+phase, func(t *testing.T) {
			f := newWatchEventsFixture(t)
			table := watchChangesCollection
			if phase == "recover" {
				table = watchScopesCollection
			}
			fault := &watchAuthorityFault{kind: "close", table: table, at: 1}
			f.s.db = watchAuthorityFaultDB{f.s.db, fault}
			var e error
			if phase == "recover" {
				e = f.s.recoverWatchTicks(context.Background())
			} else {
				_, e = f.s.CatchUp(context.Background())
			}
			if !fault.triggered {
				t.Fatal("reader not closed")
			}
			requireWatchAuthorityError(t, e, errWatchAuthority)
		})
	}
}
func TestWatchEventsCatalogProducerKinds(t *testing.T) {
	for _, kind := range []string{"save-validator", "save-query-validators", "run-check"} {
		t.Run(kind, func(t *testing.T) {
			f := newWatchEventsFixture(t)
			ctx := context.Background()
			request := HostedDetectiveAction{SpaceID: f.scope.SpaceID, ActionRequest: core.ActionRequest{Project: f.scope.ProjectID, Type: kind}}
			result := HostedDetectiveResponse{Revision: 1}
			result.Validator = new(core.PublishedValidator)
			result.Validator.ID = "validator"
			result.QueryValidators = new(core.QueryValidators)
			result.QueryValidators.QueryID = "query"
			if e := f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return recordWatchCatalogChange(ctx, tx, request, result, *f.at)
			}); e != nil {
				t.Fatal(e)
			}
			report, e := f.s.PublishChanges(ctx, 20)
			expected := 1
			if kind == "run-check" {
				expected = 0
			}
			if e != nil || report.Examined != expected {
				t.Fatal(report, e)
			}
		})
	}
}

func eventsDefinitions(t *testing.T, f watchEventsFixture, count int) {
	t.Helper()
	ctx := context.Background()
	h, e := f.s.ForUser(ctx, "actor", f.scope)
	if e != nil {
		t.Fatal(e)
	}
	store := h.(*watchdaemon.Server).Store.(*watch.Store)
	for i := 0; i < count; i++ {
		d := f.definition
		d.ID = fmt.Sprint("definition-", i)
		if _, e = store.PutDefinition(ctx, watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, d, fmt.Sprint("definition-op-", i), 0); e != nil {
			t.Fatal(e)
		}
	}
	eventsClear(t, f.s)
}

type watchEventsOldReadDB struct {
	dal.DB
	id string
}

func (db watchEventsOldReadDB) Get(ctx context.Context, r record.Record) error {
	e := db.DB.Get(ctx, r)
	if e == nil && r.Key().Collection() == watchChangesCollection && r.Key().ID == db.id {
		value := r.Data().(*WatchChange)
		value.State = "pending"
		value.SourceCursor = ""
	}
	return e
}
func TestWatchEventsSourceCursorAcknowledgementIsAtomicAndFenced(t *testing.T) {
	for _, mode := range []string{"read-failure", "write-failure", "newer-cursor", "already-done"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchEventsFixture(t)
			ctx := context.Background()
			eventsDefinitions(t, f, 12)
			event := eventsChange(t, f, "check", mode, *f.at)
			raw := f.s.db
			switch mode {
			case "read-failure":
				f.s.db = watchAuthorityFaultDB{raw, &watchAuthorityFault{kind: "get", table: watchChangesCollection, at: 2}}
			case "write-failure":
				f.s.db = watchAuthorityFaultDB{raw, &watchAuthorityFault{kind: "set", table: watchChangesCollection, at: 1}}
			case "newer-cursor", "already-done":
				event.SourceCursor = watchHash("newer-authoritative-cursor")
				if mode == "already-done" {
					event.State = "done"
				}
				eventsSave(t, f.s, watchChangeRecord(event.ID, &event))
				f.s.db = watchEventsOldReadDB{raw, event.ID}
			}
			_, e := f.s.ProcessChange(ctx, event.ID)
			f.s.db = raw
			row := eventsRead(t, f, event.ID)
			if mode == "read-failure" || mode == "write-failure" {
				requireWatchAuthorityError(t, e, errWatchAuthority)
				if row.SourceCursor != "" || row.State != "pending" {
					t.Fatal("partial cursor acknowledgement", row)
				}
				return
			}
			if e != nil || row.SourceCursor != event.SourceCursor {
				t.Fatal("stale worker replaced current cursor", row, e)
			}
			if mode == "already-done" && row.State != "done" {
				t.Fatal("stale worker revived acknowledged event", row)
			}
		})
	}
}

type watchEventsStaleQueueDB struct {
	dal.DB
	row WatchChange
}

func (db watchEventsStaleQueueDB) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if q.(dal.StructuredQuery).Where() != nil && strings.Contains(q.(dal.StructuredQuery).Where().String(), "queued") {
		old := db.row
		return dal.NewRecordsReader([]record.Record{watchChangeRecord(old.ID, &old)}), nil
	}
	return db.DB.ExecuteQueryToRecordsReader(ctx, q)
}
func TestWatchEventsCatchupRechecksQueuedStateBeforeRevival(t *testing.T) {
	for _, mode := range []string{"done", "newer-retry"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchEventsFixture(t)
			ctx := context.Background()
			event := eventsChange(t, f, "watch", mode, *f.at)
			event.State = "queued"
			event.RetryAt = *f.at
			current := event
			if mode == "done" {
				current.State = "done"
			} else {
				current.RetryAt = f.at.Add(time.Hour)
			}
			eventsSave(t, f.s, watchChangeRecord(event.ID, &current))
			raw := f.s.db
			f.s.db = watchEventsStaleQueueDB{raw, event}
			report, e := f.s.CatchUp(ctx)
			f.s.db = raw
			if e != nil || report.Published != 0 {
				t.Fatal(report, e)
			}
			if row := eventsRead(t, f, event.ID); row.State != current.State || !row.RetryAt.Equal(current.RetryAt) {
				t.Fatal("catchup overwrote newer current state", row, current)
			}
		})
	}
}
func TestWatchEventsCompletedAckIsIdempotent(t *testing.T) {
	f := newWatchEventsFixture(t)
	ctx := context.Background()
	event := eventsChange(t, f, "watch", "idempotent-ack", *f.at)
	if _, e := f.s.finishWatchChange(ctx, event, f.scope, 0, time.Time{}, false, false); e != nil {
		t.Fatal(e)
	}
	report, e := f.s.finishWatchChange(ctx, event, f.scope, 0, f.at.Add(time.Minute), true, false)
	if e != nil || report.Processed != 0 {
		t.Fatal(report, e)
	}
	var active watchActiveScope
	e = f.s.db.Get(ctx, watchScopeRecord(f.scope, &active))
	if e != nil || active.Enabled {
		t.Fatal("duplicate ack invented work", active, e)
	}
}
