package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/dal-go/record"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// Detective records are private descendants of one Space-owned project. The
// host's Firestore rules must deny direct client reads and writes for every
// collection here; all access goes through authenticated HTTPS project grants.
const (
	DetectiveChecksCollection               = "detectiveChecks"
	DetectiveValidatorsCollection           = "detectiveValidators"
	DetectiveQueryValidatorsCollection      = "detectiveQueryValidators"
	DetectiveCasesCollection                = "detectiveCases"
	DetectiveScenariosCollection            = "detectiveScenarios"
	DetectiveRunsCollection                 = "detectiveRuns"
	DetectiveProducedRunsCollection         = "detectiveProducedRuns"
	DetectiveQuerySnapshotsCollection       = "detectiveQuerySnapshots"
	DetectivePinnedQuerySnapshotsCollection = "detectivePinnedQuerySnapshots"
	DetectiveQueryAcceptancesCollection     = "detectiveQueryAcceptances"
	DetectiveRunAcceptancesCollection       = "detectiveRunAcceptances"
	DetectiveCaseEventsCollection           = "detectiveCaseEvents"
	DetectiveCaseRunLinksCollection         = "detectiveCaseRunLinks"
	DetectiveReceiptsCollection             = "detectiveReceipts"
	DetectiveAuditCollection                = "detectiveAudit"
	DetectiveDemoCollection                 = "detectiveDemo"
	DetectiveKnowledgeCollection            = "detectiveKnowledge"
	DetectiveAIProposalsCollection          = "detectiveAIProposals"
	DetectiveIncidentIntentsCollection      = "detectiveIncidentIntents"
	DetectiveIncidentRecordsCollection      = "detectiveIncidentRecords"
	DetectiveIncidentEventsCollection       = "detectiveIncidentEvents"
	DetectiveIncidentReceiptsCollection     = "detectiveIncidentReceipts"
	DetectiveIncidentCountersCollection     = "detectiveIncidentCounters"
	DetectiveProjectsCollection             = "detectiveProjects"
	MaxDetectiveRecordBytes                 = 256 << 10
)

// DetectiveDocument stores one bounded typed resource. Keeping each definition,
// Case and Run under a separate key avoids whole-State lost updates and permits
// direct-ID reads and bounded catalog pages.
type DetectiveDocument struct {
	// WorkItemID marks specialised records whose shared metadata is resolved
	// from the canonical WorkItem. It is immutable after migration.
	WorkSubjects []string  `json:"workSubjects,omitempty" firestore:"workSubjects,omitempty"`
	WorkItemID   string    `json:"workItemId,omitempty" firestore:"workItemId,omitempty"`
	Version      int       `json:"v" firestore:"v"`
	SpaceID      string    `json:"spaceID" firestore:"spaceID"`
	ProjectID    string    `json:"projectID" firestore:"projectID"`
	Kind         string    `json:"kind" firestore:"kind"`
	ID           string    `json:"id" firestore:"id"`
	Revision     int64     `json:"revision" firestore:"revision"`
	Payload      []byte    `json:"payload" firestore:"payload"`
	UpdatedAt    time.Time `json:"updatedAt" firestore:"updatedAt"`
	ExpiresAt    time.Time `json:"expiresAt,omitempty" firestore:"expiresAt,omitempty"`
}

func (d DetectiveDocument) Validate(spaceID, projectID, kind, id string) error {
	if d.Version != 1 || d.SpaceID != spaceID || d.ProjectID != projectID || d.Kind != kind || d.ID != id ||
		ValidateSharedProjectIdentifier(spaceID) != nil || ValidateSharedProjectIdentifier(projectID) != nil ||
		ValidateSharedProjectIdentifier(id) != nil || d.Revision < 1 || len(d.Payload) == 0 ||
		len(d.Payload) > MaxDetectiveRecordBytes || !json.Valid(d.Payload) || d.UpdatedAt.IsZero() || d.UpdatedAt.Location() != time.UTC ||
		(d.Kind == DetectiveQuerySnapshotsCollection && (d.ExpiresAt.IsZero() || d.ExpiresAt.Location() != time.UTC || !d.ExpiresAt.After(d.UpdatedAt))) ||
		(d.Kind != DetectiveQuerySnapshotsCollection && !d.ExpiresAt.IsZero()) {
		return fmt.Errorf("invalid detective record")
	}
	return nil
}

