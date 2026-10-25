package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"strings"
	"testing"
	"time"
)

func TestWorkActionShapeAndImmutableAccountability(t *testing.T) {
	valid := m.WorkAction{OperationID: "operation", Action: "comment", ItemID: "item", ExpectedVersion: 1, Comment: "Review"}
	for _, r := range []m.WorkAction{{}, {OperationID: "operation", Action: "create"}, {OperationID: "operation", Action: "bogus", ItemID: "item", ExpectedVersion: 1}, {OperationID: "operation", Action: "comment", ItemID: "item"}} {
		if validateWorkAction(r) == nil {
			t.Fatalf("invalid shape %+v", r)
		}
	}
	bad := valid
	bad.Draft = &m.WorkDraft{}
	if validateWorkAction(bad) == nil {
		t.Fatal("irrelevant draft")
	}
	bad = valid
	bad.Outcome = "resolved"
	if validateWorkAction(bad) == nil {
		t.Fatal("irrelevant outcome")
	}
	access := workAccess{members: []m.WorkMember{{ID: "actor"}, {ID: "developer"}}, access: sharedProjectQueryAccess{CanManageAssignments: true}}
	item := m.WorkItem{Type: "task", OwnerID: "actor", AssigneeIDs: []string{"actor"}, PrimaryAssigneeID: "actor"}
	draft := m.WorkDraft{Type: "task", Title: "Task", Priority: "normal", OwnerID: "actor", AssigneeIDs: []string{"actor"}, PrimaryAssigneeID: "actor"}
	for _, change := range []func(*m.WorkDraft){func(d *m.WorkDraft) { d.Title = "" }, func(d *m.WorkDraft) { d.Type = "case" }, func(d *m.WorkDraft) { d.OwnerID = "outsider" }, func(d *m.WorkDraft) { d.AssigneeIDs = []string{"outsider"}; d.PrimaryAssigneeID = "outsider" }} {
		candidate := draft
		change(&candidate)
		copy := item
		if applyWorkDraft(&copy, candidate, "actor", access, false) == nil {
			t.Fatal("invalid edit accepted")
		}
	}
	contributor := access
	contributor.access.CanManageAssignments = false
	badDraft := draft
	badDraft.OwnerID = "developer"
	if applyWorkDraft(&m.WorkItem{}, badDraft, "actor", contributor, true) == nil {
		t.Fatal("contributor created foreign accountability")
	}
	incident := m.WorkItem{Type: "incident", Incident: &m.WorkIncident{Environment: "demo"}}
	if applyWorkDraft(&incident, m.WorkDraft{Type: "incident", Title: "Incident", Priority: "normal", Severity: "major", Environment: "production"}, "actor", access, false) == nil {
		t.Fatal("environment rebound")
	}
}

func TestWorkAdmissionMissingParentsAndReplayIntegrity(t *testing.T) {
	f := newWorkTestFixture(t)
	request := m.WorkAction{OperationID: "immutable-create", Action: "create", Draft: &m.WorkDraft{Type: "case", Title: "Case", Priority: "normal"}}
	item := f.action(request)
	request.Draft.Title = "different request"
	if _, e := f.request(request); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatal("receipt digest was not checked", e)
	}
	for _, parent := range []string{"absent", item.Item.ID} {
		r := m.WorkAction{Action: "create", ParentID: parent, ParentVersion: 99, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "task", Title: "Child", Priority: "normal"}}
		if _, e := f.request(r); e == nil {
			t.Fatal("missing/stale parent accepted")
		}
	}
	for _, inherit := range []string{"", "synchronize"} {
		if _, e := f.request(m.WorkAction{Action: "create", ParentID: item.Item.ID, ParentVersion: item.Item.Version, Inheritance: inherit, Draft: &m.WorkDraft{Type: "task", Title: "Child", Priority: "normal"}}); e == nil {
			t.Fatal("invalid inheritance")
		}
	}
	item = f.action(m.WorkAction{Action: "transition", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Status: "archived", Summary: "Preserve"})
	if _, e := f.request(m.WorkAction{Action: "create", ParentID: item.Item.ID, ParentVersion: item.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "task", Title: "Child", Priority: "normal"}}); e == nil {
		t.Fatal("archived parent admitted")
	}
	f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return nil, errors.New("source unavailable")
	}
	if _, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{}); e != nil {
		t.Fatal("source outage hid metadata", e)
	}
	if _, e := f.request(m.WorkAction{Action: "create", Draft: &m.WorkDraft{Type: "task", Title: "Task", Priority: "normal"}}); e == nil {
		t.Fatal("unknown source admitted")
	}
	f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return []m.WorkEnvironment{{EnvironmentID: "demo", IdentityDomain: "source-demo"}}, nil
	}
	if _, e := f.request(m.WorkAction{Action: "create", Draft: &m.WorkDraft{Type: "incident", Title: "Incident", Priority: "normal", Environment: "other", Severity: "major"}}); e == nil {
		t.Fatal("unadmitted incident source")
	}
	if _, e := f.request(m.WorkAction{Action: "link", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Target: &m.WorkTarget{Kind: "check", ID: "check", Environment: "other"}, Relation: "reference"}); e == nil {
		t.Fatal("unadmitted artifact environment")
	}
	f.s.project.now = func() time.Time { return time.Time{} }
	if _, e := f.request(m.WorkAction{Action: "create", Draft: &m.WorkDraft{Type: "task", Title: "Task", Priority: "normal"}}); e == nil {
		t.Fatal("invalid creation clock")
	}
}

