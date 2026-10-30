package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"strings"
	"testing"
	"time"
)

// This deterministic DAL fixture exercises all Work commands without a server;
// separate Firestore HTTP tests prove the same writes on the real adapter.
type workTestFixture struct {
	t              *testing.T
	ctx            context.Context
	db             dal.DB
	s              *WorkService
	space, project string
	sequence       int
}

func newWorkTestFixture(t *testing.T) *workTestFixture {
	t.Helper()
	db, project := sharedProjectQueryServiceFixture(t)
	ctx := context.Background()
	created, e := project.Create(ctx, sharedCommand())
	if e != nil {
		t.Fatal(e)
	}
	s, e := NewWorkService(project, migrationTestMount{db}, func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return []m.WorkEnvironment{{EnvironmentID: "demo", IdentityDomain: "source-demo"}}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	return &workTestFixture{t: t, ctx: ctx, db: db, s: s, space: created.SpaceID, project: created.ProjectID}
}
func (f *workTestFixture) request(r m.WorkAction) (m.WorkDetail, error) {
	f.sequence++
	r.SpaceID, r.ProjectID = f.space, f.project
	if r.OperationID == "" {
		r.OperationID = fmt.Sprintf("work-test-%d", f.sequence)
	}
	return f.s.Action(f.ctx, "actor", r)
}
func (f *workTestFixture) action(r m.WorkAction) m.WorkDetail {
	f.t.Helper()
	v, e := f.request(r)
	if e != nil {
		f.t.Fatalf("%s: %v", r.Action, e)
	}
	return v
}

// seedArchivedFixture models retained legacy data for read/privacy tests.
// Application archive commands are separately tested to fail without usage proof.
func (f *workTestFixture) seedArchivedFixture(id string) m.WorkDetail {
	f.t.Helper()
	item := f.get(id).Item
	item.Status, item.Lifecycle = "archived", "archived"
	item.Version++
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if err := u.put(ctx, m.WorkItemsCollection, item.ID, item.Version, item); err != nil {
			return err
		}
		return u.flush(ctx)
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return f.get(id)
}
func (f *workTestFixture) create(kind string) m.WorkDetail {
	d := &m.WorkDraft{Type: kind, Title: "Delayed shipment", Priority: "high"}
	if kind == "incident" {
		d.Environment, d.Severity = "demo", "major"
	}
	return f.action(m.WorkAction{Action: "create", Draft: d})
}
func (f *workTestFixture) get(id string) m.WorkDetail {
	f.t.Helper()
	v, e := f.s.Get(f.ctx, "actor", f.space, f.project, id)
	if e != nil {
		f.t.Fatal(e)
	}
	return v
}
func (f *workTestFixture) context(id string) sessioncontext.Snapshot {
	f.t.Helper()
	v, e := f.s.Context(f.ctx, "actor", f.space, f.project, id)
	if e != nil {
		f.t.Fatal(e)
	}
	return v
}
func (f *workTestFixture) put(item m.WorkItem, alias string) m.WorkDetail {
	f.t.Helper()
	snapshot := f.context(item.ID)
	bag := snapshot.Bags[0]
	f.sequence++
	op := fmt.Sprintf("put-%d", f.sequence)
	value := apicontract.NewIntegerValue("11045")
	cmd := sessioncontext.Command{OpID: op, Action: "putEntry", SessionID: snapshot.Session.ID, ExpectedVersion: snapshot.Session.Version, BagID: bag.ID, ExpectedBagVersion: bag.Version, EntryID: alias, RevisionID: alias + "-v1", Alias: alias, Subject: &sessioncontext.Subject{ConceptID: alias, FieldID: "id", FieldMappingRef: "test." + alias + ".id"}, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}}
	return f.action(m.WorkAction{Action: "context", OperationID: op, ItemID: item.ID, ExpectedVersion: item.Version, ContextCommand: &cmd})
}
func TestWorkCommandsPreserveContextAndIndependentLifecycles(t *testing.T) {
	f := newWorkTestFixture(t)
	incident := f.put(f.create("incident").Item, "orderId")
	child := f.action(m.WorkAction{Action: "create", ParentID: incident.Item.ID, ParentVersion: incident.Item.Version, Inheritance: "follow-parent", Draft: &m.WorkDraft{Type: "case", Title: "Find shipment", Priority: "normal"}})
	if len(f.context(child.Item.ID).Entries) != 1 {
		t.Fatal("inheritance missing")
	}
	child = f.put(child.Item, "shipmentId")
	if len(f.context(incident.Item.ID).Entries) != 1 {
		t.Fatal("local enrichment changed parent")
	}
	snapshot, target := f.context(child.Item.ID), f.context(incident.Item.ID)
	selection := []sessioncontext.EntryRef{}
	for _, entry := range snapshot.Entries {
		if entry.ID == "shipmentId" {
			selection = append(selection, sessioncontext.EntryRef{EntryID: entry.ID, RevisionID: entry.CurrentRevisionID})
		}
	}
	child = f.action(m.WorkAction{Action: "propose-context", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, TargetItemID: incident.Item.ID, TargetVersion: incident.Item.Version, SourceSessionVersion: snapshot.Session.Version, TargetSessionVersion: target.Session.Version, Selection: selection})
	incident = f.action(m.WorkAction{Action: "accept-context", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, ProposalID: child.Proposals[0].ID})
	child = f.get(child.Item.ID)
	if len(f.context(incident.Item.ID).Entries) != 2 {
		t.Fatal("accepted context missing")
	}
	snapshot = f.context(child.Item.ID)
	selection = contextSelection(snapshot)
	request := m.WorkAction{OperationID: "execution-repeat", Action: "execution-snapshot", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, SourceSessionVersion: snapshot.Session.Version, Selection: selection}
	execution := f.action(request)
	replay := f.action(request)
	if execution.ExecutionSessionID == "" || execution.ExecutionSessionID != replay.ExecutionSessionID {
		t.Fatal("execution replay lost private identity")
	}
	child = f.get(child.Item.ID)
	for _, status := range []string{"closed", "active"} {
		child = f.action(m.WorkAction{Action: "transition", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, Status: status, Summary: "Evidence reviewed"})
	}
	task := f.create("task")
	for _, status := range []string{"in-progress", "blocked", "in-progress", "done", "open", "cancelled", "open"} {
		task = f.action(m.WorkAction{Action: "transition", ItemID: task.Item.ID, ExpectedVersion: task.Item.Version, Status: status, Summary: "Operational decision"})
	}
	for _, status := range []string{"investigating", "mitigating", "recovering", "resolved", "watching", "closed", "investigating"} {
		outcome := ""
		if status == "resolved" || status == "watching" || status == "closed" {
			outcome = "resolved"
		}
		incident = f.action(m.WorkAction{Action: "transition", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, Status: status, Summary: "Reviewed evidence", Outcome: outcome})
	}
	if incident.Item.Closure != nil || len(f.context(child.Item.ID).Entries) != 2 {
		t.Fatal("reopen lost evidence or closure reset")
	}
	page, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Limit: 1})
	if e != nil || !page.HasMore || page.NextCursor == "" {
		t.Fatalf("pagination: %+v %v", page, e)
	}
	next, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Limit: 1, Cursor: page.NextCursor})
	if e != nil || len(next.Items) != 1 || next.Items[0].ID == page.Items[0].ID {
		t.Fatal("cursor repeated item", e)
	}
	if _, e = f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Limit: 2, Cursor: page.NextCursor}); e == nil {
		t.Fatal("filter-bound cursor accepted foreign filter")
	}
	history, e := f.s.Activity(f.ctx, "actor", f.space, f.project, task.Item.ID, "")
	if e != nil || len(history.Items) != int(task.Item.Version) {
		t.Fatal("activity gap", e)
	}
}

