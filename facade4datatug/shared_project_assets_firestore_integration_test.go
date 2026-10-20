//go:build integration

package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
)

// Runs only in the existing integration harness against an explicitly supplied
// emulator. This test does not launch a process or claim production admission.
func TestSharedAssetsFirestoreConcurrentCapacityAndReadOrdering(t *testing.T) {
	_, _, _, ctx, s, ref := detectiveAIFirestoreFixture(t)
	assetAssert.NoError(t, s.ConfigureBuiltinDemoAndPaidEnvironments(paidEnvironmentFixture{}))
	request := func(id string) dto.SaveBoardRequest {
		b := datatug.Board{}
		b.ID = id
		b.Title = "Capacity board"
		if id == "seed-000" {
			q := embeddedDemoQueries()[0]
			b.Rows = datatug.BoardRows{{Cards: datatug.BoardCards{{ID: "saved-demo-query", Widget: &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: q.FolderPath + "/" + q.ID}}}}}}}
		}
		return dto.SaveBoardRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: ref.ProjectID}, Environment: "demo", OperationID: "save-" + id, IfNoneMatch: true}, Board: b}
	}
	for i := 0; i < dalgostore.MaxProjectAssets-1; i++ {
		if _, err := s.SaveProjectBoard(ctx, "actor", ref.SpaceID, request(fmt.Sprintf("seed-%03d", i))); err != nil {
			t.Fatal(err)
		}
	}
	detail, err := s.ReadProjectBoard(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo", "seed-000")
	assetAssert.NoError(t, err)
	replay, err := s.SaveProjectBoard(ctx, "actor", ref.SpaceID, request("seed-000"))
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, detail.Revision, replay.Revision)
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"concurrent-a", "concurrent-b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			<-start
			_, err := s.SaveProjectBoard(ctx, "actor", ref.SpaceID, request(id))
			results <- err
		}(id)
	}
	close(start)
	wg.Wait()
	close(results)
	success, capacity := 0, 0
	for err := range results {
		switch {
		case err == nil:
			success++
		case errors.Is(err, ErrDetectiveCapacity):
			capacity++
		default:
			t.Fatalf("unexpected concurrent result: %v", err)
		}
	}
	if success != 1 || capacity != 1 {
		t.Fatalf("success=%d capacity=%d", success, capacity)
	}
	boards, err := s.ListProjectBoards(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo")
	if err != nil || len(boards) != dalgostore.MaxProjectAssets {
		t.Fatalf("capacity persisted=%d: %v", len(boards), err)
	}
	// The native adapter must route queries through the active transaction:
	// Firestore refuses all reads after the transaction's first write.
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		store, err := assetItemsStore(tx, ref.SpaceID, ref.ProjectID)
		if err != nil {
			return err
		}
		b := request("seed-000").Board
		b.Title = "Must rollback"
		if err = store.SaveBoard(ctx, &b); err != nil {
			return err
		}
		_, err = store.LoadBoards(ctx)
		return err
	})
	if err == nil {
		t.Fatal("Firestore query executed outside the write transaction")
	}
	saved, err := s.ReadProjectBoard(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo", "seed-000")
	if err != nil || saved.Board.Title != "Capacity board" {
		t.Fatalf("read-order failure did not rollback: %+v %v", saved, err)
	}
	contact, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef(ref.SpaceID, "owner-contact"))
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, contact.Key(), []update.Update{update.ByFieldName("active", false)})
	}))
	_, err = s.ReadProjectBoard(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo", "seed-000")
	assetAssert.Error(t, err)
	_, err = s.ListProjectBoards(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo")
	assetAssert.Error(t, err)
	_, err = s.SaveProjectBoard(ctx, "actor", ref.SpaceID, request("seed-000"))
	assetAssert.Error(t, err)

}
