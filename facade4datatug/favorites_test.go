package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestFavoritesIsolationAndIdempotency(t *testing.T) {
	ctx := context.Background()
	f := NewFacade(sneatcoretesting.NewMemoryDB(), nil).WithFavoriteTargetAdmission(favoriteTargetFixture)
	p := m.FavoriteProject{StoreID: "github.com", ProjectID: "repo@org@folder"}
	board := m.Favorite{Type: "board", ID: "northwind"}
	items, e := f.SetFavorite(ctx, "alice", p, board, true)
	if e != nil || len(items) != 1 || items[0].CreatedAt.IsZero() {
		t.Fatalf("save %v %v", items, e)
	}
	at := items[0].CreatedAt
	items, e = f.SetFavorite(ctx, "alice", p, board, true)
	if e != nil || len(items) != 1 || !items[0].CreatedAt.Equal(at) {
		t.Fatalf("duplicate changed record: %v %v", items, e)
	}
	_, e = f.SetFavorite(ctx, "alice", p, m.Favorite{Type: "query", ID: "northwind"}, true)
	if e != nil {
		t.Fatal(e)
	}
	for _, test := range []struct {
		actor   string
		project m.FavoriteProject
	}{
		{"bob", p}, {"alice", m.FavoriteProject{StoreID: p.StoreID, ProjectID: p.ProjectID, Branch: "other"}},
		{"alice", m.FavoriteProject{StoreID: p.StoreID, ProjectID: p.ProjectID, ProjectAPI: "cloud"}},
	} {
		got, e := f.ReadFavorites(ctx, test.actor, test.project)
		if e != nil || len(got) != 0 {
			t.Fatalf("scope leaked: %v %v", got, e)
		}
	}
	items, e = f.SetFavorite(ctx, "alice", p, board, false)
	if e != nil || len(items) != 1 || items[0].Type != "query" {
		t.Fatalf("remove clobbered another type: %v %v", items, e)
	}
	items, e = f.SetFavorite(ctx, "alice", p, board, false)
	if e != nil || len(items) != 1 {
		t.Fatalf("idempotent remove %v %v", items, e)
	}
	if _, e = f.SetFavorite(ctx, "", p, board, true); e == nil {
		t.Fatal("missing actor accepted")
	}
}

type favoritesUnavailableDB struct{ dal.DB }
type favoritesUnavailableTx struct{ dal.ReadwriteTransaction }

func (favoritesUnavailableTx) Get(context.Context, record.Record) error {
	return errors.New("private storage failure")
}
func (db favoritesUnavailableDB) RunReadwriteTransaction(ctx context.Context, work dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return work(ctx, favoritesUnavailableTx{tx})
	}, options...)
}

func (favoritesUnavailableDB) Get(context.Context, record.Record) error {
	return errors.New("private storage failure")
}

func TestFavoritesReadsAndCapacity(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()
	f := NewFacade(db, nil).WithFavoriteTargetAdmission(favoriteTargetFixture)
	p := m.FavoriteProject{StoreID: "github.com", ProjectID: "p"}
	for _, test := range []struct {
		actor   string
		project m.FavoriteProject
	}{{"", p}, {"alice", m.FavoriteProject{}}} {
		if _, err := f.ReadFavorites(ctx, test.actor, test.project); err == nil {
			t.Fatal("invalid read accepted")
		}
	}
	if _, err := NewFacade(favoritesUnavailableDB{db}, nil).ReadFavorites(ctx, "alice", p); err == nil {
		t.Fatal("storage failure hidden")
	}
	if _, err := NewFacade(favoritesUnavailableDB{db}, nil).SetFavorite(ctx, "alice", p, m.Favorite{Type: "board", ID: "b"}, true); err == nil {
		t.Fatal("transaction read failure hidden")
	}
	items, err := f.SetFavorite(ctx, "alice", p, m.Favorite{Type: "board", ID: "absent"}, false)
	if err != nil || len(items) != 0 {
		t.Fatalf("remove absent: %v %v", items, err)
	}
	r, data := m.NewFavoritesRecord("alice", p)
	for i := 0; i < MaxProjectFavorites; i++ {
		item := m.Favorite{Type: "board", ID: fmt.Sprintf("b-%03d", i)}
		data.Items[item.Key()] = item
	}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.SetFavorite(ctx, "alice", p, m.Favorite{Type: "board", ID: "overflow"}, true); !errors.Is(err, ErrFavoriteLimit) {
		t.Fatalf("capacity: %v", err)
	}
	items, err = f.ReadFavorites(ctx, "alice", p)
	if err != nil || len(items) != MaxProjectFavorites || items[0].ID != "b-000" || items[len(items)-1].ID != "b-499" {
		t.Fatalf("bounded sorted read: %d %v", len(items), err)
	}
}

func TestFavoritesRejectInvalidReferences(t *testing.T) {
	f := NewFacade(sneatcoretesting.NewMemoryDB(), nil)
	for _, p := range []m.FavoriteProject{{}, {StoreID: "agent", ProjectID: "p"}, {StoreID: "github", ProjectID: "p", ProjectAPI: "local"}, {StoreID: "github", ProjectID: "p", Branch: "bad\nbranch"}} {
		if _, err := f.SetFavorite(context.Background(), "alice", p, m.Favorite{Type: "board", ID: "b"}, true); err == nil {
			t.Fatalf("accepted %+v", p)
		}
	}
	p := m.FavoriteProject{StoreID: "github", ProjectID: "p"}
	for _, item := range []m.Favorite{{Type: "board"}, {Type: "unknown", ID: "x"}, {Type: "board", ID: "bad\n"}} {
		if _, err := f.SetFavorite(context.Background(), "alice", p, item, true); err == nil {
			t.Fatalf("accepted %+v", item)
		}
	}
}

func TestFavoritesAddsToAnExistingNullItemCollection(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()
	p := m.FavoriteProject{StoreID: "github.com", ProjectID: "legacy"}
	r, data := m.NewFavoritesRecord("alice", p)
	data.Items = nil
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	f := NewFacade(db, nil).WithFavoriteTargetAdmission(favoriteTargetFixture)
	item := m.Favorite{Type: "board", ID: "northwind"}
	items, err := f.SetFavorite(ctx, "alice", p, item, true)
	if err != nil || len(items) != 1 || items[0].ID != item.ID {
		t.Fatalf("add to null collection: %v %v", items, err)
	}
	items, err = f.ReadFavorites(ctx, "alice", p)
	if err != nil || len(items) != 1 || items[0].Type != "board" || items[0].CreatedAt.IsZero() {
		t.Fatalf("persisted null collection repair: %v %v", items, err)
	}
}

// Only persistence/isolation tests use this port double. Production authority
// and generation tests exercise SharedProjectService.PrepareFavoriteTarget.
func favoriteTargetFixture(ctx context.Context, _ dal.ReadwriteTransaction, _ string, _ m.FavoriteProject, _ m.Favorite) (func() error, error) {
	return func() error { return ctx.Err() }, nil
}
