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
		CreatedAt:   "2026-10-01T00:00:00Z",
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

func TestSharedProjectQuery_Validate(t *testing.T) {
	q := modelSharedQuery()
	now := time.Now().UTC()
	spq := SharedProjectQuery{
		Version:    1,
		SpaceID:    "space-a",
		ProjectID:  "proj-a",
		FolderPath: "~",
		QueryID:    "customers",
		Query:      q,
		Revision:   SharedProjectQueryRevision(q),
		UpdatedAt:  now,
	}
	if err := spq.Validate(); err != nil {
		t.Fatalf("valid query rejected: %v", err)
	}

	for name, mutate := range map[string]func(*SharedProjectQuery){
		"version":             func(v *SharedProjectQuery) { v.Version = 0 },
		"spaceID":             func(v *SharedProjectQuery) { v.SpaceID = "invalid space!" },
		"projectID":           func(v *SharedProjectQuery) { v.ProjectID = "invalid proj!" },
		"query invalid":       func(v *SharedProjectQuery) { v.Query.ID = "" },
		"queryID mismatch":    func(v *SharedProjectQuery) { v.QueryID = "other" },
		"folderPath mismatch": func(v *SharedProjectQuery) { v.FolderPath = "other" },
		"revision mismatch":   func(v *SharedProjectQuery) { v.Revision = "bad-rev" },
		"updated zero":        func(v *SharedProjectQuery) { v.UpdatedAt = time.Time{} },
		"updated non-UTC":     func(v *SharedProjectQuery) { v.UpdatedAt = time.Now().In(time.FixedZone("EST", -5*3600)) },
	} {
		t.Run(name, func(t *testing.T) {
			copy := spq
			mutate(&copy)
			if err := copy.Validate(); err == nil {
				t.Fatalf("expected error for %s, got nil", name)
			}
		})
	}
}

func TestSharedProjectQuery_ErrorPaths(t *testing.T) {
	badQuery := modelSharedQuery()
	badQuery.Parameters = datatug.Parameters{{ID: "p1", DefaultValue: make(chan int)}}
	rev := SharedProjectQueryRevision(badQuery)
	if rev != "" {
		t.Fatalf("expected empty revision for unmarshalable query, got %s", rev)
	}

	req := dto.SaveQueryRequest{Query: badQuery}
	_, err := SharedProjectQueryRequestDigest("space", req)
	if err == nil {
		t.Fatal("expected error from PayloadDigest for unmarshalable query")
	}
}
