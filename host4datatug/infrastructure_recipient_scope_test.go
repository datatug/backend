package host4datatug

import (
	"context"
	"testing"

	"github.com/bots-go-framework/bots-fw-store/botsfwmodels"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestInfrastructureRecipientRequiresApprovedBotsParent(t *testing.T) {
	ctx := context.Background()
	c := infrastructureTestConfig(t)
	canonical := sneatcoretesting.NewMemoryDB()
	seedInfrastructureRecipient(t, canonical, c)
	if got := infrastructureChatKey(42).String(); got != "ext/bots/platforms/telegram/bots/DataTugBot/botChats/42" {
		t.Fatal(got)
	}
	if err := authorizeInfrastructureRecipient(ctx, canonical, c); err != nil {
		t.Fatal(err)
	}
	for _, parent := range []*record.Key{record.NewKeyWithID("botPlatforms", "telegram"), record.NewKeyWithParentAndID(record.NewKeyWithID("ext", "foreign"), "platforms", "telegram")} {
		db := sneatcoretesting.NewMemoryDB()
		user := dbo4userus.NewUserEntry(c.OperatorUserID)
		var chat botsfwmodels.ChatBaseData
		var botUser botsfwmodels.PlatformUserBaseDbo
		for _, r := range []record.Record{user.Record, record.NewRecordWithData(infrastructureChatKey(42), &chat), record.NewRecordWithData(infrastructureBotUserKey(42), &botUser)} {
			if err := canonical.Get(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			for _, r := range []record.Record{user.Record, record.NewRecordWithData(record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(parent, "bots", "DataTugBot"), "botChats", "42"), &chat), record.NewRecordWithData(record.NewKeyWithParentAndID(parent, "botUsers", "42"), &botUser)} {
				if err := tx.Set(ctx, r); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := authorizeInfrastructureRecipient(ctx, db, c); err == nil {
			t.Fatal("recipient trusted proof from", parent)
		}
	}
}
