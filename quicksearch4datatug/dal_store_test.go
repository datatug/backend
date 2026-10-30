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

// The DAL store and FirestoreStore (project-search recovery) share one document,
// under the approved ext/datatug root.
func TestQuickSearchStateKeyIsUnderDataTugExtension(t *testing.T) {
	if got := StateKey("scope").String(); got != "ext/datatug/projectQuickSearch/scope" {
		t.Fatalf("state key = %s", got)
	}
	rec, _ := stateRecord("scope")
	if got := rec.Key().String(); got != StateKey("scope").String() {
		t.Fatalf("state record key = %s", got)
	}
}
