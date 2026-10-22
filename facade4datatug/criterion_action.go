package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/investigation"
	"reflect"
)

type criterionOperation struct {
	Version  int
	Digest   string
	State    nativeCriterionState
	Mutation incidents.Mutation
}

func criterionOperationID(actor, operation string) string {
	return "criterion-operation-" + shippingHash([]byte(actor+"\x00"+operation))
}

// A valid retained selection and a valid mutation must prove the SAME original
// operation before either grants historical-open authority. This compares only
// immutable facts; it never recaptures current Session bookkeeping or source
// pointers, so legitimate lost-response retries retain their original intent.
func validateCriterionOperation(ctx context.Context, scope hostedIncidentScope, request HostedIncidentAction, op criterionOperation) error {
	ref, err := incidents.ParseIncidentRef(request.IncidentRef)
	m := op.Mutation
	if err != nil || m.Validate() != nil || m.MutationID != "criterion-"+detectiveRunID(scope.actor, request.OperationID) || m.Incident != ref || m.ExpectedSeq == nil || request.ExpectedSeq == nil || *m.ExpectedSeq != *request.ExpectedSeq || m.Event.Type != incidents.EventIncidentCriterionSet || m.Event.Actor != (incidents.Actor{Kind: incidents.ActorHuman, ID: scope.actor, Via: incidents.ActorViaWeb}) || m.Event.Assertion != (incidents.Assertion{Kind: incidents.AssertionClaim}) || len(m.Event.Refs) != 0 || !op.State.Active || op.State.Accepted || op.State.Association != (models4datatug.IncidentNativeAssociation{SpaceID: scope.space, ProjectID: scope.project, IncidentRef: request.IncidentRef}) || op.State.Manifest.ActorID != scope.actor {
		return ErrDetectiveUnavailable
	}
	if err = validateCriterionState(ctx, scope, op.State); err != nil {
		return err
	}
	var payload incidents.ResolutionCriterion
	if strictAssetDecode(m.Event.Payload, &payload) != nil || !reflect.DeepEqual(payload, op.State.Criterion) {
		return ErrDetectiveUnavailable
	}
	switch request.Type {
	case "criterion-draft":
		if request.Criterion == nil || request.Evidence == nil || payload.Finalized || payload.FinalizedAt != nil || payload.Version != request.Criterion.Version || payload.CheckID != request.Criterion.CheckID || payload.MaxAgeSeconds != request.Criterion.MaxAgeSeconds || !reflect.DeepEqual(op.State.Evidence, *request.Evidence) {
			return ErrDetectiveUnavailable
		}
	case "criterion-finalize":
		if !payload.Finalized || payload.FinalizedAt == nil || !payload.FinalizedAt.Equal(m.Event.At) || payload.Version != request.CriterionVersion+1 {
			return ErrDetectiveUnavailable
		}
	default:
		return ErrDetectiveUnavailable
	}
	return nil
}

