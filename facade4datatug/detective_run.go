package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

const detectiveRunLease = 4 * time.Minute
const maxAcceptedCatalogBytes = 512 << 10

type hostedRunNodeSnapshot struct {
	id   string
	data models4datatug.DetectiveQuerySnapshot
}

// A Case cohort is authoritative for a linked Check run. In particular a
// standalone no-input Check cannot be used to claim evidence for a Case whose
// confirmed input is a seven-ID set or range.
func caseBoundCheckInputs(schema []detective.Input, supplied, context map[string]detective.InputValue) (map[string]detective.InputValue, error) {
	accepted := make(map[string]detective.Input, len(schema))
	for _, input := range schema {
		accepted[input.Name] = input
	}
	for name, value := range context {
		if value.Set != nil || value.Range != nil {
			if _, ok := accepted[name]; !ok {
				return nil, ErrDetectiveInvalid
			}
		}
	}
	merged := make(map[string]detective.InputValue, len(supplied)+len(context))
	for name, value := range supplied {
		merged[name] = value
	}
	for name, value := range context {
		if _, ok := accepted[name]; !ok {
			continue
		}
		if specified, exists := merged[name]; exists && !reflect.DeepEqual(specified, value) {
			return nil, ErrDetectiveInvalid
		}
		merged[name] = value
	}
	return merged, nil
}

func caseCohortMatchesInputs(context, inputs map[string]detective.InputValue) error {
	for name, value := range context {
		bound, ok := inputs[name]
		if !ok {
			// A Check or query can use only a relevant subset of Case facts, but
			// sets and ranges describe a cohort and cannot be omitted.
			if value.Set != nil || value.Range != nil {
				return ErrDetectiveInvalid
			}
			continue
		}
		if !reflect.DeepEqual(bound, value) {
			return ErrDetectiveInvalid
		}
	}
	return nil
}

