package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/dal-go/record"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

const (
	SharedProjectQueriesCollection       = "queries"
	SharedProjectQueryReceiptsCollection = "querySaveReceipts"
	MaxSharedProjectQueryBytes           = 512 << 10
)

// SharedProjectQuery stores a complete query definition atomically. Unlike a
// Git-backed project it has no branch; Revision is an opaque content revision.
type SharedProjectQuery struct {
	Version    int                            `json:"v" firestore:"v"`
	SpaceID    string                         `json:"spaceID" firestore:"spaceID"`
	ProjectID  string                         `json:"projectID" firestore:"projectID"`
	FolderPath string                         `json:"folderPath" firestore:"folderPath"`
	QueryID    string                         `json:"queryID" firestore:"queryID"`
	Query      datatug.QueryDefWithFolderPath `json:"query" firestore:"query"`
	Revision   string                         `json:"revision" firestore:"revision"`
	UpdatedAt  time.Time                      `json:"updatedAt" firestore:"updatedAt"`
}

func (q SharedProjectQuery) Validate() error {
	if q.Version != 1 || ValidateSharedProjectIdentifier(q.SpaceID) != nil || ValidateSharedProjectIdentifier(q.ProjectID) != nil ||
		q.Query.Validate() != nil || q.Query.ValidateCreationMetadata() != nil || q.Query.ID != q.QueryID || q.Query.FolderPath != q.FolderPath ||
		q.Revision != SharedProjectQueryRevision(q.Query) || q.UpdatedAt.IsZero() || q.UpdatedAt.Location() != time.UTC {
		return fmt.Errorf("invalid shared project query")
	}
	return nil
}

// SharedProjectQueryRevision returns a content-derived opaque revision for the
// exact Core query DTO persisted by the Firestore adapter.
func SharedProjectQueryRevision(query datatug.QueryDefWithFolderPath) string {
	encoded, err := json.Marshal(query)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(encoded)
	return "q1-" + hex.EncodeToString(digest[:])
}

func sharedProjectQueryKey(spaceID, projectID, folderPath, queryID string) *record.Key {
	projectRecord, _ := NewSharedProjectRecord(spaceID, projectID)
	identity, _ := json.Marshal([3]string{folderPath, queryID, "datatug-query/1"})
	digest := sha256.Sum256(identity)
	return record.NewKeyWithParentAndID(projectRecord.Key(), SharedProjectQueriesCollection, hex.EncodeToString(digest[:]))
}

func NewSharedProjectQueryRecord(spaceID, projectID, folderPath, queryID string) (record.Record, *SharedProjectQuery) {
	query := new(SharedProjectQuery)
	return record.NewRecordWithData(sharedProjectQueryKey(spaceID, projectID, folderPath, queryID), query), query
}

// SharedProjectQuerySaveReceipt is immutable idempotency evidence. Space and
// project are separate fields so a receipt cannot be rebound across scopes.
type SharedProjectQuerySaveReceipt struct {
	Version       int                   `json:"v" firestore:"v"`
	ActorID       string                `json:"actorID" firestore:"actorID"`
	SpaceID       string                `json:"spaceID" firestore:"spaceID"`
	ProjectID     string                `json:"projectID" firestore:"projectID"`
	OperationID   string                `json:"operationID" firestore:"operationID"`
	Kind          string                `json:"kind" firestore:"kind"`
	RequestDigest string                `json:"requestDigest" firestore:"requestDigest"`
	Result        dto.SaveQueryResponse `json:"result" firestore:"result"`
	CreatedAtUTC  time.Time             `json:"createdAtUTC" firestore:"createdAtUTC"`
}

func (r SharedProjectQuerySaveReceipt) Validate() error {
	if r.Version != 1 || r.ActorID == "" || ValidateSharedProjectIdentifier(r.SpaceID) != nil ||
		ValidateSharedProjectIdentifier(r.ProjectID) != nil || r.OperationID == "" || r.Kind != "query_save" ||
		!validActivityDigest(r.RequestDigest) || r.Result.Query.Validate() != nil ||
		r.Result.Revision != SharedProjectQueryRevision(r.Result.Query) ||
		r.CreatedAtUTC.IsZero() || r.CreatedAtUTC.Location() != time.UTC {
		return fmt.Errorf("invalid shared project query receipt")
	}
	return nil
}

func NewSharedProjectQuerySaveReceiptRecord(spaceID, projectID, actorID, operationID string) (record.Record, *SharedProjectQuerySaveReceipt) {
	identity, _ := json.Marshal([4]string{"shared-query-operation/1", actorID, spaceID, operationID})
	digest := sha256.Sum256(identity)
	projectRecord, _ := NewSharedProjectRecord(spaceID, projectID)
	receipt := new(SharedProjectQuerySaveReceipt)
	key := record.NewKeyWithParentAndID(projectRecord.Key(), SharedProjectQueryReceiptsCollection, hex.EncodeToString(digest[:]))
	return record.NewRecordWithData(key, receipt), receipt
}

func SharedProjectQueryRequestDigest(spaceID string, request dto.SaveQueryRequest) (string, error) {
	payloadDigest, err := request.PayloadDigest()
	if err != nil {
		return "", err
	}
	encoded, _ := json.Marshal([3]string{"shared-query-save/1", spaceID, payloadDigest})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}
