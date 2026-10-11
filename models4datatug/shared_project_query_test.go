package models4datatug

import (
	"strings"
	"testing"
	"time"

	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func modelSharedQuery() datatug.QueryDefWithFolderPath {
	return datatug.QueryDefWithFolderPath{FolderPath: "~", QueryDef: datatug.QueryDef{
		ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: "customers", Title: "Customers"}},
		Type:        datatug.QueryTypeSQL, Text: "SELECT CustomerId FROM chinook.Customer", ConnectionID: "chinook-sqlite",
	}}
}

func TestSharedProjectQueryRevisionBindsExactDefinitionAndScopeKeys(t *testing.T) {
	query := modelSharedQuery()
	revision := SharedProjectQueryRevision(query)
	changed := query
	changed.Text += " LIMIT 1"
	if revision == "" || revision == SharedProjectQueryRevision(changed) || !strings.HasPrefix(revision, "q1-") {
		t.Fatal("revision did not bind query contents")
	}
	first, _ := NewSharedProjectQueryRecord("space-a", "project", "~", "customers")
	otherSpace, _ := NewSharedProjectQueryRecord("space-b", "project", "~", "customers")
	otherProject, _ := NewSharedProjectQueryRecord("space-a", "other-project", "~", "customers")
	if first.Key().String() == otherSpace.Key().String() || first.Key().String() == otherProject.Key().String() {
		t.Fatal("query record key escaped its Space/project parent")
	}
}

func TestSharedProjectQueryReceiptValidatesResultRevisionAndScope(t *testing.T) {
	query := modelSharedQuery()
	request := dto.SaveQueryRequest{
		ProjectRef:  dto.ProjectRef{StoreID: FirestoreStoreID, ProjectID: "project"},
		OperationID: "save-query-1", IfNoneMatch: true, Query: query,
	}
	digest, err := SharedProjectQueryRequestDigest("space", request)
	if err != nil {
		t.Fatal(err)
	}
	receipt := SharedProjectQuerySaveReceipt{
		Version: 1, ActorID: "actor", SpaceID: "space", ProjectID: "project", OperationID: request.OperationID,
		Kind: "query_save", RequestDigest: digest,
		Result:       dto.SaveQueryResponse{Query: query, Revision: SharedProjectQueryRevision(query)},
		CreatedAtUTC: time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC),
	}
	if err := receipt.Validate(); err != nil {
		t.Fatalf("valid receipt rejected: %v", err)
	}
	tampered := receipt
	tampered.Result.Revision = "q1-tampered"
	if err := tampered.Validate(); err == nil {
		t.Fatal("receipt accepted a result whose revision does not bind the stored query")
	}
	first, _ := NewSharedProjectQuerySaveReceiptRecord("space", "project", "actor", request.OperationID)
	otherActor, _ := NewSharedProjectQuerySaveReceiptRecord("space", "project", "other-actor", request.OperationID)
	otherSpace, _ := NewSharedProjectQuerySaveReceiptRecord("other-space", "project", "actor", request.OperationID)
	if first.Key().String() == otherActor.Key().String() || first.Key().String() == otherSpace.Key().String() {
		t.Fatal("receipt key escaped actor/Space scope")
	}
}
