package facade4datatug

import (
	"context"
	"reflect"
	"strconv"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/incidents"
)

type resolveOperation struct {
	Version  int
	Digest   string
	State    nativeCriterionState
	Mutation incidents.Mutation
}

func resolveOperationID(actor, operation string) string {
	return "resolve-operation-" + shippingHash([]byte(actor+"\x00"+operation))
}
func resolveProofRefs(proof incidents.ResolutionProof) []incidents.ArtifactRef {
	refs := []incidents.ArtifactRef{{Kind: incidents.RefCheckRun, CheckRun: &proof.Run}}
	refs = append(refs, proof.ObservationRefs...)
	return append(refs, proof.RecoveryRefs...)
}
func resolveExecutionRef(ref apicontract.ExecutionRef) incidents.ArtifactRef {
	return incidents.ArtifactRef{Kind: incidents.RefExecution, Execution: &incidents.ExecutionRef{StoreID: ref.StoreID, ProjectID: ref.ProjectID, ExecutionID: ref.ExecutionID}}
}
func validateResolveOperation(ctx context.Context, scope hostedIncidentScope, request HostedIncidentAction, op resolveOperation) error {
	ref, err := incidents.ParseIncidentRef(request.IncidentRef)
	m := op.Mutation
	if err != nil || op.Version != 1 || m.Validate() != nil || m.MutationID != "resolve-"+detectiveRunID(scope.actor, request.OperationID) || m.Incident != ref || m.ExpectedSeq == nil || request.ExpectedSeq == nil || *m.ExpectedSeq != *request.ExpectedSeq || m.Event.Type != incidents.EventIncidentResolved || m.Event.Actor != (incidents.Actor{Kind: incidents.ActorHuman, ID: scope.actor, Via: incidents.ActorViaWeb}) || m.Event.Assertion != (incidents.Assertion{Kind: incidents.AssertionClaim}) || op.State.Association.IncidentRef != request.IncidentRef || op.State.Manifest.ActorID != scope.actor || validateCriterionState(ctx, scope, op.State) != nil {
		return ErrDetectiveUnavailable
	}
	var payload incidents.ResolvedPayload
	if strictAssetDecode(m.Event.Payload, &payload) != nil || payload.HumanNote != request.HumanNote || payload.Proof.CriterionVersion != request.CriterionVersion || payload.Proof.Run != *request.Run || incidents.ValidateResolutionProof(op.State.Criterion, payload.Proof, m.Event.At) != nil || len(payload.Proof.RecoveryRefs) != 1 || !reflect.DeepEqual(payload.Proof.RecoveryRefs[0], incidents.ArtifactRef{Kind: incidents.RefSourceOperation, SourceOperation: request.Recovery}) || !reflect.DeepEqual(m.Event.Refs, resolveProofRefs(payload.Proof)) {
		return ErrDetectiveUnavailable
	}
	return nil
}
func (s *DetectiveService) authorizeResolveReplay(ctx context.Context, tx dal.ReadTransaction, scope hostedIncidentScope, request HostedIncidentAction, op resolveOperation) error {
	if err := validateResolveOperation(ctx, scope, request, op); err != nil {
		return err
	}
	// Historical success reauthorization never re-runs recovery or compares an old
	// pointer/Session bookkeeping version to today's mutable source/context.
	if _, _, err := s.readShippingSourceOperation(ctx, tx, scope.actor, scope.space, scope.project, scope.environment, *request.Recovery); err != nil {
		return err
	}
	run, _, _, err := s.resolveRetainedRun(ctx, tx, scope, op.State, *request.Run)
	if err != nil {
		return err
	}
	var payload incidents.ResolvedPayload
	if strictAssetDecode(op.Mutation.Event.Payload, &payload) != nil || !payload.Proof.EvaluatedAt.Equal(run.Run.StartedAt) {
		return ErrDetectiveUnavailable
	}
	// The retained opener already admitted the exact bounded execution list.
	available := map[string]bool{}
	for _, node := range run.Results {
		available[node.Result.Execution.ExecutionID] = true
	}
	seen := map[string]bool{}
	for _, ref := range payload.Proof.ObservationRefs {
		if ref.Kind != incidents.RefExecution || ref.Execution == nil || ref.Execution.StoreID != "firestore" || ref.Execution.ProjectID != scope.project || !available[ref.Execution.ExecutionID] || seen[ref.Execution.ExecutionID] {
			return ErrDetectiveUnavailable
		}
		seen[ref.Execution.ExecutionID] = true
	}
	return s.authorizeIncidentRefs(ctx, tx, scope.actor, scope.space, scope.project, scope.environment, op.Mutation.Event.Refs)
}
func prepareResolveProof(ctx context.Context, capture resolveCapture, before, after []byte, request HostedIncidentAction) (incidents.ResolutionProof, error) {
	var proof incidents.ResolutionProof
	value := capture.State.Criterion.Scope.AffectedInputs["order_id"]
	order, err := strconv.ParseInt(value.Str, 10, 64)
	if err != nil || value.Type != apicontract.ValueTypeInteger {
		return proof, ErrDetectiveInvalid
	}
	prior, err := readResolveRecovery(ctx, before, capture.Predecessor, order, false)
	if err != nil {
		return proof, err
	}
	current, err := readResolveRecovery(ctx, after, capture.Recovery.Receipt.Revision, order, true)
	if err != nil {
		return proof, err
	}
	return resolveProofFromRecovery(ctx, capture, prior, current, request, order)
}

