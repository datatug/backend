package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"reflect"
	"time"
)

const criterionIndexID = "criterion-acceptance-index"
const criterionLimit = 200

// Existing private Incident intent metadata, never a context/recovery store.
type criterionIndex struct {
	Version  int
	Sequence int64
	Fences   []string
}
type nativeCriterionState struct {
	Version     int
	Active      bool
	Accepted    bool
	Association models4datatug.IncidentNativeAssociation
	Criterion   incidents.ResolutionCriterion
	Definition  sessioncontext.DetectiveCheckDefinitionPin
	Evidence    models4datatug.ShippingEvidenceRequest
	Manifest    models4datatug.ShippingAppliedManifest
	Source      models4datatug.ShippingSourcePin
}
type criterionFenceWrite struct {
	id       string
	payload  any
	revision int64
	write    stagedIncidentWrite
}

func criterionStateID(ref string) string { return "criterion-state-" + shippingHash([]byte(ref)) }
func criterionFenceID(state nativeCriterionState) string {
	body, _ := json.Marshal(struct {
		Association models4datatug.IncidentNativeAssociation
		Scope       incidents.ResolutionScope
		Root        string
	}{state.Association, state.Criterion.Scope, state.Criterion.CheckID})
	return "criterion-fence-" + shippingHash(body)
}
func prepareCriterionWrite(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, id string, payload any, at time.Time) (criterionFenceWrite, error) {
	r, doc, err := readDetectiveDocument(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentIntentsCollection, id)
	if err != nil {
		return criterionFenceWrite{}, err
	}
	revision := doc.Revision + 1
	raw, err := detectiveJSON(payload)
	if err != nil {
		return criterionFenceWrite{}, err
	}
	existing := r.Exists()
	*doc = models4datatug.DetectiveDocument{Version: 1, SpaceID: scope.space, ProjectID: scope.project, Kind: models4datatug.DetectiveIncidentIntentsCollection, ID: id, Revision: revision, Payload: raw, UpdatedAt: at}
	if doc.Validate(scope.space, scope.project, models4datatug.DetectiveIncidentIntentsCollection, id) != nil {
		return criterionFenceWrite{}, ErrDetectiveUnavailable
	}
	return criterionFenceWrite{id, payload, revision, stagedIncidentWrite{r, existing}}, nil
}
func writeCriterionBatch(ctx context.Context, tx dal.ReadwriteTransaction, writes []criterionFenceWrite) error {
	for _, w := range writes {
		var err error
		if w.write.existing {
			err = tx.Set(ctx, w.write.record)
		} else {
			err = tx.Insert(ctx, w.write.record)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
func readCriterionIndex(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope) (criterionIndex, error) {
	r, doc, err := readDetectiveDocument(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentIntentsCollection, criterionIndexID)
	if err != nil {
		return criterionIndex{}, err
	}
	if !r.Exists() {
		return criterionIndex{Version: 1, Fences: []string{}}, nil
	}
	var index criterionIndex
	if strictAssetDecode(doc.Payload, &index) != nil || index.Version != 1 || index.Sequence < 1 || index.Sequence == int64(^uint64(0)>>1) || len(index.Fences) > criterionLimit || index.Fences == nil {
		return index, ErrDetectiveUnavailable
	}
	seen := map[string]bool{}
	for _, id := range index.Fences {
		if len(id) != 80 || id[:16] != "criterion-fence-" || seen[id] {
			return index, ErrDetectiveUnavailable
		}
		seen[id] = true
	}
	return index, nil
}
func readCriterionState(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, id string) (nativeCriterionState, bool, error) {
	r, doc, err := readDetectiveDocument(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentIntentsCollection, id)
	if err != nil || !r.Exists() {
		return nativeCriterionState{}, false, err
	}
	var state nativeCriterionState
	if strictAssetDecode(doc.Payload, &state) != nil || state.Version != 1 || state.Association.SpaceID != scope.space || state.Association.ProjectID != scope.project || state.Criterion.Scope.Project != (incidents.ProjectRef{StoreID: "firestore", ProjectID: scope.project, Environment: scope.environment}) || state.Criterion.Validate() != nil || state.Evidence.IncidentRef != state.Association.IncidentRef || state.Manifest.IncidentRef != state.Association.IncidentRef || state.Manifest.Ref != state.Criterion.Scope.AppliedManifestRef || state.Source.SourceID != state.Criterion.Scope.SourceID || state.Source.Revision.Generation != state.Criterion.Scope.Generation {
		return state, false, ErrDetectiveUnavailable
	}
	if err = validateCriterionState(ctx, scope, state); err != nil {
		return state, false, err
	}
	return state, true, nil
}
func validateCriterionState(ctx context.Context, scope hostedIncidentScope, state nativeCriterionState) error {
	if state.Version != 1 || state.Association.SpaceID != scope.space || state.Association.ProjectID != scope.project || state.Criterion.Validate() != nil || state.Criterion.Enforcement != "required" || state.Criterion.Scope.Project != (incidents.ProjectRef{StoreID: "firestore", ProjectID: scope.project, Environment: scope.environment}) || state.Source.SpaceID != scope.space || state.Source.ProjectID != scope.project || state.Source.Environment != scope.environment || state.Source.BindingRevision < 1 || state.Source.SourceID != state.Criterion.Scope.SourceID || state.Source.Revision.Generation != state.Criterion.Scope.Generation {
		return ErrDetectiveUnavailable
	}
	ref, err := incidents.ParseIncidentRef(state.Association.IncidentRef)
	if err != nil || ref.IncidentID == "" || state.Evidence.IncidentRef != state.Association.IncidentRef || state.Manifest.IncidentRef != state.Association.IncidentRef || state.Manifest.Session.ID != state.Criterion.Scope.SessionRef || state.Manifest.Bag.ID != state.Criterion.Scope.BagID || state.Manifest.Ref != state.Criterion.Scope.AppliedManifestRef || len(state.Manifest.Inputs) != len(state.Criterion.Scope.AffectedInputs) {
		return ErrDetectiveUnavailable
	}
	// Evidence is the original admitted reference intent. Its audit versions
	// are compared to the retained manifest, never to mutable current records.
	evidence := state.Evidence
	if !criterionEvidenceShape(&evidence) || evidence.CaseID != state.Manifest.CaseID || evidence.Context.SessionID != state.Manifest.Session.ID || evidence.Context.ExpectedSessionVersion != state.Manifest.Session.Version || evidence.Context.ExpectedContextSetID != state.Manifest.ContextSet.ID || evidence.Context.Scope != state.Manifest.Scope || len(state.Manifest.Entries) != 1 || evidence.Context.Bindings[0].EntryID != state.Manifest.Entries[0].EntryID || evidence.Context.Bindings[0].RevisionID != state.Manifest.Entries[0].RevisionID {
		return ErrDetectiveUnavailable
	}
	selectedScope, _ := shippingContextIdentity(scope.space, scope.project, scope.environment, state.Source)
	if state.Manifest.Scope != selectedScope {
		return ErrDetectiveUnavailable
	}
	manifest := state.Manifest
	stable, audit := manifest.Ref, manifest.AuditSHA256
	if _, err = sealShippingManifest(&manifest); err != nil || stable != manifest.Ref || audit != manifest.AuditSHA256 {
		return ErrDetectiveUnavailable
	}
	for name, value := range state.Manifest.Inputs {
		want, ok := state.Criterion.Scope.AffectedInputs[name]
		if !ok || value.Scalar == nil || !reflect.DeepEqual(*value.Scalar, want) || value.Set != nil {
			return ErrDetectiveUnavailable
		}
	}
	_, digest, err := sessioncontext.CanonicalDetectiveDefinition(ctx, state.Definition)
	if err != nil || digest != state.Criterion.DefinitionDigest || state.Definition.Check.ID != state.Criterion.CheckID || uint64(state.Definition.Check.Version) != state.Criterion.CheckVersion { // #nosec G115 -- successful CanonicalDetectiveDefinition above requires this same Check.Version > 0.
		return ErrDetectiveUnavailable
	}
	return nil
}

func rootMatchesState(root *models4datatug.DetectiveRootAcceptance, state nativeCriterionState) (bool, error) {
	if root.CheckID != state.Criterion.CheckID || root.Environment != state.Criterion.Scope.Project.Environment {
		return false, nil
	}
	associated := false
	for _, a := range root.Associations {
		if a == state.Association {
			associated = true
		}
	}
	if !associated {
		return false, nil
	}
	for name, want := range state.Manifest.Inputs {
		got, ok := root.Inputs[name]
		if !ok {
			return false, ErrDetectiveUnavailable
		}
		if !reflect.DeepEqual(apicontract.TypedValueOrSet{Scalar: got.Scalar, Set: got.Set}, want) {
			return false, nil
		}
	}
	if root.Source == nil {
		return false, ErrDetectiveUnavailable
	}
	if root.Source.SourceID != state.Source.SourceID {
		return false, ErrDetectiveUnavailable
	}
	if root.Source.Revision.Generation != state.Source.Revision.Generation {
		return false, nil
	}
	if root.ManifestRef == "" {
		return false, ErrDetectiveUnavailable
	}
	return root.ManifestRef == state.Manifest.Ref, nil
}

// Every root touches the shared discovery index before any write, even before a
// designation exists. Exact fences include Incident/native/source generation/
// selected manifest/affected typed inputs/root ID, not version, actor or outcome.
func (s *DetectiveService) stageCriterionRoot(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, root *models4datatug.DetectiveRootAcceptance, at time.Time) ([]criterionFenceWrite, error) {
	index, err := readCriterionIndex(ctx, tx, scope)
	if err != nil {
		return nil, err
	}
	currentFences := map[string]nativeCriterionState{}
	ownedRefs := map[string]incidents.IncidentRef{}
	var store *HostedIncidentStore
	// A missing/truncated discovery index cannot hide a current designation
	// carried by an authoritative associated Incident projection.
	for _, association := range root.Associations {
		ref, e := incidents.ParseIncidentRef(association.IncidentRef)
		if e != nil {
			return nil, ErrDetectiveUnavailable
		}
		if store == nil {
			var ok bool
			store, ok = s.incidentStore.(*HostedIncidentStore)
			if !ok {
				return nil, ErrDetectiveUnavailable
			}
		}
		ownedRefs[association.IncidentRef] = ref
		current, e := store.readProjection(ctx, tx, scope, ref)
		if e != nil {
			return nil, e
		}
		if current.ResolutionCriterion == nil || current.ResolutionCriterion.CheckID != root.CheckID {
			continue
		}
		state, found, e := readCriterionState(ctx, tx, scope, criterionStateID(association.IncidentRef))
		if e != nil {
			return nil, e
		}
		if !found || !state.Active || !reflect.DeepEqual(state.Criterion, *current.ResolutionCriterion) {
			return nil, ErrDetectiveUnavailable
		}
		indexed := false
		for _, id := range index.Fences {
			indexed = indexed || id == criterionFenceID(state)
		}
		if !indexed {
			return nil, ErrDetectiveUnavailable
		}
		currentFences[criterionFenceID(state)] = state
	}
	writes := []criterionFenceWrite{}
	for _, id := range index.Fences {
		// Fences from another environment are still structurally read below using
		// their own authoritative environment; they never grant this run authority.
		r, doc, e := readDetectiveDocument(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentIntentsCollection, id)
		if e != nil {
			return nil, e
		}
		if !r.Exists() {
			return nil, ErrDetectiveUnavailable
		}
		var header nativeCriterionState
		if strictAssetDecode(doc.Payload, &header) != nil {
			return nil, ErrDetectiveUnavailable
		}
		selectedScope := scope
		selectedScope.environment = header.Criterion.Scope.Project.Environment
		state, found, e := readCriterionState(ctx, tx, selectedScope, id)
		if e != nil || !found {
			if e != nil {
				return nil, e
			}
			return nil, ErrDetectiveUnavailable
		}
		if criterionFenceID(state) != id {
			return nil, ErrDetectiveUnavailable
		}
		if current, required := currentFences[id]; required {
			// Root admission advances Accepted on the indexed copy alone. Every
			// other immutable/current designation fact must still agree, before
			// an inactive historical fence can be skipped.
			current.Accepted = state.Accepted
			if !reflect.DeepEqual(current, state) {
				return nil, ErrDetectiveUnavailable
			}
		}
		if !state.Active {
			continue
		}
		matches, e := rootMatchesState(root, state)
		if e != nil {
			return nil, e
		}
		if !matches {
			continue
		}
		if !state.Criterion.Finalized || state.Criterion.FinalizedAt == nil || at.Before(*state.Criterion.FinalizedAt) {
			return nil, ErrDetectiveConflict
		}
		if root.DefinitionDigest != state.Criterion.DefinitionDigest || root.Definition.Check.Version != state.Definition.Check.Version {
			return nil, ErrDetectiveConflict
		}
		if !reflect.DeepEqual(root.Inputs, criterionInputs(state.Manifest.Inputs)) {
			return nil, ErrDetectiveInvalid
		}
		// rootMatchesState proved this exact association is among the owned
		// parsed refs above. Retain the SECOND current projection read.
		ref := ownedRefs[state.Association.IncidentRef]
		current, e := store.readProjection(ctx, tx, scope, ref)
		if e != nil {
			return nil, e
		}
		if current.ResolutionCriterion == nil || !reflect.DeepEqual(*current.ResolutionCriterion, state.Criterion) {
			return nil, ErrDetectiveConflict
		}
		copy, e := models4datatug.NewDetectiveAcceptedCriterion(state.Criterion)
		if e != nil {
			return nil, ErrDetectiveUnavailable
		}
		root.Criterion = copy
		state.Accepted = true
		w, e := prepareCriterionWrite(ctx, tx, scope, id, state, at)
		if e != nil {
			return nil, e
		}
		writes = append(writes, w)
	}
	index.Sequence++
	w, err := prepareCriterionWrite(ctx, tx, scope, criterionIndexID, index, at)
	if err != nil {
		return nil, err
	}
	return append(writes, w), nil
}
func criterionInputs(inputs map[string]apicontract.TypedValueOrSet) map[string]detective.InputValue {
	out := map[string]detective.InputValue{}
	for name, v := range inputs {
		out[name] = detective.InputValue{Scalar: v.Scalar, Set: v.Set}
	}
	return out
}
