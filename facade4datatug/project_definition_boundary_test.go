package facade4datatug

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestDefinitionResolverRejectsLegacyQueryBeyondLifecycleIdentityBudget(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	folder, id := strings.Repeat("f", 400), strings.Repeat("a", 120)
	original, err := f.project.ReadSharedProjectQuery(f.ctx, "actor", f.scope.SpaceID, f.scope.Project, "~", "customers")
	if err != nil {
		t.Fatal(err)
	}
	var q datatug.QueryDefWithFolderPath
	if err = json.Unmarshal(original.Query, &q); err != nil {
		t.Fatal(err)
	}
	q.FolderPath, q.ID = folder, id
	r, stored := m.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.Project, folder, id)
	*stored = m.SharedProjectQuery{Version: 1, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project, FolderPath: folder, QueryID: id, Query: q, Revision: m.SharedProjectQueryRevision(q), UpdatedAt: sharedTestTime}
	if err = stored.Validate(); err != nil {
		t.Fatal("legacy owning query must be valid", err)
	}
	if err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	if err = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		refs, complete, err := resolveHostedDefinitionReferences(ctx, tx, f.scope, []datatug.ProjectDefinitionDependency{{Kind: "query", ID: folder + "/" + id}})
		if err == nil || complete || refs != nil {
			t.Fatal("legacy long identity bypassed lifecycle bounds", refs, complete, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

type definitionBoundaryReadTx struct {
	dal.ReadTransaction
	collection string
	corrupt    bool
}

func (tx definitionBoundaryReadTx) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == tx.collection && !tx.corrupt {
		return errUsageReader
	}
	if err := tx.ReadTransaction.Get(ctx, r); err != nil {
		return err
	}
	if tx.corrupt && r.Key().Collection() == m.SharedProjectQueriesCollection {
		r.Data().(*m.SharedProjectQuery).SpaceID = "foreign"
	}
	return nil
}
func TestDefinitionResolverExactFolderCardAndEntityFieldContracts(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ctx := context.Background()
	hostedLifecycleBootstrap(t, f, "card")
	request := sharedQuerySaveRequest(f.scope.Project, "folder-dependency")
	request.Query.ConnectionID = ""
	request.Query.FolderPath = "reports"
	if _, err := f.services.Project.SaveSharedProjectQuery(ctx, "actor", f.scope.SpaceID, request); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		store, err := assetItemsStore(tx, f.scope.SpaceID, f.scope.Project)
		if err != nil {
			return err
		}
		return store.SaveEntity(ctx, &datatug.Entity{ProjectItem: datatug.ProjectItem{ID: "person", Title: "Person"}, Fields: datatug.EntityFields{&datatug.EntityField{ID: "id", Type: "string"}}})
	}); err != nil {
		t.Fatal(err)
	}
	requests := []datatug.ProjectDefinitionDependency{{Kind: "query", ID: "reports/customers"}, {Kind: "card", ID: "bootstrap"}, {Kind: "entity-field", EntityField: datatug.EntityFieldRef{Entity: "person", Field: "id"}}, {Kind: "entity-field", EntityField: datatug.EntityFieldRef{Entity: "person", Field: "id"}}}
	if err := f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		refs, complete, err := resolveHostedDefinitionReferences(ctx, tx, f.scope, requests)
		want := []datatug.ProjectObjectRef{{Kind: "card", ID: "bootstrap"}, {Kind: "entity", ID: "person"}, {Kind: "query", ID: "reports/customers"}}
		if err != nil || !complete || !reflect.DeepEqual(refs, want) {
			t.Fatal("exact dependency join", refs, complete, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"invalid scope", "request capacity", "cancel before", "cancel final", "query read", "corrupt query", "invalid field", "card read", "missing field"} {
		t.Run(mode, func(t *testing.T) {
			if err := f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				scope := f.scope
				deps := requests
				switch mode {
				case "invalid scope":
					scope.Branch = "main"
				case "request capacity":
					deps = make([]datatug.ProjectDefinitionDependency, 10001)
				case "cancel before":
					cancelled, cancel := context.WithCancel(ctx)
					cancel()
					ctx = cancelled
				case "cancel final":
					cancelled, cancel := context.WithCancel(ctx)
					defer cancel()
					ctx = &hostedFinalCancelContext{Context: cancelled, at: 1, cancel: cancel}
					deps = nil
				case "query read":
					tx = definitionBoundaryReadTx{ReadTransaction: tx, collection: m.SharedProjectQueriesCollection}
				case "corrupt query":
					tx = definitionBoundaryReadTx{ReadTransaction: tx, collection: m.SharedProjectQueriesCollection, corrupt: true}
				case "invalid field":
					deps = []datatug.ProjectDefinitionDependency{{Kind: "entity-field"}}
				case "card read":
					deps = requests[1:2]
					tx = definitionBoundaryReadTx{ReadTransaction: tx, collection: "cards"}
				case "missing field":
					deps = []datatug.ProjectDefinitionDependency{{Kind: "entity-field", EntityField: datatug.EntityFieldRef{Entity: "person", Field: "missing"}}}
				}
				refs, complete, err := resolveHostedDefinitionReferences(ctx, tx, scope, deps)
				if mode == "missing field" {
					if err != nil || complete || len(refs) != 0 {
						t.Fatal("missing field treated as protected entity reference", refs, complete, err)
					}
				} else if err == nil || complete || refs != nil {
					t.Fatal("partial dependency resolution returned", refs, complete, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDefinitionPreparationPropagatesTypedValidationAndResolverFailure(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	for _, mode := range []string{"unsupported value", "invalid board", "resolver read"} {
		t.Run(mode, func(t *testing.T) {
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				var value any = &datatug.Board{ProjectItem: datatug.ProjectItem{ID: "source", Title: "Source"}}
				if mode == "unsupported value" {
					value = struct{}{}
				}
				if mode == "invalid board" {
					value = &datatug.Board{}
				}
				resolver := hostedDefinitionResolver(resolveHostedDefinitionReferences)
				if mode == "resolver read" {
					resolver = func(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope, []datatug.ProjectDefinitionDependency) ([]datatug.ProjectObjectRef, bool, error) {
						return nil, false, errUsageReader
					}
				}
				persist, err := prepareProjectDefinitionWriteWithResolver(ctx, tx, f.scope, datatug.ProjectObjectRef{Kind: "board", ID: "source"}, value, sharedTestTime, resolver)
				if mode == "unsupported value" || mode == "invalid board" {
					if err != nil {
						return err
					}
					return persist()
				}
				if err == nil || persist != nil {
					t.Fatal("invalid definition/resolver accepted", mode, err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	// Exercise the ordinary entity definition dispatcher with the actual type;
	// unresolved physical mappings remain requests for an owning resolver.
	if _, err := projectDefinitionRequests(&datatug.Entity{ProjectItem: datatug.ProjectItem{ID: "entity", Title: "Entity"}}); err != nil {
		t.Fatal(err)
	}
}
