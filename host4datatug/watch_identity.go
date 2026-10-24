package host4datatug

import (
	"context"
	"errors"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

// NewWatchIdentityReader never bootstraps accounts. Native status, personal
// account ownership and verified recipient evidence are reread in the caller's
// transaction; Firebase status is an additional bounded provider preflight.
func NewWatchIdentityReader(readUser func(context.Context, string) (*sneatauth.AuthUserInfo, error)) (facade4datatug.WatchIdentityReader, error) {
	if readUser == nil {
		return nil, watch.ErrInvalid
	}
	return func(ctx context.Context, tx dal.ReadTransaction, userID string) (watch.RecipientAuthority, error) {
		var result watch.RecipientAuthority
		if userID == "" || tx == nil {
			return result, watch.ErrForbidden
		}
		entry := dbo4userus.NewUserEntry(userID)
		if err := tx.Get(ctx, entry.Record); err != nil {
			if record.IsNotFound(err) {
				return result, watch.ErrForbidden
			}
			return result, err
		}
		if entry.Data.Status != dbmodels.StatusActive || entry.Data.MergedIntoUserID != "" || entry.Data.IsAnonymous {
			return result, watch.ErrForbidden
		}
		account := entry.Data.GetPersonalSpaceID()
		if account == "" {
			return result, watch.ErrForbidden
		}
		if err := facade4spaceus.VerifyPersonalSpaceOwner(ctx, tx, userID, account); err != nil {
			if errors.Is(err, facade.ErrUnauthorized) || record.IsNotFound(err) {
				return result, watch.ErrForbidden
			}
			return result, err
		}
		providerCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		provider, err := readUser(providerCtx, userID)
		if err != nil {
			return result, facade4datatug.ErrDetectiveUnavailable
		}
		if provider == nil || provider.AuthProviderUserInfo == nil || provider.UID != userID || provider.Disabled {
			return result, watch.ErrForbidden
		}
		result.AccountID = string(account)
		if provider.EmailVerified && entry.Data.EmailVerified && provider.Email == entry.Data.Email {
			result.Email = provider.Email
		}
		// Firebase's phoneNumber is a verified authentication factor, unlike user
		// profile phone fields. It is never accepted from a subscription request.
		result.Phone = provider.PhoneNumber
		return result, nil
	}, nil
}
