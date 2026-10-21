package quicksearch4datatug

import (
	"context"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"testing"
)

func TestQuickSearchDALStoreSurvivesServiceRestart(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	store := DALStore{DB: db}
	ctx := context.Background()
	if e := store.Update(ctx, "partition", func(st *State) error {
		st.Phase = "deleting"
		st.Lease = "old-writer"
		st.Collections = []string{"candidate"}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	restarted := DALStore{DB: db}
	st, e := restarted.Read(ctx, "partition")
	if e != nil || st.Lease != "old-writer" || len(st.Collections) != 1 {
		t.Fatal(st, e)
	}
	if e = restarted.Update(ctx, "partition", func(st *State) error { st.Generation++; return nil }); e != nil {
		t.Fatal(e)
	}
	st, e = store.Read(ctx, "partition")
	if e != nil || st.Generation != 1 {
		t.Fatal(st, e)
	}
}
