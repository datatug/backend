package facade4datatug

import (
	"context"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestFavoritesRejectCorruptPrivateIndexAndFailedTargetOrGeneration(t *testing.T) {
	for _, mode := range []string{"corrupt index", "missing admission commit", "admission error", "write error", "invalid hosted removal scope", "removal generation read"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			db := sneatcoretesting.NewMemoryDB()
			project := m.FavoriteProject{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "project"}
			item := m.Favorite{Type: "query", ID: "customers", CreatedAt: sharedTestTime}
			if mode == "invalid hosted removal scope" {
				project.Branch = "unsupported-branch"
			}
			facade := NewFacade(db, nil).WithFavoriteTargetAdmission(favoriteTargetFixture)
			selected := true
			if mode == "corrupt index" || mode == "invalid hosted removal scope" || mode == "removal generation read" {
				r, data := m.NewFavoritesRecord("actor", project)
				data.Items[item.Key()] = item
				if mode == "corrupt index" {
					data.ReferenceVersion = 2
				}
				if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
					t.Fatal(err)
				}
				if mode == "corrupt index" {
					if got, err := facade.ReadFavorites(ctx, "actor", project); err == nil || got != nil {
						t.Fatal("corrupt private favorite index read", got, err)
					}
				} else {
					selected = false
				}
			}
			switch mode {
			case "missing admission commit":
				facade = facade.WithFavoriteTargetAdmission(func(context.Context, dal.ReadwriteTransaction, string, m.FavoriteProject, m.Favorite) (func() error, error) {
					return nil, nil
				})
			case "admission error":
				facade = facade.WithFavoriteTargetAdmission(func(context.Context, dal.ReadwriteTransaction, string, m.FavoriteProject, m.Favorite) (func() error, error) {
					return nil, errUsageReader
				})
			case "write error":
				facade.db = sharedQueryWriteFaultDB{DB: db, setErrCollection: "favorites"}
			case "removal generation read":
				facade.db = sharedQueryWriteFaultDB{DB: db, collection: projectLifecycleCollection, err: errUsageReader}
			}
			if got, err := facade.SetFavorite(ctx, "actor", project, item, selected); err == nil || got != nil {
				t.Fatal("failed favorite mutation acknowledged", got, err)
			}
			if mode == "removal generation read" {
				got, err := NewFacade(db, nil).ReadFavorites(ctx, "actor", project)
				if err != nil || len(got) != 1 {
					t.Fatal("failed reference removal persisted", got, err)
				}
			}
		})
	}
}

func TestFavoriteInventoryCancellationAtLoopBoundaryReturnsZero(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	cancelled, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx := &hostedFinalCancelContext{Context: cancelled, at: 2, cancel: cancel}
	if out, err := readHostedFavoriteReferences(ctx, hostedRegistryReadTx{reader: &mockInventoryReader{}}, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20}); err == nil || out != nil {
		t.Fatal("loop cancellation returned favorite inventory", out, err)
	}
}
