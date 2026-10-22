package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/incidents"
	"math"
	"reflect"
	"testing"
	"time"
)

func TestResolveResidualProofReadsNeverAcceptCorruptBeforeOrAfterBytes(t *testing.T) {
	ctx := context.Background()
	s, a, _, request, red, _ := resolveJourneyFixture(t)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	var capture resolveCapture
	var before, after []byte
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		capture, before, after, e = s.captureResolve(ctx, tx, scope, request)
		return e
	}))
	// Actual initial source bytes are a different real predecessor than the
	// admitted N-1 correction. They must not be accepted merely because both
	// snapshots independently satisfy their own schema/hash contracts.
	initialMeta, initialBytes, e := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, &red.SourcePin.Revision.ShippingPointer)
	assetAssert.NoError(t, e)
	wrongBefore := capture
	wrongBefore.Predecessor = initialMeta
	rejected, e := prepareResolveProof(ctx, wrongBefore, initialBytes, after, request)
	if e == nil || !reflect.DeepEqual(rejected, incidents.ResolutionProof{}) {
		t.Fatal("different actual predecessor acquired recovery proof", e)
	}
	for _, phase := range []string{"before", "after"} {
		t.Run(phase, func(t *testing.T) {
			prior, current := append([]byte(nil), before...), append([]byte(nil), after...)
			if phase == "before" {
				prior[0] ^= 1
			} else {
				current[0] ^= 1
			}
			out, e := prepareResolveProof(ctx, capture, prior, current, request)
			if e == nil || !reflect.DeepEqual(out, incidents.ResolutionProof{}) {
				t.Fatal("corrupt retained recovery bytes acquired proof", e)
			}
		})
	}
}
func TestResolveResidualReplayBindsActualEvaluationStart(t *testing.T) {
	ctx := context.Background()
	s, a, run, request, _, _ := resolveJourneyFixture(t)
	original := s.now()
	s.now = func() time.Time { return original.Add(time.Second) }
	run.OperationID = "resolve-another-actual-green"
	result, e := s.Action(ctx, "actor", run)
	assetAssert.NoError(t, e)
	ref, e := shippingCheckRunRef(a.ProjectID, *result.Run)
	assetAssert.NoError(t, e)
	request.Run = &ref
	current, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.IncidentRef)
	assetAssert.NoError(t, e)
	request.ExpectedSeq = &current.Incident.LastSeq
	s.now = func() time.Time { return original.Add(2 * time.Second) }
	_, e = s.IncidentAction(ctx, "actor", request)
	assetAssert.NoError(t, e)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var op resolveOperation
		if e := readDetectiveTyped(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentIntentsCollection, resolveOperationID("actor", request.OperationID), &op); e != nil {
			return e
		}
		var payload incidents.ResolvedPayload
		assetAssert.NoError(t, strictAssetDecode(op.Mutation.Event.Payload, &payload))
		payload.Proof.EvaluatedAt = original
		raw, e := json.Marshal(payload)
		assetAssert.NoError(t, e)
		op.Mutation.Event.Payload = raw
		// This remains a valid criterion proof at the stored event wall time; only
		// the independent actual retained run start proves the substitution wrong.
		assetAssert.NoError(t, validateResolveOperation(ctx, scope, request, op))
		if e = s.authorizeResolveReplay(ctx, tx, scope, request, op); e == nil {
			t.Fatal("different evaluation time replaced actual retained start")
		}
		return nil
	}))
}
func TestCriterionResidualProviderNonFiniteQueryMetadataFailsClosed(t *testing.T) {
	ctx := context.Background()
	s, a, run, _ := criterionFixture(t)
	count := 0
	hit := false
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		wrapped := criterionResidualReadTx{tx, func(r record.Record) error {
			q, ok := r.Data().(*models4datatug.SharedProjectQuery)
			if !ok || !r.Exists() {
				return nil
			}
			count++
			if count == 2 {
				hit = true
				q.Query.Parameters[0].Type = "number"
				q.Query.Parameters[0].DefaultValue = math.NaN()
				q.Revision = models4datatug.SharedProjectQueryRevision(q.Query)
				assetAssert.NoError(t, q.Validate())
			}
			return nil
		}}
		pin, e := s.shippingSourceInTx(ctx, tx, a.SpaceID, a.ProjectID, "demo", sharedProjectQueryAccess{Demo: true, CanRun: true, Environments: []string{"demo"}}, nil)
		if e != nil {
			return e
		}
		_, _, e = s.admitCriterionDefinition(ctx, wrapped, hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}, run.CheckID, pin)
		if !hit || e == nil {
			t.Fatal("non-finite provider metadata reached canonical admission", count, e)
		}
		return nil
	}))
}

func TestResolveResidualOtherOrderReplayCannotRepairOrRebindSelectedOrder(t *testing.T) {
	ctx := context.Background()
	s, a, run, request, _, green := resolveJourneyFixture(t)
	replay := a
	replay.Action = "replay"
	replay.OperationID = "residual-replay-other-order"
	replay.OrderID = 11062
	replay.Expected = &green.SourcePin.Revision.ShippingPointer
	ack, e := s.ShippingAction(ctx, "actor", replay)
	assetAssert.NoError(t, e)
	recovery, e := shippingOperationReference(a.SpaceID, a.ProjectID, ack.Receipt)
	assetAssert.NoError(t, e)
	request.Recovery = &recovery
	// A genuine later recovery receipt cannot be paired with an earlier run.
	assertResolveRefusedWithoutCommit(t, s, a, request)
	run.OperationID = "residual-green-after-other-order-replay"
	actual, e := s.Action(ctx, "actor", run)
	assetAssert.NoError(t, e)
	ref, e := shippingCheckRunRef(a.ProjectID, *actual.Run)
	assetAssert.NoError(t, e)
	request.Run = &ref
	current, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.IncidentRef)
	assetAssert.NoError(t, e)
	request.ExpectedSeq = &current.Incident.LastSeq
	// The current passing run and receipt now share a revision, but the real
	// replay was for11062, so its request digest cannot be used for11045.
	assertResolveRefusedWithoutCommit(t, s, a, request)
	var capture resolveCapture
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		capture, _, _, e = s.captureResolve(ctx, tx, scope, request)
		if e == nil {
			t.Fatal("other-order replay passed original request reconstruction")
		}
		if capture.Predecessor.Revision != green.SourcePin.Revision.Revision {
			t.Fatal("fixture did not reach original replay request reconstruction", e)
		}
		return nil
	}))
	_, before, e := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, &green.SourcePin.Revision.ShippingPointer)
	assetAssert.NoError(t, e)
	_, after, e := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, &ack.Current)
	assetAssert.NoError(t, e)
	proof, e := prepareResolveProof(ctx, capture, before, after, request)
	if e == nil || !reflect.DeepEqual(proof, incidents.ResolutionProof{}) {
		t.Fatal("unchanged selected attempt across another order's replay acquired proof", e)
	}
}
