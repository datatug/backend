package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type hostedRegistryReadTx struct {
	dal.ReadTransaction
	reader dal.RecordsReader
	err    error
}

func (tx hostedRegistryReadTx) ExecuteQueryToRecordsReader(context.Context, dal.Query) (dal.RecordsReader, error) {
	return tx.reader, tx.err
}

type hostedCancelReader struct {
	dal.RecordsReader
	cancel context.CancelFunc
}

func (r hostedCancelReader) Next() (record.Record, error) {
	row, err := r.RecordsReader.Next()
	r.cancel()
	return row, err
}
func hostedNeutralRow(t *testing.T, key *record.Key, value any) record.Record {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if json.Unmarshal(body, &raw) != nil {
		t.Fatal("fixture JSON")
	}
	return record.NewRecordWithData(key, &raw)
}

func TestHostedLifecycleGroupRejectsPartialReaderAndBounds(t *testing.T) {
	scope := datatug.ProjectLifecycleScope{SpaceID: "space", Project: "project"}
	parent, _ := m.NewSharedProjectRecord(scope.SpaceID, scope.Project)
	raw := map[string]any{"opaque": "retained"}
	key := record.NewKeyWithParentAndID(parent.Key(), "entities", "one")
	row := record.NewRecordWithData(key, &raw)
	for _, mode := range []string{"open", "next", "close", "cancel before", "cancel during", "documents", "bytes", "neutral bytes", "nil row", "wrong collection", "wrong data", "nil map", "duplicate", "foreign duplicate", "nested query", "nested global", "malformed global"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			budget := projectUsageReadBudget{Documents: 100, Bytes: 1 << 20}
			reader := &mockInventoryReader{rows: []record.Record{row}}
			tx := hostedRegistryReadTx{reader: reader}
			collection := "entities"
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
			case "documents":
				budget.Documents = 0
			case "bytes":
				budget.Bytes = 1
			case "neutral bytes":
				budget.Bytes = len(key.String()) + 128
			case "nil row":
				reader.rows = []record.Record{nil}
			case "wrong collection":
				reader.rows = []record.Record{record.NewRecordWithData(record.NewKeyWithID("other", "one"), &raw)}
			case "wrong data":
				reader.rows = []record.Record{record.NewRecordWithData(key, new(struct{}))}
			case "nil map":
				var empty *map[string]any
				reader.rows = []record.Record{record.NewRecordWithData(key, empty)}
			case "duplicate":
				reader.rows = append(reader.rows, row)
			case "foreign duplicate":
				foreign := record.NewRecordWithData(record.NewKeyWithID("entities", "foreign"), &raw)
				reader.rows = []record.Record{foreign, foreign}
			case "nested query":
				collection = "queries"
				reader.rows = []record.Record{record.NewRecordWithData(record.NewKeyWithParentAndID(key, "queries", "nested"), &raw)}
			case "nested global":
				collection = watchChangesCollection
				reader.rows = []record.Record{record.NewRecordWithData(record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(watchGlobalRoot(), "nested", "one"), collection, "nested"), &raw)}
			case "malformed global":
				collection = watchChangesCollection
				reader.rows = []record.Record{record.NewRecordWithData(record.NewKeyWithParentAndID(watchGlobalRoot(), collection, watchHash("bad")), &raw)}
			}
			out, err := readHostedLifecycleGroup(ctx, tx, scope, collection, &budget)
			if err == nil || out != nil {
				t.Fatalf("partial inventory accepted %s: %+v %v", mode, out, err)
			}
		})
	}
}

