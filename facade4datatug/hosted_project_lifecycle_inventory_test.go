package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

type hostedInventoryFaultTx struct {
	dal.ReadTransaction
	collection string
	get        bool
}

func (tx hostedInventoryFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.get && r.Key().Collection() == tx.collection {
		return errUsageReader
	}
	return tx.ReadTransaction.Get(ctx, r)
}
func (tx hostedInventoryFaultTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	name := q.(dal.StructuredQuery).From().Base().(interface{ Name() string }).Name()
	if !tx.get && name == tx.collection {
		return nil, errUsageReader
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}
func TestHostedLifecycleInventoryRejectsOwningReadFailureWithoutPartial(t *testing.T) {
	for _, entry := range []struct {
		name, collection string
		get              bool
	}{{"control", projectLifecycleCollection, true}, {"project", "projects", true}, {"work", m.WorkItemsCollection, false}, {"watch manifest", watchSourceManifests, false}, {"enrollment", watchEnrollmentSourceManifests, false}, {"session", sessioncontext.Collections()[0], false}, {"query receipt", "querySaveReceipts", false}, {"unsupported group", "entities", false}} {
		t.Run(entry.name, func(t *testing.T) {
			f := newHostedLifecycleFixture(t)
			err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				out, err := f.services.Project.hostedLifecycle.ReadProjectLifecycleInventory(ctx, hostedInventoryFaultTx{tx, entry.collection, entry.get}, f.scope)
				if err == nil || !reflect.DeepEqual(out, ProjectLifecycleInventoryView{}) {
					t.Fatal("partial inventory survived owning failure", out, err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	f := newHostedLifecycleFixture(t)
	var missingContext context.Context
	if _, err := f.services.Project.hostedLifecycle.ReadProjectLifecycleInventory(missingContext, nil, f.scope); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal("nil context/transaction accepted", err)
	}
}

func hostedLifecycleAssetReceiptRow(t *testing.T, scope datatug.ProjectLifecycleScope, kind string, mutate func(*sharedAssetReceipt)) hostedLifecycleRow {
	t.Helper()
	operation := "receipt-operation"
	id := m.DetectiveProjectScopeKey("asset-operation", "actor", operation)
	receipt := sharedAssetReceipt{Version: 1, Actor: "actor", Space: scope.SpaceID, Project: scope.Project, Environment: "demo", Kind: kind, Digest: watchHash("request")}
	switch kind {
	case "board":
		v := bootstrapLifecycleDefinition(kind).(*datatug.Board)
		revision, e := dto.ProjectAssetRevision(kind, v)
		if e != nil {
			t.Fatal(e)
		}
		receipt.Board = &dto.SaveBoardResponse{Board: *v, Revision: revision, Receipt: operation}
	case "card":
		v := bootstrapLifecycleDefinition(kind).(*datatug.Card)
		revision, e := dto.ProjectAssetRevision(kind, v)
		if e != nil {
			t.Fatal(e)
		}
		receipt.Card = &dto.SaveCardResponse{Card: *v, Revision: revision, Receipt: operation}
	}
	if mutate != nil {
		mutate(&receipt)
	}
	doc := new(m.DetectiveDocument)
	if err := prepareDetectiveDocument(doc, scope.SpaceID, scope.Project, projectAssetReceipts, id, 1, receipt, sharedTestTime, time.Time{}); err != nil {
		t.Fatal(err)
	}
	row := hostedNeutralRow(t, m.NewDetectiveDocumentKey(scope.SpaceID, scope.Project, projectAssetReceipts, id), doc)
	return hostedLifecycleRow{row.Key(), *row.Data().(*map[string]any)}
}
func TestHostedLifecycleAssetSourcesValidateImmutableUnionAndIdentity(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	p := f.services.Project.hostedLifecycle
	ctx := context.Background()
	for _, kind := range []string{"board", "card"} {
		for _, mode := range []string{"valid", "missing union", "cross union", "bad revision", "wrong actor key", "wrong definition identity", "bad dependency"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				row := hostedLifecycleAssetReceiptRow(t, f.scope, kind, func(r *sharedAssetReceipt) {
					switch mode {
					case "missing union":
						r.Board = nil
						r.Card = nil
					case "cross union":
						if kind == "board" {
							r.Card = &dto.SaveCardResponse{}
						} else {
							r.Board = &dto.SaveBoardResponse{}
						}
					case "bad revision":
						if kind == "board" {
							r.Board.Revision = "wrong"
						} else {
							r.Card.Revision = "wrong"
						}
					case "wrong actor key":
						r.Actor = "other"
					case "wrong definition identity":
						if kind == "board" {
							r.Board.Board.ID = ""
						} else {
							r.Card.Card.ID = ""
						}
					case "bad dependency":
						meta := &datatug.EntityFieldRef{}
						if kind == "board" {
							r.Board.Board.Parameters = datatug.Parameters{{ID: "p", Type: "string", Meta: meta}}
							r.Board.Revision, _ = dto.ProjectAssetRevision(kind, &r.Board.Board)
						} else {
							r.Card.Card.Parameters = []datatug.CardParameterDef{{ParameterDef: datatug.ParameterDef{ID: "p", Type: "string", Meta: meta}}}
							r.Card.Revision, _ = dto.ProjectAssetRevision(kind, &r.Card.Card)
						}
					}
				})
				object, known, err := p.projectHostedAssetUsage(ctx, nil, f.scope, row, projectAssetReceipts)
				if mode == "valid" {
					if err != nil || !known || !object.Historical {
						t.Fatal("valid immutable asset receipt rejected", object, known, err)
					}
				} else if known || mode != "bad dependency" && err == nil {
					t.Fatal("invalid immutable asset admitted", mode, object, known, err)
				}
			})
		}
	}
	for _, mode := range []string{"unsupported", "malformed", "unencodable", "non-string ID"} {
		t.Run(mode, func(t *testing.T) {
			row := hostedLifecycleAssetReceiptRow(t, f.scope, "entity", nil)
			switch mode {
			case "malformed":
				row.raw = map[string]any{"payload": "bad"}
			case "unencodable":
				row.raw = map[string]any{"future": make(chan int)}
			case "non-string ID":
				row.key = record.NewKeyWithID(projectAssetReceipts, 123)
			}
			_, known, err := p.projectHostedAssetUsage(ctx, nil, f.scope, row, projectAssetReceipts)
			if known || mode != "unsupported" && err == nil {
				t.Fatal("unknown receipt accepted", known, err)
			}
		})
	}
	for _, kind := range []string{"board", "card"} {
		for _, mode := range []string{"valid", "bad envelope", "bad content", "wrong key"} {
			t.Run(kind+" definition/"+mode, func(t *testing.T) {
				value := bootstrapLifecycleDefinition(kind)
				body, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				key := record.NewKeyWithID(kind+"s", "bootstrap")
				raw := map[string]any{"content": body}
				switch mode {
				case "bad envelope":
					raw = map[string]any{"unknown": true}
				case "bad content":
					raw["content"] = []byte(`{"unknown":true}`)
				case "wrong key":
					key = record.NewKeyWithID(kind+"s", "other")
				}
				_, known, err := p.projectHostedAssetUsage(ctx, nil, f.scope, hostedLifecycleRow{key, raw}, kind+"s")
				if mode == "valid" {
					if err != nil || !known {
						t.Fatal("valid definition rejected", known, err)
					}
				} else if known || err == nil {
					t.Fatal("malformed owning definition accepted", known, err)
				}
			})
		}
	}
}

func TestHostedLifecycleQuerySourcesUseExactImmutableKeyAndDependencies(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	p := f.services.Project.hostedLifecycle
	for _, collection := range []string{"queries", "querySaveReceipts"} {
		for _, mode := range []string{"valid", "folder", "invalid", "wrong scope", "wrong key", "unknown dependency"} {
			t.Run(collection+"/"+mode, func(t *testing.T) {
				query := *bootstrapLifecycleDefinition("query").(*datatug.QueryDefWithFolderPath)
				if mode == "folder" {
					query.FolderPath = "saved"
				}
				if mode == "unknown dependency" {
					query.Parameters = datatug.Parameters{{ID: "p", Type: "string", Meta: &datatug.EntityFieldRef{}}}
				}
				var value any
				var key *record.Key
				if collection == "queries" {
					r, stored := m.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.Project, query.FolderPath, query.ID)
					key = r.Key()
					*stored = m.SharedProjectQuery{Version: 1, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project, FolderPath: query.FolderPath, QueryID: query.ID, Query: query, Revision: m.SharedProjectQueryRevision(query), UpdatedAt: sharedTestTime}
					if mode == "wrong scope" {
						stored.SpaceID = "other"
					}
					value = stored
				} else {
					r, receipt := m.NewSharedProjectQuerySaveReceiptRecord(f.scope.SpaceID, f.scope.Project, "actor", "operation")
					key = r.Key()
					*receipt = m.SharedProjectQuerySaveReceipt{Version: 1, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project, ActorID: "actor", OperationID: "operation", Kind: "query_save", RequestDigest: watchHash("digest"), CreatedAtUTC: sharedTestTime, Result: dto.SaveQueryResponse{Query: query, Revision: m.SharedProjectQueryRevision(query)}}
					if mode == "wrong scope" {
						receipt.SpaceID = "other"
					}
					value = receipt
				}
				row := hostedNeutralRow(t, key, value)
				raw := *row.Data().(*map[string]any)
				if mode == "invalid" {
					raw["unexpected"] = true
				}
				if mode == "wrong key" {
					key = record.NewKeyWithParentAndID(key.Parent(), collection, watchHash("other"))
				}
				object, known, err := p.projectHostedQueryUsage(context.Background(), nil, f.scope, hostedLifecycleRow{key, raw}, collection)
				switch mode {
				case "valid", "folder":
					if err != nil || !known || object.Ref.Kind == "" {
						t.Fatal("valid exact query source rejected", object, known, err)
					}
				case "unknown dependency":
					if err != nil || known {
						t.Fatal("unknown parameter metadata admitted", object, known, err)
					}
				default:
					if err == nil || known {
						t.Fatal("malformed query source admitted", mode, known, err)
					}
				}
			})
		}
	}
}

type hostedUnknownAdapterDB struct{ dal.DB }

func (hostedUnknownAdapterDB) Adapter() dal.Adapter { return dal.NewAdapter("unknown", "test") }
func TestHostedLifecycleComposedInventoryUnknownCatalogAndOutputBounds(t *testing.T) {
	for _, mode := range []string{"invalid watch adapter", "zero enrollment clock", "malformed meanings", "nonempty meanings", "unsupported receipt", "malformed query", "invalid receipt origin", "output amplification"} {
		t.Run(mode, func(t *testing.T) {
			f := newHostedLifecycleFixture(t)
			ctx := context.Background()
			p := f.services.Project.hostedLifecycle
			switch mode {
			case "invalid watch adapter":
				db := &hostedUnknownAdapterDB{f.db}
				p.project.db = db
				p.mounted = hostedSessionTestMount{db}
			case "zero enrollment clock":
				p.project.now = func() time.Time { return time.Time{} }
			case "malformed meanings":
				r, doc := m.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, projectMeaningsCollection, projectMeaningsDocumentID)
				if err := f.db.Get(ctx, r); err != nil {
					t.Fatal(err)
				}
				doc.Payload = []byte(`{"unknown":true}`)
				if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
					t.Fatal(err)
				}
			case "nonempty meanings":
				catalog, err := f.services.Project.ReadProjectMeanings(ctx, "actor", f.scope.SpaceID, f.scope.Project)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = f.services.Project.ChangeProjectMeanings(ctx, "actor", f.scope.SpaceID, f.scope.Project, meaningWrite("add-meaning", catalog.Revision, "person", "Person")); err != nil {
					t.Fatal(err)
				}
			case "unsupported receipt":
				row := hostedLifecycleAssetReceiptRow(t, f.scope, "entity", nil)
				if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, record.NewRecordWithData(row.key, &row.raw))
				}); err != nil {
					t.Fatal(err)
				}
			case "malformed query", "output amplification":
				query := *bootstrapLifecycleDefinition("query").(*datatug.QueryDefWithFolderPath)
				if mode == "output amplification" {
					query.Title = strings.Repeat("x", 710000)
				}
				r, stored := m.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.Project, query.FolderPath, query.ID)
				*stored = m.SharedProjectQuery{Version: 1, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project, FolderPath: query.FolderPath, QueryID: query.ID, Query: query, Revision: m.SharedProjectQueryRevision(query), UpdatedAt: sharedTestTime}
				if mode == "malformed query" {
					stored.Revision = "tampered"
				}
				if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, hostedNeutralRow(t, r.Key(), stored))
				}); err != nil {
					t.Fatal(err)
				}
			case "invalid receipt origin":
				r, _ := m.NewSharedProjectQuerySaveReceiptRecord(f.scope.SpaceID, f.scope.Project, "actor", "tampered")
				raw := map[string]any{"unknown": true}
				if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, record.NewRecordWithData(r.Key(), &raw))
				}); err != nil {
					t.Fatal(err)
				}
			}
			err := f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				out, err := p.ReadProjectLifecycleInventory(ctx, tx, f.scope)
				if mode == "nonempty meanings" || mode == "unsupported receipt" {
					if err != nil || out.Snapshot.Complete {
						t.Fatal("unsupported retained family certified", out, err)
					}
				} else if err == nil || !reflect.DeepEqual(out, ProjectLifecycleInventoryView{}) {
					t.Fatal("invalid composed inventory accepted", mode, out, err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestHostedLifecycleComposedInventoryRetainsUnsupportedWorkAndWatch(t *testing.T) {
	t.Run("Work", func(t *testing.T) {
		f := newHostedLifecycleFixture(t)
		service, err := NewWorkService(f.services.Project, f.services.Project.hostedLifecycle.mounted, func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
			return []m.WorkEnvironment{{EnvironmentID: "demo", IdentityDomain: "source-demo"}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		work := &workTestFixture{t: t, ctx: context.Background(), db: f.db, s: service, space: f.scope.SpaceID, project: f.scope.Project}
		work.create("task")
		if err = f.db.RunReadonlyTransaction(work.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			out, e := f.services.Project.hostedLifecycle.ReadProjectLifecycleInventory(ctx, tx, f.scope)
			if e != nil || out.Snapshot.Complete {
				t.Fatal("unsupported retained Work certified", out, e)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("Watch", func(t *testing.T) {
		f := newWatchAuthorityFixture(t)
		store := watchManifestTestStore(t, f)
		if _, err := store.PutDefinition(context.Background(), watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, f.definition, "lifecycle-watch", 0); err != nil {
			t.Fatal(err)
		}
		project := *f.s.detective.project
		db := hostedLifecycleTestDB{project.db}
		project.db = db
		services, err := NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: &project, Sessions: hostedSessionTestMount{db}})
		if err != nil {
			t.Fatal(err)
		}
		scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, Project: f.scope.ProjectID}
		if err = db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			out, e := services.Project.hostedLifecycle.ReadProjectLifecycleInventory(ctx, tx, scope)
			if e != nil || out.Snapshot.Complete {
				t.Fatal("unsupported retained Watch certified", out, e)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
func TestHostedLifecycleComposedInventoryBoundsAggregateGraphAmplification(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ctx := context.Background()
	if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < 3600; i++ {
			query := *bootstrapLifecycleDefinition("query").(*datatug.QueryDefWithFolderPath)
			query.ID = fmt.Sprintf("bootstrap-%04d", i)
			query.Title = strings.Repeat("x", datatug.MaxTitleLength)
			r, value := m.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.Project, query.FolderPath, query.ID)
			*value = m.SharedProjectQuery{Version: 1, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project, FolderPath: query.FolderPath, QueryID: query.ID, Query: query, Revision: m.SharedProjectQueryRevision(query), UpdatedAt: sharedTestTime}
			if err := tx.Set(ctx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		out, e := f.services.Project.hostedLifecycle.ReadProjectLifecycleInventory(ctx, tx, f.scope)
		if !errors.Is(e, datatug.ErrProjectUsageIncomplete) || !reflect.DeepEqual(out, ProjectLifecycleInventoryView{}) {
			t.Fatal("bounded raw source amplified into oversized graph", len(out.Snapshot.Objects), e)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
