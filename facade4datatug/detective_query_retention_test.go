package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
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
	for _, test := range []struct {
		name      string
		mutate    func(*models4datatug.DetectiveReceipt)
		wantError error
	}{
		{"malformed response", func(receipt *models4datatug.DetectiveReceipt) { receipt.Response = []byte(`{invalid`) }, ErrDetectiveConflict},
		{"swapped execution", func(receipt *models4datatug.DetectiveReceipt) {
			var saved HostedQueryRunResponse
			if err := json.Unmarshal(receipt.Response, &saved); err != nil {
				t.Fatal(err)
			}
			saved.Result.Execution = &apicontract.ExecutionRef{StoreID: "firestore", ProjectID: ref.ProjectID, ExecutionID: "query-forged"}
			receipt.Response, _ = json.Marshal(saved)
		}, ErrDetectiveConflict},
		{"forged fingerprint", func(receipt *models4datatug.DetectiveReceipt) {
			var saved HostedQueryRunResponse
			if err := json.Unmarshal(receipt.Response, &saved); err != nil {
				t.Fatal(err)
			}
			saved.ResultFingerprint = "forged"
			receipt.Response, _ = json.Marshal(saved)
		}, ErrDetectiveSnapshot},
	} {
		t.Run(test.name, func(t *testing.T) {
			var original []byte
			setResponse := func(mutate func(*models4datatug.DetectiveReceipt)) {
				t.Helper()
				if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
					r, receipt := models4datatug.NewDetectiveReceiptRecord(ref.SpaceID, ref.ProjectID, "actor", request.OperationID)
					if err := tx.Get(txCtx, r); err != nil {
						return err
					}
					if original == nil {
						original = append([]byte(nil), receipt.Response...)
					}
					mutate(receipt)
					return tx.Set(txCtx, r)
				}); err != nil {
					t.Fatal(err)
				}
			}
			setResponse(test.mutate)
			if replay, err := service.RunSavedQuery(ctx, "actor", request); err != test.wantError || len(replay.Result.Recordset.Rows) != 0 || executor.calls != 1 {
				t.Fatalf("forged durable receipt replayed: %+v %v calls=%d", replay, err, executor.calls)
			}
			setResponse(func(receipt *models4datatug.DetectiveReceipt) { receipt.Response = original })
		})
	}
	originalNow := service.now
	service.now = func() time.Time { return originalNow().Add(hostedSnapshotTTL + time.Second) }
	if replay, err := service.RunSavedQuery(ctx, "actor", request); err == nil || len(replay.Result.Recordset.Rows) != 0 || executor.calls != 1 {
		t.Fatalf("expired operation replay resurrected or re-executed rows: %+v %v calls=%d", replay, err, executor.calls)
	}
	service.now = originalNow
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
