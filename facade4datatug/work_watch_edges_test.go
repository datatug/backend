package facade4datatug

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	m "github.com/datatug/backend/models4datatug"
)

func TestWorkWatchNonparticipantCorrelationAndOfflineReplay(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	request := watchCreate(f, "incident", "first")
	request.Draft.AssigneeIDs = []string{"actor"}
	request.Draft.PrimaryAssigneeID = "actor"
	original, e := f.s.WatchAction(f.ctx, "actor", request)
	if e != nil {
		t.Fatal(e)
	}
	request.OperationID = "bob-duplicate"
	duplicate, e := f.s.WatchAction(f.ctx, "developer", request)
	if e != nil || duplicate.Item.ID != original.Item.ID || duplicate.Capabilities.CanEdit {
		t.Fatalf("nonparticipant correlation %+v %v", duplicate, e)
	}
	h.server.Close()
	replay, e := f.s.WatchAction(f.ctx, "developer", request)
	if e != nil || replay.Item.ID != original.Item.ID || replay.Item.Version != 1 {
		t.Fatalf("offline receipt %+v %v", replay, e)
	}
	request.Draft.Title = "changed"
	if _, e = f.s.WatchAction(f.ctx, "developer", request); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatal("offline payload mismatch did not conflict", e)
	}
	request.OperationID = "new-offline"
	if _, e = f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal("new offline command accepted", e)
	}
}

func TestWorkWatchHistoricalPersonalSharingAndVersionedEvidence(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	h.mu.Lock()
	h.definition.Version = 2
	h.events[0].Visibility = "personal"
	h.mu.Unlock()
	preview, e := f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch")
	if e != nil || !preview.Contexts[0].RequiresSharing {
		t.Fatal("historical consent preview missing", e)
	}
	request := watchCreate(f, "task", "shared-without-consent")
	if _, e = f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatal("promoted Watch bypassed snapshot consent", e)
	}
	request.SharePersonal = true
	if _, e = f.s.WatchAction(f.ctx, "developer", request); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatal("nonowner shared historical private event", e)
	}
	item, e := f.s.WatchAction(f.ctx, "actor", request)
	if e != nil || item.WatchEvidence[0].SharedBy != "actor" {
		t.Fatal("old pinned event rejected or consent missing", e)
	}
	h.mu.Lock()
	h.events[0].DefinitionVersion = 3
	h.mu.Unlock()
	request.OperationID = "future-event"
	if _, e = f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatal("future definition event accepted", e)
	}
}

func TestWorkWatchExistingLinkPreservesContextAndEnvironment(t *testing.T) {
	f, _ := newWorkWatchFixture(t)
	child := f.put(f.create("case").Item, "local-context")
	request := m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, OperationID: "link-existing", Action: "link", WatchID: "watch", EventID: "event-1", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version}
	linked, e := f.s.WatchAction(f.ctx, "actor", request)
	if e != nil {
		t.Fatal(e)
	}
	context := f.context(child.Item.ID)
	if len(context.Bags) != 2 || len(context.Entries) != 2 {
		t.Fatalf("link did not retain independent context %+v", context)
	}
	original := false
	for _, entry := range context.Entries {
		original = original || entry.ID == "local-context"
	}
	if !original || len(linked.WatchEvidence) != 1 {
		t.Fatal("link replaced local enrichment")
	}
	incident := f.create("incident")
	// A restored mismatched environment is refused, even though the member can
	// read both source scopes and the evidence itself is otherwise valid.
	incident.Item.Incident.Environment = "prod"
	workBoundsPut(t, f, m.WorkItemsCollection, incident.Item.ID, incident.Item)
	request.OperationID = "wrong-env"
	request.ItemID = incident.Item.ID
	request.ExpectedVersion = incident.Item.Version
	if _, e = f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatal("cross-environment incident link accepted", e)
	}
}