func (s *DetectiveService) criterionAction(ctx context.Context, actor string, request HostedIncidentAction) (HostedIncidentResponse, error) {
	var zero HostedIncidentResponse
	digest, err := criterionRequestDigest(request)
	if err != nil {
		return zero, err
	}
	store, ok := s.incidentStore.(*HostedIncidentStore)
	if !ok || store.project != s.project {
		return zero, ErrDetectiveUnavailable
	}
	scope := hostedIncidentScope{actor, request.SpaceID, request.Project, request.Environment}
	ref, err := incidents.ParseIncidentRef(request.IncidentRef)
	if err != nil || ref.StoreID != store.scopedStoreID(scope) {
		return zero, ErrDetectiveUnauthorized
	}
	opID := criterionOperationID(actor, request.OperationID)
	var evidence *models4datatug.ShippingEvidenceRequest
	var preparedState nativeCriterionState
	var replayExpected bool
	// Native preparation is read-only. No draft reservation/receipt precedes the
	// atomic mutation, and successful receipt replay never recaptures old versions.
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if e := store.authorize(ctx, tx, scope, true); e != nil {
			return e
		}
		if _, e := store.readProjection(ctx, tx, scope, ref); e != nil {
			return e
		}
		r, doc, e := readDetectiveDocument(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentIntentsCollection, opID)
		if e != nil {
			return e
		}
		if r.Exists() {
			var op criterionOperation
			if strictAssetDecode(doc.Payload, &op) != nil || op.Version != 1 || op.Digest != digest {
				return ErrDetectiveConflict
			}
			if e = validateCriterionOperation(ctx, scope, request, op); e != nil {
				return e
			}
			replayExpected = true
			return nil
		}
		if request.Type == "criterion-draft" {
			evidence = request.Evidence
			return nil
		}
		state, found, e := readCriterionState(ctx, tx, scope, criterionStateID(request.IncidentRef))
		if e != nil {
			return e
		}
		if !found {
			return ErrDetectiveConflict
		}
		preparedState = state
		evidence = &preparedState.Evidence
		return nil
	})
	if err != nil {
		return zero, err
	}
	var authority *shippingContextAuthority
	if !replayExpected {
		authority, err = s.prepareShippingContext(ctx, actor, scope.space, scope.project, evidence)
		if err != nil {
			return zero, err
		}
	}
	var appended incidents.AppendResult
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if e := store.authorize(ctx, tx, scope, true); e != nil {
			return e
		}
		current, e := store.readProjection(ctx, tx, scope, ref)
		if e != nil {
			return e
		}
		access, e := s.assetAccess(ctx, tx, actor, scope.space, scope.project, scope.environment, true)
		if e != nil {
			return e
		}
		pin, e := s.shippingSourceInTx(ctx, tx, scope.space, scope.project, scope.environment, access, nil)
		if e != nil {
			return e
		}
		opRecord, opDoc, e := readDetectiveDocument(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentIntentsCollection, opID)
		if e != nil {
			return e
		}
		if opRecord.Exists() {
			var op criterionOperation
			if strictAssetDecode(opDoc.Payload, &op) != nil || op.Version != 1 || op.Digest != digest || op.Mutation.Incident != ref || op.Mutation.Event.Actor.ID != actor || op.State.Association != (models4datatug.IncidentNativeAssociation{SpaceID: scope.space, ProjectID: scope.project, IncidentRef: request.IncidentRef}) {
				return ErrDetectiveConflict
			}
			if e = validateCriterionOperation(ctx, scope, request, op); e != nil {
				return e
			}

			// Historical-success predicate: current rights/source publication + original
			// native selected evidence, without equality to the old mutable pointer or
			// expected Session bookkeeping version. No definition is substituted.
			if e = s.authorizeShippingManifestOpen(ctx, tx, scope.space, scope.project, scope.environment, op.State.Manifest); e != nil {
				return e
			}
			// validateCriterionOperation already binds the immutable manifest actor.
			stage, e := store.stageAppend(ctx, tx, scope, op.Mutation)
			if e != nil {
				return e
			}
			if !stage.result.Replayed {
				return ErrDetectiveUnavailable
			}
			appended = stage.result
			return nil
		}
		if replayExpected || current.LastSeq != *request.ExpectedSeq {
			return incidents.ErrSequenceConflict
		}
		if current.ResolutionCriterion != nil && current.ResolutionCriterion.Finalized {
			return ErrDetectiveConflict
		}
		at := s.now().UTC()
		if at.IsZero() {
			return ErrDetectiveUnavailable
		}
		index, e := readCriterionIndex(ctx, tx, scope)
		if e != nil {
			return e
		}
		previous, hasPrevious, e := readCriterionState(ctx, tx, scope, criterionStateID(request.IncidentRef))
		if e != nil {
			return e
		}
		var state nativeCriterionState
		if request.Type == "criterion-draft" {
			expected := uint64(1)
			if current.ResolutionCriterion != nil {
				expected = current.ResolutionCriterion.Version + 1
			}
			if request.Criterion.Version != expected {
				return ErrDetectiveConflict
			}
			inputs, e := criterionSelectedInputs(authority, request.Evidence)
			if e != nil {
				return e
			}
			manifest, e := s.captureShippingManifest(ctx, tx, actor, scope.space, scope.project, scope.environment, request.Evidence, authority, pin, inputs)
			if e != nil {
				return e
			}
			definition, closure, e := s.admitCriterionDefinition(ctx, tx, scope, request.Criterion.CheckID, pin)
			if e != nil {
				return e
			}
			affected := map[string]investigation.TypedValue{}
			for name, value := range manifest.Inputs {
				// Selection and capture admitted this exact scalar revision.
				affected[name] = *value.Scalar
			}
			criterion := incidents.ResolutionCriterion{Version: request.Criterion.Version, Enforcement: "required", CheckID: definition.Check.ID, CheckVersion: uint64(definition.Check.Version), DefinitionDigest: closure, MaxAgeSeconds: request.Criterion.MaxAgeSeconds, Scope: incidents.ResolutionScope{Project: incidents.ProjectRef{StoreID: "firestore", ProjectID: scope.project, Environment: scope.environment}, SourceID: pin.SourceID, Generation: pin.Revision.Generation, AffectedInputs: affected, SessionRef: manifest.Session.ID, BagID: manifest.Bag.ID, AppliedManifestRef: manifest.Ref}} // #nosec G115 -- admitCriterionDefinition returned the canonical Check with Version > 0; no mutation intervenes.
			// The owning Core Fold validates this criterion before any write.
			state = nativeCriterionState{Version: 1, Active: true, Association: models4datatug.IncidentNativeAssociation{SpaceID: scope.space, ProjectID: scope.project, IncidentRef: request.IncidentRef}, Criterion: criterion, Definition: definition, Evidence: *request.Evidence, Manifest: *manifest, Source: *pin}
		} else {
			if !hasPrevious || !reflect.DeepEqual(previous, preparedState) || current.ResolutionCriterion == nil || !reflect.DeepEqual(*current.ResolutionCriterion, previous.Criterion) || previous.Criterion.Version != request.CriterionVersion || !previous.Active {
				return ErrDetectiveConflict
			}
			state = previous
			inputs, e := criterionSelectedInputs(authority, &state.Evidence)
			if e != nil {
				return e
			}
			manifest, e := s.captureShippingManifest(ctx, tx, actor, scope.space, scope.project, scope.environment, &state.Evidence, authority, pin, inputs)
			if e != nil {
				return e
			}
			definition, closure, e := s.admitCriterionDefinition(ctx, tx, scope, state.Criterion.CheckID, pin)
			if e != nil {
				return e
			}
			if pin.SourceID != state.Source.SourceID || pin.Revision.Generation != state.Source.Revision.Generation || manifest.Ref != state.Manifest.Ref || !reflect.DeepEqual(inputs, state.Manifest.Inputs) || closure != state.Criterion.DefinitionDigest || !reflect.DeepEqual(definition, state.Definition) {
				return ErrDetectiveConflict
			}
			accepted, e := s.criterionHasAcceptedRoot(ctx, tx, scope, state)
			if e != nil {
				return e
			}
			if accepted || state.Accepted {
				return ErrDetectiveConflict
			}
			state.Source = *pin
			state.Manifest = *manifest
			state.Criterion.Version = request.CriterionVersion + 1
			state.Criterion.Finalized = true
			state.Criterion.FinalizedAt = &at
		}
		fenceID := criterionFenceID(state)
		mutation := incidents.Mutation{MutationID: "criterion-" + detectiveRunID(actor, request.OperationID), Incident: ref, ExpectedSeq: request.ExpectedSeq, Event: incidents.EventDraft{At: at, Actor: incidents.Actor{Kind: incidents.ActorHuman, ID: actor, Via: incidents.ActorViaWeb}, Type: incidents.EventIncidentCriterionSet, Assertion: incidents.Assertion{Kind: incidents.AssertionClaim}}}
		stage, e := store.stageAppendPayload(ctx, tx, scope, &mutation, state.Criterion)
		if e != nil {
			return e
		}
		writes := []criterionFenceWrite{}
		if hasPrevious && criterionFenceID(previous) != fenceID {
			previous.Active = false
			w, e := prepareCriterionWrite(ctx, tx, scope, criterionFenceID(previous), previous, at)
			if e != nil {
				return e
			}
			writes = append(writes, w)
		}
		exists := false
		for _, id := range index.Fences {
			exists = exists || id == fenceID
		}
		if !exists {
			if len(index.Fences) >= criterionLimit {
				return ErrDetectiveCapacity
			}
			index.Fences = append(index.Fences, fenceID)
		}
		index.Sequence++
		for _, item := range []struct {
			id    string
			value any
		}{{fenceID, state}, {criterionStateID(request.IncidentRef), state}, {criterionIndexID, index}, {opID, criterionOperation{Version: 1, Digest: digest, State: state, Mutation: mutation}}} {
			w, e := prepareCriterionWrite(ctx, tx, scope, item.id, item.value, at)
			if e != nil {
				return e
			}
			writes = append(writes, w)
		}
		// All reads, history/rights/currentness checks, capacity encoding and Fold
		// complete before the first write in this single owning transaction.
		if e = writeCriterionBatch(ctx, tx, writes); e != nil {
			return e
		}
		if e = stage.write(ctx, tx); e != nil {
			return e
		}
		appended = stage.result
		return nil
	})
	if err != nil {
		return zero, err
	}
	view, err := s.currentHostedIncidentView(ctx, actor, scope.space, scope.project, scope.environment, appended.Projection, appended.Event.ID)
	if err != nil {
		return zero, err
	}
	return HostedIncidentResponse{Event: &appended.Event, Incident: view, Replayed: appended.Replayed, Receipt: request.OperationID}, nil
}
func criterionSelectedInputs(authority *shippingContextAuthority, evidence *models4datatug.ShippingEvidenceRequest) (map[string]apicontract.TypedValueOrSet, error) {
	if authority == nil || evidence == nil || len(evidence.Context.Bindings) != 1 {
		return nil, ErrDetectiveInvalid
	}
	binding := evidence.Context.Bindings[0]
	if binding.InputName != "order_id" || !detectiveID(binding.EntryID) || !detectiveID(binding.RevisionID) || !detectiveID(evidence.Context.SessionID) || !detectiveID(evidence.Context.ExpectedContextSetID) {
		return nil, ErrDetectiveInvalid
	}
	for _, r := range authority.snapshot.Revisions {
		if r.ID == binding.RevisionID && r.EntryID == binding.EntryID && r.Value.Scalar != nil {
			return map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(*r.Value.Scalar)}, nil
		}
	}
	return nil, ErrDetectiveInvalid
}
