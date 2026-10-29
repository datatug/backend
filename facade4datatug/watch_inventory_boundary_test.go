package facade4datatug

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
)

func TestWatchManifestInventoryRejectsMalformedImmutableJoins(t *testing.T) {
	for _, mode := range []string{"invalid scope", "manifest revision", "manifest schema", "manifest duplicate", "binding schema", "binding duplicate", "missing manifest", "missing run parent", "binding join", "final cancellation"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			store := watchManifestTestStore(t, f)
			ctx := context.Background()
			if _, err := store.PutDefinition(ctx, watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, f.definition, "inventory-boundary", 0); err != nil {
				t.Fatal(err)
			}
			if err := store.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			var original retainedWatchManifestInventory
			if err := f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				var err error
				original, err = readRetainedWatchManifests(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if mode == "missing manifest" || mode == "missing run parent" {
				if err := f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					collection, id := watchSourceManifests, ""
					if mode == "missing manifest" {
						for key := range original.Manifests {
							id = key
							break
						}
					} else {
						collection = watchSourceBindings
						for key, binding := range original.Bindings {
							if binding.Kind == "definition" {
								id = key
								break
							}
						}
					}
					if id == "" {
						t.Fatal("fixture lacks exact immutable join")
					}
					return tx.Delete(ctx, m.NewDetectiveDocumentKey(f.scope.SpaceID, f.scope.ProjectID, collection, id))
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, real dal.ReadTransaction) error {
				selected := f.scope
				tx := lifecycleBoundaryReadTx{ReadTransaction: real, collection: watchSourceManifests}
				switch mode {
				case "invalid scope":
					selected.ProjectID = "../outside"
				case "manifest revision":
					tx.mutate = func(row record.Record) record.Record { row.Data().(*m.DetectiveDocument).Revision = 2; return row }
				case "manifest schema":
					tx.mutate = func(row record.Record) record.Record {
						row.Data().(*m.DetectiveDocument).Payload = []byte(`{"future":true}`)
						return row
					}
				case "manifest duplicate":
					tx.duplicate = true
				case "binding schema":
					tx.collection = watchSourceBindings
					tx.mutate = func(row record.Record) record.Record {
						row.Data().(*m.DetectiveDocument).Payload = []byte(`{"future":true}`)
						return row
					}
				case "binding duplicate":
					tx.collection = watchSourceBindings
					tx.duplicate = true
				case "binding join":
					tx.collection = watchSourceBindings
					tx.mutate = func(row record.Record) record.Record {
						doc := row.Data().(*m.DetectiveDocument)
						var value watchSourceBinding
						if json.Unmarshal(doc.Payload, &value) != nil {
							t.Fatal("fixture binding")
						}
						value.Owner = "different"
						doc.Payload, _ = json.Marshal(value)
						return row
					}
				case "final cancellation":
					probe := &hostedFinalCancelContext{Context: ctx}
					if _, err := readRetainedWatchManifests(probe, real, selected, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20}); err != nil {
						return err
					}
					cancelled, cancel := context.WithCancel(ctx)
					defer cancel()
					ctx = &hostedFinalCancelContext{Context: cancelled, at: probe.checks, cancel: cancel}
				}
				out, err := readRetainedWatchManifests(ctx, tx, selected, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
				if err == nil || !reflect.DeepEqual(out, retainedWatchManifestInventory{}) {
					t.Fatal("partial private immutable joins returned", mode, out, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProjectUsageEnvelopeReaderRejectsInvalidBoundsRowsAndLoopCancellation(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	for _, mode := range []string{"nil context", "nil transaction", "nil budget", "invalid bounds", "nil row", "wrong neutral envelope", "loop cancellation"} {
		t.Run(mode, func(t *testing.T) {
			var tx dal.ReadTransaction = hostedRegistryReadTx{reader: &mockInventoryReader{rows: []record.Record{nil}}}
			ctx := context.Background()
			budget := &projectUsageReadBudget{Documents: 10, Bytes: 1024}
			switch mode {
			case "nil context":
				ctx = nil
			case "nil transaction":
				tx = nil
			case "wrong neutral envelope":
				row, _ := m.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, watchSourceBindings, "bad")
				tx = hostedRegistryReadTx{reader: &mockInventoryReader{rows: []record.Record{record.NewRecordWithData(row.Key(), new(struct{}))}}}
			case "nil budget":
				budget = nil
			case "invalid bounds":
				budget.Documents = 10001
			case "loop cancellation":
				cancelled, cancel := context.WithCancel(ctx)
				defer cancel()
				ctx = &hostedFinalCancelContext{Context: cancelled, at: 2, cancel: cancel}
			}
			if out, err := readProjectUsageDocuments(ctx, tx, f.scope.SpaceID, f.scope.Project, watchSourceBindings, budget); err == nil || out != nil {
				t.Fatal("unbounded/canceled private envelope inventory returned", out, err)
			}
		})
	}
}
