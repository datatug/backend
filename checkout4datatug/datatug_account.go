// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/host4datatug"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/auth/facade4auth"
)

// liveSubscriptionReader belongs to Paymentus; it must decide whether the
// current provider subscription has genuinely ended. An owner fence alone is
// insufficient because it intentionally retains ended ownership history.
type liveSubscriptionReader interface {
	ReadAccountLiveSubscription(context.Context, subscriptions.Mode, string, string) (bool, error)
}

type checkoutAccountResolver struct {
	db       dal.DB
	activity liveSubscriptionReader
}

func (r checkoutAccountResolver) ResolveCheckoutAccount(ctx context.Context, buyerID string, product subscriptions.ProductSpec) (subscriptions.AccountIntent, error) {
	// The legacy port has no trusted mode; admitting against a guessed namespace
	// could let a test purchase block or authorize a live purchase.
	return subscriptions.AccountIntent{}, subscriptions.ErrAccountNotAdmin
}

// ResolveCheckoutAccountForMode is used only when Paymentus supplies its
// server-resolved mode. Until that released port exists the old method above
// keeps this checkout arm closed.
func (r checkoutAccountResolver) ResolveCheckoutAccountForMode(ctx context.Context, mode subscriptions.Mode, buyerID string, product subscriptions.ProductSpec) (subscriptions.AccountIntent, error) {
	if r.db == nil || r.activity == nil || buyerID == "" || product.Family != "datatug" ||
		product.AccountKind != subscriptions.AccountKindPersonal {
		return subscriptions.AccountIntent{}, subscriptions.ErrAccountNotAdmin
	}
	accountID, err := resolveCheckoutPersonalSpace(ctx, r.db, buyerID)
	if err != nil {
		return subscriptions.AccountIntent{}, err
	}
	live, err := r.activity.ReadAccountLiveSubscription(ctx, mode, product.Family, accountID)
	if err != nil {
		return subscriptions.AccountIntent{}, err
	}
	return subscriptions.AccountIntent{ID: accountID, Kind: subscriptions.AccountKindPersonal, LiveSubscription: live}, nil
}

func resolveCheckoutPersonalSpace(ctx context.Context, db dal.DB, buyerID string) (string, error) {
	account, err := host4datatug.PersonalAccountForCheckout(ctx, db, buyerID, nil)
	if err != nil {
		bootstrap, bootstrapErr := verifiedBootstrap(ctx, buyerID)
		if bootstrapErr != nil {
			return "", subscriptions.ErrAccountNotAdmin
		}
		account, err = host4datatug.PersonalAccountForCheckout(ctx, db, buyerID, &bootstrap)
		if err != nil {
			return "", subscriptions.ErrAccountNotAdmin
		}
	}
	return account.ID, nil
}

func verifiedBootstrap(ctx context.Context, buyerID string) (facade4auth.VerifiedPersonalBootstrap, error) {
	return host4datatug.VerifiedPersonalBootstrap(ctx, buyerID)
}
