package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"time"

	"github.com/dal-go/record"

	"github.com/dal-go/dalgo/dal"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

const hostedSnapshotTTL = 30 * time.Minute
const maxHostedSnapshotBytes = 150 << 10

type HostedQueryRunRequest struct {
	Comparison  *datatug.QueryComparison                `json:"comparison,omitempty"`
	Evidence    *models4datatug.ShippingEvidenceRequest `json:"evidence,omitempty"`
	Storage     string                                  `json:"storage"`
	SpaceID     string                                  `json:"spaceID"`
	Project     string                                  `json:"project"`
	OperationID string                                  `json:"operationId"`
	QueryID     string                                  `json:"queryId"`
	Environment string                                  `json:"environment"`
	Inputs      map[string]apicontract.TypedValueOrSet  `json:"inputs,omitempty"`
}

type HostedQueryRunResponse struct {
	Comparison          *models4datatug.ShippingComparisonAdmission `json:"comparison,omitempty"`
	SourcePin           *models4datatug.ShippingSourcePin           `json:"sourcePin,omitempty"`
	AttachedIncidentRef string                                      `json:"attachedIncidentRef,omitempty"`
	AppliedManifestRef  string                                      `json:"appliedManifestRef,omitempty"`
	Result              apicontract.Result                          `json:"result"`
	QueryRevision       string                                      `json:"queryRevision"`
	ResultFingerprint   string                                      `json:"resultFingerprint"`
	Receipt             string                                      `json:"receipt"`
}

func hostedQueryExecutionID(actor, operation string) string {
	h := sha256.Sum256([]byte("hosted-query/1\x00" + actor + "\x00" + operation))
	return "query-" + hex.EncodeToString(h[:16])
}