// resolveProofFromRecovery compares the independently read immutable recovery
// facts with retained observations. Source reads and admission stay with its
// caller; cancellation is checked after proof construction, before publication.
func resolveProofFromRecovery(ctx context.Context, capture resolveCapture, prior, current resolveRecoveryRow, request HostedIncidentAction, order int64) (incidents.ResolutionProof, error) {
	var proof incidents.ResolutionProof
	if prior.Request != current.Request || prior.Message != current.Message || prior.Configuration != current.Configuration || prior.Attempt == current.Attempt || current.AttemptNumber != prior.AttemptNumber+1 || current.Attempts != prior.Attempts+1 || prior.State == "accepted" {
		return proof, ErrDetectiveSnapshot
	}
	observations := []incidents.ArtifactRef{}
	for _, node := range capture.Run.Results {
		query, err := resolveObservationProfile(node.SavedQuery)
		if err != nil {
			continue
		}
		want := resolveExpectedCells(order, current)
		result := node.Result
		if !reflect.DeepEqual(node.Inputs, criterionInputs(capture.State.Manifest.Inputs)) || len(result.Limitations) != 0 || result.Execution == nil || len(result.Recordset.Rows) != 1 || len(result.Recordset.Columns) != len(want) || !reflect.DeepEqual(result.Recordset.Rows[0], want) {
			return proof, ErrDetectiveSnapshot
		}
		for index, column := range result.Recordset.Columns {
			declared := query.Recordsets[0].Columns[index]
			if column.Name != declared.Name || column.Type != string(declared.Type) {
				return proof, ErrDetectiveSnapshot
			}
		}
		observations = append(observations, resolveExecutionRef(*result.Execution))
	}
	if len(observations) == 0 {
		return proof, ErrDetectiveUnavailable
	}
	proof = incidents.ResolutionProof{DefinitionDigest: capture.State.Criterion.DefinitionDigest, CriterionVersion: request.CriterionVersion, Scope: capture.State.Criterion.Scope, Run: *request.Run, EvaluatedAt: capture.Run.Run.StartedAt, Outcome: capture.Run.Run.Outcome, ObservationRefs: observations, RecoveryRefs: []incidents.ArtifactRef{{Kind: incidents.RefSourceOperation, SourceOperation: request.Recovery}}}
	if err := ctx.Err(); err != nil {
		return incidents.ResolutionProof{}, err
	}
	return proof, nil
}
func (s *DetectiveService) resolveIncident(ctx context.Context, actor string, request HostedIncidentAction) (HostedIncidentResponse, error) {
	var zero HostedIncidentResponse
	digest, err := resolveRequestDigest(request)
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
	opID := resolveOperationID(actor, request.OperationID)
	var captured resolveCapture
	var capturedIncident incidents.Incident
	var capturedWork *models4datatug.WorkItem
	var before, after []byte
	var replayExpected bool
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if e := store.authorize(ctx, tx, scope, true); e != nil {
			return e
		}
		currentWork, e := authorizeLegacyWorkMutation(ctx, tx, s.project, actor, scope.space, scope.project, "incident", ref.IncidentID, true)
		if e != nil {
			return e
		}
		current, e := store.readProjection(ctx, tx, scope, ref)
		if e != nil {
			return e
		}
		r, doc, e := readDetectiveDocument(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentIntentsCollection, opID)
		if e != nil {
			return e
		}
		if r.Exists() {
			var op resolveOperation
			if strictAssetDecode(doc.Payload, &op) != nil || op.Digest != digest {
				return ErrDetectiveConflict
			}
			if e = s.authorizeResolveReplay(ctx, tx, scope, request, op); e != nil {
				return e
			}
			replayExpected = true
			return nil
		}
		// Approval binds the exact Work criteria the client displayed. Capture
		// and final transaction checks alone cannot protect a stale form.
		if currentWork != nil && currentWork.Version != request.ExpectedWorkVersion || currentWork == nil && request.ExpectedWorkVersion != 0 {
			return ErrDetectiveConflict
		}
		if current.LastSeq != *request.ExpectedSeq || current.Resolution != nil || current.ResolutionCriterion == nil {
			return incidents.ErrSequenceConflict
		}
		capturedIncident, capturedWork = current, currentWork
		captured, before, after, e = s.captureResolve(ctx, tx, scope, request)
		if e != nil {
			return e
		}
		if !reflect.DeepEqual(*current.ResolutionCriterion, captured.State.Criterion) {
			return ErrDetectiveConflict
		}
		return nil
	})
	if err != nil {
		return zero, err
	}
	var proof incidents.ResolutionProof
	if !replayExpected {
		work, cancel := context.WithTimeout(ctx, shippingSQLDeadline)
		proof, err = prepareResolveProof(work, captured, before, after, request)
		cancel()
		if err != nil {
			return zero, err
		}
		// Epoch and run start are server-captured; assigning a current epoch to
		// an old run does not bypass the reopen visibility fence.
		proof.ResolutionEpoch = capturedIncident.ResolutionEpoch
		if incidents.ValidateIncidentResolutionProof(capturedIncident, proof, s.now().UTC()) != nil {
			return zero, ErrDetectiveConflict
		}
	}
	var appended incidents.AppendResult
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if e := store.authorize(ctx, tx, scope, true); e != nil {
			return e
		}
		currentWork, e := authorizeLegacyWorkMutation(ctx, tx, s.project, actor, scope.space, scope.project, "incident", ref.IncidentID, true)
		if e != nil {
			return e
		}
		current, e := store.readProjection(ctx, tx, scope, ref)
		if e != nil {
			return e
		}
		r, doc, e := readDetectiveDocument(ctx, tx, scope.space, scope.project, models4datatug.DetectiveIncidentIntentsCollection, opID)
		if e != nil {
			return e
		}
		if r.Exists() {
			var op resolveOperation
			if strictAssetDecode(doc.Payload, &op) != nil || op.Digest != digest {
				return ErrDetectiveConflict
			}
			if e = s.authorizeResolveReplay(ctx, tx, scope, request, op); e != nil {
				return e
			}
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
		if (capturedWork == nil) != (currentWork == nil) || capturedWork != nil && currentWork.Version != capturedWork.Version {
			return ErrDetectiveConflict
		}
		if current.ResolutionEpoch != capturedIncident.ResolutionEpoch || !reflect.DeepEqual(current.ReopenedAt, capturedIncident.ReopenedAt) || incidents.ValidateIncidentResolutionProof(current, proof, s.now().UTC()) != nil {
			return ErrDetectiveConflict
		}
		if replayExpected || current.LastSeq != *request.ExpectedSeq || current.Resolution != nil {
			return incidents.ErrSequenceConflict
		}
		final, _, _, e := s.captureResolve(ctx, tx, scope, request)
		if e != nil {
			return e
		}
		if !reflect.DeepEqual(captured, final) || current.ResolutionCriterion == nil || !reflect.DeepEqual(*current.ResolutionCriterion, final.State.Criterion) {
			return ErrDetectiveConflict
		}
		at := dal.NormalizeTime(s.now().UTC())
		operation, stage, e := s.prepareFreshResolveOperation(ctx, tx, store, scope, ref, request, digest, final.State, proof, at)
		if e != nil {
			return e
		}
		write, e := prepareCriterionWrite(ctx, tx, scope, opID, operation, at)
		if e != nil {
			return e
		}
		var workWrites *workUnit
		if currentWork != nil {
			workWrites, e = prepareWorkResolve(ctx, tx, scope, *currentWork, request, at)
			if e != nil {
				return e
			}
		}
		// All current authorization/stream/proof/receipt/capacity reads and Core Fold
		// finish before the first write. Both owners commit in this one native tx.
		if e = writeCriterionBatch(ctx, tx, []criterionFenceWrite{write}); e != nil {
			return e
		}
		if e = stage.write(ctx, tx); e != nil {
			return e
		}
		if workWrites != nil {
			if e = workWrites.flush(ctx); e != nil {
				return e
			}
		}
		appended = stage.result
		return ctx.Err()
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

// Fresh proof, current reference authority, Core Fold and immutable operation
// linkage all finish before the caller's first private/Incident write.
func (s *DetectiveService) prepareFreshResolveOperation(ctx context.Context, tx dal.ReadTransaction, store *HostedIncidentStore, scope hostedIncidentScope, ref incidents.IncidentRef, request HostedIncidentAction, digest string, state nativeCriterionState, proof incidents.ResolutionProof, at time.Time) (resolveOperation, *hostedIncidentAppendStage, error) {
	if e := incidents.ValidateResolutionProof(state.Criterion, proof, at); e != nil {
		return resolveOperation{}, nil, ErrDetectiveConflict
	}
	mutation := incidents.Mutation{MutationID: "resolve-" + detectiveRunID(scope.actor, request.OperationID), Incident: ref, ExpectedSeq: request.ExpectedSeq, Event: incidents.EventDraft{At: at, Actor: incidents.Actor{Kind: incidents.ActorHuman, ID: scope.actor, Via: incidents.ActorViaWeb}, Type: incidents.EventIncidentResolved, Assertion: incidents.Assertion{Kind: incidents.AssertionClaim}, Refs: resolveProofRefs(proof)}}
	if e := s.authorizeIncidentRefs(ctx, tx, scope.actor, scope.space, scope.project, scope.environment, mutation.Event.Refs); e != nil {
		return resolveOperation{}, nil, e
	}
	stage, e := store.stageAppendPayload(ctx, tx, scope, &mutation, incidents.ResolvedPayload{LifecycleVersion: 1, HumanNote: request.HumanNote, Proof: proof})
	if e != nil {
		return resolveOperation{}, nil, e
	}
	operation := resolveOperation{Version: 1, Digest: digest, State: state, Mutation: mutation}
	// Mandatory fresh-operation validation returns directly; historical replay
	// uses this same validator independently with current rights.
	return operation, stage, validateResolveOperation(ctx, scope, request, operation)
}
