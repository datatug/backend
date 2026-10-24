package facade4datatug

import (
	"context"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-cli/pkg/watch"
)

// A public bot ID proves no possession. Its first cloud reservation binds only
// the issuing user and exact scope; recipient control still requires the nonce
// link flow. Never recycle this record on runner expiry/revoke/offline: linked
// recipients can survive all three. Transfer is an operator-reviewed operation,
// not a new enrollment. This intentionally leaves first-reservation squatting
// as a deployment limitation rather than disclosing another issuer's deliveries.
type watchTelegramIssuer struct {
	BotID     string      `firestore:"botID"`
	OwnerID   string      `firestore:"ownerID"`
	Scope     watch.Scope `firestore:"scope"`
	CreatedAt time.Time   `firestore:"createdAt"`
}

func (s *CloudWatchService) telegramIssuer(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, botID, owner string, reserve bool) (record.Record, error) {
	if botID == "" {
		return nil, nil
	}
	var issuer watchTelegramIssuer
	key := record.NewKeyWithParentAndID(record.NewKeyWithID("datatugWatchControl", "telegram"), "botIssuers", watchHash(botID))
	row := record.NewRecordWithData(key, &issuer)
	if err := tx.Get(ctx, row); err != nil {
		if !record.IsNotFound(err) {
			return nil, err
		}
		if !reserve {
			return nil, watch.ErrForbidden
		}
		issuer = watchTelegramIssuer{BotID: botID, OwnerID: owner, Scope: scope.Scope(), CreatedAt: s.now().UTC()}
		return row, nil
	}
	if issuer.BotID != botID || issuer.OwnerID != owner || issuer.Scope != scope.Scope() || issuer.CreatedAt.IsZero() {
		return nil, watch.ErrForbidden
	}
	return nil, nil
}
