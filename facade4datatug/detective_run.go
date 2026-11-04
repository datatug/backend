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
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

const detectiveRunLease = 4 * time.Minute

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
	merged := make(map[string]detective.InputValue, len(supplied))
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

func caseContextDigest(context map[string]detective.InputValue) string {
	if len(context) == 0 {
		context = map[string]detective.InputValue{}
	}
	encoded, _ := json.Marshal(context)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func detectiveRunID(actor, operation string) string {
	h := sha256.Sum256([]byte(actor + "\x00" + operation))
	return "run-" + hex.EncodeToString(h[:16])
}

func (s *DetectiveService) runAction(ctx context.Context, actor string, request HostedDetectiveAction) (HostedDetectiveResponse, error) {
	var response HostedDetectiveResponse
	if s.execute == nil && !s.shippingSQL {
		return response, ErrDetectiveUnavailable
	}
	if request.Environment == "" || request.CheckID == "" && request.QueryID == "" ||
		request.Type == "run-check" && (!detectiveID(request.CheckID) || request.QueryID != "") ||
		request.Type == "run-query-validators" && (queryDocumentID(request.QueryID) == "" || request.CheckID != "") ||
		request.Execution != nil && (request.Type != "run-query-validators" || len(request.Inputs) != 0) ||
		request.CaseID != "" && !detectiveID(request.CaseID) {
		return response, ErrDetectiveInvalid
	}
	digest, _ := models4datatug.DetectiveRequestDigest(request.SpaceID, request.Project, actor, request.Type, request.ActionRequest)
	if request.sessionNative != nil {
		if err := request.sessionNative.validateAction(actor, request); err != nil {
			return response, err
		}
		digest = request.sessionNative.pin.Dispatch.NativeRequestDigest
	}
	if request.Evidence != nil {
		if request.sessionNative != nil || request.Evidence.CaseID != request.CaseID || request.Type != "run-check" {
			return response, ErrDetectiveInvalid
		}
		digest, _ = models4datatug.DetectiveRequestDigest(request.SpaceID, request.Project, actor, request.Type, struct {
			Action   detective.ActionRequest
			Evidence *models4datatug.ShippingEvidenceRequest
		}{request.ActionRequest, request.Evidence})
	}
	contextAuthority, err := s.prepareShippingContext(ctx, actor, request.SpaceID, request.Project, request.Evidence)
	if err != nil {
		return response, err
	}
	var manifest *models4datatug.ShippingAppliedManifest
	var serverStartedAt time.Time
	var caseIncidentRefs []string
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
	var shippingPin *models4datatug.ShippingSourcePin
	err = s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		accepted = false
		shippingPin = nil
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
		if acceptRecord.Exists() && request.Type == "run-check" {
			if err := rejectCheckComparisonQueries(acceptance.AcceptedQueries); err != nil {
				return err
			}
		}
		if receiptRecord.Exists() {
			if !receipt.MatchesReplay(request.SpaceID, request.Project, actor, request.OperationID, request.Type, digest) || !acceptRecord.Exists() || acceptance.Version != 1 || acceptance.SpaceID != request.SpaceID || acceptance.ProjectID != request.Project || acceptance.ActorID != actor || acceptance.OperationID != request.OperationID || acceptance.RequestDigest != digest || acceptance.RunID != runID || !acceptance.Completed {
				return ErrDetectiveConflict
			}
			for _, query := range acceptance.AcceptedQueries {
				if _, err := s.admitExecutionSource(txCtx, tx, request.SpaceID, request.Project, request.Environment, query.JSON, access, query.SourcePin); err != nil {
					return err
				}
			}
			if json.Unmarshal(receipt.Response, &response) != nil {
				return ErrDetectiveConflict
			}
			if acceptance.Manifest != nil {
				if response.Run == nil {
					return ErrDetectiveSnapshot
				}
				ref, e := shippingCheckRunRef(request.Project, *response.Run)
				if e != nil {
					return e
				}
				if _, e = s.readShippingCheckRun(txCtx, tx, actor, request.SpaceID, request.Project, request.Environment, ref); e != nil {
					return e
				}
			}
			return nil
		}
		at := dal.NormalizeTime(s.now().UTC())
		if at.IsZero() {
			return ErrDetectiveUnavailable
		}
		if acceptRecord.Exists() {
			if acceptance.Version != 1 || acceptance.SpaceID != request.SpaceID || acceptance.ProjectID != request.Project || acceptance.ActorID != actor || acceptance.OperationID != request.OperationID || acceptance.RequestDigest != digest || acceptance.RunID != runID || acceptance.Completed {
				return ErrDetectiveConflict
			}
			if at.Before(acceptance.LeaseUntil) {
				run, err := readDetectiveRun(txCtx, tx, request.SpaceID, request.Project, runID)
				if err != nil || run == nil {
					return keepTxAbort(ErrDetectiveUnavailable, err)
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
			canonical, gateErr := workLegacyAuthority(txCtx, tx, request.SpaceID, request.Project, "case", request.CaseID)
			if gateErr != nil {
				return gateErr
			}
			if canonical != nil && !access.CanManageAssignments && !canonical.Participant(actor) {
				return ErrDetectiveUnauthorized
			}
			if current.Status == "archived" {
				return ErrDetectiveInvalid
			}
			if request.sessionNative != nil && (current.Status != "active" || current.Version != request.sessionNative.pin.Dispatch.CaseVersion) {
				return ErrDetectiveConflict
			}
			caseContext = current.Context
			caseIncidentRefs = append([]string(nil), current.IncidentRefs...)
			acceptedCaseContextDigest = caseContextDigest(caseContext)
		}
		if request.sessionNative != nil {
			reader, err := request.sessionNative.repo.ReaderInTransaction(tx)
			if err != nil {
				return err
			}
			if err := request.sessionNative.owner.CheckFenceWithReader(request.sessionNative.fenceContext(txCtx, tx, s.project.db), request.sessionNative.principal, request.sessionNative.fence, reader); err != nil {
				return err
			}
			catalog, acceptedQueries, err = request.sessionNative.catalog(txCtx)
			if err != nil {
				return err
			}
			effectiveInputs = request.Inputs
			if currentDigest := caseContextDigest(caseContext); request.CaseID != "" && currentDigest != request.sessionNative.pin.Dispatch.CaseContextDigest {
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
			for queryID := range queryIDs {
				folder, id, _ := splitDetectiveQueryID(queryID)
				queryRecord, query := models4datatug.NewSharedProjectQueryRecord(request.SpaceID, request.Project, folder, id)
				if err := tx.Get(txCtx, queryRecord); err != nil || query.Validate() != nil {
					return keepTxAbort(ErrDetectiveUnavailable, err)
				}
				encoded, _ := json.Marshal(query.Query)
				if len(encoded) > maxHostedQueryBytes {
					return ErrDetectiveCapacity
				}
				queryPin, err := s.admitExecutionSource(txCtx, tx, request.SpaceID, request.Project, request.Environment, encoded, runAccess, shippingPin)
				if err != nil {
					return err
				}
				if queryPin != nil {
					shippingPin = queryPin
				}
				acceptedQueries[queryID] = models4datatug.DetectiveAcceptedQuery{SourcePin: queryPin, Revision: query.Revision, JSON: encoded}
			}
		}
		if request.sessionNative != nil {
			for id, query := range acceptedQueries {
				pin, e := s.admitExecutionSource(txCtx, tx, request.SpaceID, request.Project, request.Environment, query.JSON, runAccess, shippingPin)
				if e != nil {
					return e
				}
				if pin != nil {
					shippingPin = pin
				}
				query.SourcePin = pin
				acceptedQueries[id] = query
			}
		}
		if request.Type == "run-check" {
			if err := rejectCheckComparisonQueries(acceptedQueries); err != nil {
				return err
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
		if request.Evidence != nil {
			for _, query := range acceptedQueries {
				if query.SourcePin == nil {
					return ErrDetectiveInvalid
				}
			}
			converted := map[string]apicontract.TypedValueOrSet{}
			for name, value := range effectiveInputs {
				if value.Range != nil {
					return ErrDetectiveInvalid
				}
				converted[name] = apicontract.TypedValueOrSet{Scalar: value.Scalar, Set: value.Set}
			}
			manifest, err = s.captureShippingManifest(txCtx, tx, actor, request.SpaceID, request.Project, request.Environment, request.Evidence, contextAuthority, shippingPin, converted)
			if err != nil {
				return err
			}
			if _, _, err = s.shippingPinnedCapacity(txCtx, tx, request.SpaceID, request.Project, 1); err != nil {
				return err
			}
		}
		var root *models4datatug.DetectiveRootAcceptance
		var criterionWrites []criterionFenceWrite
		if request.Type == "run-check" {
			root, criterionWrites, err = s.prepareRootAcceptance(txCtx, tx, actor, request, catalog, acceptedQueries, effectiveInputs, shippingPin, manifest, caseIncidentRefs, at)
			if err != nil {
				return err
			}
		}
		serverStartedAt = at
		persistReferences, err := prepareUnprojectedProjectWrite(txCtx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: request.SpaceID, Project: request.Project}, at)
		if err != nil {
			return err
		}
		if request.aiConfirmation != nil {
			if err := request.aiConfirmation.accept(txCtx, tx, at, runID); err != nil {
				return err
			}
		}
		if !acceptRecord.Exists() {
			*acceptance = models4datatug.DetectiveRunAcceptance{Root: root, Manifest: manifest, Version: 1, SpaceID: request.SpaceID, ProjectID: request.Project, ActorID: actor, OperationID: request.OperationID, RequestDigest: digest, CaseContextDigest: acceptedCaseContextDigest, AcceptedQueries: acceptedQueries, RunID: runID, Generation: 1, LeaseUntil: at.Add(detectiveRunLease)}
			if request.sessionNative != nil {
				fence := request.sessionNative.fence
				pin := request.sessionNative.pin

				acceptance.SessionFence = &fence
				acceptance.SessionPin = &pin
			}
			if err := writeCriterionBatch(txCtx, tx, criterionWrites); err != nil {
				return err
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
		return persistReferences()
	})
	if err != nil || !accepted {
		if err != nil {
			response = HostedDetectiveResponse{}
		}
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
	rctx := &hostedQueryRunnerContext{
		s:               s,
		actor:           actor,
		request:         request,
		runAccess:       runAccess,
		acceptedQueries: acceptedQueries,
		receipts:        receipts,
		receiptsMu:      &receiptsMu,
		nodeSnapshots:   &nodeSnapshots,
		nodeOrdinal:     &nodeOrdinal,
		nativeSourceMu:  &nativeSourceMu,
		producedBudget:  &producedBudget,
		runID:           runID,
		manifest:        manifest,
	}
	runner := rctx.runner
	metadata := rctx.metadata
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
		encoded, _ := json.Marshal(run)
		if len(encoded) > maxSessionProducedRunBytes {
			run = detective.CheckRun{ID: runID, Kind: "check", CheckID: request.CheckID, CaseID: request.CaseID, Environment: request.Environment, Actor: actor, InputReference: request.InputReference, ExecutionStatus: "error", Outcome: "unknown", StartedAt: s.now().UTC(), Steps: []detective.StepResult{{StepID: "checkpoint", Kind: "check", ExecutionStatus: "error", Outcome: "unknown", ErrorCode: "produced_checkpoint_capacity"}}}
		}
		run.StartedAt = serverStartedAt
		if err := s.persistSessionProduced(ctx, actor, request, digest, generation, run, nodeSnapshots); err != nil {
			return HostedDetectiveResponse{}, fmt.Errorf("native produced checkpoint: %w", err)
		}
	}
	run.StartedAt = serverStartedAt
	caseLinkStatus, finalError := s.finalizeRun(ctx, actor, request, digest, generation, run, nodeSnapshots, contextAuthority)
	if finalError != nil {
		if request.sessionNative != nil {
			return HostedDetectiveResponse{}, fmt.Errorf("native finalization: %w", finalError)
		}
		return HostedDetectiveResponse{}, finalError
	}
	response = HostedDetectiveResponse{ActionResponse: detective.ActionResponse{Run: &run}, Revision: 2, Receipt: request.OperationID, CaseLinkStatus: caseLinkStatus}
	return response, nil
}

type hostedQueryRunnerContext struct {
	s               *DetectiveService
	actor           string
	request         HostedDetectiveAction
	runAccess       sharedProjectQueryAccess
	acceptedQueries map[string]models4datatug.DetectiveAcceptedQuery
	receipts        map[string]HostedSavedQueryResult
	receiptsMu      *sync.Mutex
	nodeSnapshots   *[]hostedRunNodeSnapshot
	nodeOrdinal     *int
	nativeSourceMu  *sync.Mutex
	producedBudget  *sessionProducedBudget
	runID           string
	manifest        *models4datatug.ShippingAppliedManifest
}

func (c *hostedQueryRunnerContext) runner(runCtx context.Context, queryID, environment string, params map[string]apicontract.TypedValueOrSet) (apicontract.Result, error) {
	// Serialize this bounded native profile so no later source starts after
	// a prior result exhausts the durable checkpoint budget.
	if c.request.sessionNative != nil || c.manifest != nil {
		c.nativeSourceMu.Lock()
		defer c.nativeSourceMu.Unlock()
	}
	var zero apicontract.Result
	c.receiptsMu.Lock()
	exhausted := (c.request.sessionNative != nil || c.manifest != nil) && c.producedBudget.exhausted
	c.receiptsMu.Unlock()
	if exhausted {
		return zero, &detective.QueryFailure{Code: "produced_checkpoint_capacity"}
	}
	if environment != c.request.Environment {
		return zero, &detective.QueryFailure{Code: "environment_mismatch"}
	}
	acceptedQuery, ok := c.acceptedQueries[queryID]
	if !ok || acceptedQuery.Revision == "" || len(acceptedQuery.JSON) == 0 {
		return zero, &detective.QueryFailure{Code: "query_unavailable"}
	}
	query, revision := acceptedQuery.JSON, acceptedQuery.Revision
	if acceptedQuery.SourcePin == nil && admittedHostedQuerySource(c.runAccess, environment, query) != nil {
		return zero, &detective.QueryFailure{Code: "query_unavailable"}
	}
	if c.request.sessionNative != nil {
		if err := c.request.sessionNative.owner.CheckFence(runCtx, c.request.sessionNative.principal, c.request.sessionNative.fence); err != nil {
			return zero, &detective.QueryFailure{Code: "session_fenced"}
		}
	}
	result, err := c.s.executeHostedQuery(runCtx, HostedSavedQueryExecution{shippingEvidence: c.request.Evidence, shippingManifest: c.manifest, SourcePin: acceptedQuery.SourcePin, ActorID: c.actor, SpaceID: c.request.SpaceID, ProjectID: c.request.Project, QueryID: queryID, Revision: revision, Environment: environment, QueryJSON: query, Inputs: params})
	if err != nil {
		return zero, &detective.QueryFailure{Code: "source_unavailable"}
	}
	if result.Revision != revision || len(result.ResultJSON) > 4<<20 || json.Unmarshal(result.ResultJSON, &zero) != nil || zero.Validate() != nil {
		return apicontract.Result{}, &detective.QueryFailure{Code: "invalid_execution_result"}
	}
	c.receiptsMu.Lock()
	*c.nodeOrdinal++
	id := c.runID + "-node-" + strconv.Itoa(*c.nodeOrdinal)
	c.receiptsMu.Unlock()
	zero.Execution = &apicontract.ExecutionRef{StoreID: models4datatug.FirestoreStoreID, ProjectID: c.request.Project, ExecutionID: id}
	if c.manifest != nil && acceptedQuery.SourcePin != nil {
		if err := attachShippingRowEvidence(&zero, c.request.SpaceID, c.request.Project, environment, *acceptedQuery.SourcePin); err != nil {
			return apicontract.Result{}, &detective.QueryFailure{Code: "invalid_row_evidence"}
		}
	}
	encoded, _ := detectiveJSON(zero)
	if len(encoded) > maxHostedSnapshotBytes {
		return apicontract.Result{}, &detective.QueryFailure{Code: "result_too_large"}
	}
	fingerprint := sha256.Sum256(encoded)
	persistedInputs := make(map[string]detective.InputValue, len(params))
	for name, input := range params {
		persistedInputs[name] = detective.InputValue{Scalar: input.Scalar, Set: input.Set}
	}
	at := dal.NormalizeTime(c.s.now().UTC())
	if at.IsZero() {
		return apicontract.Result{}, &detective.QueryFailure{Code: "receipt_unavailable"}
	}
	c.receiptsMu.Lock()
	c.receipts[id] = HostedSavedQueryResult{Revision: revision, Fingerprint: hex.EncodeToString(fingerprint[:])}
	node := hostedRunNodeSnapshot{id: id, data: models4datatug.DetectiveQuerySnapshot{SourcePin: acceptedQuery.SourcePin, Version: 1, ActorID: c.actor, SpaceID: c.request.SpaceID, ProjectID: c.request.Project, QueryID: queryID, Environment: environment, Revision: revision, Fingerprint: hex.EncodeToString(fingerprint[:]), Result: encoded, Inputs: persistedInputs, CreatedAt: at, ExpiresAt: at.Add(hostedSnapshotTTL)}}
	if c.manifest != nil {
		if acceptedQuery.SourcePin == nil {
			c.receiptsMu.Unlock()
			return apicontract.Result{}, &detective.QueryFailure{Code: "source_pin_missing"}
		}
		node.data.ExpiresAt = time.Time{}
		node.data.Pinned = &models4datatug.ShippingRetainedExecution{SourcePin: *acceptedQuery.SourcePin, OperationID: c.request.OperationID, Manifest: *c.manifest, SavedQuery: acceptedQuery.JSON}
	}
	if c.request.sessionNative != nil || c.manifest != nil {
		payload, _ := json.Marshal(node.data)
		if !c.producedBudget.reserve(len(payload)) {
			c.receiptsMu.Unlock()
			return apicontract.Result{}, &detective.QueryFailure{Code: "produced_checkpoint_capacity"}
		}
	}
	*c.nodeSnapshots = append(*c.nodeSnapshots, node)
	c.receiptsMu.Unlock()
	return zero, nil
}

func (c *hostedQueryRunnerContext) metadata(_ context.Context, ref *apicontract.ExecutionRef) (string, string, error) {
	if ref == nil {
		return "", "", nil
	}
	c.receiptsMu.Lock()
	item, ok := c.receipts[ref.ExecutionID]
	c.receiptsMu.Unlock()
	if !ok {
		return "", "", ErrDetectiveUnavailable
	}
	return item.Revision, item.Fingerprint, nil
}

func (s *DetectiveService) finalizeRun(ctx context.Context, actor string, request HostedDetectiveAction, digest string, generation int64, run detective.CheckRun, snapshots []hostedRunNodeSnapshot, contextAuthorities ...*shippingContextAuthority) (string, error) {
	if request.Evidence != nil {
		current, err := s.prepareShippingContext(ctx, actor, request.SpaceID, request.Project, request.Evidence)
		if err != nil {
			return "", err
		}
		contextAuthorities = []*shippingContextAuthority{current}
	}
	if request.sessionNative != nil {
		if err := validateSessionProducedBudget(run, snapshots); err != nil {
			return "", err
		}
	}
	if request.Evidence != nil {
		ref, err := shippingCheckRunRef(request.Project, run)
		if err != nil {
			return "", err
		}
		definition, _ := json.Marshal(run.Definition)
		for i := range snapshots {
			if snapshots[i].data.Pinned == nil {
				return "", ErrDetectiveSnapshot
			}
			proof := *snapshots[i].data.Pinned
			proof.CheckRun = &ref
			proof.CheckDefinition = definition
			snapshots[i].data.Pinned = &proof
		}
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
		if request.Type == "run-check" {
			if err := rejectCheckComparisonQueries(acceptance.AcceptedQueries); err != nil {
				return err
			}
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
			if err = request.sessionNative.owner.CheckFenceWithReader(request.sessionNative.fenceContext(txCtx, tx, s.project.db), request.sessionNative.principal, request.sessionNative.fence, reader); err != nil {
				if !errors.Is(err, sessioncontext.ErrReadOnly) && !errors.Is(err, sessioncontext.ErrForbidden) {
					return err
				}
				sessionFenced = true
			}
		}
		if request.sessionNative != nil {
			for _, query := range request.sessionNative.pin.Definition.Queries {
				if _, err := s.admitExecutionSource(txCtx, tx, request.SpaceID, request.Project, request.Environment, query.DefinitionJSON, access, acceptance.AcceptedQueries[query.QueryID].SourcePin); err != nil {
					return err
				}
			}
		}
		for _, query := range acceptance.AcceptedQueries {
			if _, err := s.admitExecutionSource(txCtx, tx, request.SpaceID, request.Project, request.Environment, query.JSON, access, query.SourcePin); err != nil {
				return err
			}
		}
		collection := models4datatug.DetectiveQuerySnapshotsCollection
		var counter record.Record
		var capacity *shippingPinnedCounter
		if acceptance.Manifest != nil {
			var authority *shippingContextAuthority
			if len(contextAuthorities) > 0 {
				authority = contextAuthorities[0]
			}
			// Run carries effective input identity through its immutable manifest; the
			// source query nodes retain the exact bound values independently.
			converted := acceptance.Manifest.Inputs
			var pin *models4datatug.ShippingSourcePin
			for _, query := range acceptance.AcceptedQueries {
				if query.SourcePin != nil {
					pin = query.SourcePin
					break
				}
			}
			current, e := s.captureShippingManifest(txCtx, tx, actor, request.SpaceID, request.Project, request.Environment, request.Evidence, authority, pin, converted)
			if e != nil {
				return e
			}
			if !reflect.DeepEqual(current, acceptance.Manifest) {
				return ErrDetectiveConflict
			}
			if len(snapshots) > 0 {
				counter, capacity, err = s.shippingPinnedCapacity(txCtx, tx, request.SpaceID, request.Project, len(snapshots))
				if err != nil {
					return err
				}
			}
			collection = models4datatug.DetectivePinnedQuerySnapshotsCollection
		}
		r, doc, err := readDetectiveDocument(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveRunsCollection, run.ID)
		if err != nil {
			return err
		}
		if !r.Exists() || doc.Revision != 1 {
			return ErrDetectiveConflict
		}
		at := dal.NormalizeTime(s.now().UTC())
		if at.IsZero() {
			return ErrDetectiveInvalid
		}
		persistReferences, err := prepareUnprojectedProjectWrite(txCtx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: request.SpaceID, Project: request.Project}, at)
		if err != nil {
			return err
		}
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
			snapshotRecord, snapshotDoc, err := readDetectiveDocument(txCtx, tx, request.SpaceID, request.Project, collection, snapshot.id)
			if err != nil {
				return keepTxAbort(ErrDetectiveConflict, err)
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
				if currentDigest := caseContextDigest(old.Context); currentDigest != acceptance.CaseContextDigest {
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
		var attachment *shippingIncidentAttachment
		if acceptance.Manifest != nil && len(snapshots) > 0 {
			pending := make([]models4datatug.DetectiveQuerySnapshot, 0, len(snapshots))
			for _, snapshot := range snapshots {
				pending = append(pending, snapshot.data)
			}
			attachment, err = s.stageShippingAttachment(txCtx, tx, actor, request.SpaceID, request.Project, request.Environment, request.OperationID, acceptance.Manifest, pending, at, run)
			if err != nil {
				return err
			}
		}
		for _, pending := range pendingSnapshots {
			if acceptance.Manifest != nil {
				definition, _ := json.Marshal(run.Definition)
				pending.value.data.Pinned.CheckDefinition = definition
				if err := s.writeShippingPinnedSnapshot(txCtx, tx, pending.record, pending.doc, request.SpaceID, request.Project, pending.value.id, pending.value.data, at); err != nil {
					return err
				}
				continue
			}
			if err := writeDetectiveDocumentWithExpiry(txCtx, tx, pending.record, pending.doc, request.SpaceID, request.Project, models4datatug.DetectiveQuerySnapshotsCollection, pending.value.id, 1, pending.value.data, at, pending.value.data.ExpiresAt); err != nil {
				return err
			}
		}
		if err = attachment.write(txCtx, tx); err != nil {
			return err
		}
		if capacity != nil {
			capacity.Count += len(pendingSnapshots)
			if err = tx.Set(txCtx, counter); err != nil {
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
		encoded, _ := detectiveJSON(response)
		receiptRecord, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, actor, request.OperationID)
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: request.SpaceID, ProjectID: request.Project, ActorID: actor, OperationID: request.OperationID, Action: request.Type, RequestDigest: digest, Response: encoded, CreatedAt: at}
		if err := tx.Insert(txCtx, receiptRecord); err != nil {
			return err
		}
		acceptance.Completed = true
		if err := tx.Set(txCtx, acceptRecord); err != nil {
			return err
		}
		return persistReferences()
	})
	return caseLinkStatus, err
}
