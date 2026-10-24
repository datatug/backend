package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

func TestWorkWatchDeletedSourceBlocksNewHandoffsAndPreservesCommittedHistory(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	original := watchCreate(f, "incident", "before-source-delete")
	incident, e := f.s.WatchAction(f.ctx, "actor", original)
	if e != nil {
		t.Fatal(e)
	}
	target := f.create("task")
	h.mu.Lock()
	h.definition.Lifecycle = "deleted"
	h.definition.Enabled = false
	h.mu.Unlock()
	create := watchCreate(f, "case", "after-source-delete")
	for _, request := range []m.WorkWatchAction{
		create,
		{SpaceID: f.space, ProjectID: f.project, OperationID: "link-deleted-source", Action: "link", WatchID: "watch", EventID: "event-1", ItemID: target.Item.ID, ExpectedVersion: target.Item.Version},
		{SpaceID: f.space, ProjectID: f.project, OperationID: "sync-deleted-source", Action: "sync", WatchID: "watch", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version},
	} {
		if _, e = f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveUnauthorized) {
			t.Fatalf("%s allowed a new deleted-source handoff: %v", request.Action, e)
		}
	}
	h.mu.Lock()
	requests := h.requests
	h.mu.Unlock()
	retained, e := f.s.Get(f.ctx, "actor", f.space, f.project, incident.Item.ID)
	if e != nil || !reflect.DeepEqual(retained.WatchEvidence, incident.WatchEvidence) || retained.Item.Version != incident.Item.Version {
		t.Fatalf("source deletion lost committed history %+v %v", retained, e)
	}
	replay, e := f.s.WatchAction(f.ctx, "actor", original)
	if e != nil || replay.Item.ID != incident.Item.ID || replay.Item.Version != incident.Item.Version {
		t.Fatalf("committed receipt became new deleted-source work %+v %v", replay, e)
	}
	h.mu.Lock()
	after := h.requests
	h.mu.Unlock()
	if after != requests {
		t.Fatal("local history/receipt recovery contacted deleted source")
	}
	page, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
	if e != nil || len(page.Items) != 2 {
		t.Fatal("deleted source created duplicate work", e)
	}
	if current := f.get(target.Item.ID); current.Item.Version != target.Item.Version || len(current.WatchEvidence) != 0 {
		t.Fatal("rejected link mutated its target")
	}
}

func TestWorkWatchRemovedTargetRejectsLinkSyncReplayAndCorrelationWithoutRecreation(t *testing.T) {
	f, _ := newWorkWatchFixture(t)
	original := watchCreate(f, "task", "before-target-removal")
	item, e := f.s.WatchAction(f.ctx, "actor", original)
	if e != nil {
		t.Fatal(e)
	}
	// Product deletion is archival. Simulate an externally removed/restored
	// canonical record while its durable receipt/links/evidence still exist.
	e = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, m.NewDetectiveDocumentKey(f.space, f.project, m.WorkItemsCollection, item.Item.ID))
	})
	if e != nil {
		t.Fatal(e)
	}
	correlated := watchCreate(f, "task", "after-target-removal")
	for _, request := range []m.WorkWatchAction{
		original,
		correlated,
		{SpaceID: f.space, ProjectID: f.project, OperationID: "link-removed-target", Action: "link", WatchID: "watch", EventID: "event-1", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version},
		{SpaceID: f.space, ProjectID: f.project, OperationID: "sync-removed-target", Action: "sync", WatchID: "watch", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version},
	} {
		if _, e = f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrWorkNotFound) {
			t.Fatalf("%s recreated or accepted removed target: %v", request.Action, e)
		}
	}
	if _, e = f.s.Get(f.ctx, "actor", f.space, f.project, item.Item.ID); !errors.Is(e, ErrWorkNotFound) {
		t.Fatal("removed canonical item reappeared", e)
	}
	page, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
	if e != nil || len(page.Items) != 0 {
		t.Fatalf("removed target became replacement work %+v %v", page.Items, e)
	}
}

func TestWorkWatchLateOutOfOrderEvidencePreservesHumanStateAndDeterministicHistory(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	incident, e := f.s.WatchAction(f.ctx, "actor", watchCreate(f, "incident", "out-of-order-create"))
	if e != nil {
		t.Fatal(e)
	}
	incident = f.action(m.WorkAction{Action: "transition", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, Status: "investigating", Summary: "Investigator owns the next action"})
	contextBefore := f.context(incident.Item.ID)
	h.mu.Lock()
	initial := h.events[0]
	newest := initial
	newest.ID = "event-newest"
	newest.RunID = "run-newest"
	newest.Previous = "true"
	newest.OccurredAt = initial.OccurredAt.Add(4 * time.Minute)
	h.events = []workWatchNativeEvent{newest, initial}
	h.mu.Unlock()
	request := m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, OperationID: "newest-first", Action: "sync", WatchID: "watch", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version}
	first, e := f.s.WatchAction(f.ctx, "actor", request)
	if e != nil || len(first.WatchEvidence) != 2 {
		t.Fatal("newer evidence not imported", e)
	}
	h.mu.Lock()
	lateRecovery := initial
	lateRecovery.ID = "event-late-a"
	lateRecovery.RunID = "run-late-a"
	lateRecovery.Kind = "recovery"
	lateRecovery.Outcome = "pass"
	lateRecovery.Previous = "false"
	lateRecovery.OccurredAt = initial.OccurredAt.Add(2 * time.Minute)
	lateTrigger := initial
	lateTrigger.ID = "event-late-z"
	lateTrigger.RunID = "run-late-z"
	lateTrigger.Previous = "true"
	lateTrigger.OccurredAt = lateRecovery.OccurredAt
	// Deliberately deliver an older recovery first, an already-imported newest
	// trigger next, then another late same-time event and the original duplicate.
	h.events = []workWatchNativeEvent{lateRecovery, newest, lateTrigger, initial}
	h.mu.Unlock()
	request.OperationID = "late-evidence"
	request.ExpectedVersion = first.Item.Version
	late, e := f.s.WatchAction(f.ctx, "actor", request)
	if e != nil {
		t.Fatal(e)
	}
	if late.Item.Status != "investigating" || late.Item.Closure != nil || late.Item.Version != first.Item.Version+1 {
		t.Fatalf("late recovery overrode human state %+v", late.Item)
	}
	ids := []string{}
	for _, entry := range late.WatchEvidence {
		ids = append(ids, entry.Event.ID)
	}
	if !reflect.DeepEqual(ids, []string{"event-1", "event-late-a", "event-late-z", "event-newest"}) {
		t.Fatalf("nondeterministic event chronology/tie break: %v", ids)
	}
	if !late.WatchEvidence[1].Event.OccurredAt.Equal(lateRecovery.OccurredAt) || !late.WatchEvidence[3].Event.OccurredAt.Equal(newest.OccurredAt) {
		t.Fatal("import rewrote source event timestamps")
	}
	request.OperationID = "duplicate-late-evidence"
	request.ExpectedVersion = late.Item.Version
	duplicate, e := f.s.WatchAction(f.ctx, "actor", request)
	if e != nil || duplicate.Item.Version != late.Item.Version || !reflect.DeepEqual(duplicate.WatchEvidence, late.WatchEvidence) || !reflect.DeepEqual(duplicate.Activity, late.Activity) {
		t.Fatal("duplicate out-of-order delivery changed evidence or activity", e)
	}
	if after := f.context(incident.Item.ID); !reflect.DeepEqual(after, contextBefore) {
		t.Fatal("history reconciliation changed the human Context Bag")
	}
}