func TestHostedLifecycleGlobalWatchMetadataStrictIdentityAndJoins(t *testing.T) {
	scope := datatug.ProjectLifecycleScope{SpaceID: "space", Project: "project"}
	key := record.NewKeyWithParentAndID(watchGlobalRoot(), watchChangesCollection, watchHash("change"))
	change := WatchChange{ID: key.ID.(string), SpaceID: scope.SpaceID, ProjectID: scope.Project, Kind: "query", ResourceID: watchHash("~/q"), Revision: "revision", CreatedAt: sharedTestTime, NotBefore: sharedTestTime, State: "pending"}
	row := hostedNeutralRow(t, key, change)
	raw := *row.Data().(*map[string]any)
	if matches, err := hostedLifecycleWatchMetadata(scope, key, raw, watchChangesCollection); err != nil || !matches {
		t.Fatal("valid owning identity rejected", err)
	}
	for _, mode := range []string{"nested", "duplicate global", "duplicate foreign global"} {
		t.Run(mode, func(t *testing.T) {
			rows := []record.Record{row, row}
			if mode == "nested" {
				rows = []record.Record{record.NewRecordWithData(record.NewKeyWithParentAndID(key, watchChangesCollection, key.ID), &raw)}
			}
			if mode == "duplicate foreign global" {
				foreign := change
				foreign.ProjectID = "foreign"
				r := hostedNeutralRow(t, key, foreign)
				rows = []record.Record{r, r}
			}
			out, err := readHostedLifecycleGroup(context.Background(), hostedRegistryReadTx{reader: &mockInventoryReader{rows: rows}}, scope, watchChangesCollection, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
			if !errors.Is(err, datatug.ErrProjectUsageIncomplete) || out != nil {
				t.Fatal("untrusted global ancestry/duplicate accepted", err)
			}
		})
	}
	for _, mode := range []string{"unknown member", "wrong ID", "wrong scope", "wrong state", "zero time", "bad scalar"} {
		t.Run(mode, func(t *testing.T) {
			value := map[string]any{}
			for k, v := range raw {
				value[k] = v
			}
			switch mode {
			case "unknown member":
				value["queryID"] = "q"
			case "wrong ID":
				value["id"] = "other"
			case "wrong scope":
				value["spaceID"] = "bad/id"
			case "wrong state":
				value["state"] = "future"
			case "zero time":
				value["createdAt"] = "0001-01-01T00:00:00Z"
			case "bad scalar":
				value["revision"] = make(chan int)
			}
			if _, err := hostedLifecycleWatchMetadata(scope, key, value, watchChangesCollection); err == nil {
				t.Fatal("malformed owning global metadata accepted")
			}
		})
	}
	active := watchActiveScope{SpaceID: scope.SpaceID, ProjectID: scope.Project, Environment: "prod", Generation: 1}
	activeKey := record.NewKeyWithParentAndID(watchGlobalRoot(), watchScopesCollection, "wrong-key")
	activeRaw := *hostedNeutralRow(t, activeKey, active).Data().(*map[string]any)
	if _, err := hostedLifecycleWatchMetadata(scope, activeKey, activeRaw, watchScopesCollection); err == nil {
		t.Fatal("scope identity alias accepted")
	}
	origins := map[string]hostedQueryChangeOrigin{change.ID: {query: datatug.ProjectObjectRef{Kind: "query", ID: "q"}, resource: change.ResourceID, revision: change.Revision, at: sharedTestTime}}
	for _, mode := range []string{"valid", "unknown origin", "different resource", "different revision", "different time", "active watch", "environment", "generation", "kind", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			value := change
			known := mode == "valid"
			empty := true
			switch mode {
			case "unknown origin":
				value.ID = watchHash("orphan")
			case "different resource":
				value.ResourceID = watchHash("other")
			case "different revision":
				value.Revision = "other"
			case "different time":
				value.CreatedAt = value.CreatedAt.AddDate(0, 0, 1)
			case "active watch":
				empty = false
			case "environment":
				value.Environment = "prod"
			case "generation":
				value.Generation = 1
			case "kind":
				value.Kind = "watch"
			}
			rawRow := hostedNeutralRow(t, key, value)
			if mode == "malformed" {
				(*rawRow.Data().(*map[string]any))["unknown"] = true
			}
			object, ok := hostedQueryWatchChangeUsage(hostedLifecycleRow{key, *rawRow.Data().(*map[string]any)}, origins, empty)
			if ok != known || !known && object.Ref.Kind != "" {
				t.Fatal("queue origin proof accepted mismatched tuple", object, ok)
			}
		})
	}
}

func TestHostedLifecycleQueryChangeOriginsRequireExactImmutableReceipts(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	var rows []hostedLifecycleRow
	if err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		rows, err = readHostedLifecycleGroup(ctx, tx, f.scope, "querySaveReceipts", &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatal("missing actual query save receipt", rows)
	}
	for _, mode := range []string{"malformed", "wrong owner key", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			input := append([]hostedLifecycleRow(nil), rows...)
			switch mode {
			case "malformed":
				input[0].raw = map[string]any{"unexpected": true}
			case "wrong owner key":
				parent, _ := m.NewSharedProjectRecord(f.scope.SpaceID, f.scope.Project)
				input[0].key = record.NewKeyWithParentAndID(parent.Key(), "querySaveReceipts", watchHash("other-owner"))
			case "duplicate":
				input = append(input, input[0])
			}
			if _, err := hostedQueryChangeOrigins(f.scope, input); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
				t.Fatal("untrusted immutable query origin accepted", err)
			}
		})
	}
}
