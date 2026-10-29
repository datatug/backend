package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestFavoritesRequireExactTargetAndPreserveRemovalAfterAccessLoss(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	p := m.FavoriteProject{StoreID: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project}
	item := m.Favorite{Type: "query", ID: f.query.ID}
	base := NewFacade(f.db, nil)
	for _, actor := range []string{"actor", "stranger"} {
		unbound := base
		if actor == "stranger" {
			unbound = base.WithFavoriteTargetAdmission(f.project.PrepareFavoriteTarget)
		}
		if got, err := unbound.SetFavorite(f.ctx, actor, p, item, true); err == nil || got != nil {
			t.Fatal("unauthorized new reference accepted")
		}
	}
	writer := base.WithFavoriteTargetAdmission(f.project.PrepareFavoriteTarget)
	bad := item
	bad.ID = "guessed-id"
	before := f.review(f.query).Revision
	if _, err := writer.SetFavorite(f.ctx, "actor", p, bad, true); err == nil || f.review(f.query).Revision != before {
		t.Fatal("missing target changed project")
	}
	if _, err := writer.SetFavorite(f.ctx, "actor", p, item, true); err != nil {
		t.Fatal(err)
	}
	withFavorite := f.review(f.query)
	if withFavorite.Revision == before || !withFavorite.CanArchive {
		t.Fatal("favorite did not fence generation or blocked Archive")
	}
	encoded, err := json.Marshal(withFavorite)
	if err != nil || strings.Contains(string(encoded), "actor") || strings.Contains(string(encoded), "private-favorite") {
		t.Fatal("review leaked favorite owner/index")
	}
	if _, err = writer.SetFavorite(f.ctx, "actor", p, item, true); err != nil || f.review(f.query).Revision != withFavorite.Revision {
		t.Fatal("replay changed graph")
	}
	f.change(f.query, "archive", "archive-with-favorite")
	// Removal succeeds with the target authorizer deliberately unavailable.
	if _, err = base.SetFavorite(f.ctx, "actor", p, item, false); err != nil {
		t.Fatal(err)
	}
	if got, err := base.ReadFavorites(f.ctx, "actor", p); err != nil || len(got) != 0 {
		t.Fatal("favorite removal failed")
	}
	// Archived definitions remain valid navigation destinations.
	if _, err = writer.SetFavorite(f.ctx, "actor", p, item, true); err != nil {
		t.Fatal(err)
	}
}

func TestFavoritesPrivateInventoryIncludesAllOwnersAndLegacyDocuments(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	p := m.FavoriteProject{StoreID: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project}
	for i, owner := range []string{"alice", "bob"} {
		r, data := m.NewFavoritesRecord(owner, p)
		item := m.Favorite{Type: "query", ID: f.query.ID, CreatedAt: time.Now().UTC()}
		data.Items[item.Key()] = item
		if i == 1 {
			data.RefreshReferenceIndex()
		}
		if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
			t.Fatal(err)
		}
	}
	var sources []datatug.ProjectObjectUsage
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		sources, err = readHostedFavoriteReferences(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
		return err
	})
	if err != nil || len(sources) != 2 {
		t.Fatalf("all-owner inventory: count=%d error=%v", len(sources), err)
	}
	snapshot := datatug.ProjectUsageSnapshot{Complete: true, Revision: "test-only", Objects: append([]datatug.ProjectObjectUsage{{Ref: f.query, ContentRevision: "q"}}, sources...)}
	for _, action := range []string{"archive", "delete"} {
		_, err = datatug.PlanProjectLifecycle(snapshot, datatug.ProjectLifecycleWrite{OperationID: "test", ExpectedRevision: snapshot.Revision, Change: datatug.ProjectLifecycleChange{Object: f.query, Action: action}})
		if action == "delete" && !errors.Is(err, datatug.ErrProjectObjectReferenced) || action == "archive" && err != nil {
			t.Fatalf("favorite %s policy: %v", action, err)
		}
	}
	// This is the actual store overlay, with the controlled provider fixture.
	if !f.review(f.query).CanArchive {
		t.Fatal("store overlay changed archive policy")
	}
	for _, limit := range []int{0, 1} {
		err = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			out, err := readHostedFavoriteReferences(ctx, tx, f.scope, &projectUsageReadBudget{Documents: limit, Bytes: 1 << 20})
			if out != nil {
				t.Fatal("partial private inventory returned")
			}
			return err
		})
		if !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
			t.Fatal("truncated inventory accepted")
		}
	}
	// A matching private index cannot suppress an unindexed legacy favorite.
	r, data := m.NewFavoritesRecord("bob", p)
	if err = f.db.Get(f.ctx, r); err != nil {
		t.Fatal(err)
	}
	data.ReferenceVersion = 1
	data.ReferenceKeys = nil
	if err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	err = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := readHostedFavoriteReferences(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
		return err
	})
	if !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal("corrupt private index accepted")
	}
}

