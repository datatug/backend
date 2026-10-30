//go:build integration

package facade4datatug

import (
	"testing"

	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
)

// On Firestore, the subtree read of a project finds its rows at any depth and
// none of a sibling project whose id extends it with a dash.
func TestCloudProjectSubtreeFirestoreSkipsDashSiblings(t *testing.T) {
	db, _, ctx, _ := paidFirestore(t)
	project := func(id string) *record.Key {
		r, _ := models4datatug.NewSharedProjectRecord("space1", id)
		return r.Key()
	}
	root := project("proj1")
	ours := []*record.Key{
		record.NewKeyWithParentAndID(root, "queries", "q1"),
		record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(root, "shippingSources", "s"), "shippingGenerations", "g"), "queries", "q2"),
	}
	keys := append([]*record.Key{
		record.NewKeyWithParentAndID(project("proj1-a"), "queries", "qa"),
		record.NewKeyWithParentAndID(project("proj1-x"), "queries", "qx"),
		record.NewKeyWithParentAndID(project("proj1x"), "queries", "qy"),
		record.NewKeyWithParentAndID(project("proj2"), "queries", "qz"),
	}, ours...)
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for _, key := range keys {
			if err := tx.Set(ctx, record.NewRecordWithData(key, &map[string]any{"v": 1})); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	found, err := cloudSubtreeKeys(ctx, db, "queries", root, 10)
	if err != nil || len(found) != len(ours) {
		t.Fatalf("subtree = %v, %v", found, err)
	}
	for i, key := range found {
		if key.String() != ours[i].String() {
			t.Fatalf("subtree[%d] = %s, want %s", i, key, ours[i])
		}
	}
}
