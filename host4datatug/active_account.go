// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

// NewActiveAccountChecker requires an explicitly initialized Firebase Admin user
// reader. It reads existing users only; it never bootstraps a Space or entitlement.
// Firebase verification is a preflight (including retries), never atomic with
// Firestore. Native fence callbacks reuse only their exact trusted owner reader;
// ordinary callers read the configured database in their own read transaction.
func NewActiveAccountChecker(db dal.DB, readUser func(context.Context, string) (*sneatauth.AuthUserInfo, error)) (func(context.Context, string) error, error) {
	if db == nil || readUser == nil {
		return nil, facade4datatug.ErrDetectiveUnavailable
	}
	return func(ctx context.Context, actor string) error {
		if actor == "" || currentProjectActorID(ctx) != actor {
			return facade4datatug.ErrDetectiveUnauthorized
		}
		user, err := readUser(ctx, actor)
		if err != nil {
			return fmt.Errorf("%w: auth account lookup: %w", facade4datatug.ErrDetectiveUnavailable, err)
		}
		if user == nil || user.AuthProviderUserInfo == nil || user.UID != actor || user.Disabled {
			return facade4datatug.ErrDetectiveUnauthorized
		}
		read := func(ctx context.Context, tx dal.ReadTransaction) error {
			entry := dbo4userus.NewUserEntry(actor)
			if err := tx.Get(ctx, entry.Record); err != nil {
				if record.IsNotFound(err) {
					return facade4datatug.ErrDetectiveUnauthorized
				}
				return fmt.Errorf("%w: native account lookup: %w", facade4datatug.ErrDetectiveUnavailable, err)
			}
			if entry.Data.Status != dbmodels.StatusActive || entry.Data.MergedIntoUserID != "" {
				return facade4datatug.ErrDetectiveUnauthorized
			}
			return nil
		}
		if tx, ok := facade4datatug.NativeSessionAccountReader(ctx, actor, db); ok {
			return read(ctx, tx)
		}
		return db.RunReadonlyTransaction(ctx, read)
	}, nil
}
