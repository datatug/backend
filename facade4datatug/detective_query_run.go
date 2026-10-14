package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

const hostedSnapshotTTL = 30 * time.Minute
const maxHostedSnapshotBytes = 150 << 10

type HostedQueryRunRequest struct {
	Storage     string                                 `json:"storage"`
	SpaceID     string                                 `json:"spaceID"`
	Project     string                                 `json:"project"`
	OperationID string                                 `json:"operationId"`
	QueryID     string                                 `json:"queryId"`
	Environment string                                 `json:"environment"`
	Inputs      map[string]apicontract.TypedValueOrSet `json:"inputs,omitempty"`
}

type HostedQueryRunResponse struct {
	Result            apicontract.Result `json:"result"`
	QueryRevision     string             `json:"queryRevision"`
	ResultFingerprint string             `json:"resultFingerprint"`
	Receipt           string             `json:"receipt"`
}

func hostedQueryExecutionID(actor, operation string) string {
	h := sha256.Sum256([]byte("hosted-query/1\x00" + actor + "\x00" + operation))
	return "query-" + hex.EncodeToString(h[:16])
}

func (s *DetectiveService) RunSavedQuery(ctx context.Context, actor string, request HostedQueryRunRequest) (HostedQueryRunResponse, error) {
	var response HostedQueryRunResponse
	if s == nil || s.execute == nil {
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
	digest, err := models4datatug.DetectiveRequestDigest(request.SpaceID, request.Project, actor, "run-query", struct {
		QueryID, Environment string
		Inputs               map[string]apicontract.TypedValueOrSet
	}{request.QueryID, request.Environment, request.Inputs})
	if err != nil {
		return response, ErrDetectiveInvalid
	}
	executionID := hostedQueryExecutionID(actor, request.OperationID)
	var saved []byte
	var revision string
	var runAccess sharedProjectQueryAccess
	var generation int64
	var accepted bool
	err = s.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		accepted = false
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
			if !acceptRecord.Exists() || acceptance.Version != 1 || acceptance.RequestDigest != digest || !acceptance.Completed || acceptance.QueryID != request.QueryID || acceptance.Revision != response.QueryRevision || admittedHostedQuerySource(access, request.Environment, acceptance.SavedQuery) != nil {
				return ErrDetectiveUnauthorized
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
		at := s.now().UTC()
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
		folder, queryID, err := splitDetectiveQueryID(request.QueryID)
		if err != nil {
			return err
		}
		queryRecord, query := models4datatug.NewSharedProjectQueryRecord(request.SpaceID, request.Project, folder, queryID)
		if err := tx.Get(txCtx, queryRecord); err != nil {
			return err
		}
		if query.Validate() != nil {
			return ErrDetectiveUnavailable
		}
		if err := validateHostedQueryInputs(query.Query.QueryDef, request.Inputs); err != nil {
			return err
		}
		revision = query.Revision
		saved, err = json.Marshal(query.Query)
		if err != nil {
			return ErrDetectiveUnavailable
		}
		if err := admittedHostedQuerySource(runAccess, request.Environment, saved); err != nil {
			return err
		}
		if !acceptRecord.Exists() {
			*acceptance = models4datatug.DetectiveQueryAcceptance{Version: 1, ActorID: actor, SpaceID: request.SpaceID, ProjectID: request.Project, OperationID: request.OperationID, RequestDigest: digest, QueryID: request.QueryID, Revision: revision, SavedQuery: append([]byte(nil), saved...), AcceptedAt: at, ExecutionID: executionID, Generation: 1, LeaseUntil: at.Add(30 * time.Second)}
			if err := tx.Insert(txCtx, acceptRecord); err != nil {
				return err
			}
			if err := writeDetectiveAudit(txCtx, tx, request.SpaceID, request.Project, actor, request.OperationID+"-accepted", detective.AuditEvent{ID: executionID + "-accepted", At: at, Actor: actor, Project: request.Project, Action: "query-accepted", QueryID: request.QueryID, QueryRevision: revision, Environment: request.Environment}); err != nil {
				return err
			}
		}
		generation, accepted = acceptance.Generation, true
		return nil
	})
	if err != nil || !accepted {
		return response, err
	}
	executed, err := s.execute.ExecuteSavedQuery(ctx, HostedSavedQueryExecution{ActorID: actor, SpaceID: request.SpaceID, ProjectID: request.Project, QueryID: request.QueryID, Revision: revision, Environment: request.Environment, QueryJSON: saved, Inputs: request.Inputs})
	if err != nil {
		return response, err
	}
	if executed.Revision != revision || len(executed.ResultJSON) == 0 || len(executed.ResultJSON) > maxHostedSnapshotBytes || json.Unmarshal(executed.ResultJSON, &response.Result) != nil || response.Result.Validate() != nil {
		return response, ErrDetectiveUnavailable
	}
	response.Result.Execution = &apicontract.ExecutionRef{StoreID: models4datatug.FirestoreStoreID, ProjectID: request.Project, ExecutionID: executionID}
	response.QueryRevision, response.Receipt = revision, request.OperationID
	encoded, err := detectiveJSON(response.Result)
	if err != nil || len(encoded) > maxHostedSnapshotBytes {
		return HostedQueryRunResponse{}, ErrDetectiveCapacity
	}
	fingerprint := sha256.Sum256(encoded)
	response.ResultFingerprint = hex.EncodeToString(fingerprint[:])
	if err := s.finalizeSavedQuery(ctx, actor, request, digest, generation, response, encoded); err != nil {
		return HostedQueryRunResponse{}, err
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

func (s *DetectiveService) finalizeSavedQuery(ctx context.Context, actor string, request HostedQueryRunRequest, digest string, generation int64, response HostedQueryRunResponse, resultJSON []byte) error {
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
		if err := admittedHostedQuerySource(access, request.Environment, acceptance.SavedQuery); err != nil {
			return err
		}
		snapshotRecord, snapshotDoc, err := readDetectiveDocument(txCtx, tx, request.SpaceID, request.Project, models4datatug.DetectiveQuerySnapshotsCollection, response.Result.Execution.ExecutionID)
		if err != nil {
			return err
		}
		if snapshotRecord.Exists() {
			return ErrDetectiveConflict
		}
		at := s.now().UTC()
		persistedInputs := make(map[string]detective.InputValue, len(request.Inputs))
		for name, input := range request.Inputs {
			persistedInputs[name] = detective.InputValue{Scalar: input.Scalar, Set: input.Set}
		}
		snapshot := models4datatug.DetectiveQuerySnapshot{Version: 1, ActorID: actor, SpaceID: request.SpaceID, ProjectID: request.Project, QueryID: request.QueryID, Environment: request.Environment, Revision: response.QueryRevision, Fingerprint: response.ResultFingerprint, Result: resultJSON, Inputs: persistedInputs, CreatedAt: at, ExpiresAt: at.Add(hostedSnapshotTTL)}
		if err := writeDetectiveDocumentWithExpiry(txCtx, tx, snapshotRecord, snapshotDoc, request.SpaceID, request.Project, models4datatug.DetectiveQuerySnapshotsCollection, response.Result.Execution.ExecutionID, 1, snapshot, at, snapshot.ExpiresAt); err != nil {
			return err
		}
		if err := writeDetectiveAudit(txCtx, tx, request.SpaceID, request.Project, actor, request.OperationID+"-final", detective.AuditEvent{ID: response.Result.Execution.ExecutionID, At: at, Actor: actor, Project: request.Project, Action: "query-run", QueryID: request.QueryID, QueryRevision: response.QueryRevision, ResultFingerprint: response.ResultFingerprint, ExecutionID: response.Result.Execution.ExecutionID, Environment: request.Environment, RowCount: len(response.Result.Recordset.Rows)}); err != nil {
			return err
		}
		// The permanent operation receipt stores only identity and metadata.
		// Rows live solely in the separately expiring query snapshot.
		durable := response
		durable.Result = apicontract.Result{Execution: response.Result.Execution}
		encoded, err := detectiveJSON(durable)
		if err != nil {
			return err
		}
		receiptRecord, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, actor, request.OperationID)
		*receipt = models4datatug.DetectiveReceipt{Version: 1, SpaceID: request.SpaceID, ProjectID: request.Project, ActorID: actor, OperationID: request.OperationID, Action: "run-query", RequestDigest: digest, Response: encoded, CreatedAt: at}
		if err := tx.Insert(txCtx, receiptRecord); err != nil {
			return err
		}
		acceptance.Completed = true
		return tx.Set(txCtx, acceptRecord)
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
	return result, revision, fingerprint, inputs, err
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
	folder, id, err := splitDetectiveQueryID(queryID)
	if err != nil {
		return result, "", "", nil, ErrDetectiveSnapshot
	}
	queryRecord, query := models4datatug.NewSharedProjectQueryRecord(space, project, folder, id)
	if err := tx.Get(ctx, queryRecord); err != nil || query.Validate() != nil {
		return result, "", "", nil, ErrDetectiveSnapshot
	}
	saved, err := json.Marshal(query.Query)
	if err != nil || admittedHostedQuerySource(access, environment, saved) != nil {
		return result, "", "", nil, ErrDetectiveUnauthorized
	}
	r, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveQuerySnapshotsCollection, ref.ExecutionID)
	if err != nil || !r.Exists() {
		return result, "", "", nil, ErrDetectiveSnapshot
	}
	var snapshot models4datatug.DetectiveQuerySnapshot
	if json.Unmarshal(doc.Payload, &snapshot) != nil || !doc.ExpiresAt.Equal(snapshot.ExpiresAt) || snapshot.Version != 1 || snapshot.ActorID != actor || snapshot.SpaceID != space || snapshot.ProjectID != project || snapshot.QueryID != queryID || snapshot.Environment != environment || snapshot.Revision != query.Revision || !s.now().UTC().Before(snapshot.ExpiresAt) || len(snapshot.Result) == 0 || len(snapshot.Result) > maxHostedSnapshotBytes || json.Unmarshal(snapshot.Result, &result) != nil || result.Validate() != nil || result.Execution == nil || *result.Execution != ref {
		return apicontract.Result{}, "", "", nil, ErrDetectiveSnapshot
	}
	actual := sha256.Sum256(snapshot.Result)
	if snapshot.Fingerprint != hex.EncodeToString(actual[:]) {
		return apicontract.Result{}, "", "", nil, ErrDetectiveSnapshot
	}
	for _, input := range snapshot.Inputs {
		if input.Validate() != nil {
			return apicontract.Result{}, "", "", nil, ErrDetectiveSnapshot
		}
	}
	return result, snapshot.Revision, snapshot.Fingerprint, snapshot.Inputs, nil
}
