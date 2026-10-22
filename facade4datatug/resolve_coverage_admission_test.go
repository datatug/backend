package facade4datatug

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/incidents"
)

// This wrapper preserves the real reader and only corrupts the second returned
// acceptance representation, after the retained opener has checked the first.
// It tests a provider consistency failure between two owning reads, not a new
// admitted run or a fabricated successful proof.
type resolveCoverageChangingRead struct {
	dal.ReadTransaction
	count  *int
	change func(*models4datatug.DetectiveRunAcceptance)
}

func (tx resolveCoverageChangingRead) Get(ctx context.Context, r record.Record) error {
	if e := tx.ReadTransaction.Get(ctx, r); e != nil {
		return e
	}
	if a, ok := r.Data().(*models4datatug.DetectiveRunAcceptance); ok && r.Exists() {
		*tx.count++
		if *tx.count == 2 {
			tx.change(a)
		}
	}
	return nil
}
func TestResolveCoverageRetainedAcceptanceSecondReadCannotSubstitute(t *testing.T) {
	ctx := context.Background()
	s, a, _, request, _, _ := resolveJourneyFixture(t)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	var state nativeCriterionState
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		v, _, e := readCriterionState(ctx, tx, scope, criterionStateID(request.IncidentRef))
		state = v
		return e
	}))
	for name, change := range map[string]func(*models4datatug.DetectiveRunAcceptance){
		"missing manifest":         func(a *models4datatug.DetectiveRunAcceptance) { a.Manifest = nil },
		"wrong retained actor":     func(a *models4datatug.DetectiveRunAcceptance) { a.ActorID = "other" },
		"missing root criterion":   func(a *models4datatug.DetectiveRunAcceptance) { a.Root.Criterion = nil },
		"full closure digest":      func(a *models4datatug.DetectiveRunAcceptance) { a.Root.DefinitionDigest = "changed" },
		"executed closure differs": func(a *models4datatug.DetectiveRunAcceptance) { a.Root.Definition.Queries = nil },
		"admitted query revision": func(a *models4datatug.DetectiveRunAcceptance) {
			for id, q := range a.AcceptedQueries {
				q.Revision = "changed"
				a.AcceptedQueries[id] = q
			}
		},
		"admitted query bytes": func(a *models4datatug.DetectiveRunAcceptance) {
			for id, q := range a.AcceptedQueries {
				q.JSON = json.RawMessage(`{}`)
				a.AcceptedQueries[id] = q
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				count := 0
				_, _, _, e := s.resolveRetainedRun(ctx, resolveCoverageChangingRead{tx, &count, change}, scope, state, *request.Run)
				if count < 2 || e == nil {
					t.Fatalf("second-read inconsistency accepted count=%d err=%v", count, e)
				}
				return nil
			}))
		})
	}
	for name, change := range map[string]func(*nativeCriterionState){
		"not finalized": func(v *nativeCriterionState) { v.Criterion.Finalized = false; v.Criterion.FinalizedAt = nil },
		"inactive":      func(v *nativeCriterionState) { v.Active = false },
	} {
		t.Run(name, func(t *testing.T) {
			v := criterionCoverageClone(t, state)
			change(&v)
			criterionCoveragePut(t, s, request, criterionStateID(request.IncidentRef), v)
			assertResolveRefusedWithoutCommit(t, s, a, request)
		})
	}
	criterionCoveragePut(t, s, request, criterionStateID(request.IncidentRef), state)
	// An accepted-fence record must retain the exact finalized state.
	fence := criterionCoverageClone(t, state)
	fence.Accepted = false
	criterionCoveragePut(t, s, request, criterionFenceID(state), fence)
	assertResolveRefusedWithoutCommit(t, s, a, request)
}
func TestResolveCoverageDirectOwnerBoundaryAndFinalProjection(t *testing.T) {
	ctx := context.Background()
	s, a, _, request, _, _ := resolveJourneyFixture(t)
	for _, kind := range []string{"invalid-shape", "wrong-store", "unbound-store", "stale-sequence", "wrong-criterion-version", "zero-clock"} {
		t.Run(kind, func(t *testing.T) {
			r := criterionCoverageClone(t, request)
			store, clock := s.incidentStore, s.now
			switch kind {
			case "invalid-shape":
				r.Run = nil
			case "wrong-store":
				r.IncidentRef = "foreign/INC-1"
			case "unbound-store":
				s.incidentStore = &HostedIncidentStore{}
			case "stale-sequence":
				*r.ExpectedSeq--
			case "wrong-criterion-version":
				r.CriterionVersion++
			case "zero-clock":
				s.now = func() time.Time { return time.Time{} }
			}
			out, e := s.resolveIncident(ctx, "actor", r)
			s.incidentStore, s.now = store, clock
			if e == nil || !reflect.DeepEqual(out, HostedIncidentResponse{}) {
				t.Fatal("invalid owning Resolve admitted", e)
			}
		})
	}
	// A successful retry's stored payload remains authoritative; corruption cannot
	// be repaired by today's matching run or by trusting the digest alone.
	_, e := s.IncidentAction(ctx, "actor", request)
	assetAssert.NoError(t, e)
	var op resolveOperation
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return readDetectiveTyped(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentIntentsCollection, resolveOperationID("actor", request.OperationID), &op)
	}))
	var payload incidents.ResolvedPayload
	assetAssert.NoError(t, json.Unmarshal(op.Mutation.Event.Payload, &payload))
	payload.Proof.ObservationRefs = append(payload.Proof.ObservationRefs, payload.Proof.ObservationRefs[0])
	op.Mutation.Event.Refs = resolveProofRefs(payload.Proof)
	op.Mutation.Event.Payload, e = json.Marshal(payload)
	assetAssert.NoError(t, e)
	criterionCoveragePut(t, s, request, resolveOperationID("actor", request.OperationID), op)
	denied, e := s.IncidentAction(ctx, "actor", request)
	if e == nil || !reflect.DeepEqual(denied, HostedIncidentResponse{}) {
		t.Fatal("corrupt historical observation refs replayed")
	}
}
