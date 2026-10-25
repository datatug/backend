package facade4datatug

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
)

func criterionCoverageClone[T any](t *testing.T, value T) T {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err = json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func criterionCoveragePut(t *testing.T, s *DetectiveService, r HostedIncidentAction, id string, value any) {
	t.Helper()
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		rec, doc, err := readDetectiveDocument(ctx, tx, r.SpaceID, r.Project, models4datatug.DetectiveIncidentIntentsCollection, id)
		if err != nil {
			return err
		}
		return writeDetectiveDocument(ctx, tx, rec, doc, r.SpaceID, r.Project, models4datatug.DetectiveIncidentIntentsCollection, id, doc.Revision+1, value, s.now())
	}))
}
func TestCriterionCoverageRetainedStateCorruptionIsClosed(t *testing.T) {
	ctx := context.Background()
	s, _, _, draft := criterionFixture(t)
	first, err := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, err)
	op := criterionReadOperation(t, s, draft)
	scope := hostedIncidentScope{"actor", draft.SpaceID, draft.Project, draft.Environment}
	mutations := map[string]func(*nativeCriterionState){
		"foreign source account":        func(v *nativeCriterionState) { v.Source.SpaceID = "foreign" },
		"foreign incident":              func(v *nativeCriterionState) { v.Association.IncidentRef = "bad" },
		"session substitution":          func(v *nativeCriterionState) { v.Manifest.Session.ID = "other" },
		"binding revision substitution": func(v *nativeCriterionState) { v.Evidence.Context.Bindings[0].RevisionID = "other" },
		"source identity substitution": func(v *nativeCriterionState) {
			v.Manifest.Scope.IdentityDomain = "other"
			v.Evidence.Context.Scope.IdentityDomain = "other"
		},
		"manifest bytes changed": func(v *nativeCriterionState) { v.Manifest.AuditSHA256 = strings.Repeat("a", 64) },
		"typed selected value changed": func(v *nativeCriterionState) {
			v.Criterion.Scope.AffectedInputs["order_id"] = apicontract.NewIntegerValue("11062")
		},
		"closure substitution": func(v *nativeCriterionState) { v.Definition.Check.Title = "changed" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			state := criterionCoverageClone(t, op.State)
			mutate(&state)
			if validateCriterionState(ctx, scope, state) == nil {
				t.Fatal("corrupt retained state accepted")
			}
			criterionCoveragePut(t, s, draft, criterionStateID(draft.IncidentRef), state)
			denied, e := s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, first.Event.Seq))
			if e == nil || !reflect.DeepEqual(denied, HostedIncidentResponse{}) {
				t.Fatal("corruption exposed response", e)
			}
			current, e := s.ProjectIncident(ctx, "actor", draft.SpaceID, draft.Project, draft.Environment, draft.IncidentRef)
			assetAssert.NoError(t, e)
			if current.Incident.LastSeq != first.Event.Seq || current.Incident.ResolutionCriterion.Finalized {
				t.Fatal("corruption caused partial finalize")
			}
		})
	}
	criterionCoveragePut(t, s, draft, criterionStateID(draft.IncidentRef), op.State)
	for name, index := range map[string]criterionIndex{
		"bad version": {Version: 2, Sequence: 1, Fences: []string{}}, "zero sequence": {Version: 1, Fences: []string{}}, "exhausted sequence": {Version: 1, Sequence: 1<<63 - 1, Fences: []string{}}, "nil list": {Version: 1, Sequence: 1}, "short id": {Version: 1, Sequence: 1, Fences: []string{"short"}}, "wrong prefix": {Version: 1, Sequence: 1, Fences: []string{strings.Repeat("a", 80)}}, "duplicate": {Version: 1, Sequence: 1, Fences: []string{criterionFenceID(op.State), criterionFenceID(op.State)}},
	} {
		t.Run(name, func(t *testing.T) {
			criterionCoveragePut(t, s, draft, criterionIndexID, index)
			denied, e := s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, first.Event.Seq))
			if e == nil || !reflect.DeepEqual(denied, HostedIncidentResponse{}) {
				t.Fatal("corrupt index finalized")
			}
		})
	}
}
func TestCriterionCoverageRootMatchDistinguishesIncompleteFromUnrelated(t *testing.T) {
	ctx := context.Background()
	s, _, _, draft := criterionFixture(t)
	_, err := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, err)
	state := criterionReadOperation(t, s, draft).State
	root := models4datatug.DetectiveRootAcceptance{CheckID: state.Criterion.CheckID, Environment: draft.Environment, Associations: []models4datatug.IncidentNativeAssociation{state.Association}, Inputs: criterionInputs(state.Manifest.Inputs), Source: &state.Source, ManifestRef: state.Manifest.Ref}
	if ok, e := rootMatchesState(&root, state); !ok || e != nil {
		t.Fatal("real selected root mismatch", e)
	}
	for name, test := range map[string]struct {
		mutate    func(*models4datatug.DetectiveRootAcceptance)
		wantError bool
	}{
		"other check":    {func(v *models4datatug.DetectiveRootAcceptance) { v.CheckID = "other" }, false},
		"other incident": {func(v *models4datatug.DetectiveRootAcceptance) { v.Associations = nil }, false},
		"missing input":  {func(v *models4datatug.DetectiveRootAcceptance) { v.Inputs = nil }, true},
		"different input": {func(v *models4datatug.DetectiveRootAcceptance) {
			x := apicontract.NewIntegerValue("11062")
			v.Inputs["order_id"] = detective.InputValue{Scalar: &x}
		}, false},
		"missing source":   {func(v *models4datatug.DetectiveRootAcceptance) { v.Source = nil }, true},
		"other source":     {func(v *models4datatug.DetectiveRootAcceptance) { v.Source.SourceID = "other" }, true},
		"new generation":   {func(v *models4datatug.DetectiveRootAcceptance) { v.Source.Revision.Generation = "other" }, false},
		"missing manifest": {func(v *models4datatug.DetectiveRootAcceptance) { v.ManifestRef = "" }, true},
	} {
		t.Run(name, func(t *testing.T) {
			v := criterionCoverageClone(t, root)
			test.mutate(&v)
			ok, e := rootMatchesState(&v, state)
			if ok || (e != nil) != test.wantError {
				t.Fatalf("classification %v %v", ok, e)
			}
		})
	}
}