func TestWorkReadsRejectCorruptedCanonicalMetadata(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task")
	if _, e := f.s.Get(f.ctx, "actor", f.space, f.project, "bad/id"); e == nil {
		t.Fatal("invalid identity")
	}
	if _, e := f.s.Get(f.ctx, "stranger", f.space, f.project, item.Item.ID); e == nil {
		t.Fatal("foreign read")
	}
	if _, e := f.s.Get(f.ctx, "actor", f.space, f.project, "missing"); !errors.Is(e, ErrWorkNotFound) {
		t.Fatal(e)
	}
	var empty *WorkService
	if _, e := empty.Action(f.ctx, "actor", m.WorkAction{}); e == nil {
		t.Fatal("nil service")
	}
	e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, d, e := readDetectiveDocument(ctx, tx, f.space, f.project, m.WorkItemsCollection, item.Item.ID)
		if e != nil {
			return e
		}
		corrupted := item.Item
		corrupted.ProjectID = "other"
		d.Payload, _ = json.Marshal(corrupted)
		return tx.Set(ctx, r)
	})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.Get(f.ctx, "actor", f.space, f.project, item.Item.ID); e == nil {
		t.Fatal("foreign item payload")
	}
	if _, e = f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{}); e == nil {
		t.Fatal("foreign list payload")
	}
	e = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if e := u.put(ctx, m.WorkItemsCollection, "bad", 1, func() {}); e == nil {
			t.Fatal("unencodable payload")
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Cursor: strings.Repeat("a", 100)}); e == nil {
		t.Fatal("malformed cursor")
	}
}

func TestWorkCommandsRejectInvalidDraftClockAndUnownedIncident(t *testing.T) {
	f := newWorkTestFixture(t)
	if _, e := f.request(m.WorkAction{Action: "create", Draft: &m.WorkDraft{Type: "task", Title: "", Priority: "normal"}}); e == nil {
		t.Fatal("invalid draft admitted")
	}
	incident := f.create("incident")
	if _, e := f.request(m.WorkAction{Action: "comment", ItemID: incident.Item.ID, ExpectedVersion: 99, Comment: "stale"}); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatal(e)
	}
	f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return nil, errors.New("catalog interrupted")
	}
	if _, e := f.request(m.WorkAction{Action: "link", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, Relation: "reference", Target: &m.WorkTarget{Kind: "check", ID: "check", Environment: "demo"}}); e == nil {
		t.Fatal("scope without catalog admitted")
	}
	f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return []m.WorkEnvironment{{EnvironmentID: "demo", IdentityDomain: "source-demo"}}, nil
	}
	calls := 0
	f.s.project.now = func() time.Time {
		calls++
		if calls == 1 {
			return sharedTestTime
		}
		return time.Time{}
	}
	if _, e := f.request(m.WorkAction{Action: "comment", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, Comment: "invalid clock"}); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal("invalid commit clock", e)
	}
	f.s.project.now = func() time.Time { return sharedTestTime }
	ref := contactFixtureRef(f.space, "developer")
	seedProjectContact(t, f.db, ref, "developer", true)
	linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, "contributor")
	incident = f.action(m.WorkAction{Action: "edit", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, Draft: &m.WorkDraft{Type: "incident", Title: incident.Item.Title, Priority: "normal", Severity: "major", Environment: "demo", OwnerID: "actor", AssigneeIDs: []string{"developer"}, PrimaryAssigneeID: "developer"}})
	if _, e := f.s.Action(f.ctx, "developer", m.WorkAction{OperationID: "developer-transition", SpaceID: f.space, ProjectID: f.project, Action: "transition", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, Status: "investigating"}); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatal("execution assignment changed incident lifecycle", e)
	}
}