func (s *DetectiveService) RunSavedQuery(ctx context.Context, actor string, request HostedQueryRunRequest) (HostedQueryRunResponse, error) {
	var response HostedQueryRunResponse
	if s == nil || s.execute == nil && !s.shippingSQL {
		return response, ErrDetectiveUnavailable
	}
	if request.Storage != models4datatug.FirestoreStoreID || detectiveScope(actor, request.SpaceID, request.Project) != nil || !detectiveID(request.OperationID) || queryDocumentID(request.QueryID) == "" || request.Environment == "" {
		return response, ErrDetectiveInvalid
	}
	for _, input := range request.Inputs {
		if input.Validate() != nil {
			return response, ErrDetectiveInvalid
		}
	}
	// Keep the historical digest stable for ordinary unlinked executions.
	payload := any(struct {
		QueryID, Environment string
		Inputs               map[string]apicontract.TypedValueOrSet
	}{request.QueryID, request.Environment, request.Inputs})
	if request.Evidence != nil {
		payload = struct {
			QueryID, Environment string
			Evidence             *models4datatug.ShippingEvidenceRequest
			Inputs               map[string]apicontract.TypedValueOrSet
		}{request.QueryID, request.Environment, request.Evidence, request.Inputs}
	}
	if request.Comparison != nil {
		payload = struct {
			QueryID, Environment string
			Evidence             *models4datatug.ShippingEvidenceRequest
			Inputs               map[string]apicontract.TypedValueOrSet
			Comparison           *datatug.QueryComparison
		}{request.QueryID, request.Environment, request.Evidence, request.Inputs, request.Comparison}
	}
	digest, _ := models4datatug.DetectiveRequestDigest(request.SpaceID, request.Project, actor, "run-query", payload)
	contextAuthority, err := s.prepareShippingContext(ctx, actor, request.SpaceID, request.Project, request.Evidence)
	if err != nil {
		return response, err
	}
	var manifest *models4datatug.ShippingAppliedManifest
	var comparison *models4datatug.ShippingComparisonAdmission
	executionID := hostedQueryExecutionID(actor, request.OperationID)
	var saved []byte
	var sourcePin *models4datatug.ShippingSourcePin
	var revision string
	var runAccess sharedProjectQueryAccess
	var generation int64
	var accepted bool
	err = s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		accepted = false
		if request.Comparison != nil {
			if _, err := s.shippingOperationAccess(txCtx, tx, actor, request.SpaceID, request.Project, request.Environment); err != nil {
				return err
			}
		}
		access, err := s.detectiveExecutionAccess(txCtx, tx, actor, request.SpaceID, request.Project)
		if err != nil {
			return err
		}
		allowed := false
		for _, environment := range access.Environments {
			if environment == request.Environment {
				allowed = true
			}
		}
		if !access.CanRun || !allowed {
			return ErrDetectiveUnauthorized
		}
		runAccess = access
		acceptRecord, acceptance := models4datatug.NewDetectiveQueryAcceptanceRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(txCtx, acceptRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		receiptRecord, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(txCtx, receiptRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		if receiptRecord.Exists() {
			if !receipt.MatchesReplay(request.SpaceID, request.Project, actor, request.OperationID, "run-query", digest) || json.Unmarshal(receipt.Response, &response) != nil {
				return ErrDetectiveConflict
			}
			if !acceptRecord.Exists() || acceptance.Version != 1 || acceptance.RequestDigest != digest || !acceptance.Completed || acceptance.QueryID != request.QueryID || acceptance.Revision != response.QueryRevision {
				return ErrDetectiveUnauthorized
			}
			if _, err := s.admitExecutionSource(txCtx, tx, request.SpaceID, request.Project, request.Environment, acceptance.SavedQuery, access, acceptance.SourcePin); err != nil {
				return err
			}
			ref := apicontract.ExecutionRef{StoreID: models4datatug.FirestoreStoreID, ProjectID: request.Project, ExecutionID: acceptance.ExecutionID}
			if response.Result.Execution == nil || *response.Result.Execution != ref {
				return ErrDetectiveConflict
			}
			result, revision, fingerprint, _, err := s.readAuthorizedSnapshotInTx(txCtx, tx, actor, request.SpaceID, request.Project, request.QueryID, request.Environment, ref)
			if err != nil {
				return err
			}
			if revision != response.QueryRevision || fingerprint != response.ResultFingerprint {
				return ErrDetectiveSnapshot
			}
			response.Result = result
			return nil
		}
		at := dal.NormalizeTime(s.now().UTC())
		if at.IsZero() {
			return ErrDetectiveUnavailable
		}
		if acceptRecord.Exists() {
			if acceptance.Version != 1 || acceptance.ActorID != actor || acceptance.SpaceID != request.SpaceID || acceptance.ProjectID != request.Project || acceptance.OperationID != request.OperationID || acceptance.RequestDigest != digest || acceptance.QueryID != request.QueryID || acceptance.ExecutionID != executionID || acceptance.Completed {
				return ErrDetectiveConflict
			}
			if at.Before(acceptance.LeaseUntil) {
				return ErrDetectiveConflict
			}
			return ErrDetectiveInterrupted
		}
		folder, queryID, _ := splitDetectiveQueryID(request.QueryID)
		queryRecord, query := models4datatug.NewSharedProjectQueryRecord(request.SpaceID, request.Project, folder, queryID)
		if err := tx.Get(txCtx, queryRecord); err != nil {
			return err
		}
		if query.Validate() != nil {
			return ErrDetectiveUnavailable
		}
		if err := requireProjectObjectActive(txCtx, tx, request.SpaceID, request.Project, hostedQueryObject(folder, queryID)); err != nil {
			return err
		}
		if err := validateHostedQueryInputs(query.Query.QueryDef, request.Inputs); err != nil {
			return err
		}
		revision = query.Revision
		saved, _ = json.Marshal(query.Query)
		if sourcePin, err = s.admitExecutionSource(txCtx, tx, request.SpaceID, request.Project, request.Environment, saved, runAccess, nil); err != nil {
			return err
		}
		manifestInputs, err := shippingComparisonSelectedInputs(query.Query.QueryDef, request)
		if err != nil {
			return err
		}
		manifest, err = s.captureShippingManifest(txCtx, tx, actor, request.SpaceID, request.Project, request.Environment, request.Evidence, contextAuthority, sourcePin, manifestInputs)
		if err != nil {
			return err
		}
		if request.Comparison != nil {
			comparison = &models4datatug.ShippingComparisonAdmission{Version: 1, Declaration: *request.Comparison, Inputs: request.Inputs, QueryID: request.QueryID, QueryRevision: revision, ManifestRef: manifest.Ref}
			// The selected-input owner validated this exact declaration/pair;
			// captureShippingManifest proved its primary equals the one-entry
			// selected manifest and sealed this nonempty Ref. IDs/revision above
			// are copied from the same admitted query. Retained/publication
			// admission still revalidates the full association independently.
		}
		if manifest != nil {
			if _, _, err = s.shippingPinnedCapacity(txCtx, tx, request.SpaceID, request.Project, 1); err != nil {
				return err
			}
		}
		persistReferences, err := prepareUnprojectedProjectWrite(txCtx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: request.SpaceID, Project: request.Project}, at)
		if err != nil {
			return err
		}
		if !acceptRecord.Exists() {
			*acceptance = models4datatug.DetectiveQueryAcceptance{Comparison: comparison, Manifest: manifest, SourcePin: sourcePin, Version: 1, ActorID: actor, SpaceID: request.SpaceID, ProjectID: request.Project, OperationID: request.OperationID, RequestDigest: digest, QueryID: request.QueryID, Revision: revision, SavedQuery: append([]byte(nil), saved...), AcceptedAt: at, ExecutionID: executionID, Generation: 1, LeaseUntil: at.Add(30 * time.Second)}
			if err := tx.Insert(txCtx, acceptRecord); err != nil {
				return err
			}
			if err := writeDetectiveAudit(txCtx, tx, request.SpaceID, request.Project, actor, request.OperationID+"-accepted", detective.AuditEvent{ID: executionID + "-accepted", At: at, Actor: actor, Project: request.Project, Action: "query-accepted", QueryID: request.QueryID, QueryRevision: revision, Environment: request.Environment}); err != nil {
				return err
			}
		}
		generation, accepted = acceptance.Generation, true
		return persistReferences()
	})
	// Successful transaction completion can race with request cancellation,
	// including the receipt-replay path that skips fresh finalization below.
	if err == nil && request.Comparison != nil && ctx.Err() != nil {
		return HostedQueryRunResponse{}, ctx.Err()
	}
	if err != nil || !accepted {
		if err != nil {
			response = HostedQueryRunResponse{}
		}
		return response, err
	}
	executed, err := s.executeHostedQuery(ctx, HostedSavedQueryExecution{comparison: comparison, shippingEvidence: request.Evidence, shippingManifest: manifest, SourcePin: sourcePin, ActorID: actor, SpaceID: request.SpaceID, ProjectID: request.Project, QueryID: request.QueryID, Revision: revision, Environment: request.Environment, QueryJSON: saved, Inputs: request.Inputs})
	if err != nil {
		return response, err
	}
	if executed.Revision != revision || len(executed.ResultJSON) == 0 || len(executed.ResultJSON) > maxHostedSnapshotBytes || json.Unmarshal(executed.ResultJSON, &response.Result) != nil || response.Result.Validate() != nil {
		return HostedQueryRunResponse{}, ErrDetectiveUnavailable
	}
	response.Result.Execution = &apicontract.ExecutionRef{StoreID: models4datatug.FirestoreStoreID, ProjectID: request.Project, ExecutionID: executionID}
	response.SourcePin = sourcePin
	response.Comparison = comparison
	if manifest != nil {
		response.AppliedManifestRef = manifest.Ref
		response.AttachedIncidentRef = manifest.IncidentRef
		if err = attachShippingQueryRowEvidence(&response.Result, request.SpaceID, request.Project, request.Environment, *sourcePin, comparison); err != nil {
			return HostedQueryRunResponse{}, err
		}
	}
	response.QueryRevision, response.Receipt = revision, request.OperationID
	encoded, _ := detectiveJSON(response.Result)
	if len(encoded) > maxHostedSnapshotBytes {
		return HostedQueryRunResponse{}, ErrDetectiveCapacity
	}
	fingerprint := sha256.Sum256(encoded)
	response.ResultFingerprint = hex.EncodeToString(fingerprint[:])
	if err := s.finalizeSavedQuery(ctx, actor, request, digest, generation, response, encoded, contextAuthority); err != nil {
		return HostedQueryRunResponse{}, err
	}
	if request.Comparison != nil && ctx.Err() != nil {
		return HostedQueryRunResponse{}, ctx.Err()
	}
	return response, nil
}