// DetectiveProjectScopeKey binds the normalized store, project and branch to a
// single opaque server-only namespace. The Space remains the outer authority.
func DetectiveProjectScopeKey(storeID, projectID, branch string) string {
	return detectiveOpaqueID("detective-project-scope/1", storeID, projectID, branch)
}

func detectiveProjectKey(spaceID, projectID string) *record.Key {
	return record.NewKeyWithParentAndID(sharedProjectExtensionKey(spaceID), DetectiveProjectsCollection,
		DetectiveProjectScopeKey(FirestoreStoreID, projectID, ""))
}

func NewDetectiveDocumentKey(spaceID, projectID, collection, id string) *record.Key {
	return record.NewKeyWithParentAndID(detectiveProjectKey(spaceID, projectID), collection, id)
}

func NewDetectiveDocumentRecord(spaceID, projectID, collection, id string) (record.Record, *DetectiveDocument) {
	doc := new(DetectiveDocument)
	return record.NewRecordWithData(NewDetectiveDocumentKey(spaceID, projectID, collection, id), doc), doc
}

// DetectiveReceipt binds an idempotent operation to its verified actor, exact
// project, action and canonical request digest. It is committed with the
// resource and audit event, so a response-loss retry cannot replay a mutation.
type DetectiveReceipt struct {
	Version       int       `json:"v" firestore:"v"`
	SpaceID       string    `json:"spaceID" firestore:"spaceID"`
	ProjectID     string    `json:"projectID" firestore:"projectID"`
	ActorID       string    `json:"actorID" firestore:"actorID"`
	OperationID   string    `json:"operationID" firestore:"operationID"`
	Action        string    `json:"action" firestore:"action"`
	RequestDigest string    `json:"requestDigest" firestore:"requestDigest"`
	Response      []byte    `json:"response" firestore:"response"`
	CreatedAt     time.Time `json:"createdAt" firestore:"createdAt"`
}

func NewDetectiveReceiptRecord(spaceID, projectID, actorID, operationID string) (record.Record, *DetectiveReceipt) {
	key := detectiveOpaqueID("receipt", actorID, operationID)
	item := new(DetectiveReceipt)
	return record.NewRecordWithData(NewDetectiveDocumentKey(spaceID, projectID, DetectiveReceiptsCollection, key), item), item
}

func detectiveOpaqueID(parts ...string) string {
	encoded, _ := json.Marshal(parts)
	h := sha256.Sum256(encoded)
	return hex.EncodeToString(h[:])
}

func DetectiveRequestDigest(spaceID, projectID, actorID, action string, payload any) (string, error) {
	binding, err := detective.BindOperation(projectID, actorID, action, "", struct {
		SpaceID string `json:"spaceID"`
		Payload any    `json:"payload"`
	}{spaceID, payload})
	return binding.PayloadDigest, err
}

// MatchesReplay applies Core's scope/actor/action/payload idempotency guard to
// the adapter's private receipt before any stored response can be returned.
func (r DetectiveReceipt) MatchesReplay(spaceID, projectID, actorID, operationID, action, digest string) bool {
	if r.Version != 1 || r.SpaceID != spaceID || r.ProjectID != projectID || r.ActorID != actorID || r.OperationID != operationID || r.Action != action {
		return false
	}
	saved := detective.OperationReceipt{ID: r.OperationID, Project: r.ProjectID, Actor: r.ActorID, Action: r.Action, ResourceVersion: 0, PayloadDigest: r.RequestDigest, At: r.CreatedAt}
	current := detective.OperationBinding{Project: projectID, Actor: actorID, Action: action, PayloadDigest: digest}
	return detective.CheckOperationReplay(saved, current) == nil
}

// Audit contains redacted metadata only. Context/input values, query rows,
// pasted content and credentials are deliberately absent from this type.
type DetectiveAudit struct {
	Version   int                  `json:"v" firestore:"v"`
	SpaceID   string               `json:"spaceID" firestore:"spaceID"`
	ProjectID string               `json:"projectID" firestore:"projectID"`
	Event     detective.AuditEvent `json:"event" firestore:"event"`
}

