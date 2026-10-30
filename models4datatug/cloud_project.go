package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/dal-go/record"
)

// ProjectConnectionSavesCollection holds save_connection operation receipts
// under the project document.
const ProjectConnectionSavesCollection = "connectionSaves"

// IsCloudProject reports whether the project was created by
// create_cloud_project: only that command sets the own connection catalog.
func (p *Project) IsCloudProject() bool {
	return p != nil && p.ConnectionCatalog == ConnectionCatalogOwn
}

// SpaceProjectBriefKey is the key of a Space project's brief in a user's
// DataTug index. It includes the Space id, so equal project ids from two
// Spaces cannot collide; ':' never occurs in either id.
func SpaceProjectBriefKey(spaceID, projectID string) string {
	return spaceID + ":" + projectID
}

// ProjectConnectionSaveResult is the response of save_connection, stored in
// its receipt so an identical retry returns it unchanged.
type ProjectConnectionSaveResult struct {
	ConnectionID        string `json:"connectionID" firestore:"connectionID"`
	ConnectionsRevision int64  `json:"connectionsRevision" firestore:"connectionsRevision"`
}

// ProjectConnectionSaveReceipt is immutable save_connection command evidence.
type ProjectConnectionSaveReceipt struct {
	Version       int                         `json:"v" firestore:"v"`
	ActorID       string                      `json:"actorID" firestore:"actorID"`
	SpaceID       string                      `json:"spaceID" firestore:"spaceID"`
	ProjectID     string                      `json:"projectID" firestore:"projectID"`
	OperationID   string                      `json:"operationID" firestore:"operationID"`
	RequestDigest string                      `json:"requestDigest" firestore:"requestDigest"`
	Result        ProjectConnectionSaveResult `json:"result" firestore:"result"`
	CreatedAt     time.Time                   `json:"createdAt" firestore:"createdAt"`
}

// ProjectConnectionSaveDigest freezes every save_connection payload field.
func ProjectConnectionSaveDigest(actorID, spaceID, projectID, operationID, ifMatch, demoDB string) string {
	b, _ := json.Marshal([7]string{"project-connection-save/1", actorID, spaceID, projectID, operationID, ifMatch, demoDB})
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:])
}

// NewProjectConnectionSaveReceiptRecord keys a receipt by actor and
// operation id under spaces/{spaceID}/ext/datatug/projects/{projectID}.
func NewProjectConnectionSaveReceiptRecord(spaceID, projectID, actorID, operationID string) (record.Record, *ProjectConnectionSaveReceipt) {
	identity, _ := json.Marshal([3]string{"project-connection-operation/1", actorID, operationID})
	digest := sha256.Sum256(identity)
	projectRecord, _ := NewSharedProjectRecord(spaceID, projectID)
	receipt := new(ProjectConnectionSaveReceipt)
	key := record.NewKeyWithParentAndID(projectRecord.Key(), ProjectConnectionSavesCollection, hex.EncodeToString(digest[:]))
	return record.NewRecordWithData(key, receipt), receipt
}