func TestWorkWatchPaginationCapacityAndOmittedSecrets(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	h.mu.Lock()
	base := h.events[0]
	h.events = nil
	for i := 0; i < 12; i++ {
		event := base
		event.ID = fmt.Sprintf("event-%02d", i)
		event.RunID = fmt.Sprintf("run-%02d", i)
		event.OccurredAt = base.OccurredAt.Add(time.Duration(i) * time.Minute)
		h.events = append(h.events, event)
	}
	h.mu.Unlock()
	view, e := f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch")
	if e != nil || len(view.Events) != 12 {
		t.Fatalf("paging omitted history %d %v", len(view.Events), e)
	}
	body, _ := json.Marshal(view)
	if strings.Contains(string(body), "sensitive-unmapped-value") {
		t.Fatal("paging exposed unallowed context")
	}
	h.mu.Lock()
	for i := 12; i < 201; i++ {
		event := base
		event.ID = fmt.Sprintf("event-%03d", i)
		event.RunID = fmt.Sprintf("run-%03d", i)
		h.events = append(h.events, event)
	}
	h.mu.Unlock()
	if _, e = f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch"); !errors.Is(e, ErrDetectiveCapacity) {
		t.Fatal("history was silently truncated", e)
	}
}

func TestWorkWatchPendingEvidenceAndReferencePairCapacity(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	item, e := f.s.WatchAction(f.ctx, "actor", watchCreate(f, "task", "capacity"))
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 199; i++ {
		event := item.WatchEvidence[0]
		event.ID = fmt.Sprintf("import-%03d", i)
		event.Event.ID = event.ID
		workBoundsPut(t, f, workWatchEvidenceCollection, event.ID, event)
	}
	h.mu.Lock()
	event := h.events[0]
	event.ID = "new-recovery"
	event.RunID = "new-run"
	event.Kind = "recovery"
	event.Outcome = "pass"
	h.events = []workWatchNativeEvent{event}
	h.mu.Unlock()
	request := m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, OperationID: "overfull-sync", Action: "sync", WatchID: "watch", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version}
	if _, e = f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveCapacity) {
		t.Fatal("pending evidence exceeded aggregate cap", e)
	}
	current := f.get(item.Item.ID)
	if current.Item.Version != 1 || len(current.WatchEvidence) != 200 {
		t.Fatal("capacity failed after mutation")
	}
	task := f.create("task")
	for i := 0; i < 199; i++ {
		link := m.WorkLink{SourceID: task.Item.ID, Relation: "reference", Target: m.WorkTarget{Kind: "query", ID: fmt.Sprintf("query-%03d", i), StoreID: m.FirestoreStoreID, ProjectID: f.project}, CreatedBy: "actor", CreatedAt: sharedTestTime}
		link.ID = m.WorkLinkID(link.SourceID, link.Relation, link.Target)
		workBoundsPut(t, f, m.WorkLinksCollection, link.ID, link)
	}
	request.Action = "link"
	request.OperationID = "overfull-link"
	request.ItemID = task.Item.ID
	request.ExpectedVersion = task.Item.Version
	request.EventID = event.ID
	if _, e = f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveCapacity) {
		t.Fatal("reference pair exceeded aggregate cap", e)
	}
}

func TestWorkWatchCompletedOneShotRecoveryCreatesConfirmedCaseOrTask(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	h.mu.Lock()
	h.definition.Mode = "one_shot"
	h.definition.Lifecycle = "completed"
	h.definition.Visibility = "personal"
	h.events[0].Kind = "recovery"
	h.events[0].Outcome = "pass"
	h.events[0].Previous = "false"
	h.events[0].Visibility = "personal"
	h.mu.Unlock()
	request := watchCreate(f, "task", "completed-task")
	if _, e := f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatal("personal completed event bypassed consent", e)
	}
	request.SharePersonal = true
	if item, e := f.s.WatchAction(f.ctx, "actor", request); e != nil || item.Item.Type != "task" {
		t.Fatal("completed one-shot task unavailable", e)
	}
	request = watchCreate(f, "case", "completed-case")
	request.SharePersonal = true
	if item, e := f.s.WatchAction(f.ctx, "actor", request); e != nil || item.Item.Type != "case" {
		t.Fatal("completed one-shot case unavailable", e)
	}
	request = watchCreate(f, "incident", "completed-incident")
	request.SharePersonal = true
	if _, e := f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal("recovery-only incident accepted", e)
	}
}