func caseContextDigest(context map[string]detective.InputValue) (string, error) {
	if len(context) == 0 {
		context = map[string]detective.InputValue{}
	}
	encoded, err := json.Marshal(context)
	if err != nil {
		return "", ErrDetectiveInvalid
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func detectiveRunID(actor, operation string) string {
	h := sha256.Sum256([]byte(actor + "\x00" + operation))
	return "run-" + hex.EncodeToString(h[:16])
}

func (s *DetectiveService) runAction(ctx context.Context, actor string, request HostedDetectiveAction) (HostedDetectiveResponse, error) {
	var response HostedDetectiveResponse
	if s.execute == nil {
		return response, ErrDetectiveUnavailable
	}
	if request.Environment == "" || request.CheckID == "" && request.QueryID == "" ||
		request.Type == "run-check" && (!detectiveID(request.CheckID) || request.QueryID != "") ||
		request.Type == "run-query-validators" && (queryDocumentID(request.QueryID) == "" || request.CheckID != "") ||
		request.Execution != nil && (request.Type != "run-query-validators" || len(request.Inputs) != 0) ||
		request.CaseID != "" && !detectiveID(request.CaseID) {
		return response, ErrDetectiveInvalid
	}
	digest, err := models4datatug.DetectiveRequestDigest(request.SpaceID, request.Project, actor, request.Type, request.ActionRequest)
	if err != nil {
		return response, ErrDetectiveInvalid
	}
	if request.sessionNative != nil {
		if err := request.sessionNative.validateAction(actor, request); err != nil {
			return response, err
		}
		digest = request.sessionNative.pin.Dispatch.NativeRequestDigest
	}
	runID := detectiveRunID(actor, request.OperationID)
	var catalog detective.Catalog
	var snapshotResult apicontract.Result
	var snapshotInputs map[string]detective.InputValue
	var snapshotRevision, snapshotFingerprint string
	var generation int64
	var accepted bool
	var caseContext map[string]detective.InputValue
	var acceptedCaseContextDigest string
	var effectiveInputs map[string]detective.InputValue
	var runAccess sharedProjectQueryAccess
	var acceptedQueries map[string]models4datatug.DetectiveAcceptedQuery
	err = s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		accepted = false
		access, err := s.detectiveExecutionAccess(txCtx, tx, actor, request.SpaceID, request.Project)
		if err != nil {
			return err
		}
		allowedEnvironment := false
		for _, environment := range access.Environments {
			if environment == request.Environment {
				allowedEnvironment = true
				break
			}
		}
		if !access.CanRun || !allowedEnvironment {
			return ErrDetectiveUnauthorized
		}
		runAccess = access
		receiptRecord, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(txCtx, receiptRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		acceptRecord, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(txCtx, acceptRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		if acceptRecord.Exists() && request.sessionNative != nil {
			if err := request.sessionNative.matchesAcceptance(acceptance); err != nil {
				return err
			}
		}
		if receiptRecord.Exists() {
			if !receipt.MatchesReplay(request.SpaceID, request.Project, actor, request.OperationID, request.Type, digest) || !acceptRecord.Exists() || acceptance.Version != 1 || acceptance.SpaceID != request.SpaceID || acceptance.ProjectID != request.Project || acceptance.ActorID != actor || acceptance.OperationID != request.OperationID || acceptance.RequestDigest != digest || acceptance.RunID != runID || !acceptance.Completed {
				return ErrDetectiveConflict
			}
			for _, query := range acceptance.AcceptedQueries {
				if err := admittedHostedQuerySource(access, request.Environment, query.JSON); err != nil {
					return err
				}
			}
			if json.Unmarshal(receipt.Response, &response) != nil {
				return ErrDetectiveConflict
			}
			return nil
		}
		at := s.now().UTC()
		if at.IsZero() {
			return ErrDetectiveUnavailable
		}
		if acceptRecord.Exists() {
			if acceptance.Version != 1 || acceptance.SpaceID != request.SpaceID || acceptance.ProjectID != request.Project || acceptance.ActorID != actor || acceptance.OperationID != request.OperationID || acceptance.RequestDigest != digest || acceptance.RunID != runID || acceptance.Completed {
				return ErrDetectiveConflict
			}
			if at.Before(acceptance.LeaseUntil) {
				run, err := readDetectiveRun(txCtx, tx, request.SpaceID, request.Project, runID)
				if err != nil {
					return err
				}
				response.Run = run
				return nil
			}
			return ErrDetectiveInterrupted
		}
		if request.CaseID != "" {
			if !access.CanSave {
				return ErrDetectiveUnauthorized
			}
			var current detective.Case
			if err := readDetectiveTyped(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveCasesCollection, request.CaseID, &current); err != nil {
				return err
			}
			if current.Status == "archived" {
				return ErrDetectiveInvalid
			}
			if request.sessionNative != nil && (current.Status != "active" || current.Version != request.sessionNative.pin.Dispatch.CaseVersion) {
				return ErrDetectiveConflict
			}
			caseContext = current.Context
			acceptedCaseContextDigest, err = caseContextDigest(caseContext)
			if err != nil {
				return err
			}
		}
		if request.sessionNative != nil {
			reader, err := request.sessionNative.repo.ReaderInTransaction(tx)
			if err != nil {
				return err
			}
			if err := request.sessionNative.owner.CheckFenceWithReader(request.sessionNative.fenceContext(txCtx), request.sessionNative.principal, request.sessionNative.fence, reader); err != nil {
				return err
			}
			catalog, acceptedQueries, err = request.sessionNative.catalog(txCtx)
			if err != nil {
				return err
			}
			effectiveInputs = request.Inputs
			if currentDigest, err := caseContextDigest(caseContext); err != nil || request.CaseID != "" && currentDigest != request.sessionNative.pin.Dispatch.CaseContextDigest {
				return ErrDetectiveConflict
			}
		} else {
			reader := detectiveCatalogReader{tx: tx, space: request.SpaceID, project: request.Project}
			if request.Type == "run-check" {
				catalog, err = detective.LoadCatalog(txCtx, request.CheckID, "", reader)
			} else {
				catalog, err = detective.LoadCatalog(txCtx, "", request.QueryID, reader)
			}
			if err != nil {
				return detectorError(err)
			}
			acceptedQueries = make(map[string]models4datatug.DetectiveAcceptedQuery)
			queryIDs := map[string]bool{}
			if request.QueryID != "" {
				queryIDs[request.QueryID] = true
			}
			for _, check := range catalog.Checks {
				for _, step := range check.Steps {
					if step.Kind == "query" {
						queryIDs[step.QueryID] = true
					}
				}
			}
			acceptedBytes := 0
			for queryID := range queryIDs {
				folder, id, splitErr := splitDetectiveQueryID(queryID)
				if splitErr != nil {
					return splitErr
				}
				queryRecord, query := models4datatug.NewSharedProjectQueryRecord(request.SpaceID, request.Project, folder, id)
				if err := tx.Get(txCtx, queryRecord); err != nil || query.Validate() != nil {
					return ErrDetectiveUnavailable
				}
				encoded, encodeErr := json.Marshal(query.Query)
				if encodeErr != nil || len(encoded) > maxHostedQueryBytes {
					return ErrDetectiveCapacity
				}
				if err := admittedHostedQuerySource(runAccess, request.Environment, encoded); err != nil {
					return err
				}
				acceptedBytes += len(encoded)
				if acceptedBytes > maxAcceptedCatalogBytes {
					return ErrDetectiveCapacity
				}
				acceptedQueries[queryID] = models4datatug.DetectiveAcceptedQuery{Revision: query.Revision, JSON: encoded}
			}
		}
		if request.Type == "run-check" {
			effectiveInputs, err = caseBoundCheckInputs(catalog.Checks[request.CheckID].Inputs, request.Inputs, caseContext)
			if err != nil {
				return err
			}
		}
		if request.Execution != nil {
			snapshotResult, snapshotRevision, snapshotFingerprint, snapshotInputs, err = s.readAuthorizedSnapshotInTx(txCtx, tx, actor, request.SpaceID, request.Project, request.QueryID, request.Environment, *request.Execution)
			if err != nil {
				return err
			}
			if err = caseCohortMatchesInputs(caseContext, snapshotInputs); err != nil {
				return err
			}
		} else if request.CaseID != "" && request.Type == "run-query-validators" {
			// A fresh query-validator run does not have a Case input schema. Use an
			// ordinary saved-query receipt to prove the cohort first.
			if err = caseCohortMatchesInputs(caseContext, request.Inputs); err != nil {
				return err
			}
		}
		if request.aiConfirmation != nil {
			if err := request.aiConfirmation.accept(txCtx, tx, at, runID); err != nil {
				return err
			}
		}
		if !acceptRecord.Exists() {
			*acceptance = models4datatug.DetectiveRunAcceptance{Version: 1, SpaceID: request.SpaceID, ProjectID: request.Project, ActorID: actor, OperationID: request.OperationID, RequestDigest: digest, CaseContextDigest: acceptedCaseContextDigest, AcceptedQueries: acceptedQueries, RunID: runID, Generation: 1, LeaseUntil: at.Add(detectiveRunLease)}
			if request.sessionNative != nil {
				fence := request.sessionNative.fence
				pin := request.sessionNative.pin
				acceptance.AcceptedQueries = nil
				acceptance.SessionFence = &fence
				acceptance.SessionPin = &pin
			}
			if encoded, err := json.Marshal(acceptance); err != nil || len(encoded) > 800000 {
				return ErrDetectiveCapacity
			}
			if err := tx.Insert(txCtx, acceptRecord); err != nil {
				return err
			}
			pending := detective.CheckRun{ID: runID, Kind: "check", CheckID: request.CheckID, QueryID: request.QueryID, CaseID: request.CaseID, Environment: request.Environment, ExecutionStatus: "pending", Outcome: "unknown", StartedAt: at, Actor: actor}
			if request.Type == "run-query-validators" {
				pending.Kind = "query-validators"
			}
			if request.Type == "run-check" {
				pending.Definition = catalog.Checks[request.CheckID]
			}
			for id, check := range catalog.Checks {
				if id != request.CheckID {
					pending.Dependencies = append(pending.Dependencies, check)
				}
			}
			for _, validator := range catalog.Validators {
				pending.PublishedValidators = append(pending.PublishedValidators, validator)
			}
			for _, validators := range catalog.QueryValidators {
				pending.QueryValidators = append(pending.QueryValidators, validators)
			}
			sort.Slice(pending.Dependencies, func(i, j int) bool { return pending.Dependencies[i].ID < pending.Dependencies[j].ID })
			sort.Slice(pending.PublishedValidators, func(i, j int) bool { return pending.PublishedValidators[i].ID < pending.PublishedValidators[j].ID })
			sort.Slice(pending.QueryValidators, func(i, j int) bool { return pending.QueryValidators[i].QueryID < pending.QueryValidators[j].QueryID })
			boundInputs := effectiveInputs
			if request.Type == "run-query-validators" {
				boundInputs = request.Inputs
				if request.Execution != nil {
					boundInputs = snapshotInputs
				}
			}
			for name := range boundInputs {
				pending.InputNames = append(pending.InputNames, name)
			}
			sort.Strings(pending.InputNames)
			r, doc := models4datatug.NewDetectiveDocumentRecord(request.SpaceID, request.Project, models4datatug.DetectiveRunsCollection, runID)
			if err := writeDetectiveDocument(txCtx, tx, r, doc, request.SpaceID, request.Project, models4datatug.DetectiveRunsCollection, runID, 1, pending, at); err != nil {
				return err
			}
			if err := writeDetectiveAudit(txCtx, tx, request.SpaceID, request.Project, actor, request.OperationID+"-accepted", detective.AuditEvent{ID: runID + "-accepted", At: at, Actor: actor, Project: request.Project, Action: "run-accepted", CaseID: request.CaseID, CheckID: request.CheckID, QueryID: request.QueryID, RunID: runID, Environment: request.Environment}); err != nil {
				return err
			}
		}
		generation = acceptance.Generation
		accepted = true
		return nil
	})
	if err != nil || !accepted {
		if err != nil && request.sessionNative != nil {
			return response, fmt.Errorf("native acceptance: %w", err)
		}
		return response, err
	}

	receipts := make(map[string]HostedSavedQueryResult)
	var nodeSnapshots []hostedRunNodeSnapshot
	var nodeOrdinal int
	if request.Execution != nil {
		receipts[request.Execution.ExecutionID] = HostedSavedQueryResult{Revision: snapshotRevision, Fingerprint: snapshotFingerprint}
	}
	var receiptsMu sync.Mutex
	var nativeSourceMu sync.Mutex
	var producedBudget sessionProducedBudget
	runner := func(runCtx context.Context, queryID, environment string, params map[string]apicontract.TypedValueOrSet) (apicontract.Result, error) {
		// Serialize this bounded native profile so no later source starts after
		// a prior result exhausts the durable checkpoint budget.
		if request.sessionNative != nil {
			nativeSourceMu.Lock()
			defer nativeSourceMu.Unlock()
		}
		var zero apicontract.Result
		receiptsMu.Lock()
		exhausted := request.sessionNative != nil && producedBudget.exhausted
		receiptsMu.Unlock()
		if exhausted {
			return zero, &detective.QueryFailure{Code: "produced_checkpoint_capacity"}
		}
		if environment != request.Environment {
			return zero, &detective.QueryFailure{Code: "environment_mismatch"}
		}
		acceptedQuery, ok := acceptedQueries[queryID]
		if !ok || acceptedQuery.Revision == "" || len(acceptedQuery.JSON) == 0 {
			return zero, &detective.QueryFailure{Code: "query_unavailable"}
		}
		query, revision := acceptedQuery.JSON, acceptedQuery.Revision
		if admittedHostedQuerySource(runAccess, environment, query) != nil {
			return zero, &detective.QueryFailure{Code: "query_unavailable"}
		}
		if request.sessionNative != nil {
			if err := request.sessionNative.owner.CheckFence(runCtx, request.sessionNative.principal, request.sessionNative.fence); err != nil {
				return zero, &detective.QueryFailure{Code: "session_fenced"}
			}
		}
		result, err := s.execute.ExecuteSavedQuery(runCtx, HostedSavedQueryExecution{ActorID: actor, SpaceID: request.SpaceID, ProjectID: request.Project, QueryID: queryID, Revision: revision, Environment: environment, QueryJSON: query, Inputs: params})
		if err != nil {
			return zero, &detective.QueryFailure{Code: "source_unavailable"}
		}
		if result.Revision != revision || len(result.ResultJSON) > 4<<20 || json.Unmarshal(result.ResultJSON, &zero) != nil || zero.Validate() != nil {
			return apicontract.Result{}, &detective.QueryFailure{Code: "invalid_execution_result"}
		}
		receiptsMu.Lock()
		nodeOrdinal++
		id := runID + "-node-" + strconv.Itoa(nodeOrdinal)
		receiptsMu.Unlock()
		zero.Execution = &apicontract.ExecutionRef{StoreID: models4datatug.FirestoreStoreID, ProjectID: request.Project, ExecutionID: id}
		encoded, encodeErr := detectiveJSON(zero)
		if encodeErr != nil || len(encoded) > maxHostedSnapshotBytes {
			return apicontract.Result{}, &detective.QueryFailure{Code: "result_too_large"}
		}
		fingerprint := sha256.Sum256(encoded)
		persistedInputs := make(map[string]detective.InputValue, len(params))
		for name, input := range params {
			persistedInputs[name] = detective.InputValue{Scalar: input.Scalar, Set: input.Set}
		}
		at := s.now().UTC()
		if at.IsZero() {
			return apicontract.Result{}, &detective.QueryFailure{Code: "receipt_unavailable"}
		}
		receiptsMu.Lock()
		receipts[id] = HostedSavedQueryResult{Revision: revision, Fingerprint: hex.EncodeToString(fingerprint[:])}
		node := hostedRunNodeSnapshot{id: id, data: models4datatug.DetectiveQuerySnapshot{Version: 1, ActorID: actor, SpaceID: request.SpaceID, ProjectID: request.Project, QueryID: queryID, Environment: environment, Revision: revision, Fingerprint: hex.EncodeToString(fingerprint[:]), Result: encoded, Inputs: persistedInputs, CreatedAt: at, ExpiresAt: at.Add(hostedSnapshotTTL)}}
		if request.sessionNative != nil {
			payload, encodeErr := json.Marshal(node.data)
			if encodeErr != nil || !producedBudget.reserve(len(payload)) {
				receiptsMu.Unlock()
				return apicontract.Result{}, &detective.QueryFailure{Code: "produced_checkpoint_capacity"}
			}
		}
		nodeSnapshots = append(nodeSnapshots, node)
		receiptsMu.Unlock()
		return zero, nil
	}
	metadata := func(_ context.Context, ref *apicontract.ExecutionRef) (string, string, error) {
		if ref == nil {
			return "", "", nil
		}
		receiptsMu.Lock()
		item, ok := receipts[ref.ExecutionID]
		receiptsMu.Unlock()
		if !ok {
			return "", "", ErrDetectiveUnavailable
		}
		return item.Revision, item.Fingerprint, nil
	}
	inputs := effectiveInputs
	if request.Type != "run-check" {
		inputs = request.Inputs
	}
	if request.Execution != nil {
		inputs = snapshotInputs
	}
	runRequest := detective.RunRequest{ID: runID, CheckID: request.CheckID, QueryID: request.QueryID, CaseID: request.CaseID, Environment: request.Environment, Actor: actor, Inputs: inputs}
	if request.sessionNative != nil {
		runRequest.InputReference = request.InputReference
		runRequest.ExpectedDefinitionDigest = request.sessionNative.pin.Dispatch.DefinitionDigest
		runRequest.ExpectedCaseContextDigest = request.sessionNative.pin.Dispatch.CaseContextDigest
	}
	var run detective.CheckRun
	if request.Type == "run-check" {
		run, err = detective.EvaluateCheck(ctx, runRequest, catalog, runner, metadata)
	} else if request.Execution != nil {
		run, err = detective.EvaluateQueryValidatorsForResult(ctx, runRequest, catalog, snapshotResult, runner, metadata)
	} else {
		run, err = detective.EvaluateQueryValidators(ctx, runRequest, catalog, runner, metadata)
	}
	if err != nil {
		run = detective.CheckRun{ID: runID, Kind: "check", CheckID: request.CheckID, QueryID: request.QueryID, CaseID: request.CaseID, Environment: request.Environment, ExecutionStatus: "error", Outcome: "unknown", StartedAt: s.now().UTC(), Actor: actor}
		if request.Type == "run-query-validators" {
			run.Kind = "query-validators"
		}
	}
	if request.sessionNative != nil {
		if encoded, encodeErr := json.Marshal(run); encodeErr != nil || len(encoded) > maxSessionProducedRunBytes {
			run = detective.CheckRun{ID: runID, Kind: "check", CheckID: request.CheckID, CaseID: request.CaseID, Environment: request.Environment, Actor: actor, InputReference: request.InputReference, ExecutionStatus: "error", Outcome: "unknown", StartedAt: s.now().UTC(), Steps: []detective.StepResult{{StepID: "checkpoint", Kind: "check", ExecutionStatus: "error", Outcome: "unknown", ErrorCode: "produced_checkpoint_capacity"}}}
		}
		if err := s.persistSessionProduced(ctx, actor, request, digest, generation, run, nodeSnapshots); err != nil {
			return HostedDetectiveResponse{}, fmt.Errorf("native produced checkpoint: %w", err)
		}
	}
	caseLinkStatus, finalError := s.finalizeRun(ctx, actor, request, digest, generation, run, nodeSnapshots)
	if finalError != nil {
		if request.sessionNative != nil {
			return HostedDetectiveResponse{}, fmt.Errorf("native finalization: %w", finalError)
		}
		return HostedDetectiveResponse{}, finalError
	}
	response = HostedDetectiveResponse{ActionResponse: detective.ActionResponse{Run: &run}, Revision: 2, Receipt: request.OperationID, CaseLinkStatus: caseLinkStatus}
	return response, nil
}

func (s *DetectiveService) finalizeRun(ctx context.Context, actor string, request HostedDetectiveAction, digest string, generation int64, run detective.CheckRun, snapshots []hostedRunNodeSnapshot) (string, error) {
	if request.sessionNative != nil {
		if err := validateSessionProducedBudget(run, snapshots); err != nil {
			return "", err
		}
	}
	var caseLinkStatus string
	err := s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		caseLinkStatus = ""
		access, err := s.detectiveExecutionAccess(txCtx, tx, actor, request.SpaceID, request.Project)
		if err != nil {
			return err
		}
		acceptRecord, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(txCtx, acceptRecord); err != nil {
			return err
		}
		if acceptance.Version != 1 || acceptance.ActorID != actor || acceptance.RequestDigest != digest || acceptance.Generation != generation || acceptance.Completed || (request.sessionNative == nil || acceptance.ProducedRun == "") && !s.now().UTC().Before(acceptance.LeaseUntil) {
			return ErrDetectiveConflict
		}
		sessionFenced := false
		if request.sessionNative != nil {
			if err := request.sessionNative.matchesAcceptance(acceptance); err != nil {
				return err
			}
			reader, err := request.sessionNative.repo.ReaderInTransaction(tx)
			if err != nil {
				return err
			}
			if err = request.sessionNative.owner.CheckFenceWithReader(request.sessionNative.fenceContext(txCtx), request.sessionNative.principal, request.sessionNative.fence, reader); err != nil {
				if !errors.Is(err, sessioncontext.ErrReadOnly) && !errors.Is(err, sessioncontext.ErrForbidden) {
					return err
				}
				sessionFenced = true
			}
		}
		if request.sessionNative != nil {
			for _, query := range request.sessionNative.pin.Definition.Queries {
				if err := admittedHostedQuerySource(access, request.Environment, query.DefinitionJSON); err != nil {
					return err
				}
			}
		}
		for _, query := range acceptance.AcceptedQueries {
			if err := admittedHostedQuerySource(access, request.Environment, query.JSON); err != nil {
				return err
			}
		}
		r, doc, err := readDetectiveDocument(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveRunsCollection, run.ID)
		if err != nil {
			return err
		}
		if !r.Exists() || doc.Revision != 1 {
			return ErrDetectiveConflict
		}
		at := s.now().UTC()
		if len(snapshots) > 100 {
			return ErrDetectiveCapacity
		}
		type pendingSnapshot struct {
			record record.Record
			doc    *models4datatug.DetectiveDocument
			value  hostedRunNodeSnapshot
		}
		pendingSnapshots := make([]pendingSnapshot, 0, len(snapshots))
		for _, snapshot := range snapshots {
			snapshotRecord, snapshotDoc, err := readDetectiveDocument(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveQuerySnapshotsCollection, snapshot.id)
			if err != nil {
				if request.sessionNative == nil {
					return ErrDetectiveConflict
				}
				return err
			}
			if snapshotRecord.Exists() {
				if request.sessionNative == nil {
					return ErrDetectiveConflict
				}
				encoded, _ := json.Marshal(snapshot.data)
				if !reflect.DeepEqual(snapshotDoc.Payload, encoded) {
					return ErrDetectiveConflict
				}
				continue
			}
			pendingSnapshots = append(pendingSnapshots, pendingSnapshot{snapshotRecord, snapshotDoc, snapshot})
		}
		var caseRecord record.Record
		var caseDoc *models4datatug.DetectiveDocument
		var old, next detective.Case
		var linkRecord record.Record
		var linkDoc *models4datatug.DetectiveDocument
		if request.CaseID != "" && sessionFenced {
			caseLinkStatus = "link-unavailable"
		} else if request.CaseID != "" && !access.CanSave {
			// A viewer may execute an admitted Check, but linking its evidence
			// changes the Case. Check current save authority at finalization so a
			// role downgrade during execution cannot mutate it either.
			caseLinkStatus = "link-unavailable"
		} else if request.CaseID != "" {
			caseLinkStatus = "linked"
			caseRecord, caseDoc, err = readDetectiveDocument(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveCasesCollection, request.CaseID)
			if err != nil {
				return err
			}
			if !caseRecord.Exists() {
				caseLinkStatus = "case-unavailable"
			} else if json.Unmarshal(caseDoc.Payload, &old) != nil {
				return ErrDetectiveUnavailable
			} else if old.Status == "archived" {
				// A Case may be archived after the source run was accepted. Its
				// lifecycle remains immutable, while the completed evidence and
				// replay receipt must still survive.
				caseLinkStatus = "case-archived"
			} else {
				currentDigest, digestErr := caseContextDigest(old.Context)
				if digestErr != nil || currentDigest != acceptance.CaseContextDigest {
					caseLinkStatus = "case-changed"
				} else if next, _, err = detective.AttachRun(old, run, run.ID, actor, at); err != nil {
					caseLinkStatus = "link-unavailable"
				} else {
					linkRecord, linkDoc, err = readDetectiveDocument(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveCaseRunLinksCollection, detectiveCaseRunLinkID(old.ID, run.ID))
					if err != nil {
						return err
					}
					if linkRecord.Exists() {
						caseLinkStatus = "already-linked"
					}
				}
			}
		}
		for _, pending := range pendingSnapshots {
			if err := writeDetectiveDocumentWithExpiry(txCtx, tx, pending.record, pending.doc, request.SpaceID, request.Project, models4datatug.DetectiveQuerySnapshotsCollection, pending.value.id, 1, pending.value.data, at, pending.value.data.ExpiresAt); err != nil {
				return err
			}
		}
		if err := writeDetectiveDocument(txCtx, tx, r, doc, request.SpaceID, request.Project, models4datatug.DetectiveRunsCollection, run.ID, 2, run, at); err != nil {
			return err
		}
		if caseLinkStatus == "linked" {
			linkID := detectiveCaseRunLinkID(old.ID, run.ID)
			link := detective.CaseRunLink{CaseID: old.ID, RunID: run.ID, At: at, Actor: actor}
			if err := writeDetectiveDocument(txCtx, tx, linkRecord, linkDoc, request.SpaceID, request.Project, models4datatug.DetectiveCaseRunLinksCollection, linkID, 1, link, at); err != nil {
				return err
			}
			if err := writeNewCaseEvents(txCtx, tx, request.SpaceID, request.Project, old, &next); err != nil {
				return err
			}
			trimDetectiveCaseRunProjection(&next)
			if err := writeDetectiveDocument(txCtx, tx, caseRecord, caseDoc, request.SpaceID, request.Project, models4datatug.DetectiveCasesCollection, old.ID, next.Version, next, at); err != nil {
				return err
			}
		}
		audit := detective.AuditForRun(run)
		audit.Project = request.Project
		if err := writeDetectiveAudit(txCtx, tx, request.SpaceID, request.Project, actor, request.OperationID+"-final", audit); err != nil {
			return err
		}
		response := HostedDetectiveResponse{ActionResponse: detective.ActionResponse{Run: &run}, Revision: 2, Receipt: request.OperationID, CaseLinkStatus: caseLinkStatus}
		encoded, err := detectiveJSON(response)
		if err != nil {
			return err
		}
		receiptRecord, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, actor, request.OperationID)
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: request.SpaceID, ProjectID: request.Project, ActorID: actor, OperationID: request.OperationID, Action: request.Type, RequestDigest: digest, Response: encoded, CreatedAt: at}
		if err := tx.Insert(txCtx, receiptRecord); err != nil {
			return err
		}
		acceptance.Completed = true
		return tx.Set(txCtx, acceptRecord)
	})
	return caseLinkStatus, err
}
