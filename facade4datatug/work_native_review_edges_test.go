package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestWorkNativeReviewRejectsUnsafeTransactionEntry(t *testing.T) {
	f := newWorkTestFixture(t)
	c := f.create("case")
	service, err := NewDetectiveService(f.s.project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = service.caseActionInTransaction(f.ctx, nil, "actor", HostedDetectiveAction{}, sharedTestTime); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatal("empty case transaction admitted", err)
	}
	err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		request := HostedDetectiveAction{Storage: "firestore", SpaceID: f.space, IfMatch: 1, OperationID: "native-edit", ActionRequest: detective.ActionRequest{Type: "update-case", Project: f.project, Case: &detective.Case{ID: c.Item.Case.LegacyCaseID, Title: "Bypass canonical title", Status: "active"}}}
		if _, _, e := service.caseActionInTransaction(ctx, workFaultWrite{tx, &workIOFault{target: 1}}, "actor", request, sharedTestTime); e == nil {
			t.Fatal("unavailable legacy read admitted")
		}
		if _, _, e := service.caseActionInTransaction(ctx, tx, "actor", request, sharedTestTime); !errors.Is(e, ErrDetectiveConflict) {
			t.Fatal("shared legacy title write admitted", e)
		}
		store, e := NewHostedIncidentStore(f.s.project, "firestore")
		if e != nil {
			return e
		}
		if _, e = store.stageAppend(ctx, tx, hostedIncidentScope{actor: "actor", space: f.space, project: f.project}, incidents.Mutation{}); !errors.Is(e, ErrDetectiveUnauthorized) {
			t.Fatal("invalid native draft admitted", e)
		}
		e = store.writeEventAndProjection(ctx, workFaultWrite{tx, &workIOFault{target: 1}}, hostedIncidentScope{actor: "actor", space: f.space, project: f.project}, incidents.Event{}, incidents.Incident{Ref: incidents.IncidentRef{IncidentID: "INC-valid"}, LastSeq: 1}, sharedTestTime)
		if e == nil {
			t.Fatal("projection lookup failure ignored")
		}
		d := m.DetectiveDocument{WorkItemID: "work"}
		if e = prepareDetectiveDocument(&d, f.space, f.project, m.DetectiveCasesCollection, "case", 1, []string{"not-object"}, sharedTestTime, time.Time{}); !errors.Is(e, ErrDetectiveInvalid) {
			t.Fatal("marked extension accepted nonobject", e)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A real concurrent Work edit happens after proof capture, before final native
// commit. The database wrapper schedules the edit; it does not alter read data.
type workNativeReviewRaceDB struct {
	dal.DB
	before func() error
	fired  bool
}

func (db *workNativeReviewRaceDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	if !db.fired {
		db.fired = true
		if err := db.before(); err != nil {
			return err
		}
	}
	return db.DB.RunReadwriteTransaction(ctx, worker, opts...)
}
func TestWorkNativeReviewResolutionRejectsConcurrentWorkEdit(t *testing.T) {
	s, _, _, request, _, _ := resolveJourneyFixture(t)
	item := bindResolveWork(t, s, request)
	request.ExpectedWorkVersion = item.Version
	request.CriteriaAccepted = true
	base := s.project.db
	wrapper := &workNativeReviewRaceDB{DB: base}
	wrapper.before = func() error {
		return base.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			item.Version++
			item.Criteria = "Another lead must review"
			u := &workUnit{tx: tx, space: item.SpaceID, project: item.ProjectID, at: s.now()}
			if err := u.put(ctx, m.WorkItemsCollection, item.ID, item.Version, item); err != nil {
				return err
			}
			return u.flush(ctx)
		})
	}
	s.project.db = wrapper
	if _, err := s.IncidentAction(context.Background(), "actor", request); !errors.Is(err, ErrDetectiveConflict) || !wrapper.fired {
		t.Fatal("proof overwrote concurrent criterion", err)
	}
	s.project.db = base
	err := base.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		current, e := readWork(ctx, tx, item.SpaceID, item.ProjectID, item.ID)
		if e != nil {
			return e
		}
		if current.Status != "recovering" || current.Version != 2 || current.Criteria != "Another lead must review" {
			t.Fatal("failed resolve overwrote head")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Invalid server proof must fail before any append helper can touch storage.
	if _, _, err = s.prepareFreshResolveOperation(context.Background(), nil, nil, hostedIncidentScope{}, incidents.IncidentRef{}, HostedIncidentAction{}, "", nativeCriterionState{}, incidents.ResolutionProof{}, s.now()); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatal("invalid proof admitted", err)
	}
}

func workNativeReviewService(t *testing.T, f *workTestFixture) *DetectiveService {
	t.Helper()
	s, err := NewDetectiveService(f.s.project, &detectiveFixtureExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{{SpaceID: f.space, ProjectID: f.project, Name: "demo", Sources: []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "invoices-db", Collection: "Invoice"}}}}}); err != nil {
		t.Fatal(err)
	}
	store, err := NewHostedIncidentStore(f.s.project, "firestore")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfigureIncidents(store, "firestore"); err != nil {
		t.Fatal(err)
	}
	return s
}
func TestWorkNativeReviewMappedCaseLinksAndMigrationFence(t *testing.T) {
	f := newWorkTestFixture(t)
	c := f.create("case")
	incident := f.create("incident")
	s := workNativeReviewService(t, f)
	if result, err := s.LinkedIncidents(f.ctx, "actor", f.space, f.project, c.Item.Case.LegacyCaseID); err != nil || len(result.Incidents) != 0 {
		t.Fatal("mapped independent case", err)
	}
	request := HostedIncidentAction{Storage: "firestore", SpaceID: f.space, Project: f.project, Environment: "demo", OperationID: "native-link", Type: "link", CaseID: c.Item.Case.LegacyCaseID, IfMatch: 1, IncidentRef: incident.Item.Incident.LegacyRef.String()}
	if _, err := s.IncidentAction(f.ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatal("native route bypassed canonical relationship", err)
	}
	workBoundsPut(t, f, m.WorkControlCollection, workMigrationControlID, workMigrationControl{SchemaVersion: 1, State: "migrating", Total: 1})
	if _, err := s.IncidentAction(f.ctx, "actor", request); !errors.Is(err, ErrWorkMigrationRequired) {
		t.Fatal("native link bypassed migration gate", err)
	}
}
func TestWorkNativeReviewRunGateAndCaseParticipant(t *testing.T) {
	f := newWorkTestFixture(t)
	c := f.create("case")
	s := workNativeReviewService(t, f)
	contact := contactFixtureRef(f.space, "developer")
	seedProjectContact(t, f.db, contact, "developer", true)
	linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), contact, "contributor")
	request := HostedDetectiveAction{Storage: "firestore", SpaceID: f.space, OperationID: "native-check", ActionRequest: detective.ActionRequest{Type: "run-check", Project: f.project, Environment: "demo", CaseID: c.Item.Case.LegacyCaseID, CheckID: "check"}}
	if _, err := s.runAction(f.ctx, "developer", request); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatal("unassigned contributor executed into case", err)
	}
	workBoundsPut(t, f, m.WorkControlCollection, workMigrationControlID, workMigrationControl{SchemaVersion: 1, State: "migrating", Total: 1})
	if _, err := s.runAction(f.ctx, "actor", request); !errors.Is(err, ErrWorkMigrationRequired) {
		t.Fatal("run bypassed migration gate", err)
	}

}
