package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
)

func TestHostedOrdinaryQueryReplayCannotResurrectDeletedSnapshotRows(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	executor := new(detectiveFixtureExecutor)
	service, err := NewDetectiveService(project, executor)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "retention-demo"})
	if err != nil {
		t.Fatal(err)
	}
	request := HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "retention-query", QueryID: "hosted/chinook-customer-preview", Environment: "demo"}
	first, err := service.RunSavedQuery(ctx, "actor", request)
	if err != nil || first.Result.Execution == nil || len(first.Result.Recordset.Rows) != 1 {
		t.Fatalf("first query: %+v %v", first, err)
	}
	if err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		r, receipt := models4datatug.NewDetectiveReceiptRecord(ref.SpaceID, ref.ProjectID, "actor", request.OperationID)
		if err := tx.Get(txCtx, r); err != nil {
			return err
		}
		var durable HostedQueryRunResponse
		if err := json.Unmarshal(receipt.Response, &durable); err != nil {
			return err
		}
		if len(durable.Result.Recordset.Rows) != 0 {
			return fmt.Errorf("permanent operation receipt retained full query rows")
		}
		snapshotRecord, snapshot := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveQuerySnapshotsCollection, first.Result.Execution.ExecutionID)
		if err := tx.Get(txCtx, snapshotRecord); err != nil {
			return err
		}
		var payload models4datatug.DetectiveQuerySnapshot
		if err := json.Unmarshal(snapshot.Payload, &payload); err != nil {
			return err
		}
		var topLevel map[string]json.RawMessage
		encoded, err := json.Marshal(snapshot)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(encoded, &topLevel); err != nil {
			return err
		}
		var expiresAt time.Time
		if err := json.Unmarshal(topLevel["expiresAt"], &expiresAt); err != nil || !expiresAt.Equal(payload.ExpiresAt) {
			return fmt.Errorf("snapshot has no top-level Firestore TTL field matching its payload")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Firestore's managed TTL sweep is asynchronous and absent from the emulator.
	// Deleting its exact snapshot document models physical expiry without removing
	// the permanent operation identity or acceptance record.
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveQuerySnapshotsCollection, first.Result.Execution.ExecutionID)
		return tx.Delete(txCtx, r.Key())
	}); err != nil {
		t.Fatal(err)
	}
	replayed, replayErr := service.RunSavedQuery(ctx, "actor", request)
	if executor.calls != 1 {
		t.Fatalf("expired operation re-executed source %d times", executor.calls)
	}
	if replayErr == nil && len(replayed.Result.Recordset.Rows) != 0 {
		t.Fatal("completed operation replay resurrected physically deleted result rows")
	}
}
