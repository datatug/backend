package googlecloudlogs4datatug

import (
	"context"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
)

// The registry's dynamic query and point-read helpers share the extension parent.
func TestPersonalLogExtensionScopeExcludesLegacyAndForeignDecoys(t *testing.T) {
	ctx := context.Background()
	db := newMemoryDB()
	r, err := NewRegistry(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	type row struct {
		ExpiresAt time.Time `firestore:"expiresAt"`
		Value     string    `firestore:"value"`
	}
	canonical := key(pendingCollection, "same")
	decoys := []*record.Key{
		record.NewKeyWithID("datatugPersonalLogPending", "same"),
		record.NewKeyWithID(pendingCollection, "same"),
		record.NewKeyWithParentAndID(record.NewKeyWithID("ext", "foreign"), pendingCollection, "same"),
		record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "S1"), "ext", "datatug"), pendingCollection, "same"),
	}
	for _, k := range decoys {
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, record.NewRecordWithData(k, &row{now, "decoy"}))
		}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := r.query(ctx, pendingCollection, "expiresAt", dal.LessOrEqual, now, 10, func() any { return new(row) })
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if _, exists, err := get[row](ctx, db, pendingCollection, "same"); err != nil || exists {
		t.Fatal("point read used decoy", exists, err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(canonical, &row{now, "canonical"}))
	}); err != nil {
		t.Fatal(err)
	}
	rows, err = r.query(ctx, pendingCollection, "expiresAt", dal.LessOrEqual, now, 1, func() any { return new(row) })
	if err != nil || len(rows) != 1 || rows[0].Key().String() != canonical.String() || rows[0].Data().(*row).Value != "canonical" {
		t.Fatal(rows, err)
	}
}
