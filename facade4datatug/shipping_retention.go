package facade4datatug

import (
	"context"
	"encoding/json"
	"reflect"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

const shippingPinnedMax = 128

type shippingPinnedCounter struct {
	Count int `firestore:"count"`
}

func (s *DetectiveService) shippingPinnedCapacity(ctx context.Context, tx dal.ReadTransaction, space, project string, adding int) (record.Record, *shippingPinnedCounter, error) {
	counter := new(shippingPinnedCounter)
	r, err := shippingGet(ctx, tx, shippingKey(space, project, "shippingEvidenceCapacity", "pinned"), counter)
	if err != nil {
		return nil, nil, err
	}
	if counter.Count < 0 || adding < 1 || counter.Count > shippingPinnedMax-adding {
		return nil, nil, ErrDetectiveCapacity
	}
	return r, counter, nil
}
func (s *DetectiveService) writeShippingPinnedSnapshot(ctx context.Context, tx dal.ReadwriteTransaction, r record.Record, doc *models4datatug.DetectiveDocument, space, project, id string, snapshot models4datatug.DetectiveQuerySnapshot, at time.Time) error {
	if snapshot.Pinned == nil || !snapshot.ExpiresAt.IsZero() || len(snapshot.Result) > maxHostedSnapshotBytes {
		return ErrDetectiveInvalid
	}
	return writeDetectiveDocument(ctx, tx, r, doc, space, project, models4datatug.DetectivePinnedQuerySnapshotsCollection, id, 1, snapshot, at)
}
func attachShippingRowEvidence(result *apicontract.Result, space, project, environment string, pin models4datatug.ShippingSourcePin) error {
	return attachShippingRowEvidenceColumn(result, space, project, environment, pin, "row_key")
}
func attachShippingRowEvidenceColumn(result *apicontract.Result, space, project, environment string, pin models4datatug.ShippingSourcePin, rowKey string) error {
	if result.Execution == nil {
		return ErrDetectiveUnavailable
	}
	columns := map[string]int{}
	for i, c := range result.Recordset.Columns {
		columns[c.Name] = i
	}
	key, ok := columns[rowKey]
	if !ok {
		return nil
	}
	// The sidecar offers the held execution+row only. It does not fabricate a
	// physical source-record, Incident event or original direct-log reference.
	slots := []string{}
	for _, name := range []string{"evidence_ref", "start_evidence_ref", "end_evidence_ref", "start_ref", "end_ref"} {
		if _, ok := columns[name]; ok {
			slots = append(slots, name)
		}
	}
	if len(slots) == 0 {
		return nil
	}
	fingerprint, err := apicontract.FingerprintRecordset(result.Recordset)
	if err != nil {
		return err
	}
	sidecar := &apicontract.RowEvidence{Version: 1, Execution: *result.Execution, RecordsetFingerprint: fingerprint, Scope: apicontract.RowEvidenceScope{StoreID: models4datatug.FirestoreStoreID, SpaceID: space, ProjectID: project, Environment: environment}, Source: apicontract.RowEvidenceSource{ID: models4datatug.ShippingSourceID, Generation: pin.Revision.Generation}, RowKeyColumn: rowKey, Rows: []apicontract.RowEvidenceRow{}}
	for _, row := range result.Recordset.Rows {
		item := apicontract.RowEvidenceRow{RowKey: row[key], Slots: map[string]apicontract.RowEvidenceSlot{}}
		for _, name := range slots {
			slot := apicontract.RowEvidenceSlot{State: "unavailable"}
			observed := true
			if name != "evidence_ref" {
				prefix := "start"
				if name == "end_evidence_ref" || name == "end_ref" {
					prefix = "end"
				}
				id, exists := columns[prefix+"_event_id"]
				if !exists || row[id].Type != apicontract.ValueTypeString || row[id].Str == "" {
					observed = false
				}
			}
			generation, hasGeneration := columns["source_generation"]
			if !hasGeneration || row[generation].Type != apicontract.ValueTypeString || row[generation].Str != pin.Revision.Generation {
				observed = false
			}
			if observed {
				ref := incidents.ExecutionRef(*result.Execution)
				slot.State = "available"
				slot.Refs = []incidents.ArtifactRef{{Kind: incidents.RefExecution, Execution: &ref}}
			}
			item.Slots[name] = slot
		}
		sidecar.Rows = append(sidecar.Rows, item)
	}
	result.RowEvidence = sidecar
	return result.Validate()
}

// shippingPinnedRead carries the result validated by the single current-policy
// reader. Consumers do not decode the same protected payload a second time.
type shippingPinnedRead struct {
	models4datatug.DetectiveQuerySnapshot
	decoded                apicontract.Result
	queryFolder, queryLeaf string
}

func (s *DetectiveService) readShippingPinnedSnapshot(ctx context.Context, tx dal.ReadTransaction, actor, space, project, queryID, environment string, ref apicontract.ExecutionRef, access sharedProjectQueryAccess) (shippingPinnedRead, bool, error) {
	var snapshot shippingPinnedRead
	r, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectivePinnedQuerySnapshotsCollection, ref.ExecutionID)
	if err != nil {
		return snapshot, false, err
	}
	if !r.Exists() {
		return snapshot, false, nil
	}
	if strictAssetDecode(doc.Payload, &snapshot.DetectiveQuerySnapshot) != nil || snapshot.Version != 1 || snapshot.SpaceID != space || snapshot.ProjectID != project || (queryID != "" && snapshot.QueryID != queryID) || snapshot.Environment != environment || snapshot.Pinned == nil || !snapshot.ExpiresAt.IsZero() || len(snapshot.Result) == 0 || len(snapshot.Result) > maxHostedSnapshotBytes || shippingHash(snapshot.Result) != snapshot.Fingerprint {
		return shippingPinnedRead{}, true, ErrDetectiveSnapshot
	}
	// An explicit expected query identity is required by node consumers; cold
	// execution opens derive it from this same strictly decoded held snapshot.
	queryID = snapshot.QueryID
	proof := snapshot.Pinned
	order := snapshot.Inputs["order_id"]
	if !reflect.DeepEqual(apicontract.TypedValueOrSet{Scalar: order.Scalar, Set: order.Set}, proof.Manifest.Inputs["order_id"]) {
		return shippingPinnedRead{}, true, ErrDetectiveSnapshot
	}
	if !detectiveID(proof.OperationID) || proof.Manifest.ActorID != snapshot.ActorID || !reflect.DeepEqual(snapshot.SourcePin, &proof.SourcePin) {
		return shippingPinnedRead{}, true, ErrDetectiveSnapshot
	}
	var executed datatug.QueryDefWithFolderPath
	folderID, leafID, splitErr := splitDetectiveQueryID(queryID)
	if splitErr != nil || strictAssetDecode(proof.SavedQuery, &executed) != nil || executed.FolderPath != folderID || executed.ID != leafID || models4datatug.SharedProjectQueryRevision(executed) != snapshot.Revision {
		return shippingPinnedRead{}, true, ErrDetectiveSnapshot
	}
	// Preserve the exact admitted coordinates, including root folder "~".
	snapshot.queryFolder, snapshot.queryLeaf = folderID, leafID
	if err := s.validateRetainedComparison(ctx, tx, actor, space, project, environment, snapshot, executed); err != nil {
		return shippingPinnedRead{}, true, err
	}
	if proof.CheckRun == nil {
		r, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(space, project, snapshot.ActorID, proof.OperationID)
		if err := tx.Get(ctx, r); err != nil || accepted.Version != 1 || accepted.ActorID != snapshot.ActorID || accepted.SpaceID != space || accepted.ProjectID != project || accepted.OperationID != proof.OperationID || !accepted.Completed || accepted.ExecutionID != ref.ExecutionID || accepted.QueryID != queryID || accepted.Revision != snapshot.Revision || !reflect.DeepEqual(accepted.SourcePin, &proof.SourcePin) || !reflect.DeepEqual(accepted.Manifest, &proof.Manifest) || !reflect.DeepEqual(accepted.SavedQuery, []byte(proof.SavedQuery)) || !reflect.DeepEqual(accepted.Comparison, snapshot.Comparison) {
			return shippingPinnedRead{}, true, keepTxAbort(ErrDetectiveSnapshot, err)
		}
		receiptRecord, receipt := models4datatug.NewDetectiveReceiptRecord(space, project, snapshot.ActorID, proof.OperationID)
		var original HostedQueryRunResponse
		if tx.Get(ctx, receiptRecord) != nil || !receiptRecord.Exists() || !receipt.MatchesReplay(space, project, snapshot.ActorID, proof.OperationID, "run-query", accepted.RequestDigest) || strictAssetDecode(receipt.Response, &original) != nil || original.QueryRevision != snapshot.Revision || original.ResultFingerprint != snapshot.Fingerprint || original.Result.Execution == nil || *original.Result.Execution != ref || original.AppliedManifestRef != proof.Manifest.Ref || original.AttachedIncidentRef != proof.Manifest.IncidentRef || !reflect.DeepEqual(original.SourcePin, &proof.SourcePin) || !reflect.DeepEqual(original.Comparison, snapshot.Comparison) {
			return shippingPinnedRead{}, true, ErrDetectiveSnapshot
		}
	} else {
		r, accepted := models4datatug.NewDetectiveRunAcceptanceRecord(space, project, snapshot.ActorID, proof.OperationID)
		if err := tx.Get(ctx, r); err != nil || accepted.Version != 1 || accepted.ActorID != snapshot.ActorID || accepted.SpaceID != space || accepted.ProjectID != project || accepted.OperationID != proof.OperationID || !accepted.Completed || accepted.RunID != proof.CheckRun.RunID || !reflect.DeepEqual(accepted.Manifest, &proof.Manifest) {
			return shippingPinnedRead{}, true, keepTxAbort(ErrDetectiveSnapshot, err)
		}
		query, found := accepted.AcceptedQueries[queryID]
		if !found || query.Revision != snapshot.Revision || !reflect.DeepEqual(query.SourcePin, &proof.SourcePin) || !reflect.DeepEqual(query.JSON, []byte(proof.SavedQuery)) {
			return shippingPinnedRead{}, true, ErrDetectiveSnapshot
		}
		if err = shippingAdmitPinnedCheckReceipt(ctx, tx, space, project, environment, snapshot, ref, accepted); err != nil {
			return shippingPinnedRead{}, true, err
		}
	}
	if !shippingEnvironment(access, environment) {
		return shippingPinnedRead{}, true, ErrDetectiveUnauthorized
	}
	if _, err = s.admitExecutionSource(ctx, tx, space, project, environment, proof.SavedQuery, access, &proof.SourcePin); err != nil {
		return shippingPinnedRead{}, true, err
	}
	if snapshot.Comparison == nil {
		qr, current := models4datatug.NewSharedProjectQueryRecord(space, project, folderID, leafID)
		if err = tx.Get(ctx, qr); err != nil || current.Validate() != nil {
			return shippingPinnedRead{}, true, keepTxAbort(ErrDetectiveUnauthorized, err)
		}
		currentJSON, _ := json.Marshal(current.Query)
		if _, err = s.admitExecutionSource(ctx, tx, space, project, environment, currentJSON, access, nil); err != nil {
			return shippingPinnedRead{}, true, err
		}
	}
	if err = s.authorizeShippingManifestOpen(ctx, tx, space, project, environment, proof.Manifest); err != nil {
		return shippingPinnedRead{}, true, err
	}
	var result apicontract.Result
	if apicontract.DecodeStrict(snapshot.Result, &result) != nil || result.Validate() != nil || result.Execution == nil || *result.Execution != ref {
		return shippingPinnedRead{}, true, ErrDetectiveSnapshot
	}
	snapshot.decoded = result
	return snapshot, true, nil
}
func (s *DetectiveService) authorizeShippingManifestOpen(ctx context.Context, tx dal.ReadTransaction, space, project, environment string, manifest models4datatug.ShippingAppliedManifest) error {
	if manifest.Version != 1 || manifest.Ref == "" || manifest.ActorID == "" || len(manifest.Entries) != 1 || s.shippingSessions == nil {
		return ErrDetectiveSnapshot
	}
	ref, audit := manifest.Ref, manifest.AuditSHA256
	_, sealErr := sealShippingManifest(&manifest)
	if sealErr != nil || manifest.Ref != ref || manifest.AuditSHA256 != audit {
		return ErrDetectiveSnapshot
	}
	opScope, err := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", project, space, project)
	if err != nil {
		return err
	}
	repo, err := SessionNativeRepository(s.shippingSessions.options.Mounted, opScope)
	if err != nil {
		return err
	}
	reader, err := repo.ReaderInTransaction(tx)
	if err != nil {
		return err
	}
	var session sessioncontext.Session
	_, err = reader.Load(ctx, sessioncontext.Sessions, manifest.Session.ID, &session)
	if err != nil || session.Owner != manifest.ActorID || session.State == "deleted" || session.DatabaseID != manifest.Session.DatabaseID || session.ProjectID != manifest.Session.ProjectID {
		return ErrDetectiveUnauthorized
	}
	var revision sessioncontext.EntryRevision
	entry := manifest.Entries[0]
	_, err = reader.Load(ctx, sessioncontext.Revisions, entry.RevisionID, &revision)
	if err != nil || revision.ID != entry.RevisionID || revision.EntryID != entry.EntryID || revision.BagID != manifest.Bag.ID || revision.Value.Scalar == nil || !reflect.DeepEqual(apicontract.ScalarValue(*revision.Value.Scalar), manifest.Inputs["order_id"]) {
		return ErrDetectiveUnauthorized
	}
	store, ok := s.incidentStore.(*HostedIncidentStore)
	if !ok {
		return ErrDetectiveUnavailable
	}
	incidentRef, err := incidents.ParseIncidentRef(manifest.IncidentRef)
	if err != nil {
		return ErrDetectiveSnapshot
	}
	_, err = store.readProjection(ctx, tx, hostedIncidentScope{actor: manifest.ActorID, space: space, project: project, environment: environment}, incidentRef)
	return err
}

