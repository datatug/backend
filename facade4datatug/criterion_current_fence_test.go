package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
)

func TestCriterionCurrentIndexedFenceCannotDisappearBehindInactiveFlag(t *testing.T) {
	for _, finalized := range []bool{false, true} {
		t.Run(map[bool]string{false: "draft", true: "finalized"}[finalized], func(t *testing.T) {
			ctx := context.Background()
			s, a, run, draft := criterionFixture(t)
			first, err := s.IncidentAction(ctx, "actor", draft)
			assetAssert.NoError(t, err)
			owner := draft
			if finalized {
				owner = criterionFinalizeRequest(draft, first.Event.Seq)
				_, err = s.IncidentAction(ctx, "actor", owner)
				assetAssert.NoError(t, err)
			}
			state := criterionReadOperation(t, s, owner).State
			state.Active = false
			criterionCoveragePut(t, s, draft, criterionFenceID(state), state)
			before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
			assetAssert.NoError(t, err)
			run.OperationID = "corrupt-current-fence"
			result, err := s.Action(ctx, "actor", run)
			if !errors.Is(err, ErrDetectiveUnavailable) || result.Run != nil {
				t.Fatalf("inactive CURRENT fence admitted root: %+v %v", result.Run, err)
			}
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				ar, _ := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", run.OperationID)
				if e := tx.Get(ctx, ar); e != nil && !record.IsNotFound(e) {
					return e
				}
				if ar.Exists() {
					t.Fatal("corrupt current fence left durable acceptance")
				}
				return nil
			}))
			after, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
			assetAssert.NoError(t, err)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("corrupt fence refusal changed Incident")
			}
		})
	}
}

func TestCriterionSupersededInactiveFenceDoesNotHideOrBlockCurrentDesignation(t *testing.T) {
	ctx := context.Background()
	s, a, run, first := criterionFixture(t)
	initial, err := s.IncidentAction(ctx, "actor", first)
	assetAssert.NoError(t, err)
	oldState := criterionReadOperation(t, s, first).State
	next := criterionCoverageClone(t, first)
	next.OperationID = "superseding-draft"
	next.ExpectedSeq = &initial.Event.Seq
	next.Criterion.Version = 2
	next.Evidence = criterionAlternateEvidence(t, s, first)
	_, err = s.IncidentAction(ctx, "actor", next)
	assetAssert.NoError(t, err)
	var inactive nativeCriterionState
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var found bool
		var e error
		inactive, found, e = readCriterionState(ctx, tx, hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}, criterionFenceID(oldState))
		if e != nil {
			return e
		}
		if !found || inactive.Active {
			t.Fatal("superseded fence was not retained inactive")
		}
		return nil
	}))
	// A genuinely superseded selected Session remains unrelated to today's
	// designation. Its ordinary root is allowed, without borrowing that criterion.
	run.OperationID = "superseded-context-root"
	_, err = s.Action(ctx, "actor", run)
	assetAssert.NoError(t, err)
	if acceptance := readCriterionAcceptance(t, s, a, run); acceptance.Root.Criterion != nil {
		t.Fatal("historical scope borrowed current criterion")
	}
	// The current selected scope is still blocked while its designation is draft.
	currentRun := run
	currentRun.OperationID = "current-draft-root"
	currentRun.Evidence = next.Evidence
	result, err := s.Action(ctx, "actor", currentRun)
	if !errors.Is(err, ErrDetectiveConflict) || result.Run != nil {
		t.Fatal("current draft evaded enforcement", err)
	}
	// Inactive history is not an exemption from structural validation.
	corrupt := criterionCoverageClone(t, inactive)
	corrupt.Source.SpaceID = "foreign"
	criterionCoveragePut(t, s, next, criterionFenceID(oldState), corrupt)
	currentRun.OperationID = "corrupt-superseded-history"
	result, err = s.Action(ctx, "actor", currentRun)
	if !errors.Is(err, ErrDetectiveUnavailable) || result.Run != nil {
		t.Fatal("corrupt inactive history silently skipped", err)
	}
	criterionCoveragePut(t, s, next, criterionFenceID(oldState), inactive)
	current, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", first.IncidentRef)
	assetAssert.NoError(t, err)
	final := criterionFinalizeRequest(next, current.Incident.LastSeq)
	_, err = s.IncidentAction(ctx, "actor", final)
	assetAssert.NoError(t, err)
	currentRun.OperationID = "current-finalized-root"
	_, err = s.Action(ctx, "actor", currentRun)
	assetAssert.NoError(t, err)
	accepted := readCriterionAcceptance(t, s, a, currentRun)
	if accepted.Root.Criterion == nil || accepted.Root.Criterion.Version != 3 {
		t.Fatal("current finalized root missing exact criterion")
	}
	// Root admission legitimately advances Accepted on the fence alone. A later
	// qualifying root must still agree with the current immutable designation.
	currentRun.OperationID = "current-finalized-second-root"
	_, err = s.Action(ctx, "actor", currentRun)
	assetAssert.NoError(t, err)
	accepted = readCriterionAcceptance(t, s, a, currentRun)
	if accepted.Root.Criterion == nil || accepted.Root.Criterion.Version != 3 {
		t.Fatal("Accepted fence advance broke current designation")
	}
}
