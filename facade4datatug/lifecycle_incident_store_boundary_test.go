package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

func TestIncidentCreationSharesFenceAcrossIntentStoreAndReceiptTransactions(t *testing.T) {
	setup := func(t *testing.T) (*DetectiveService, HostedIncidentAction) {
		s, r := incidentMessageFixture(t)
		return s, HostedIncidentAction{Storage: m.FirestoreStoreID, SpaceID: r.SpaceID, Project: r.Project, Environment: "demo", OperationID: "incident-fence-create", Type: "create", Title: "Second incident"}
	}
	s, r := setup(t)
	probe := &lifecycleControlFaultDB{DB: s.project.db}
	s.project.db = probe
	if _, e := s.IncidentAction(context.Background(), "actor", r); e != nil {
		t.Fatal("valid incident creation", e)
	}
	for _, kind := range []string{"read", "commit"} {
		limit := probe.reads
		if kind == "commit" {
			limit = probe.sets
		}
		for at := 1; at <= limit; at++ {
			t.Run(fmt.Sprintf("%s-%d", kind, at), func(t *testing.T) {
				s, r := setup(t)
				base := s.project.db
				fault := &lifecycleControlFaultDB{DB: base}
				if kind == "read" {
					fault.readAt = at
				} else {
					fault.setAt = at
				}
				s.project.db = fault
				if _, e := s.IncidentAction(context.Background(), "actor", r); e == nil {
					t.Fatal("incident acknowledged failed shared fence", kind, at)
				}
				s.project.db = base
				result, e := s.IncidentAction(context.Background(), "actor", r)
				if e != nil || result.Incident.Ref.IncidentID != "INC-2" {
					t.Fatal("interrupted incident creation duplicated allocation or failed recovery", result, e)
				}
			})
		}
	}
}

func TestIncidentAppendStageRejectsMissingOwnerAndCanceledCommitBeforeWrites(t *testing.T) {
	var absent *hostedIncidentAppendStage
	if e := absent.write(context.Background(), nil); e == nil {
		t.Fatal("nil incident stage accepted")
	}
	f := newLifecyclePersistenceFixture(t)
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := m.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, m.DetectiveIncidentRecordsCollection, "boundary")
		invalid := &hostedIncidentAppendStage{writes: []stagedIncidentWrite{{record: r}}}
		if e := invalid.write(ctx, tx); e == nil {
			t.Fatal("unprepared append stage acquired writes")
		}
		persist, e := prepareUnprojectedProjectWrite(ctx, tx, f.scope, sharedTestTime)
		if e != nil {
			return e
		}
		valid := &hostedIncidentAppendStage{writes: invalid.writes, preparedTx: tx, persistReferences: persist}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if e := valid.write(cancelled, tx); !errors.Is(e, context.Canceled) {
			t.Fatal("canceled incident stage wrote", e)
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
}

func TestIncidentFinalReceiptRejectsClockLossAfterNativeCreation(t *testing.T) {
	setup := func() (*DetectiveService, HostedIncidentAction) {
		s, r := incidentMessageFixture(t)
		return s, HostedIncidentAction{Storage: m.FirestoreStoreID, SpaceID: r.SpaceID, Project: r.Project, Environment: "demo", OperationID: "clock-fence-create", Type: "create", Title: "Clock boundary"}
	}
	probe, r := setup()
	baseClock := probe.now
	calls := 0
	probe.now = func() time.Time { calls++; return baseClock() }
	if _, e := probe.IncidentAction(context.Background(), "actor", r); e != nil || calls < 2 {
		t.Fatal("incident clock baseline", calls, e)
	}
	target := calls - 1
	s, r := setup()
	baseClock = s.now
	calls = 0
	s.now = func() time.Time {
		calls++
		if calls == target {
			return time.Time{}
		}
		return baseClock()
	}
	if _, e := s.IncidentAction(context.Background(), "actor", r); e == nil || calls != target {
		t.Fatal("lost clock acknowledged final incident receipt", calls, target, e)
	}
	s.now = baseClock
	if result, e := s.IncidentAction(context.Background(), "actor", r); e != nil || result.Incident.Ref.IncidentID != "INC-2" {
		t.Fatal("clock-loss recovery duplicated native incident", result, e)
	}
}

func TestIncidentCreationAuditAndReceiptFailuresKeepNativeAllocationRecoverable(t *testing.T) {
	for _, collection := range []string{m.DetectiveAuditCollection, m.DetectiveReceiptsCollection} {
		t.Run(collection, func(t *testing.T) {
			s, existing := incidentMessageFixture(t)
			base := s.project.db
			r := HostedIncidentAction{Storage: m.FirestoreStoreID, SpaceID: existing.SpaceID, Project: existing.Project, Environment: "demo", OperationID: "incident-metadata-failure", Type: "create", Title: "Metadata failure"}
			s.project.db = sharedQueryWriteFaultDB{DB: base, insertErrCollection: collection}
			if _, e := s.IncidentAction(context.Background(), "actor", r); e == nil {
				t.Fatal("failed immutable metadata write acknowledged", collection)
			}
			s.project.db = base
			result, e := s.IncidentAction(context.Background(), "actor", r)
			if e != nil || result.Incident.Ref.IncidentID != "INC-2" {
				t.Fatal("metadata interruption duplicated incident", result, e)
			}
		})
	}
}