func TestWorkListUsesStableTimeOrderAndBoundsRestoredStores(t *testing.T) {
	f := newWorkTestFixture(t)
	older := f.create("task")
	f.s.project.now = func() time.Time { return sharedTestTime.Add(time.Hour) }
	newer := f.create("case")
	page, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
	if e != nil || len(page.Items) != 2 || page.Items[0].ID != newer.Item.ID {
		t.Fatal("newest first", page, e)
	}
	if _, e = f.s.List(f.ctx, "outsider", f.space, f.project, WorkFilter{}); e == nil {
		t.Fatal("foreign list")
	}
	e = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		for n := 0; n < 4999; n++ {
			item := older.Item
			item.ID = fmt.Sprintf("restored-%d", n)
			item.ContextSessionID = "ws_" + item.ID
			if e := u.put(ctx, m.WorkItemsCollection, item.ID, 1, item); e != nil {
				return e
			}
		}
		return u.flush(ctx)
	})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{}); !errors.Is(e, ErrDetectiveCapacity) {
		t.Fatal("oversize restored store silently truncated", e)
	}
}

func TestWorkMemberDirectoryUsesCurrentReciprocalContacts(t *testing.T) {
	for _, mode := range []string{"inactive", "duplicate-user", "nonreciprocal"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkTestFixture(t)
			for _, id := range []string{"member-one", "member-two"} {
				ref := contactFixtureRef(f.space, id)
				user := id
				if mode == "duplicate-user" {
					user = "developer"
				}
				seedProjectContact(t, f.db, ref, user, mode != "inactive")
				linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, "contributor")
			}
			if mode == "nonreciprocal" {
				pr, p := m.NewSharedLinkedProjectRecord(f.space, f.project)
				e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					if e := tx.Get(ctx, pr); e != nil {
						return e
					}
					cmd := contract4linkage.RelationshipItemRolesCommand{ItemRef: contactFixtureRef(f.space, "member-one").ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{"viewer"}}}
					if _, e := p.ApplyDirectedRelationshipAndID(sharedTestTime, "damage", coretypes.SpaceID(f.space), cmd); e != nil {
						return e
					}
					return tx.Set(ctx, pr)
				})
				if e != nil {
					t.Fatal(e)
				}
			}
			page, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
			if mode == "inactive" {
				if e != nil || len(page.Members) != 1 {
					t.Fatal("inactive users offered assignment", page, e)
				}
			} else if !errors.Is(e, ErrDetectiveUnauthorized) {
				t.Fatal("ambiguous membership admitted", e)
			}
		})
	}
}