type ShippingEvidenceOpenRequest struct {
	SpaceID     string                          `json:"spaceID"`
	ProjectID   string                          `json:"projectId"`
	Environment string                          `json:"environment"`
	Selector    apicontract.RowEvidenceSelector `json:"selector"`
}
type ShippingEvidenceOpenResponse struct {
	Comparison         *models4datatug.ShippingComparisonAdmission `json:"comparison,omitempty"`
	OriginalEvidence   *ShippingOriginalEvidence                   `json:"originalEvidence,omitempty"`
	Inputs             map[string]detective.InputValue             `json:"inputs"`
	Manifest           models4datatug.ShippingAppliedManifest      `json:"manifest"`
	SavedQuery         json.RawMessage                             `json:"savedQuery"`
	ActorID            string                                      `json:"actorId"`
	Result             apicontract.Result                          `json:"result"`
	SourcePin          models4datatug.ShippingSourcePin            `json:"sourcePin"`
	AppliedManifestRef string                                      `json:"appliedManifestRef"`
	QueryRevision      string                                      `json:"queryRevision"`
	Evidence           *apicontract.RowEvidenceSlot                `json:"evidence,omitempty"`
}

func (s *DetectiveService) OpenShippingEvidence(ctx context.Context, actor string, request ShippingEvidenceOpenRequest) (ShippingEvidenceOpenResponse, error) {
	var out ShippingEvidenceOpenResponse
	selector := request.Selector
	if shippingScope(s, actor, request.SpaceID, request.ProjectID, models4datatug.ShippingSourceID) != nil || selector.Execution.Validate() != nil || selector.Scope.StoreID != "firestore" || selector.Scope.SpaceID != request.SpaceID || selector.Scope.ProjectID != request.ProjectID || selector.Scope.Environment != request.Environment {
		return out, ErrDetectiveInvalid
	}
	var before shippingOriginalFence
	var blob []byte
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		before, blob, err = s.captureShippingOriginalFence(ctx, tx, actor, request)
		return err
	})
	if err != nil {
		return ShippingEvidenceOpenResponse{}, err
	}
	snapshot := before.Snapshot
	result := snapshot.decoded
	slot, _, _ := result.ResolveRowEvidence(selector)
	out = ShippingEvidenceOpenResponse{Comparison: snapshot.Comparison, Inputs: snapshot.Inputs, Manifest: snapshot.Pinned.Manifest, SavedQuery: append(json.RawMessage(nil), snapshot.Pinned.SavedQuery...), Result: result, SourcePin: snapshot.Pinned.SourcePin, AppliedManifestRef: snapshot.Pinned.Manifest.Ref, QueryRevision: snapshot.Revision, Evidence: &slot, ActorID: snapshot.ActorID}
	originalCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	out.OriginalEvidence, err = shippingReadOriginalEvidence(originalCtx, s.originalLogs, before.Snapshot, blob, selector)
	cancel()
	return s.completeShippingOriginalOpen(ctx, actor, request, before, out, err)
}

