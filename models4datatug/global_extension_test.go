package models4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"testing"
)

func TestPrivateProjectExtensionIsolationWithoutLegacyFallback(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()
	for _, k := range []*record.Key{
		record.NewKeyWithID("datatug_projects", "same"),
		record.NewKeyWithParentAndID(record.NewKeyWithID("ext", "foreign"), "projects", "same"),
		NewSharedProjectKeyForCutoverTest("same"),
	} {
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Insert(ctx, record.NewRecordWithData(k, &Project{Title: "decoy"}))
		}); err != nil {
			t.Fatal(err)
		}
	}
	private, _ := NewProjectRecord("same")
	if err := db.Get(ctx, private); err == nil {
		t.Fatal("private read fell back to decoy")
	}
	private, value := NewProjectRecord("same")
	value.Title = "private"
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Insert(ctx, private) }); err != nil {
		t.Fatal(err)
	}
	got, gotValue := NewProjectRecord("same")
	if err := db.Get(ctx, got); err != nil || gotValue.Title != "private" {
		t.Fatal(gotValue, err)
	}
	for _, factory := range []func() *record.Key{
		func() *record.Key { return NewGithubAppCredentialKey("same") },
		func() *record.Key { return NewGithubOAuthAppCredentialKey("same") },
		func() *record.Key { return NewGithubOAuthStateKey("same", "state") },
		func() *record.Key { return NewPlanApplicationKey("live", "datatug", "same") },
		func() *record.Key { return NewPaidMoneyMonthKey("live", "datatug", "same", "2026-10") },
	} {
		if k := factory(); k.Parent() == nil || k.Parent().String() != "ext/datatug" {
			t.Fatal(k)
		}
	}
}

func NewSharedProjectKeyForCutoverTest(id string) *record.Key {
	r, _ := NewSharedProjectRecord("same", id)
	return r.Key()
}