func NewDetectiveAuditRecord(spaceID, projectID, id string) (record.Record, *DetectiveAudit) {
	item := new(DetectiveAudit)
	return record.NewRecordWithData(NewDetectiveDocumentKey(spaceID, projectID, DetectiveAuditCollection, id), item), item
}

// DemoAdmission is a separate, limited product grant. Paid admission records
// retain their existing meaning and are never synthesized for a free demo.
type DetectiveDemoAdmission struct {
	Version        int       `json:"v" firestore:"v"`
	SpaceID        string    `json:"spaceID" firestore:"spaceID"`
	ProjectID      string    `json:"projectID" firestore:"projectID"`
	ActorID        string    `json:"actorID" firestore:"actorID"`
	TemplateCommit string    `json:"templateCommit" firestore:"templateCommit"`
	Environments   []string  `json:"environments" firestore:"environments"`
	CreatedAt      time.Time `json:"createdAt" firestore:"createdAt"`
}

// RunAcceptance is the durable lease around external execution. It has no
// input values for ordinary runs. Trusted session runs additionally retain the
// immutable private pin; public receipts and audit remain metadata-only. A stale worker
// cannot finalize after another accepted generation takes over.
type DetectiveRunAcceptance struct {
	Root     *DetectiveRootAcceptance `json:"root,omitempty" firestore:"root"`
	Manifest *ShippingAppliedManifest `json:"manifest,omitempty" firestore:"manifest"`
	// SessionFence is trusted native ownership, never decoded from an action.
	SessionFence       *sessioncontext.DetectiveFence    `json:"sessionFence,omitempty" firestore:"sessionFence"`
	SessionPinRedacted bool                              `json:"sessionPinRedacted,omitempty" firestore:"sessionPinRedacted"`
	SessionPin         *sessioncontext.DetectiveInputPin `json:"sessionPin,omitempty" firestore:"sessionPin"`
	ProducedRun        string                            `json:"producedRun,omitempty" firestore:"producedRun"`
	ProducedSnapshots  []string                          `json:"producedSnapshots,omitempty" firestore:"producedSnapshots"`

	Version           int                               `json:"v" firestore:"v"`
	SpaceID           string                            `json:"spaceID" firestore:"spaceID"`
	ProjectID         string                            `json:"projectID" firestore:"projectID"`
	ActorID           string                            `json:"actorID" firestore:"actorID"`
	OperationID       string                            `json:"operationID" firestore:"operationID"`
	RequestDigest     string                            `json:"requestDigest" firestore:"requestDigest"`
	CaseContextDigest string                            `json:"caseContextDigest,omitempty" firestore:"caseContextDigest"`
	AcceptedQueries   map[string]DetectiveAcceptedQuery `json:"acceptedQueries,omitempty" firestore:"acceptedQueries"`
	RunID             string                            `json:"runID" firestore:"runID"`
	Generation        int64                             `json:"generation" firestore:"generation"`
	LeaseUntil        time.Time                         `json:"leaseUntil" firestore:"leaseUntil"`
	Completed         bool                              `json:"completed" firestore:"completed"`
}

type DetectiveAcceptedQuery struct {
	SourcePin *ShippingSourcePin `json:"sourcePin,omitempty" firestore:"sourcePin"`
	Revision  string             `json:"revision" firestore:"revision"`
	JSON      []byte             `json:"json" firestore:"json"`
}

// Hosted query receipts retain a bounded exact result for same-execution
// query-validator overlays. They are private to the creator and project.
type DetectiveQuerySnapshot struct {
	Comparison  *ShippingComparisonAdmission    `json:"comparison,omitempty" firestore:"comparison"`
	Pinned      *ShippingRetainedExecution      `json:"pinned,omitempty" firestore:"pinned"`
	SourcePin   *ShippingSourcePin              `json:"sourcePin,omitempty" firestore:"sourcePin"`
	Version     int                             `json:"v" firestore:"v"`
	ActorID     string                          `json:"actorID" firestore:"actorID"`
	SpaceID     string                          `json:"spaceID" firestore:"spaceID"`
	ProjectID   string                          `json:"projectID" firestore:"projectID"`
	QueryID     string                          `json:"queryID" firestore:"queryID"`
	Environment string                          `json:"environment" firestore:"environment"`
	Revision    string                          `json:"revision" firestore:"revision"`
	Fingerprint string                          `json:"fingerprint" firestore:"fingerprint"`
	Result      []byte                          `json:"result" firestore:"result"`
	Inputs      map[string]detective.InputValue `json:"inputs,omitempty" firestore:"inputs"`
	CreatedAt   time.Time                       `json:"createdAt" firestore:"createdAt"`
	ExpiresAt   time.Time                       `json:"expiresAt" firestore:"expiresAt"`
}