// completeShippingOriginalOpen owns completion of the actual outside-transaction
// original read. Parent cancellation precedes the read error; only a successful
// completed read can enter the existing current-rights and unchanged-proof fence.
func (s *DetectiveService) completeShippingOriginalOpen(ctx context.Context, actor string, request ShippingEvidenceOpenRequest, before shippingOriginalFence, prepared ShippingEvidenceOpenResponse, readErr error) (ShippingEvidenceOpenResponse, error) {
	if ctx.Err() != nil {
		return ShippingEvidenceOpenResponse{}, ctx.Err()
	}
	if readErr != nil {
		return ShippingEvidenceOpenResponse{}, readErr
	}
	return s.finishShippingOriginalOpen(ctx, actor, request, before, prepared)
}

// ReadShippingExecution opens the exact retained ordinary execution without a
// row selector. It never grants a slot that the result sidecar does not admit.
func (s *DetectiveService) ReadShippingExecution(ctx context.Context, actor, space, project, environment string, ref apicontract.ExecutionRef) (ShippingEvidenceOpenResponse, error) {
	var out ShippingEvidenceOpenResponse
	if shippingScope(s, actor, space, project, models4datatug.ShippingSourceID) != nil || ref.Validate() != nil || ref.StoreID != models4datatug.FirestoreStoreID || ref.ProjectID != project {
		return out, ErrDetectiveInvalid
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		snapshot, err := s.openShippingPinnedSnapshot(ctx, tx, actor, space, project, environment, ref)
		if err != nil {
			return err
		}
		result := snapshot.decoded
		out = ShippingEvidenceOpenResponse{Comparison: snapshot.Comparison, Inputs: snapshot.Inputs, Manifest: snapshot.Pinned.Manifest, SavedQuery: append(json.RawMessage(nil), snapshot.Pinned.SavedQuery...), Result: result, SourcePin: snapshot.Pinned.SourcePin, AppliedManifestRef: snapshot.Pinned.Manifest.Ref, QueryRevision: snapshot.Revision, ActorID: snapshot.ActorID}
		return nil
	})
	if err != nil {
		return ShippingEvidenceOpenResponse{}, err
	}
	if out.Comparison != nil && ctx.Err() != nil {
		return ShippingEvidenceOpenResponse{}, ctx.Err()
	}
	return out, nil
}

// openShippingPinnedSnapshot is the common current-authorization and exact-held
// proof reader for execution and row-selector transports. No cache or rerun can
// substitute for a missing original snapshot, receipt or current grant.
func (s *DetectiveService) openShippingPinnedSnapshot(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, ref apicontract.ExecutionRef) (shippingPinnedRead, error) {
	access, err := s.detectiveExecutionAccess(ctx, tx, actor, space, project)
	if err != nil {
		return shippingPinnedRead{}, err
	}
	if !shippingEnvironment(access, environment) {
		return shippingPinnedRead{}, ErrDetectiveUnauthorized
	}
	snapshot, found, err := s.readShippingPinnedSnapshot(ctx, tx, actor, space, project, "", environment, ref, access)
	if err != nil {
		return shippingPinnedRead{}, err
	}
	if !found {
		return shippingPinnedRead{}, ErrDetectiveSnapshot
	}
	return snapshot, nil
}
