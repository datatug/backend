// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/host4datatug"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dal4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

type purchaseBillingHome struct{ db dal.DB }

// Recovery only binds existing native records. The purchase resolver below
// remains the sole path here that may bootstrap a missing personal home.
func (h purchaseBillingHome) ReadBillingHome(ctx context.Context, buyer string) (home string, err error) {
	err = h.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		user, err := dal4userus.GetUserByID(ctx, tx, buyer)
		if record.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if user.Data == nil || user.Data.MergedIntoUserID != "" {
			return subscriptions.ErrAccountNotAdmin
		}
		personal := user.Data.GetSpaceBriefsByType(coretypes.SpaceTypePersonal)
		if len(personal) > 1 {
			return subscriptions.ErrAccountNotAdmin
		}
		for id := range personal {
			home = id
		}
		return nil
	})
	return
}

func (h purchaseBillingHome) ResolveBillingHome(ctx context.Context, buyer string) (string, error) {
	return resolveCheckoutPersonalSpace(ctx, h.db, buyer)
}
func (purchaseBillingHome) VerifyBillingHome(ctx context.Context, tx dal.ReadTransaction, buyer, home string) error {
	return host4datatug.PersonalOwner().VerifyPersonalOwner(ctx, tx, buyer, home)
}

// These bindings translate native Core operations only. Purchase eligibility,
// money fences, one-base-per-Space and idempotent attachment live in Paymentus.
type purchaseSpacePlatform struct{ db dal.DB }

func (purchaseSpacePlatform) ReadAuthorizedSpaceKind(ctx context.Context, tx dal.ReadTransaction, buyer, space string) (string, error) {
	if err := facade4spaceus.NewCurrentSpaceAccessAuthority().AuthorizePurchaseInSession(ctx, tx, coretypes.SpaceID(space), buyer); err != nil {
		return "", err
	}
	entry, err := facade4spaceus.GetSpaceByID(ctx, tx, coretypes.SpaceID(space))
	if err != nil {
		return "", err
	}
	return string(entry.Data.Type), nil
}
func (p purchaseSpacePlatform) CreateBusinessSpace(ctx context.Context, buyer, key, title string) (string, error) {
	created, err := facade4spaceus.CreateSpace(facade.NewContextWithUserID(facade.WithSneatDB(ctx, p.db), buyer), dto4spaceus.CreateSpaceRequest{Type: coretypes.SpaceTypeCompany, Title: title, RequestID: key})
	return string(created.Space.ID), err
}
func (p purchaseSpacePlatform) PlanBusinessSpaceActivation(ctx context.Context, tx dal.ReadwriteTransaction, buyer, space, id string, at time.Time) (subscriptions.PreparedPurchaseSpaceActivation, error) {
	return facade4spaceus.NewCapabilityAuthority().PlanRoleCapabilityActivationInTransaction(
		facade.NewContextWithUserID(facade.WithSneatDB(ctx, p.db), buyer), tx,
		contract4spaceus.ReserveRoleCapabilityRequest{ReserveCapabilityRequest: contract4spaceus.ReserveCapabilityRequest{SpaceID: coretypes.SpaceID(space), Capability: "datatug", Purpose: "subscription-attachment", Stage: "paid-space-setup", CommandID: id, TTL: time.Minute}, RequiredRoles: []string{"owner", "admin"}}, at)
}

func newBusinessPurchaseAccounts(db dal.DB, mode subscriptions.Mode, current *subscriptions.CurrentSpaceServiceAuthority, providerAccountID string) (*subscriptions.PurchaseAccounts, *subscriptions.PurchaseSpaceReader, error) {
	accounts, err := subscriptions.NewPurchaseAccounts(subscriptions.PurchaseAccountsConfig{
		DB: db, Home: purchaseBillingHome{db: db}, Spaces: subscriptions.NativePurchaseSpaces{Platform: purchaseSpacePlatform{db: db}, Legacy: current, SpaceKind: string(coretypes.SpaceTypeCompany), ServiceID: "datatug"},
		Owner: subscriptions.NewDalgoAccountReconciliationStore(db), Products: map[string]bool{"datatug-business-usage": true}, OptionalPersonalProductID: "datatug-pro", MaxEvidenceAge: businessCurrentEvidenceMaxAge,
		TransferSafety: subscriptions.UnusedUsagePeriodTransfer{Pricing: map[string]subscriptions.UsagePricingConfig{"datatug-business-usage": subscriptions.DataTugBusinessUsagePricing()}},
	})
	if err != nil {
		return nil, nil, err
	}
	reader, err := subscriptions.NewPurchaseSpaceReader(accounts, mode, providerAccountID, current, current, businessCurrentEvidenceMaxAge)
	return accounts, reader, err
}

var newBusinessPurchaseAccountsFunc = newBusinessPurchaseAccounts

func configureBusinessAccountCheckout(db dal.DB, cfg *subscriptions.Config) error {
	live, err := BusinessLiveCheckoutEnabled()
	if err != nil {
		return err
	}
	if !live && !BusinessTestCheckoutEnabled() {
		return nil
	}
	var current *subscriptions.CurrentSpaceServiceAuthority
	var purchase subscriptions.ServicePurchaseConfig
	mode := subscriptions.ModeLive
	if BusinessTestCheckoutEnabled() {
		mode = subscriptions.ModeTest
		_, current, purchase, err = newBusinessTestCurrentAuthority(db, cfg.Test)
	} else {
		_, current, purchase, err = newBusinessLiveCurrentAuthority(db, cfg.Live)
	}
	if err != nil {
		return err
	}
	accounts, _, err := newBusinessPurchaseAccountsFunc(db, mode, current, purchase.ProviderAccountID)
	if err != nil {
		return err
	}
	cfg.PurchaseAccounts = accounts
	cfg.AccountProductOffers = map[subscriptions.Mode]map[string]subscriptions.OfferSpec{mode: {purchase.ProductID: purchase.Offer}}
	if cfg.EnabledAccountPlans == nil {
		cfg.EnabledAccountPlans = map[string]bool{}
	}
	for _, id := range purchase.PlanIDs {
		cfg.EnabledAccountPlans[id] = true
	}
	cfg.AccountCheckoutEnabled = true
	cfg.AccountReconciliation.PlanSink = subscriptions.AccountPlanRouter{subscriptions.AccountKindPersonal: cfg.AccountReconciliation.PlanSink, subscriptions.AccountKindOrganisation: accounts}
	if mode == subscriptions.ModeTest && cfg.SignedEventScope != nil {
		cfg.SignedEventScope.PlanIDs = append(cfg.SignedEventScope.PlanIDs, purchase.PlanIDs...)
	}
	return nil
}
