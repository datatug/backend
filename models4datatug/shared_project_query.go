package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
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
	CloneReadOnly bool `json:"cloneReadOnly,omitempty" firestore:"cloneReadOnly,omitempty"`
	// CloneDefinition preserves source metadata outside the current Core DTO.
	// The effective read overlays current typed fields on this immutable JSON.
	CloneDefinition string                         `json:"cloneDefinition,omitempty" firestore:"cloneDefinition,omitempty"`
	Version         int                            `json:"v" firestore:"v"`
	SpaceID         string                         `json:"spaceID" firestore:"spaceID"`
	ProjectID       string                         `json:"projectID" firestore:"projectID"`
	FolderPath      string                         `json:"folderPath" firestore:"folderPath"`
	QueryID         string                         `json:"queryID" firestore:"queryID"`
	Query           datatug.QueryDefWithFolderPath `json:"query" firestore:"query"`
	Revision        string                         `json:"revision" firestore:"revision"`
	UpdatedAt       time.Time                      `json:"updatedAt" firestore:"updatedAt"`
}

// Validate also hydrates the native SDK's persisted numeric representation,
// after every invariant and the exact complete content revision have passed.
// Public mutation input continues to use Core's strict request validation.
func (q *SharedProjectQuery) Validate() error {
	if q == nil {
		return fmt.Errorf("invalid shared project query")
	}
	if q.CloneDefinition != "" {
		var fields map[string]json.RawMessage
		if len(q.CloneDefinition) > MaxSharedProjectQueryBytes || json.Unmarshal([]byte(q.CloneDefinition), &fields) != nil || fields == nil {
			return fmt.Errorf("invalid cloned query definition")
		}
	}
	query, restored, err := restoreNativeQueryNumbers(q.Query)
	if err != nil || q.Version != 1 || ValidateSharedProjectIdentifier(q.SpaceID) != nil || ValidateSharedProjectIdentifier(q.ProjectID) != nil ||
		query.Validate() != nil || query.ValidateCreationMetadata() != nil || query.ID != q.QueryID || query.FolderPath != q.FolderPath ||
		(restored && q.Revision == "") || q.Revision != SharedProjectQueryRevision(query) || q.UpdatedAt.IsZero() || q.UpdatedAt.Location() != time.UTC {
		return fmt.Errorf("invalid shared project query")
	}
	// Hydrate only after the complete model and immutable content revision agree.
	// Failed validation never changes the caller's model or aliased parameters.
	// Already-typed values keep their existing downstream encoding boundaries.
	if restored {
		q.Query = query
	}
	return nil
}

// Core's JSON codec preserves exact numeric defaults as json.Number. The native
// Firestore SDK persists that string-backed Go type as a string; native integer
// fields also decode to int64, which is outside Core's JSON-facing scalar types.
// Restore only numeric parameter types on a copy. Callers must validate the
// complete candidate and its existing content revision before installing it.
// The boolean distinguishes actual restoration from an already-typed value.
// The public request validators remain unchanged and reject numeric-typed
// string input before it can enter a write.
func restoreNativeQueryNumbers(query datatug.QueryDefWithFolderPath) (datatug.QueryDefWithFolderPath, bool, error) {
	var copied bool
	for i, parameter := range query.Parameters {
		if parameter.Type != "number" && parameter.Type != "integer" && parameter.Type != "bit" {
			continue
		}
		var encoded string
		switch value := parameter.DefaultValue.(type) {
		case string:
			encoded = value
		case int64:
			encoded = strconv.FormatInt(value, 10)
		default:
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(encoded))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return datatug.QueryDefWithFolderPath{}, false, err
		}
		number, ok := value.(json.Number)
		if !ok {
			return datatug.QueryDefWithFolderPath{}, false, fmt.Errorf("invalid native query number")
		}
		if decoder.Decode(&value) != io.EOF {
			return datatug.QueryDefWithFolderPath{}, false, fmt.Errorf("invalid native query number suffix")
		}
		if string(number) != encoded {
			return datatug.QueryDefWithFolderPath{}, false, fmt.Errorf("invalid native query number whitespace")
		}
		if !copied {
			query.Parameters = append(datatug.Parameters(nil), query.Parameters...)
			copied = true
		}
		query.Parameters[i].DefaultValue = number
	}
	return query, copied, nil
}

// ReadJSON retains unknown copied metadata while the typed current fields are
// authoritative. Saving an imported query cannot erase fields a newer source
// declared but the current Core editor does not know about.
func (q SharedProjectQuery) ReadJSON() (json.RawMessage, error) {
	body, err := json.Marshal(q.Query)
	if err != nil || q.CloneDefinition == "" {
		return body, err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal([]byte(q.CloneDefinition), &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("invalid cloned query definition")
	}
	if q.CloneReadOnly {
		for key, value := range map[string]any{"id": q.Query.ID, "folderPath": q.Query.FolderPath, "type": q.Query.Type, "text": q.Query.Text, "createdAt": q.Query.CreatedAt, "structuredBody": q.Query.StructuredBody} {
			fields[key], _ = json.Marshal(value)
		}
		return json.Marshal(fields)
	}
	var removeKnown func(reflect.Type)
	removeKnown = func(t reflect.Type) {
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.Anonymous {
				removeKnown(f.Type)
				continue
			}
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name != "" && name != "-" {
				delete(fields, name)
			}
		}
	}
	removeKnown(reflect.TypeFor[datatug.QueryDefWithFolderPath]())
	var current map[string]json.RawMessage
	// body was just marshaled from this concrete struct, so it is an object.
	_ = json.Unmarshal(body, &current)
	for key, value := range current {
		fields[key] = value
	}
	return json.Marshal(fields)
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

func (r *SharedProjectQuerySaveReceipt) Validate() error {
	if r == nil {
		return fmt.Errorf("invalid shared project query receipt")
	}
	query, restored, err := restoreNativeQueryNumbers(r.Result.Query)
	if err != nil || r.Version != 1 || r.ActorID == "" || ValidateSharedProjectIdentifier(r.SpaceID) != nil ||
		ValidateSharedProjectIdentifier(r.ProjectID) != nil || r.OperationID == "" || r.Kind != "query_save" ||
		!validActivityDigest(r.RequestDigest) || query.Validate() != nil ||
		(restored && r.Result.Revision == "") || r.Result.Revision != SharedProjectQueryRevision(query) ||
		r.CreatedAtUTC.IsZero() || r.CreatedAtUTC.Location() != time.UTC {
		return fmt.Errorf("invalid shared project query receipt")
	}
	if restored {
		r.Result.Query = query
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