func TestWorkOwnershipAssignmentFiltersAndArchivedFences(t *testing.T) {
	f := newWorkTestFixture(t)
	for _, member := range []struct{ id, role string }{{"developer", "contributor"}, {"reader", "viewer"}} {
		ref := contactFixtureRef(f.space, member.id)
		seedProjectContact(t, f.db, ref, member.id, true)
		linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, member.role)
	}
	invoke := func(actor string, r m.WorkAction) (m.WorkDetail, error) {
		f.sequence++
		r.SpaceID, r.ProjectID = f.space, f.project
		if r.OperationID == "" {
			r.OperationID = fmt.Sprintf("member-%d", f.sequence)
		}
		return f.s.Action(f.ctx, actor, r)
	}
	create := m.WorkAction{Action: "create", Draft: &m.WorkDraft{Type: "task", Title: "Unblock shipment", Priority: "urgent"}}
	for _, actor := range []string{"reader", "stranger"} {
		if _, e := invoke(actor, create); e == nil {
			t.Fatal("nonwriter created Work")
		}
	}
	own, e := invoke("developer", create)
	if e != nil || own.Item.OwnerID != "developer" {
		t.Fatal("contributor default ownership", e)
	}
	assigned := f.action(m.WorkAction{Action: "create", Draft: &m.WorkDraft{Type: "case", Title: "Delegated case", Priority: "normal", OwnerID: "actor", AssigneeIDs: []string{"developer"}, PrimaryAssigneeID: "developer"}})
	due := sharedTestTime.Add(-time.Hour)
	edit := m.WorkDraft{Type: "case", Title: "Investigation", Description: "Evidence", Priority: "high", OwnerID: "actor", AssigneeIDs: []string{"developer"}, PrimaryAssigneeID: "developer", DueAt: &due, Criteria: "Lead reviews findings"}
	result, e := invoke("developer", m.WorkAction{Action: "edit", ItemID: assigned.Item.ID, ExpectedVersion: assigned.Item.Version, Draft: &edit})
	if e != nil {
		t.Fatal(e)
	}
	assigned = result
	illegal := edit
	illegal.OwnerID = "developer"
	if _, e = invoke("developer", m.WorkAction{Action: "edit", ItemID: assigned.Item.ID, ExpectedVersion: assigned.Item.Version, Draft: &illegal}); e == nil {
		t.Fatal("contributor reassigned accountability")
	}
	if _, e = invoke("developer", m.WorkAction{Action: "transition", ItemID: assigned.Item.ID, ExpectedVersion: assigned.Item.Version, Status: "closed", Summary: "Not accepted"}); e == nil {
		t.Fatal("manual criteria bypassed")
	}
	for _, filter := range []WorkFilter{{Type: "case"}, {Owner: "actor"}, {Assignee: "developer"}, {Status: "active"}, {Priority: "high"}, {Due: "overdue"}, {Due: "scheduled"}, {Search: "INVESTIGATION"}} {
		page, e := f.s.List(f.ctx, "actor", f.space, f.project, filter)
		if e != nil || len(page.Items) == 0 {
			t.Fatalf("filter %+v: %+v %v", filter, page, e)
		}
	}
	for _, filter := range []WorkFilter{{Type: "incident"}, {Owner: "nobody"}, {Assignee: "nobody"}, {Status: "closed"}, {Priority: "low"}, {Search: "not present"}} {
		page, e := f.s.List(f.ctx, "actor", f.space, f.project, filter)
		if e != nil || len(page.Items) != 0 {
			t.Fatalf("filter %+v: %+v %v", filter, page, e)
		}
	}
	if page, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Due: "none"}); e != nil || len(page.Items) != 1 || page.Items[0].ID != own.Item.ID {
		t.Fatal("undated filter", e)
	}
	for _, filter := range []WorkFilter{{Limit: -1}, {Limit: 101}, {Due: "yesterday"}, {Type: "watch"}, {Priority: "critical"}, {Status: "unknown"}, {Type: "task", Status: "active"}, {Search: strings.Repeat("x", 257)}, {Cursor: "?"}, {Cursor: "e30"}} {
		if _, e = f.s.List(f.ctx, "actor", f.space, f.project, filter); e == nil {
			t.Fatalf("accepted invalid filter %+v", filter)
		}
	}
	if _, e = f.request(m.WorkAction{Action: "transition", ItemID: assigned.Item.ID, ExpectedVersion: assigned.Item.Version, Status: "archived", Summary: "Retain evidence"}); !errors.Is(e, datatug.ErrProjectUsageIncomplete) {
		t.Fatalf("unverified Work archive accepted: %v", e)
	}
	if current := f.get(assigned.Item.ID); current.Item.Version != assigned.Item.Version || current.Item.Lifecycle == "archived" {
		t.Fatal("rejected archive changed Work")
	}
	assigned = f.seedArchivedFixture(assigned.Item.ID)
	if _, e = invoke("developer", m.WorkAction{Action: "comment", ItemID: assigned.Item.ID, ExpectedVersion: assigned.Item.Version, Comment: "mutate archived"}); e == nil {
		t.Fatal("archived mutation accepted")
	}
	if detail := f.get(assigned.Item.ID); detail.Capabilities.CanContext {
		t.Fatal("archived context advertised writable")
	}
	for _, r := range []m.WorkAction{{Action: "edit", ItemID: own.Item.ID, ExpectedVersion: own.Item.Version}, {Action: "comment", ItemID: own.Item.ID, ExpectedVersion: own.Item.Version, Comment: "  "}, {Action: "comment", ItemID: own.Item.ID, ExpectedVersion: own.Item.Version, Comment: strings.Repeat("x", 4097)}} {
		if _, e = invoke("developer", r); e == nil {
			t.Fatal("invalid mutation accepted")
		}
	}
	for _, actor := range []string{"reader", "developer"} {
		if _, e = invoke(actor, m.WorkAction{Action: "comment", ItemID: f.create("task").Item.ID, ExpectedVersion: 1, Comment: "foreign"}); e == nil {
			t.Fatal("nonparticipant edited")
		}
	}
}
