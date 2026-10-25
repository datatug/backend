package facade4datatug

import (
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
	"time"
)

// shippingComponentRecordCodec is private to this service and contains only
// serialization/record-construction boundaries. It grants no project or source
// authority and is not accepted from an HTTP request or host configuration.
// Tests can make these existing boundaries fail without replacing authorization.
type shippingComponentRecordCodec struct {
	marshal     func(any) ([]byte, error)
	digest      func(string, string, string, string, any) (string, error)
	queryValue  func(string, string, datatug.QueryDefWithFolderPath, time.Time) models4datatug.SharedProjectQuery
	checkValue  func(string, string, detective.Check, []byte, time.Time) models4datatug.DetectiveDocument
	encodeCheck func(any) ([]byte, error)
	items       func(dal.ReadSession, string, string) (*dalgostore.ProjectStore, error)
}

func (s *DetectiveService) shippingComponentCodec() shippingComponentRecordCodec {
	if s.componentCodec != nil {
		return *s.componentCodec
	}
	return shippingComponentRecordCodec{marshal: json.Marshal, digest: models4datatug.DetectiveRequestDigest, queryValue: componentQueryValue, checkValue: componentCheckValue, encodeCheck: detectiveJSON, items: assetItemsStore}
}
func componentQueryValue(space, project string, query datatug.QueryDefWithFolderPath, at time.Time) models4datatug.SharedProjectQuery {
	query.CreatedAt = at.UTC().Format(time.RFC3339Nano)
	return models4datatug.SharedProjectQuery{Version: 1, SpaceID: space, ProjectID: project, FolderPath: query.FolderPath, QueryID: query.ID, Query: query, Revision: models4datatug.SharedProjectQueryRevision(query), UpdatedAt: at}
}
func componentCheckValue(space, project string, check detective.Check, payload []byte, at time.Time) models4datatug.DetectiveDocument {
	return models4datatug.DetectiveDocument{Version: 1, SpaceID: space, ProjectID: project, Kind: models4datatug.DetectiveChecksCollection, ID: check.ID, Revision: 1, Payload: payload, UpdatedAt: at}
}