func TestWorkAssignmentDirectoryExcludesUnassignedAndForeignContacts(t *testing.T) {
	f := newWorkTestFixture(t)
	refs := []contract4linkage.RelationshipEntityRef{contactFixtureRef(f.space, "unassigned"), contactFixtureRef("foreign", "external")}
	for _, ref := range refs {
		seedProjectContact(t, f.db, ref, ref.ItemRef.ItemID, true)
		linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, "viewer")
	}
	pr, p := m.NewSharedLinkedProjectRecord(f.space, f.project)
	e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if e := tx.Get(ctx, pr); e != nil {
			return e
		}
		// Relationship records may retain unassigned contacts for history/navigation.
		for key, item := range p.Related["contactus"]["contacts"] {
			if strings.HasPrefix(key, "unassigned") {
				item.RolesOfItem = nil
			}
		}
		return tx.Set(ctx, pr)
	})
	if e != nil {
		t.Fatal(e)
	}
	page, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
	if e != nil || len(page.Members) != 1 || page.Members[0].ID != "actor" {
		t.Fatal("non-members offered as assignments", page.Members, e)
	}
	for _, actor := range []string{"unassigned", "external"} {
		if _, e := f.request(m.WorkAction{Action: "create", Draft: &m.WorkDraft{Type: "task", Title: "Must be a member", Priority: "normal", OwnerID: "actor", AssigneeIDs: []string{actor}, PrimaryAssigneeID: actor}}); !errors.Is(e, ErrDetectiveUnauthorized) {
			t.Fatal("nonmember assigned", actor, e)
		}
	}
}

func TestWorkConstructorScopeAndParentRestorationFailClosed(t *testing.T) {
	f := newWorkTestFixture(t)
	if _, e := NewWorkService(nil, f.s.mounted, f.s.environments); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
	if e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := f.s.access(ctx, tx, "", f.space, f.project)
		return e
	}); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal(e)
	}
	parent := f.create("task").Item
	parent.ParentID = parent.ID
	workBoundsPut(t, f, m.WorkItemsCollection, parent.ID, parent)
	if _, e := f.request(m.WorkAction{Action: "create", ParentID: parent.ID, ParentVersion: parent.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "case", Title: "Must not inherit restored cycle", Priority: "normal"}}); !errors.Is(e, ErrDetectiveCapacity) {
		t.Fatal(e)
	}
}

func TestWorkPrivateDemoDoesNotOfferOtherContactsAsAssignees(t *testing.T) {
	db, native := demoActivationFixture(t, demoPersonalOwner{}, true)
	ctx := facade.NewContextWithUserID(context.Background(), "actor")
	project, e := native.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "work-private-demo"})
	if e != nil {
		t.Fatal(e)
	}
	other := contactFixtureRef(project.SpaceID, "other-member")
	seedProjectContact(t, db, other, "other", true)
	linkActivityContact(t, db, projectFixtureRef(project.SpaceID, project.ProjectID), other, "contributor")
	service, e := NewWorkService(native.project, migrationTestMount{db}, func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return []m.WorkEnvironment{}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	page, e := service.List(ctx, "actor", project.SpaceID, project.ProjectID, WorkFilter{})
	if e != nil || len(page.Members) != 1 || page.Members[0].ID != "actor" {
		t.Fatal("private demo exposes assignment", page.Members, e)
	}
}

func TestWorkAuditIdentifiesDelegationAndExactChangedRelationship(t *testing.T) {
	f := newWorkTestFixture(t)
	parent := f.create("incident")
	child := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "case", Title: "Investigate", Priority: "normal"}})
	changes := map[string]m.WorkChange{}
	for _, change := range child.Activity[0].Changes {
		changes[change.Field] = change
	}
	if changes["parentId"].After != parent.Item.ID || changes["inheritance"].After != "snapshot" || changes["linkId"].After != child.Links[0].ID {
		t.Fatal("delegation identity absent from audit", child.Activity)
	}
	task := f.create("task")
	child = f.action(m.WorkAction{Action: "link", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, Relation: "blocks", Target: &m.WorkTarget{Kind: "work", ID: task.Item.ID}})
	event := child.Activity[len(child.Activity)-1]
	link := event.Changes[len(event.Changes)-1]
	if link.Field != "linkId" || link.After != m.WorkLinkID(child.Item.ID, "blocks", m.WorkTarget{Kind: "work", ID: task.Item.ID}) {
		t.Fatal("added relation not identifiable", event)
	}
	child = f.action(m.WorkAction{Action: "unlink", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, LinkID: link.After})
	event = child.Activity[len(child.Activity)-1]
	removed := event.Changes[len(event.Changes)-1]
	if removed.Field != "linkId" || removed.Before != link.After || removed.After != "" {
		t.Fatal("removed relation not identifiable", event)
	}
}