func TestFavoritesDeniedAdmissionCommitsNoPrivateOrGenerationState(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	p := m.FavoriteProject{StoreID: m.FirestoreStoreID, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project}
	item := m.Favorite{Type: "query", ID: f.query.ID}
	denied := errors.New("target denied")
	writer := NewFacade(f.db, nil).WithFavoriteTargetAdmission(func(context.Context, dal.ReadwriteTransaction, string, m.FavoriteProject, m.Favorite) (func() error, error) {
		return nil, denied
	})
	before := f.review(f.query).Revision
	if out, err := writer.SetFavorite(f.ctx, "actor", p, item, true); !errors.Is(err, denied) || out != nil || f.review(f.query).Revision != before {
		t.Fatal("failed admission committed")
	}
	r, _ := m.NewFavoritesRecord("actor", p)
	if err := f.db.Get(f.ctx, r); !record.IsNotFound(err) {
		t.Fatal("failed admission persisted favorite")
	}
}

func TestFavoritesInventorySkipsForeignSchemaButChargesEveryByte(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	parent := record.NewKeyWithParentAndID(record.NewKeyWithID("users", "foreign-user"), "ext", "other-product")
	foreign := record.NewRecordWithData(record.NewKeyWithParentAndID(parent, "favorites", "foreign"), map[string]any{"items": []string{"incompatible schema"}, "content": strings.Repeat("x", 2000)})
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, foreign) }); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{1024, 30000} {
		err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			budget := &projectUsageReadBudget{Documents: 100, Bytes: limit}
			out, err := readHostedFavoriteReferences(ctx, tx, f.scope, budget)
			if limit == 1024 {
				if !errors.Is(err, datatug.ErrProjectUsageIncomplete) || out != nil {
					t.Fatal("oversized foreign row bypassed budget or returned partial inventory")
				}
			} else if err != nil || len(out) != 0 || budget.Documents != 99 || budget.Bytes >= limit-2000 {
				t.Fatalf("foreign schema was decoded or uncharged: %v", err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

type favoriteInventoryReaderTx struct {
	dal.ReadTransaction
	reader dal.RecordsReader
}

func (tx favoriteInventoryReaderTx) ExecuteQueryToRecordsReader(context.Context, dal.Query) (dal.RecordsReader, error) {
	return tx.reader, nil
}

func TestFavoritesForeignNonfiniteDatabaseValuesDoNotRequireJSON(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	parent := record.NewKeyWithParentAndID(record.NewKeyWithID("users", "foreign"), "ext", "other-product")
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		raw := map[string]any{"value": value, "items": []any{"foreign-schema"}}
		row := record.NewRecordWithData(record.NewKeyWithParentAndID(parent, "favorites", "foreign"), &raw)
		tx := favoriteInventoryReaderTx{reader: &mockInventoryReader{rows: []record.Record{row}}}
		budget := &projectUsageReadBudget{Documents: 100, Bytes: 10000}
		out, err := readHostedFavoriteReferences(f.ctx, tx, f.scope, budget)
		if err != nil || len(out) != 0 || budget.Bytes == 10000 || budget.Documents != 99 {
			t.Fatalf("foreign database value broke inventory or escaped budget: %v", err)
		}
	}
}