type DetectiveQueryAcceptance struct {
	Comparison    *ShippingComparisonAdmission `json:"comparison,omitempty" firestore:"comparison"`
	Manifest      *ShippingAppliedManifest     `json:"manifest,omitempty" firestore:"manifest"`
	SourcePin     *ShippingSourcePin           `json:"sourcePin,omitempty" firestore:"sourcePin"`
	Version       int                          `json:"v" firestore:"v"`
	ActorID       string                       `json:"actorID" firestore:"actorID"`
	SpaceID       string                       `json:"spaceID" firestore:"spaceID"`
	ProjectID     string                       `json:"projectID" firestore:"projectID"`
	OperationID   string                       `json:"operationID" firestore:"operationID"`
	RequestDigest string                       `json:"requestDigest" firestore:"requestDigest"`
	QueryID       string                       `json:"queryID" firestore:"queryID"`
	Revision      string                       `json:"revision" firestore:"revision"`
	SavedQuery    []byte                       `json:"savedQuery" firestore:"savedQuery"`
	AcceptedAt    time.Time                    `json:"acceptedAt" firestore:"acceptedAt"`
	ExecutionID   string                       `json:"executionID" firestore:"executionID"`
	Generation    int64                        `json:"generation" firestore:"generation"`
	LeaseUntil    time.Time                    `json:"leaseUntil" firestore:"leaseUntil"`
	Completed     bool                         `json:"completed" firestore:"completed"`
}

func NewDetectiveQueryAcceptanceRecord(spaceID, projectID, actorID, operationID string) (record.Record, *DetectiveQueryAcceptance) {
	id := detectiveOpaqueID("query-acceptance/1", actorID, operationID)
	item := new(DetectiveQueryAcceptance)
	return record.NewRecordWithData(NewDetectiveDocumentKey(spaceID, projectID, DetectiveQueryAcceptancesCollection, id), item), item
}

func NewDetectiveRunAcceptanceRecord(spaceID, projectID, actorID, operationID string) (record.Record, *DetectiveRunAcceptance) {
	id := detectiveOpaqueID("run-acceptance/1", actorID, operationID)
	item := new(DetectiveRunAcceptance)
	return record.NewRecordWithData(NewDetectiveDocumentKey(spaceID, projectID, DetectiveRunAcceptancesCollection, id), item), item
}

func NewDetectiveDemoAdmissionRecord(spaceID, projectID string) (record.Record, *DetectiveDemoAdmission) {
	item := new(DetectiveDemoAdmission)
	return record.NewRecordWithData(NewDetectiveDocumentKey(spaceID, projectID, DetectiveDemoCollection, "admission"), item), item
}

type DetectiveDemoCreateReceipt struct {
	Version       int       `json:"v" firestore:"v"`
	ActorID       string    `json:"actorID" firestore:"actorID"`
	SpaceID       string    `json:"spaceID" firestore:"spaceID"`
	ProjectID     string    `json:"projectID" firestore:"projectID"`
	OperationID   string    `json:"operationID" firestore:"operationID"`
	RequestDigest string    `json:"requestDigest" firestore:"requestDigest"`
	CreatedAt     time.Time `json:"createdAt" firestore:"createdAt"`
}

func NewDetectiveDemoCreateReceiptRecord(spaceID, projectID, actorID, operationID string) (record.Record, *DetectiveDemoCreateReceipt) {
	id := detectiveOpaqueID("demo-create/1", actorID, operationID)
	item := new(DetectiveDemoCreateReceipt)
	return record.NewRecordWithData(NewDetectiveDocumentKey(spaceID, projectID, DetectiveDemoCollection, id), item), item
}
