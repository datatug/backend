package facade4datatug

import (
	"context"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

func TestFavoriteReferenceInventoryRejectsPartialReaderAndOwnedSchema(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	project := m.FavoriteProject{StoreID: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project}
	item := m.Favorite{Type: "query", ID: "customers", CreatedAt: sharedTestTime}
	data := m.Favorites{Project: project, Items: map[string]m.Favorite{item.Key(): item}}
	r, _ := m.NewFavoritesRecord("owner", project)
	valid := hostedNeutralRow(t, r.Key(), data)
	modes := []string{"open", "next", "close", "cancel before", "cancel during", "document budget", "byte budget", "neutral budget", "nil row", "wrong data", "nil map", "nested owner", "wrong user root", "invalid user", "numeric ID", "duplicate", "unknown member", "unencodable owned value", "wrong project key", "branch alias", "invalid item identity", "foreign project"}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			budget := projectUsageReadBudget{Documents: 100, Bytes: 16 << 20}
			reader := &mockInventoryReader{rows: []record.Record{valid}}
			tx := hostedRegistryReadTx{reader: reader}
			raw := map[string]any{}
			for k, v := range *valid.Data().(*map[string]any) {
				raw[k] = v
			}
			key := valid.Key()
			switch mode {
			case "open":
				tx.err = errUsageReader
			case "next":
				reader.nextErr = errUsageReader
			case "close":
				reader.closeErr = errUsageReader
			case "cancel before":
				cancel()
			case "cancel during":
				tx.reader = hostedCancelReader{reader, cancel}
			case "document budget":
				budget.Documents = 0
			case "byte budget":
				budget.Bytes = 1
			case "neutral budget":
				budget.Bytes = len(key.String()) + 128
			case "nil row":
				reader.rows = []record.Record{nil}
			case "wrong data":
				reader.rows = []record.Record{record.NewRecordWithData(key, new(struct{}))}
			case "nil map":
				var missing *map[string]any
				reader.rows = []record.Record{record.NewRecordWithData(key, missing)}
			case "nested owner":
				key = record.NewKeyWithParentAndID(key, "favorites", project.Key())
			case "wrong user root":
				key = record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "owner"), "ext", "datatug"), "favorites", project.Key())
			case "invalid user":
				key = record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithID("users", "bad\\user"), "ext", "datatug"), "favorites", project.Key())
			case "numeric ID":
				key = record.NewKeyWithParentAndID(key.Parent(), "favorites", 123)
			case "duplicate":
				reader.rows = append(reader.rows, valid)
			case "unknown member":
				raw["queryUse"] = true
			case "unencodable owned value":
				raw["future"] = math.NaN()
			case "wrong project key":
				key = record.NewKeyWithParentAndID(key.Parent(), "favorites", "wrong")
			case "branch alias":
				copy := data
				copy.Project.Branch = "branch"
				wire := hostedNeutralRow(t, record.NewKeyWithParentAndID(key.Parent(), "favorites", copy.Project.Key()), copy)
				key = wire.Key()
				raw = *wire.Data().(*map[string]any)
			case "invalid item identity":
				copy := data
				bad := item
				bad.ID = "../outside"
				copy.Items = map[string]m.Favorite{bad.Key(): bad}
				raw = *hostedNeutralRow(t, key, copy).Data().(*map[string]any)
			case "foreign project":
				copy := data
				copy.Project.ProjectID = "other"
				wire := hostedNeutralRow(t, record.NewKeyWithParentAndID(key.Parent(), "favorites", copy.Project.Key()), copy)
				key = wire.Key()
				raw = *wire.Data().(*map[string]any)
			}
			switch mode {
			case "nested owner", "wrong user root", "invalid user", "numeric ID", "unknown member", "unencodable owned value", "wrong project key", "branch alias", "invalid item identity", "foreign project":
				reader.rows = []record.Record{record.NewRecordWithData(key, &raw)}
			}
			out, err := readHostedFavoriteReferences(ctx, tx, f.scope, &budget)
			if mode == "foreign project" {
				if err != nil || len(out) != 0 {
					t.Fatal("foreign favorite claimed as local target", out, err)
				}
			} else if err == nil || out != nil {
				t.Fatal("partial/malformed private favorite inventory returned", mode, out, err)
			}
		})
	}
	for _, mode := range []string{"nil context", "nil transaction", "invalid scope", "nil budget", "invalid bounds"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			var read dal.ReadTransaction = hostedRegistryReadTx{reader: &mockInventoryReader{}}
			scope := f.scope
			budget := &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20}
			switch mode {
			case "nil context":
				ctx = nil
			case "nil transaction":
				read = nil
			case "invalid scope":
				scope.Storage = "local"
			case "nil budget":
				budget = nil
			case "invalid bounds":
				budget.Documents = 10001
			}
			if out, err := readHostedFavoriteReferences(ctx, read, scope, budget); err == nil || out != nil {
				t.Fatal("unbounded favorite inventory accepted", mode, out, err)
			}
		})
	}
}
func TestFavoriteReferenceInventoryBoundsAggregateItemsAcrossAllOwners(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	project := m.FavoriteProject{StoreID: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project}
	rows := []record.Record{}
	for owner := 0; owner < 21; owner++ {
		data := m.Favorites{Project: project, Items: map[string]m.Favorite{}}
		for i := 0; i < 500; i++ {
			item := m.Favorite{Type: "query", ID: "q" + strconv.Itoa(i), CreatedAt: sharedTestTime}
			data.Items[item.Key()] = item
		}
		r, _ := m.NewFavoritesRecord("owner"+strconv.Itoa(owner), project)
		rows = append(rows, hostedNeutralRow(t, r.Key(), data))
	}
	out, err := readHostedFavoriteReferences(context.Background(), hostedRegistryReadTx{reader: &mockInventoryReader{rows: rows}}, f.scope, &projectUsageReadBudget{Documents: 10000, Bytes: 16 << 20})
	if err == nil || out != nil {
		t.Fatal("aggregate favorite item limit bypassed", len(out), err)
	}
}
func TestNeutralInventoryBudgetBoundsNativeValueTraversal(t *testing.T) {
	type native struct {
		Value   string
		private chan int
	}
	private := native{Value: "safe", private: make(chan int)}
	if private.private == nil {
		t.Fatal("private unsupported-value fixture missing")
	}
	for _, value := range []any{nil, true, int64(1), float64(1), []byte{1, 2}, []string{"one"}, map[string]any{"native": private}, private, (*native)(nil)} {
		remaining := 10000
		if !chargeNeutralInventoryValue(reflect.ValueOf(value), &remaining, 0) {
			t.Fatal("bounded native value rejected", reflect.TypeOf(value))
		}
	}
	deep := any("leaf")
	for i := 0; i < 66; i++ {
		deep = map[string]any{"next": deep}
	}
	for _, value := range []any{make(chan int), map[int]string{1: "unsupported"}, []string{strings.Repeat("x", 1000)}, native{Value: strings.Repeat("x", 1000)}, deep} {
		remaining := 500
		if chargeNeutralInventoryValue(reflect.ValueOf(value), &remaining, 0) {
			t.Fatal("unbounded/unsupported native value accepted", reflect.TypeOf(value))
		}
	}
	remaining := -1
	if chargeNeutralInventoryValue(reflect.Value{}, &remaining, 0) {
		t.Fatal("negative native budget accepted")
	}
}
