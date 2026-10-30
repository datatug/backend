package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-core/pkg/dto"
)

// EnvironmentOperation is private actor-bound evidence. Expiry changes replay
// status; the record is retained as a tombstone for the lifetime of the project.
type EnvironmentExpectedFile struct {
	OID  string
	Mode string
	Size int64
}
type EnvironmentOperation struct {
	ExpectedTree  map[string]EnvironmentExpectedFile `json:"expectedTree,omitempty" firestore:"expectedTree,omitempty"`
	Version       int                                `json:"v" firestore:"v"`
	ActorID       string                             `json:"actorID" firestore:"actorID"`
	Scope         dto.EnvironmentScope               `json:"scope" firestore:"scope"`
	Binding       string                             `json:"binding" firestore:"binding"`
	Result        dto.EnvironmentOperationResult     `json:"result" firestore:"result"`
	ExpectedHead  string                             `json:"expectedHead,omitempty" firestore:"expectedHead,omitempty"`
	CommittedHead string                             `json:"committedHead,omitempty" firestore:"committedHead,omitempty"`
	Changes       map[string][]byte                  `json:"changes,omitempty" firestore:"changes,omitempty"`
	ProofCursor   string                             `json:"proofCursor,omitempty" firestore:"proofCursor,omitempty"`
}

func NewEnvironmentOperationRecord(actorID, operationID string) (record.Record, *EnvironmentOperation) {
	// Reuse the existing server-private evidence root, denied by the owning
	// Firestore rules even with forged membership fields. A versioned hash
	// domain separates these records from query saves.
	data, _ := json.Marshal([3]string{"environment-operation/1", actorID, operationID})
	digest := sha256.Sum256(data)
	key := record.NewKeyWithParentAndID(GlobalExtensionKey(), "githubQueryOperations", hex.EncodeToString(digest[:]))
	value := new(EnvironmentOperation)
	return record.NewRecordWithData(key, value), value
}

// SharedEnvironmentMetadata projects only the safe, transactionally maintained
// fields on the project root; callers patch these fields instead of replacing it.
type SharedEnvironmentMetadata struct {
	EnvironmentOrder      []string               `json:"environmentOrder" firestore:"environmentOrder"`
	EnvironmentGeneration int64                  `json:"environmentGeneration" firestore:"environmentGeneration"`
	EnvironmentIndex      []dto.EnvironmentBrief `json:"environmentIndex" firestore:"environmentIndex"`
}

func NewSharedEnvironmentMetadataRecord(spaceID, projectID string) (record.Record, *SharedEnvironmentMetadata) {
	root, _ := NewSharedProjectRecord(spaceID, projectID)
	value := new(SharedEnvironmentMetadata)
	return record.NewRecordWithData(root.Key(), value), value
}
