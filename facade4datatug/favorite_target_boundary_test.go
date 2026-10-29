package facade4datatug

import (
	"context"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type favoriteTargetReadFault struct {
	dal.ReadwriteTransaction
	collection string
}

func (tx favoriteTargetReadFault) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == tx.collection {
		return errUsageReader
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func TestFavoriteTargetsUseOwningDefinitionAndMeaningIdentity(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ctx := context.Background()
	project := m.FavoriteProject{StoreID: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project}
	hostedLifecycleBootstrap(t, f, "board")
	hostedLifecycleBootstrap(t, f, "card")
	catalog, err := f.services.Project.ReadProjectMeanings(ctx, "actor", f.scope.SpaceID, f.scope.Project)
	if err != nil {
		t.Fatal(err)
	}
	entity, err := f.services.Project.ChangeProjectMeanings(ctx, "actor", f.scope.SpaceID, f.scope.Project, meaningWrite("favorite-entity", catalog.Revision, "person", "Person"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.services.Project.ChangeProjectMeanings(ctx, "actor", f.scope.SpaceID, f.scope.Project, datatug.ProjectMeaningWrite{OperationID: "favorite-field", IfMatch: entity.Catalog.Revision, Change: datatug.ProjectMeaningAction{Action: "add-field", ConceptID: "person-id", Name: "ID", Entity: datatug.MeaningIdentity{DocumentID: "project", ConceptID: "person"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct {
		kind, id string
		allowed  bool
	}{{"board", "bootstrap", true}, {"card", "bootstrap", true}, {"meaning", "person", true}, {"meaning", "person-id", true}, {"meaning", "missing", false}, {"card", "missing", false}, {"board", "missing", false}, {"database", "browser-id", false}, {"query", "bad//identity", false}, {"query", "customers", true}} {
		t.Run(entry.kind+"/"+entry.id, func(t *testing.T) {
			if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				persist, e := f.services.Project.PrepareFavoriteTarget(ctx, tx, "actor", project, m.Favorite{Type: entry.kind, ID: entry.id})
				if !entry.allowed {
					if e == nil || persist != nil {
						t.Fatal("unresolved favorite definition accepted", entry, e)
					}
					return nil
				}
				if e != nil || persist == nil {
					t.Fatal("exact favorite target denied", entry, e)
				}
				return persist()
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, collection := range []string{"queries", projectMeaningsCollection, projectLifecycleCollection} {
		t.Run("read-failure/"+collection, func(t *testing.T) {
			if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				kind, id := "query", "customers"
				if collection == projectMeaningsCollection {
					kind, id = "meaning", "person"
				}
				persist, e := f.services.Project.PrepareFavoriteTarget(ctx, favoriteTargetReadFault{tx, collection}, "actor", project, m.Favorite{Type: kind, ID: id})
				if e == nil || persist != nil {
					t.Fatal("favorite source read failure bypassed", collection, e)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	if persist, e := f.services.Project.PrepareFavoriteTarget(ctx, nil, "actor", project, m.Favorite{Type: "query", ID: "customers"}); e == nil || persist != nil {
		t.Fatal("favorite without transaction accepted")
	}
	if FavoriteMeaningExists(datatug.ProjectMeaningsDocument{}, "person") {
		t.Fatal("invalid meaning document accepted")
	}
	valid := datatug.ProjectMeaningsDocument{Version: 1, Entities: []datatug.MeaningEntity{{MeaningIdentity: datatug.MeaningIdentity{DocumentID: "project", ConceptID: "person"}, Origin: "project", Name: "Person", Fields: []datatug.MeaningField{{MeaningIdentity: datatug.MeaningIdentity{DocumentID: "project", ConceptID: "person-id"}, Name: "ID"}}}}}
	for _, id := range []string{"person", "person-id", "missing"} {
		if got := FavoriteMeaningExists(valid, id); got != (id != "missing") {
			t.Fatal("meaning navigation identity mismatch", id, got)
		}
	}
}
