package facade4datatug

import (
	"context"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
)

func TestCriterionCoverageRootFenceRevalidatesAuthoritativeRecords(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	first, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	final := criterionFinalizeRequest(draft, first.Event.Seq)
	_, e = s.IncidentAction(ctx, "actor", final)
	assetAssert.NoError(t, e)
	_, e = s.Action(ctx, "actor", run)
	assetAssert.NoError(t, e)
	root := readCriterionAcceptance(t, s, a, run).Root
	state := criterionReadOperation(t, s, final).State
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	invoke := func(tx dal.ReadTransaction, value *models4datatug.DetectiveRootAcceptance) error {
		_, err := s.stageCriterionRoot(ctx, tx, scope, value, s.now())
		return err
	}
	// The actual first-root fence remains fully staged, without writes, while
	// every read can fail. This covers index, association, fence and staging reads.
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		p := new(criterionCoverageReads)
		assetAssert.NoError(t, invoke(criterionCoverageReadTx{tx, p}, criterionCoveragePointer(t, root)))
		for n := 1; n <= p.count; n++ {
			probe := &criterionCoverageReads{fail: n}
			err := invoke(criterionCoverageReadTx{tx, probe}, criterionCoveragePointer(t, root))
			if !probe.hit || err == nil {
				t.Fatalf("root fence read %d swallowed", n)
			}
		}
		return nil
	}))
	for name, mutate := range map[string]func(*models4datatug.DetectiveRootAcceptance){
		"malformed association": func(v *models4datatug.DetectiveRootAcceptance) { v.Associations[0].IncidentRef = "bad" },
		"missing incident":      func(v *models4datatug.DetectiveRootAcceptance) { v.Associations[0].IncidentRef = "store/INC-missing" },
		"changed closure":       func(v *models4datatug.DetectiveRootAcceptance) { v.DefinitionDigest = "changed" },
		"extra unselected input": func(v *models4datatug.DetectiveRootAcceptance) {
			x := apicontract.NewIntegerValue("1")
			v.Inputs["unselected"] = detective.InputValue{Scalar: &x}
		},
		"missing matching input": func(v *models4datatug.DetectiveRootAcceptance) { v.Inputs = nil },
	} {
		t.Run(name, func(t *testing.T) {
			value := criterionCoveragePointer(t, root)
			mutate(value)
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				if err := invoke(tx, value); err == nil {
					t.Fatal("invalid root fence admitted")
				}
				return nil
			}))
		})
	}
	id := criterionFenceID(state)
	for name, payload := range map[string]any{"invalid fence header": map[string]any{"unknown": true}, "invalid fence version": nativeCriterionState{}, "different fence identity": func() nativeCriterionState {
		v := criterionCoverageClone(t, state)
		v.Criterion.CheckID = "another"
		v.Definition.Check.ID = "another"
		return v
	}()} {
		t.Run(name, func(t *testing.T) {
			criterionCoveragePut(t, s, draft, id, payload)
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				if err := invoke(tx, criterionCoveragePointer(t, root)); err == nil {
					t.Fatal("corrupt indexed fence admitted")
				}
				return nil
			}))
		})
	}
	criterionCoveragePut(t, s, draft, id, state)
	// Absence of the indexed record cannot mean absence of a designation.
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, models4datatug.NewDetectiveDocumentKey(a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentIntentsCollection, id))
	}))
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if err := invoke(tx, criterionCoveragePointer(t, root)); err == nil {
			t.Fatal("missing indexed fence admitted")
		}
		return nil
	}))
}
func criterionCoveragePointer(t *testing.T, v *models4datatug.DetectiveRootAcceptance) *models4datatug.DetectiveRootAcceptance {
	t.Helper()
	value := criterionCoverageClone(t, *v)
	return &value
}

func TestCriterionCoverageFreshActionBoundaryAndClockRefusals(t *testing.T) {
	ctx := context.Background()
	s, _, _, draft := criterionFixture(t)
	for _, kind := range []string{"digest", "wrong-store", "different-owner", "missing-finalize", "version", "stale-selection"} {
		t.Run(kind, func(t *testing.T) {
			request := criterionCoverageClone(t, draft)
			owner := s.incidentStore
			switch kind {
			case "digest":
				request.ExpectedSeq = nil
			case "wrong-store":
				request.IncidentRef = "foreign/INC-1"
			case "different-owner":
				s.incidentStore = &HostedIncidentStore{}
			case "missing-finalize":
				request = criterionFinalizeRequest(draft, *draft.ExpectedSeq)
			case "version":
				request.Criterion.Version = 2
			case "stale-selection":
				request.Evidence.Context.ExpectedSessionVersion++
			}
			out, e := s.criterionAction(ctx, "actor", request)
			s.incidentStore = owner
			if e == nil || !reflect.DeepEqual(out, HostedIncidentResponse{}) {
				t.Fatal("invalid criterion action exposed response", e)
			}
		})
	}
	if criterionActionShape(HostedIncidentAction{Type: "other", ExpectedSeq: draft.ExpectedSeq, IncidentRef: draft.IncidentRef}) {
		t.Fatal("unknown action accepted")
	}
	if criterionEvidenceShape(nil) {
		t.Fatal("nil evidence accepted")
	}
	if _, e := criterionMembers([]byte(`null`), nil); e == nil {
		t.Fatal("null closed object admitted")
	}
}
