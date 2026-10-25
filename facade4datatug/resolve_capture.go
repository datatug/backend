package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

type resolveCapture struct {
	Fence           nativeCriterionState
	State           nativeCriterionState
	Run             ShippingCheckRunOpenResponse
	Acceptance      models4datatug.DetectiveRunAcceptance
	RunReceipt      models4datatug.DetectiveReceipt
	Recovery        ShippingSourceOperationOpenResponse
	Authority       shippingOperationAuthority
	CurrentManifest models4datatug.ShippingAppliedManifest
	Predecessor     models4datatug.ShippingRevision
}

func (s *DetectiveService) resolveRetainedRun(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, state nativeCriterionState, ref incidents.CheckRunRef) (ShippingCheckRunOpenResponse, models4datatug.DetectiveRunAcceptance, models4datatug.DetectiveReceipt, error) {
	var acceptance models4datatug.DetectiveRunAcceptance
	var receipt models4datatug.DetectiveReceipt
	opened, err := s.readShippingCheckRun(ctx, tx, scope.actor, scope.space, scope.project, scope.environment, ref)
	if err != nil {
		return opened, acceptance, receipt, err
	}
	run := opened.Run
	if run.Outcome != "pass" || run.Actor != scope.actor || opened.Manifest.ActorID != scope.actor || opened.Manifest.IncidentRef != state.Association.IncidentRef || opened.Manifest.Ref != state.Criterion.Scope.AppliedManifestRef || run.CheckID != state.Criterion.CheckID || uint64(run.Definition.Version) != state.Criterion.CheckVersion || !reflect.DeepEqual(opened.Manifest.Inputs, state.Manifest.Inputs) { // #nosec G115 -- readShippingCheckRun admits Definition.Version >= 1 through shippingCheckRunRef; no mutation intervenes.
		return opened, acceptance, receipt, fmt.Errorf("resolve run scope: %w", ErrDetectiveSnapshot)
	}
	// The retained opener already bounded/flattened all steps and admitted one
	// nonnil exact execution per result, in the same order. Keep the owning
	// snapshot read, using that admitted first execution identity.
	r, doc, err := readDetectiveDocument(ctx, tx, scope.space, scope.project, models4datatug.DetectivePinnedQuerySnapshotsCollection, opened.Results[0].Result.Execution.ExecutionID)
	var snapshot models4datatug.DetectiveQuerySnapshot
	if err != nil || !r.Exists() || strictAssetDecode(doc.Payload, &snapshot) != nil || snapshot.Pinned == nil {
		return opened, acceptance, receipt, fmt.Errorf("resolve retained node: %w", ErrDetectiveSnapshot)
	}
	ar, a := models4datatug.NewDetectiveRunAcceptanceRecord(scope.space, scope.project, run.Actor, snapshot.Pinned.OperationID)
	if err = tx.Get(ctx, ar); err != nil {
		return opened, acceptance, receipt, err
	}
	if !ar.Exists() || a.Version != 1 || !a.Completed || a.Root == nil || a.Manifest == nil || a.ActorID != run.Actor || a.SpaceID != scope.space || a.ProjectID != scope.project || a.OperationID != snapshot.Pinned.OperationID || a.RunID != run.ID || run.ID != detectiveRunID(a.ActorID, a.OperationID) || !reflect.DeepEqual(a.Manifest, &opened.Manifest) {
		return opened, acceptance, receipt, fmt.Errorf("resolve run acceptance: %w", ErrDetectiveSnapshot)
	}
	root := a.Root
	association := models4datatug.IncidentNativeAssociation{SpaceID: scope.space, ProjectID: scope.project, IncidentRef: state.Association.IncidentRef}
	found := false
	for _, item := range root.Associations {
		found = found || item == association
	}
	criterion, criterionErr := root.Criterion.Core()
	if criterionErr != nil || root.Version != 1 || !found || root.CheckID != run.CheckID || root.Environment != scope.environment || root.Criterion == nil || !reflect.DeepEqual(criterion, state.Criterion) || root.Source == nil || !reflect.DeepEqual(root.Source, &opened.SourcePin) || root.ManifestRef != opened.Manifest.Ref || !reflect.DeepEqual(root.Inputs, criterionInputs(state.Manifest.Inputs)) || !root.ServerStartedAt.Equal(run.StartedAt) || run.StartedAt.IsZero() {
		return opened, acceptance, receipt, fmt.Errorf("resolve root association: %w", ErrDetectiveSnapshot)
	}
	rootCanonical, rootDigest, rootErr := sessioncontext.CanonicalDetectiveDefinition(ctx, root.Definition)
	if rootErr != nil || rootDigest != root.DefinitionDigest {
		return opened, acceptance, receipt, fmt.Errorf("invalid admitted closure: %w", ErrDetectiveSnapshot)
	}
	definition := sessioncontext.DetectiveCheckDefinitionPin{SchemaVersion: 1, Check: run.Definition, Dependencies: run.Dependencies, PublishedValidators: run.PublishedValidators, QueryValidators: run.QueryValidators, Queries: root.Definition.Queries}
	// Engine run history normalizes empty closure slices to []; the admitted
	// canonical definition can retain null. Preserve only that empty encoding,
	// while every nonempty executed dependency/validator remains compared.
	if len(definition.Dependencies) == 0 {
		definition.Dependencies = root.Definition.Dependencies[:0]
	}
	if len(definition.PublishedValidators) == 0 {
		definition.PublishedValidators = root.Definition.PublishedValidators[:0]
	}
	if len(definition.QueryValidators) == 0 {
		definition.QueryValidators = root.Definition.QueryValidators[:0]
	}
	canonical, digest, err := sessioncontext.CanonicalDetectiveDefinition(ctx, definition)
	if err != nil || digest != root.DefinitionDigest || digest != state.Criterion.DefinitionDigest || !reflect.DeepEqual(canonical, rootCanonical) || !reflect.DeepEqual(canonical, state.Definition) || len(a.AcceptedQueries) != len(canonical.Queries) {
		return opened, acceptance, receipt, fmt.Errorf("resolve executed closure mismatch: %w", ErrDetectiveSnapshot)
	}
	acceptedDefinition := canonical
	acceptedDefinition.Queries = append([]sessioncontext.DetectiveAcceptedQueryPin(nil), canonical.Queries...)
	for index, q := range canonical.Queries {
		admitted, ok := a.AcceptedQueries[q.QueryID]
		if !ok || admitted.Revision != q.Revision || !reflect.DeepEqual(admitted.SourcePin, &opened.SourcePin) {
			return opened, acceptance, receipt, fmt.Errorf("resolve retained query source/revision: %w", ErrDetectiveSnapshot)
		}
		acceptedDefinition.Queries[index].DefinitionJSON = append(json.RawMessage(nil), admitted.JSON...)
	}
	admittedCanonical, admittedDigest, e := sessioncontext.CanonicalDetectiveDefinition(ctx, acceptedDefinition)
	if e != nil || admittedDigest != digest || !reflect.DeepEqual(admittedCanonical, canonical) {
		return opened, acceptance, receipt, fmt.Errorf("resolve canonical admitted queries: %w", ErrDetectiveSnapshot)
	}

	rr, saved := models4datatug.NewDetectiveReceiptRecord(scope.space, scope.project, run.Actor, a.OperationID)
	if err = tx.Get(ctx, rr); err != nil || !rr.Exists() {
		return opened, acceptance, receipt, fmt.Errorf("resolve missing run receipt: %w", ErrDetectiveSnapshot)
	}
	// Each retained query's owner already checked the exact atomically produced
	// run receipt response. Capture it again here for the final unchanged fence.
	if !saved.MatchesReplay(scope.space, scope.project, run.Actor, a.OperationID, "run-check", a.RequestDigest) {
		return opened, acceptance, receipt, fmt.Errorf("resolve run receipt digest: %w", ErrDetectiveSnapshot)
	}
	return opened, *a, *saved, nil
}
func (s *DetectiveService) resolveCurrentManifest(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, state nativeCriterionState, pin models4datatug.ShippingSourcePin, runManifest models4datatug.ShippingAppliedManifest) (models4datatug.ShippingAppliedManifest, error) {
	var zero models4datatug.ShippingAppliedManifest
	selected, err := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", scope.project, scope.space, scope.project)
	if err != nil {
		return zero, err
	}
	repo, err := SessionNativeRepository(s.shippingSessions.options.Mounted, selected)
	if err != nil {
		return zero, err
	}
	reader, err := repo.ReaderInTransaction(tx)
	if err != nil {
		return zero, err
	}
	var session sessioncontext.Session
	var set sessioncontext.AppliedContextSet
	if _, err = reader.Load(ctx, sessioncontext.Sessions, state.Manifest.Session.ID, &session); err != nil {
		return zero, err
	}
	if session.ContextSetID != state.Manifest.ContextSet.ID {
		return zero, ErrDetectiveConflict
	}
	if _, err = reader.Load(ctx, sessioncontext.ContextSets, session.ContextSetID, &set); err != nil {
		return zero, err
	}
	evidence := state.Evidence
	// Session/Case bookkeeping versions are audit, not selected scope identity.
	// Rebuild ONLY from today's actual records while preserving frozen selection.
	evidence.Context.ExpectedSessionVersion = session.Version
	if evidence.CaseID != "" && evidence.CaseID != runManifest.CaseID {
		return zero, ErrDetectiveConflict
	}
	evidence.CaseID = runManifest.CaseID
	authority := &shippingContextAuthority{repo: repo, snapshot: sessioncontext.Snapshot{Session: session, ContextSet: set}}
	manifest, err := s.captureShippingManifest(ctx, tx, scope.actor, scope.space, scope.project, scope.environment, &evidence, authority, &pin, state.Manifest.Inputs)
	if err != nil {
		return zero, err
	}
	if manifest.Ref != state.Criterion.Scope.AppliedManifestRef {
		return zero, ErrDetectiveConflict
	}
	return *manifest, nil
}
func (s *DetectiveService) captureResolve(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, request HostedIncidentAction) (resolveCapture, []byte, []byte, error) {
	var out resolveCapture
	state, found, err := readCriterionState(ctx, tx, scope, criterionStateID(request.IncidentRef))
	if err != nil {
		return out, nil, nil, err
	}
	if !found || !state.Active || !state.Criterion.Finalized || state.Criterion.Version != request.CriterionVersion || state.Association.IncidentRef != request.IncidentRef {
		return out, nil, nil, ErrDetectiveConflict
	}
	fence, found, err := readCriterionState(ctx, tx, scope, criterionFenceID(state))
	if err != nil {
		return out, nil, nil, err
	}
	expected := state
	expected.Accepted = true
	if !found || !reflect.DeepEqual(expected, fence) {
		return out, nil, nil, fmt.Errorf("resolve recovery identity: %w", ErrDetectiveSnapshot)
	}
	out.Fence = fence
	out.State = state
	out.Recovery, out.Authority, err = s.readShippingSourceOperation(ctx, tx, scope.actor, scope.space, scope.project, scope.environment, *request.Recovery)
	if err != nil {
		return out, nil, nil, err
	}
	receipt := out.Recovery.Receipt
	if receipt.Action != "replay" || receipt.Outcome != "applied" || receipt.Revision.Revision <= 1 || out.Authority.Source.Current != receipt.Revision.ShippingPointer || receipt.Revision.Generation != state.Criterion.Scope.Generation {
		return out, nil, nil, ErrDetectiveConflict
	}
	out.Run, out.Acceptance, out.RunReceipt, err = s.resolveRetainedRun(ctx, tx, scope, state, *request.Run)
	if err != nil {
		return out, nil, nil, err
	}
	if out.Run.SourcePin.Revision.ShippingPointer != receipt.Revision.ShippingPointer || out.Run.SourcePin.BindingRevision != out.Authority.Publication.Revision {
		return out, nil, nil, ErrDetectiveConflict
	}
	out.CurrentManifest, err = s.resolveCurrentManifest(ctx, tx, scope, state, out.Run.SourcePin, out.Run.Manifest)
	if err != nil {
		return out, nil, nil, err
	}
	var meta models4datatug.ShippingRevision
	r, err := shippingGet(ctx, tx, shippingRevisionKey(scope.space, scope.project, receipt.Revision.Generation, "shippingRevisions", receipt.Revision.Revision-1), &meta)
	if err != nil || !r.Exists() || !shippingValidRevision(meta) || meta.Generation != receipt.Revision.Generation || meta.Revision != receipt.Revision.Revision-1 {
		return out, nil, nil, fmt.Errorf("resolve recovery identity: %w", ErrDetectiveSnapshot)
	}
	out.Predecessor = meta
	_, before, err := shippingLoadRevision(ctx, tx, scope.space, scope.project, meta.ShippingPointer)
	if err != nil {
		return out, nil, nil, err
	}
	_, after, err := shippingLoadRevision(ctx, tx, scope.space, scope.project, receipt.Revision.ShippingPointer)
	if err != nil {
		return out, nil, nil, err
	}
	value := state.Criterion.Scope.AffectedInputs["order_id"]
	// The retained native query passed executeHostedQuery's exact bound
	// order_id/manifest equality and shippingSQLArguments' signed64/canonical
	// integer admission before execution. The retained run, criterion and
	// CURRENT selected manifest above prove that identical scalar here.
	// Direct private proof callers remain validated in prepareResolveProof.
	order, _ := strconv.ParseInt(value.Str, 10, 64)
	original := models4datatug.ShippingAction{SpaceID: scope.space, ProjectID: scope.project, SourceID: models4datatug.ShippingSourceID, OperationID: receipt.OperationID, Action: "replay", Expected: &meta.ShippingPointer, OrderID: order}
	if shippingRequest(s, scope.actor, original) != nil || shippingActionRequestDigest(original) != receipt.RequestSHA256 {
		return out, nil, nil, fmt.Errorf("resolve recovery identity: %w", ErrDetectiveSnapshot)
	}
	return out, before, after, nil
}
