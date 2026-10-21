package quicksearch4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"testing"
	"time"
)

type deniedStateDB struct{ dal.DB }

func (d deniedStateDB) Get(context.Context, record.Record) error { return errors.New("store denied") }
func (d deniedStateDB) RunReadwriteTransaction(ctx context.Context, fn dal.RWTxWorker, options ...dal.TransactionOption) error {
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return fn(ctx, deniedStateTx{tx}) }, options...)
}

type deniedStateTx struct{ dal.ReadwriteTransaction }

func (deniedStateTx) Get(context.Context, record.Record) error {
	return errors.New("transaction read denied")
}
func TestQuickSearchDALStoreFailureBoundaries(t *testing.T) {
	ctx := context.Background()
	empty := DALStore{}
	if _, e := empty.Read(ctx, "scope"); e != ErrUnavailable {
		t.Fatal(e)
	}
	if e := empty.Update(ctx, "scope", func(*State) error { return nil }); e != ErrUnavailable {
		t.Fatal(e)
	}
	db := sneatcoretesting.NewMemoryDB()
	store := DALStore{DB: db}
	if st, e := store.Read(ctx, "missing"); e != nil || st.Generation != 0 {
		t.Fatal(st, e)
	}
	failed := DALStore{DB: deniedStateDB{db}}
	if _, e := failed.Read(ctx, "scope"); e != ErrUnavailable {
		t.Fatal(e)
	}
	if e := failed.Update(ctx, "scope", func(*State) error { return nil }); e != ErrUnavailable {
		t.Fatal(e)
	}
	if e := store.Update(ctx, "scope", func(*State) error { return ErrConflict }); e != ErrConflict {
		t.Fatal(e)
	}
	if e := store.Update(ctx, "scope", func(st *State) error { st.ConsentAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC); return nil }); e != ErrUnavailable {
		t.Fatal(e)
	}
	rec, data := stateRecord("corrupt")
	data.State = []byte("broken")
	if e := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Insert(ctx, rec) }); e != nil {
		t.Fatal(e)
	}
	if e := store.Update(ctx, "corrupt", func(*State) error { return nil }); e != ErrUnavailable {
		t.Fatal(e)
	}
}
func TestQuickSearchCanonicalProjectionFallbacks(t *testing.T) {
	if d := NamedDocument("query", "folder/query", "", nil, Reference{ObjectID: "query"}); d.Name != "query" {
		t.Fatal(d)
	}
	if d := NamedDocument("query", "fallback", "", nil, Reference{}); d.Name != "fallback" {
		t.Fatal(d)
	}
	if _, e := NamedDocumentJSON("query", "q", []byte("bad"), Reference{}); e != ErrDenied {
		t.Fatal(e)
	}
	d, e := NamedDocumentJSON("query", "q", []byte(`{"title":"Customers","tags":[" sale ","sale",7,""]}`), Reference{ObjectID: "q"})
	if e != nil || len(d.Tags) != 1 || d.Tags[0] != "sale" {
		t.Fatal(d, e)
	}
	if len(RawTags(nil)) != 0 {
		t.Fatal("invalid tags accepted")
	}
	if d = SchemaDocument("chinook", "", "dbo", "Customers", "", "table", nil); d.SourceName != "chinook" {
		t.Fatal(d)
	}
}