func validateHostedQueryInputs(def datatug.QueryDef, inputs map[string]apicontract.TypedValueOrSet) error {
	declared := make(map[string]datatug.ParameterDef, len(def.Parameters))
	for _, parameter := range def.Parameters {
		declared[parameter.ID] = parameter
	}
	for name, value := range inputs {
		parameter, ok := declared[name]
		if !ok || value.IsSet() != parameter.IsMultiValue {
			return ErrDetectiveInvalid
		}
		check := func(v apicontract.TypedValue) bool {
			return string(v.Type) == parameter.Type || v.Type == apicontract.ValueTypeNull && !parameter.IsRequired
		}
		if value.Scalar != nil && !check(*value.Scalar) {
			return ErrDetectiveInvalid
		}
		if value.Set != nil {
			for _, item := range value.Set.Values {
				if !check(item) {
					return ErrDetectiveInvalid
				}
			}
		}
	}
	for _, parameter := range def.Parameters {
		if parameter.IsRequired {
			if _, ok := inputs[parameter.ID]; !ok {
				return ErrDetectiveInvalid
			}
		}
	}
	return nil
}

func (s *DetectiveService) finalizeSavedQuery(ctx context.Context, actor string, request HostedQueryRunRequest, digest string, generation int64, response HostedQueryRunResponse, resultJSON []byte, contextAuthorities ...*shippingContextAuthority) error {
	if request.Evidence != nil {
		current, err := s.prepareShippingContext(ctx, actor, request.SpaceID, request.Project, request.Evidence)
		if err != nil {
			return err
		}
		contextAuthorities = []*shippingContextAuthority{current}
	}
	return s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := s.detectiveExecutionAccess(txCtx, tx, actor, request.SpaceID, request.Project)
		if err != nil {
			return err
		}
		acceptRecord, acceptance := models4datatug.NewDetectiveQueryAcceptanceRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(txCtx, acceptRecord); err != nil {
			return err
		}
		if acceptance.Version != 1 || acceptance.RequestDigest != digest || acceptance.Generation != generation || acceptance.Completed || acceptance.Revision != response.QueryRevision || !s.now().UTC().Before(acceptance.LeaseUntil) {
			return ErrDetectiveConflict
		}
		if _, err := s.admitExecutionSource(txCtx, tx, request.SpaceID, request.Project, request.Environment, acceptance.SavedQuery, access, acceptance.SourcePin); err != nil {
			return err
		}
		if err := s.shippingComparisonPublicationFence(txCtx, tx, actor, request, *acceptance, response.Comparison); err != nil {
			return err
		}
		collection := models4datatug.DetectiveQuerySnapshotsCollection
		var counter record.Record
		var capacity *shippingPinnedCounter
		if acceptance.Manifest != nil {
			var authority *shippingContextAuthority
			if len(contextAuthorities) > 0 {
				authority = contextAuthorities[0]
			}
			manifestInputs := request.Inputs
			if acceptance.Comparison != nil {
				manifestInputs = acceptance.Manifest.Inputs
			}
			current, e := s.captureShippingManifest(txCtx, tx, actor, request.SpaceID, request.Project, request.Environment, request.Evidence, authority, acceptance.SourcePin, manifestInputs)
			if e != nil {
				return e
			}
			if !reflect.DeepEqual(current, acceptance.Manifest) {
				return ErrDetectiveConflict
			}
			counter, capacity, err = s.shippingPinnedCapacity(txCtx, tx, request.SpaceID, request.Project, 1)
			if err != nil {
				return err
			}
			collection = models4datatug.DetectivePinnedQuerySnapshotsCollection
		}
		snapshotRecord, snapshotDoc, err := readDetectiveDocument(txCtx, tx, request.SpaceID, request.Project, collection, response.Result.Execution.ExecutionID)
		if err != nil {
			return err
		}
		if snapshotRecord.Exists() {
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
		persistedInputs := make(map[string]detective.InputValue, len(request.Inputs))
		for name, input := range request.Inputs {
			persistedInputs[name] = detective.InputValue{Scalar: input.Scalar, Set: input.Set}
		}
		snapshot := models4datatug.DetectiveQuerySnapshot{Comparison: acceptance.Comparison, SourcePin: acceptance.SourcePin, Version: 1, ActorID: actor, SpaceID: request.SpaceID, ProjectID: request.Project, QueryID: request.QueryID, Environment: request.Environment, Revision: response.QueryRevision, Fingerprint: response.ResultFingerprint, Result: resultJSON, Inputs: persistedInputs, CreatedAt: at, ExpiresAt: at.Add(hostedSnapshotTTL)}
		var attachment *shippingIncidentAttachment
		if acceptance.Manifest != nil {
			snapshot.ExpiresAt = time.Time{}
			snapshot.Pinned = &models4datatug.ShippingRetainedExecution{SourcePin: *acceptance.SourcePin, OperationID: request.OperationID, Manifest: *acceptance.Manifest, SavedQuery: acceptance.SavedQuery}
			attachment, err = s.stageShippingAttachment(txCtx, tx, actor, request.SpaceID, request.Project, request.Environment, request.OperationID, acceptance.Manifest, []models4datatug.DetectiveQuerySnapshot{snapshot}, at)
			if err != nil {
				return err
			}
		}
		if acceptance.Manifest != nil {
			if err = s.writeShippingPinnedSnapshot(txCtx, tx, snapshotRecord, snapshotDoc, request.SpaceID, request.Project, response.Result.Execution.ExecutionID, snapshot, at); err != nil {
				return err
			}
			capacity.Count++
			if err = tx.Set(txCtx, counter); err != nil {
				return err
			}
		} else {
			if err := writeDetectiveDocumentWithExpiry(txCtx, tx, snapshotRecord, snapshotDoc, request.SpaceID, request.Project, models4datatug.DetectiveQuerySnapshotsCollection, response.Result.Execution.ExecutionID, 1, snapshot, at, snapshot.ExpiresAt); err != nil {
				return err
			}
		}
		if err := writeDetectiveAudit(txCtx, tx, request.SpaceID, request.Project, actor, request.OperationID+"-final", detective.AuditEvent{ID: response.Result.Execution.ExecutionID, At: at, Actor: actor, Project: request.Project, Action: "query-run", QueryID: request.QueryID, QueryRevision: response.QueryRevision, ResultFingerprint: response.ResultFingerprint, ExecutionID: response.Result.Execution.ExecutionID, Environment: request.Environment, RowCount: len(response.Result.Recordset.Rows)}); err != nil {
			return err
		}
		if err = attachment.write(txCtx, tx); err != nil {
			return err
		}
		// The permanent operation receipt stores only identity and metadata.
		// Rows live solely in the separately governed ephemeral or pinned snapshot.
		durable := response
		durable.Result = apicontract.Result{Execution: response.Result.Execution}
		encoded, _ := detectiveJSON(durable)
		receiptRecord, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, actor, request.OperationID)
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: request.SpaceID, ProjectID: request.Project, ActorID: actor, OperationID: request.OperationID, Action: "run-query", RequestDigest: digest, Response: encoded, CreatedAt: at}
		if err := tx.Insert(txCtx, receiptRecord); err != nil {
			return err
		}
		acceptance.Completed = true
		if err := tx.Set(txCtx, acceptRecord); err != nil {
			return err
		}
		if err := persistReferences(); err != nil {
			return err
		}
		if acceptance.Comparison != nil {
			return txCtx.Err()
		}
		return nil
	})
}

