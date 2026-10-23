package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func seedWorkCaseForNativeTest(t *testing.T, db dal.DB, space, project string) m.WorkItem {
	t.Helper()
	w := m.WorkItem{ID: "work-case", SpaceID: space, ProjectID: project, Type: "case", Title: "Shared investigation", Status: "active", Lifecycle: "active", Version: 1, OwnerID: "actor", AssigneeIDs: []string{"assigned"}, PrimaryAssigneeID: "assigned", CreatedBy: "actor", CreatedAt: sharedTestTime, UpdatedAt: sharedTestTime, Priority: "normal", ContextSessionID: "ws_test", Case: &m.WorkCase{LegacyCaseID: "native-case"}}
	c, _, err := detective.CreateCase(detective.Case{ID: w.Case.LegacyCaseID, Title: w.Title}, "actor", sharedTestTime)
	if err != nil {
		t.Fatal(err)
	}
	c.WorkItemID = w.ID
	err = db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: space, project: project, at: sharedTestTime}
		if e := u.put(ctx, m.WorkItemsCollection, w.ID, w.Version, w); e != nil {
			return e
		}
		if e := u.putExtension(ctx, m.DetectiveCasesCollection, c.ID, w.ID, c.Version, c); e != nil {
			return e
		}
		return u.flush(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestWorkNativeCaseEvidenceRequiresParticipant(t *testing.T) {
	ctx := context.Background()
	db, project := sharedProjectQueryServiceFixture(t)
	created, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"assigned", "unassigned"} {
		ref := contactFixtureRef(created.SpaceID, user)
		seedProjectContact(t, db, ref, user, true)
		linkActivityContact(t, db, projectFixtureRef(created.SpaceID, created.ProjectID), ref, string(m.ProjectRoleContributor))
	}
	w := seedWorkCaseForNativeTest(t, db, created.SpaceID, created.ProjectID)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	request := HostedDetectiveAction{Storage: "firestore", SpaceID: w.SpaceID, OperationID: "native-evidence", IfMatch: 1, ActionRequest: detective.ActionRequest{Project: w.ProjectID, Type: "append-event", CaseID: w.Case.LegacyCaseID, Event: &detective.CaseEvent{Type: "note", Message: "Review the delayed shipment"}}}
	// Use the real transaction-local mutator so this verifies its protection even
	// when another admitted native route calls it without the Work HTTP handler.
	mutate := func(actor string) error {
		return db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			_, _, e := service.caseActionInTransaction(ctx, tx, actor, request, sharedTestTime)
			return e
		})
	}
	if err = mutate("unassigned"); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("unassigned contributor mutated evidence: %v", err)
	}
	if err = mutate("assigned"); err != nil {
		t.Fatalf("assigned contributor denied: %v", err)
	}
	err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var c detective.Case
		if e := readDetectiveTyped(ctx, tx, w.SpaceID, w.ProjectID, m.DetectiveCasesCollection, w.Case.LegacyCaseID, &c); e != nil {
			return e
		}
		if c.Version != 2 {
			t.Fatalf("native version=%d", c.Version)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func bindResolveWork(t *testing.T, s *DetectiveService, request HostedIncidentAction) m.WorkItem {
	t.Helper()
	ref, err := incidents.ParseIncidentRef(request.IncidentRef)
	if err != nil {
		t.Fatal(err)
	}
	w := m.WorkItem{ID: "work-resolve", SpaceID: request.SpaceID, ProjectID: request.Project, Type: "incident", Title: "Delayed shipment", Status: "recovering", Lifecycle: "active", Version: 1, OwnerID: "actor", AssigneeIDs: []string{"actor"}, PrimaryAssigneeID: "actor", CreatedBy: "actor", CreatedAt: s.now(), UpdatedAt: s.now(), Priority: "high", Criteria: "Lead approval received", ContextSessionID: "work_resolve_session", Incident: &m.WorkIncident{Environment: request.Environment, Severity: "major", LegacyRef: &ref}}
	err = s.project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		var current incidents.Incident
		if e := readDetectiveTyped(ctx, tx, w.SpaceID, w.ProjectID, m.DetectiveIncidentRecordsCollection, ref.IncidentID, &current); e != nil {
			return e
		}
		u := &workUnit{tx: tx, space: w.SpaceID, project: w.ProjectID, at: s.now()}
		if e := u.put(ctx, m.WorkItemsCollection, w.ID, w.Version, w); e != nil {
			return e
		}
		if e := u.putExtension(ctx, m.DetectiveIncidentRecordsCollection, ref.IncidentID, w.ID, int64(current.LastSeq), current); e != nil {
			return e
		}
		return u.flush(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestWorkNativeResolveAtomicCanonicalStateAndReplay(t *testing.T) {
	s, _, _, request, _, _ := resolveJourneyFixture(t)
	w := bindResolveWork(t, s, request)
	request.ExpectedWorkVersion = w.Version
	ctx := context.Background()
	if _, err := s.IncidentAction(ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("native proof silently accepted manual lead approval: %v", err)
	}
	request.CriteriaAccepted = true
	request.ExpectedWorkVersion = w.Version + 1
	if _, err := s.IncidentAction(ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("stale manual criteria approval accepted: %v", err)
	}
	request.ExpectedWorkVersion = w.Version
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var decoded HostedIncidentAction
	if err = decodeIncidentResolve(encoded, &decoded); err != nil || !decoded.CriteriaAccepted || decoded.ExpectedWorkVersion != w.Version {
		t.Fatalf("approval transport lost binding: %+v %v", decoded, err)
	}
	base := s.project.db
	// Native resolve already stages four writes; fail the fifth canonical write.
	for _, fail := range []int{5, 6} {
		s.project.db = criterionFaultDB{DB: base, fail: fail}
		if _, err := s.IncidentAction(ctx, "actor", request); err == nil {
			t.Fatalf("canonical write %d failure accepted", fail)
		}
		s.project.db = base
	}
	assertWork := func(version int64, status string, events int) {
		t.Helper()
		err := base.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			current, e := readWork(ctx, tx, w.SpaceID, w.ProjectID, w.ID)
			if e != nil {
				return e
			}
			if current.Version != version || current.Status != status {
				t.Fatalf("canonical state=%+v", current)
			}
			_, activity, _, e := workRelated(ctx, tx, w.SpaceID, w.ProjectID, w.ID)
			if e != nil {
				return e
			}
			if len(activity) != events {
				t.Fatalf("activity count=%d", len(activity))
			}
			if events > 0 && (activity[0].Summary != request.HumanNote || activity[0].Outcome != "resolved") {
				t.Fatalf("lost resolution audit=%+v", activity)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	assertWork(1, "recovering", 0)
	result, err := s.IncidentAction(ctx, "actor", request)
	if err != nil {
		t.Fatal(err)
	}
	if result.Incident.Status != incidents.StatusResolved {
		t.Fatalf("native status=%s", result.Incident.Status)
	}
	assertWork(2, "resolved", 1)
	replay, err := s.IncidentAction(ctx, "actor", request)
	if err != nil || !replay.Replayed {
		t.Fatalf("replay=%+v %v", replay, err)
	}
	assertWork(2, "resolved", 1)
	unapprovedReplay := request
	unapprovedReplay.CriteriaAccepted = false
	if _, err := s.IncidentAction(ctx, "actor", unapprovedReplay); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("approval flag not bound to immutable receipt: %v", err)
	}
	// The generic append API cannot diverge Work status from immutable history.
	payload, _ := json.Marshal(incidents.StatusPayload{Status: incidents.StatusWatching, LifecycleVersion: 1})
	seq := result.Event.Seq
	mutation := incidents.Mutation{MutationID: "generic-work-status", Incident: *w.Incident.LegacyRef, ExpectedSeq: &seq, Event: incidents.EventDraft{At: s.now(), Actor: incidents.Actor{Kind: incidents.ActorHuman, ID: "actor", Via: incidents.ActorViaWeb}, Type: incidents.EventIncidentStatus, Assertion: incidents.Assertion{Kind: incidents.AssertionClaim}, Payload: payload}}
	store := s.incidentStore.(*HostedIncidentStore)
	_, err = store.Append(withHostedIncidentScope(ctx, "actor", w.SpaceID, w.ProjectID, request.Environment), mutation)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("generic shared status accepted: %v", err)
	}
	assertWork(2, "resolved", 1)
}

func TestWorkCaseRelationshipProjectionDoesNotResurrectDeletedLink(t *testing.T) {
	ctx := context.Background()
	db, project := sharedProjectQueryServiceFixture(t)
	created, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	w := seedWorkCaseForNativeTest(t, db, created.SpaceID, created.ProjectID)
	ref := incidents.IncidentRef{StoreID: "incident-store", IncidentID: "INC-WORK"}
	incident := m.WorkItem{ID: "work-incident", SpaceID: w.SpaceID, ProjectID: w.ProjectID, Version: 1, Type: "incident", Title: "Shipment incident", Status: "open", Lifecycle: "open", Incident: &m.WorkIncident{LegacyRef: &ref}}
	link := m.WorkLink{SourceID: incident.ID, Relation: "parent", Target: m.WorkTarget{Kind: "work", ID: w.ID}, CreatedBy: "actor", CreatedAt: sharedTestTime}
	link.ID = m.WorkLinkID(link.SourceID, link.Relation, link.Target)
	err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: w.SpaceID, project: w.ProjectID, at: sharedTestTime}
		if e := u.put(ctx, m.WorkItemsCollection, incident.ID, 1, incident); e != nil {
			return e
		}
		if e := u.putExtension(ctx, m.DetectiveIncidentRecordsCollection, ref.IncidentID, incident.ID, 1, incidents.Incident{Ref: ref, LastSeq: 1}); e != nil {
			return e
		}
		if e := u.put(ctx, m.WorkLinksCollection, link.ID, 1, link); e != nil {
			return e
		}
		return u.flush(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a legacy endpoint materializing and persisting its hydrated shape.
	err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, d, e := readDetectiveDocument(ctx, tx, w.SpaceID, w.ProjectID, m.DetectiveCasesCollection, w.Case.LegacyCaseID)
		if e != nil {
			return e
		}
		var c detective.Case
		if json.Unmarshal(d.Payload, &c) != nil {
			t.Fatal("invalid case")
		}
		if len(c.IncidentRefs) != 1 || c.IncidentRefs[0] != ref.String() {
			t.Fatalf("derived relation missing: %+v", c.IncidentRefs)
		}
		c.IncidentRefs = append(c.IncidentRefs, "missing-store/INC-HISTORY")
		return writeDetectiveDocument(ctx, tx, r, d, w.SpaceID, w.ProjectID, m.DetectiveCasesCollection, c.ID, c.Version, c, sharedTestTime)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: w.SpaceID, project: w.ProjectID, at: sharedTestTime.Add(time.Second)}
		link.Deleted = true
		if e := u.put(ctx, m.WorkLinksCollection, link.ID, 2, link); e != nil {
			return e
		}
		return u.flush(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var c detective.Case
		if e := readDetectiveTyped(ctx, tx, w.SpaceID, w.ProjectID, m.DetectiveCasesCollection, w.Case.LegacyCaseID, &c); e != nil {
			return e
		}
		if len(c.IncidentRefs) != 1 || c.IncidentRefs[0] != "missing-store/INC-HISTORY" {
			t.Fatalf("deleted relation resurrected / historical ref lost: %+v", c.IncidentRefs)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWorkNativeResolveAfterReopenRequiresFreshRun(t *testing.T) {
	s, _, run, request, _, _ := resolveJourneyFixture(t)
	request.CriteriaAccepted = true
	w := bindResolveWork(t, s, request)
	request.ExpectedWorkVersion = w.Version
	ctx := context.Background()
	if _, err := s.IncidentAction(ctx, "actor", request); err != nil {
		t.Fatal(err)
	}
	service, err := NewWorkService(s.project, migrationTestMount{s.project.db}, func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return []m.WorkEnvironment{{EnvironmentID: "demo", IdentityDomain: "demo-native"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	clock := s.now().Add(time.Second)
	s.now = func() time.Time { return clock }
	s.project.now = s.now
	s.incidentStore.(*HostedIncidentStore).now = s.now
	reopened, err := service.Action(ctx, "actor", m.WorkAction{SpaceID: w.SpaceID, ProjectID: w.ProjectID, OperationID: "work-reopen", Action: "transition", ItemID: w.ID, ExpectedVersion: 2, Status: "investigating", Summary: "The recovery must be verified again"})
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Item.Closure != nil {
		t.Fatal("reopen retained stale closure")
	}
	// A historical receipt remains historical after reopen; it cannot resolve the
	// new epoch or change the canonical head.
	replay, err := s.IncidentAction(ctx, "actor", request)
	if err != nil || !replay.Replayed {
		t.Fatalf("historical resolve replay: %v", err)
	}
	if _, err = service.Action(ctx, "actor", m.WorkAction{SpaceID: w.SpaceID, ProjectID: w.ProjectID, OperationID: "work-recovering", Action: "transition", ItemID: w.ID, ExpectedVersion: 3, Status: "recovering", Summary: "Validate recovery again"}); err != nil {
		t.Fatal(err)
	}
	view, err := s.ProjectIncident(ctx, "actor", w.SpaceID, w.ProjectID, "demo", request.IncidentRef)
	if err != nil {
		t.Fatal(err)
	}
	seq := view.Incident.LastSeq
	request.ExpectedSeq = &seq
	request.OperationID = "resolve-old-run-after-reopen"
	request.ExpectedWorkVersion = 4
	if _, err = s.IncidentAction(ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("old proof accepted after reopening: %v", err)
	}
	clock = clock.Add(time.Second)
	run.OperationID = "resolve-fresh-run-after-reopen"
	fresh, err := s.Action(ctx, "actor", run)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := shippingCheckRunRef(w.ProjectID, *fresh.Run)
	if err != nil {
		t.Fatal(err)
	}
	request.Run = &ref
	view, err = s.ProjectIncident(ctx, "actor", w.SpaceID, w.ProjectID, "demo", request.IncidentRef)
	if err != nil {
		t.Fatal(err)
	}
	seq = view.Incident.LastSeq
	request.ExpectedSeq = &seq
	request.OperationID = "resolve-new-epoch"
	resolved, err := s.IncidentAction(ctx, "actor", request)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Incident.Resolution == nil || resolved.Incident.Resolution.Proof.ResolutionEpoch != 1 || resolved.Incident.WorkItemID != w.ID || resolved.Incident.Outcome != incidents.OutcomeResolved {
		t.Fatalf("fresh epoch proof/association missing: %+v", resolved.Incident)
	}
	detail, err := service.Get(ctx, "actor", w.SpaceID, w.ProjectID, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Item.Version != 5 || detail.Item.Status != "resolved" {
		t.Fatalf("canonical re-resolution: %+v", detail.Item)
	}
}

func TestWorkNativeResolveApprovalIsBoundToDisplayedCriteria(t *testing.T) {
	s, _, _, request, _, _ := resolveJourneyFixture(t)
	w := bindResolveWork(t, s, request)
	request.ExpectedWorkVersion = w.Version
	request.CriteriaAccepted = true
	ctx := context.Background()
	// Another authorized edit replaces the criterion after the lead read it.
	w.Criteria = "Security owner approved the recovery"
	w.Version++
	err := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: w.SpaceID, project: w.ProjectID, at: s.now()}
		if e := u.put(ctx, m.WorkItemsCollection, w.ID, w.Version, w); e != nil {
			return e
		}
		return u.flush(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.IncidentAction(ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("approval of superseded criteria accepted: %v", err)
	}
	request.ExpectedWorkVersion = w.Version
	request.CriteriaAccepted = false
	if _, err = s.IncidentAction(ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("new criteria silently approved: %v", err)
	}
	request.CriteriaAccepted = true
	if _, err = s.IncidentAction(ctx, "actor", request); err != nil {
		t.Fatalf("explicit current criteria acceptance refused: %v", err)
	}
}