func (s *DetectiveService) readAuthorizedSnapshot(ctx context.Context, actor, space, project, queryID, environment string, ref apicontract.ExecutionRef) (apicontract.Result, string, string, map[string]detective.InputValue, error) {
	var result apicontract.Result
	var revision, fingerprint string
	var inputs map[string]detective.InputValue
	err := s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		var err error
		result, revision, fingerprint, inputs, err = s.readAuthorizedSnapshotInTx(txCtx, tx, actor, space, project, queryID, environment, ref)
		return err
	})
	if err != nil {
		return apicontract.Result{}, "", "", nil, err
	}
	return result, revision, fingerprint, inputs, nil
}

func (s *DetectiveService) readAuthorizedSnapshotInTx(ctx context.Context, tx dal.ReadTransaction, actor, space, project, queryID, environment string, ref apicontract.ExecutionRef) (apicontract.Result, string, string, map[string]detective.InputValue, error) {
	var result apicontract.Result
	if ref.StoreID != models4datatug.FirestoreStoreID || ref.ProjectID != project || !detectiveID(ref.ExecutionID) {
		return result, "", "", nil, ErrDetectiveSnapshot
	}
	access, err := s.detectiveExecutionAccess(ctx, tx, actor, space, project)
	if err != nil {
		return result, "", "", nil, err
	}
	allowed := false
	for _, env := range access.Environments {
		if env == environment {
			allowed = true
		}
	}
	if !access.CanRun || !allowed {
		return result, "", "", nil, ErrDetectiveUnauthorized
	}
	if pinned, found, err := s.readShippingPinnedSnapshot(ctx, tx, actor, space, project, queryID, environment, ref, access); found || err != nil {
		return pinned.decoded, pinned.Revision, pinned.Fingerprint, pinned.Inputs, err
	}
	folder, id, err := splitDetectiveQueryID(queryID)
	if err != nil {
		return result, "", "", nil, ErrDetectiveSnapshot
	}
	queryRecord, query := models4datatug.NewSharedProjectQueryRecord(space, project, folder, id)
	if err := tx.Get(ctx, queryRecord); err != nil || query.Validate() != nil {
		return result, "", "", nil, keepTxAbort(ErrDetectiveSnapshot, err)
	}
	saved, err := json.Marshal(query.Query)
	if err != nil {
		return result, "", "", nil, ErrDetectiveUnauthorized
	}
	if _, err := s.admitExecutionSource(ctx, tx, space, project, environment, saved, access, nil); err != nil {
		return result, "", "", nil, keepTxAbort(ErrDetectiveUnauthorized, err)
	}
	r, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveQuerySnapshotsCollection, ref.ExecutionID)
	if err != nil || !r.Exists() {
		return result, "", "", nil, keepTxAbort(ErrDetectiveSnapshot, err)
	}
	var snapshot models4datatug.DetectiveQuerySnapshot
	if json.Unmarshal(doc.Payload, &snapshot) != nil || !sameStoredInstant(doc.ExpiresAt, snapshot.ExpiresAt) || snapshot.Version != 1 || snapshot.ActorID != actor || snapshot.SpaceID != space || snapshot.ProjectID != project || snapshot.QueryID != queryID || snapshot.Environment != environment || snapshot.Revision != query.Revision || !s.now().UTC().Before(snapshot.ExpiresAt) || len(snapshot.Result) == 0 || len(snapshot.Result) > maxHostedSnapshotBytes || json.Unmarshal(snapshot.Result, &result) != nil || result.Validate() != nil || result.Execution == nil || *result.Execution != ref {
		return apicontract.Result{}, "", "", nil, ErrDetectiveSnapshot
	}
	if snapshot.SourcePin != nil {
		if _, err := s.admitExecutionSource(ctx, tx, space, project, environment, saved, access, snapshot.SourcePin); err != nil {
			return apicontract.Result{}, "", "", nil, err
		}
	}
	actual := sha256.Sum256(snapshot.Result)
	if snapshot.Fingerprint != hex.EncodeToString(actual[:]) {
		return apicontract.Result{}, "", "", nil, ErrDetectiveSnapshot
	}
	return result, snapshot.Revision, snapshot.Fingerprint, snapshot.Inputs, nil
}
