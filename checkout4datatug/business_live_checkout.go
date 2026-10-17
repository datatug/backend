// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
)

const (
	// BusinessLiveCheckoutEnabledEnv arms the Business LIVE checkout: empty or
	// "0" leaves it closed, "1" arms it.
	BusinessLiveCheckoutEnabledEnv = "DATATUG_BUSINESS_LIVE_CHECKOUT_ENABLED"
	// BusinessLiveAccountEnv holds the fixed LIVE Stripe account ID (acct_...).
	BusinessLiveAccountEnv = "DATATUG_BUSINESS_STRIPE_LIVE_ACCOUNT_ID"
	// BusinessLiveCouponEnv holds the LIVE Stripe coupon ID of the founding offer.
	BusinessLiveCouponEnv         = "DATATUG_BUSINESS_STRIPE_LIVE_COUPON_ID"
	businessCurrentEvidenceMaxAge = 30 * time.Minute
	businessOfferID               = "datatug-founding"
	businessOfferPercentOff       = 30
	businessOfferPlaces           = 30
	businessOfferFamily           = "datatug"
)

var errBusinessLiveCheckoutConfig = errors.New("DataTug Business LIVE checkout configuration is invalid")

func BusinessLiveCheckoutEnabled() (bool, error) {
	value := os.Getenv(BusinessLiveCheckoutEnabledEnv)
	switch value {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, fmt.Errorf("%w: %s must be empty, '0', or '1'", errBusinessLiveCheckoutConfig, BusinessLiveCheckoutEnabledEnv)
	}
}

func businessLivePurchaseConfig(accountID, couponID string) subscriptions.ServicePurchaseConfig {
	return subscriptions.ServicePurchaseConfig{
		ServiceID: "datatug", StorefrontID: "datatug", ProductID: "datatug-business-usage",
		CatalogueVersion:  "datatug-business-usage-v1",
		PlanIDs:           []string{"datatug-business-usage-monthly", "datatug-business-usage-annual"},
		ProviderAccountID: accountID, OwnerFamily: "datatug", Currency: "eur",
		Offer:  businessOfferSpec(couponID),
		Return: subscriptions.ServiceReturnContract{ID: "datatug-business-return-v1", URL: businessReturnURL},
	}
}

func businessOfferSpec(couponID string) subscriptions.OfferSpec {
	return subscriptions.OfferSpec{
		ID: businessOfferID, CouponID: couponID, Name: "Business launch price",
		PercentOff: businessOfferPercentOff, Places: businessOfferPlaces, Family: businessOfferFamily,
	}
}

func newBusinessLiveCurrentAuthority(db dal.DB, keys subscriptions.Keys) (*stripeplumbing.ServiceCheckoutClient, *subscriptions.CurrentSpaceServiceAuthority, subscriptions.ServicePurchaseConfig, error) {
	if db == nil || !validBusinessLiveKeys(keys) {
		return nil, nil, subscriptions.ServicePurchaseConfig{}, errBusinessLiveCheckoutConfig
	}
	return buildBusinessLiveCurrentAuthority(db, keys.SecretKey, os.Getenv(BusinessLiveAccountEnv), os.Getenv(BusinessLiveCouponEnv))
}

// buildBusinessLiveCurrentAuthority binds the LIVE provider client and the
// mode-pinned current-service authority from explicit values. It needs only
// the Stripe secret key: the publishable key and webhook secret belong to the
// checkout host and are validated by its own constructors.
func buildBusinessLiveCurrentAuthority(db dal.DB, secretKey, accountID, couponID string) (*stripeplumbing.ServiceCheckoutClient, *subscriptions.CurrentSpaceServiceAuthority, subscriptions.ServicePurchaseConfig, error) {
	if db == nil || !validBusinessLiveSecretKey(secretKey) ||
		!validBusinessLiveIdentifier(accountID) || !strings.HasPrefix(accountID, "acct_") ||
		!validBusinessLiveIdentifier(couponID) {
		return nil, nil, subscriptions.ServicePurchaseConfig{}, errBusinessLiveCheckoutConfig
	}
	client, err := newServiceCheckoutClientFunc(stripeplumbing.NewClient(secretKey), stripeplumbing.ServiceModeLive)
	if err != nil {
		return nil, nil, subscriptions.ServicePurchaseConfig{}, fmt.Errorf("configure Business LIVE provider client: %w", err)
	}
	purchase := businessLivePurchaseConfig(accountID, couponID)
	current, err := newCurrentSpaceServiceAuthorityFunc(db, client, subscriptions.CurrentSpaceServiceConfig{
		Enabled: true, Mode: subscriptions.ModeLive, Purchase: purchase, MaxEvidenceAge: businessCurrentEvidenceMaxAge,
	})
	if err != nil {
		return nil, nil, subscriptions.ServicePurchaseConfig{}, fmt.Errorf("configure Business LIVE current authority: %w", err)
	}
	return client, current, purchase, nil
}

func validBusinessLiveKeys(keys subscriptions.Keys) bool {
	return validBusinessLiveSecretKey(keys.SecretKey) &&
		strings.HasPrefix(keys.PublishableKey, "pk_live_") && len(keys.PublishableKey) > len("pk_live_") &&
		strings.HasPrefix(keys.WebhookSecret, "whsec_") && len(keys.WebhookSecret) > len("whsec_")
}

func validBusinessLiveSecretKey(secretKey string) bool {
	return strings.HasPrefix(secretKey, "sk_live_") && len(secretKey) > len("sk_live_")
}

func validBusinessLiveIdentifier(value string) bool {
	if value == "" || len(value) > 128 || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

func configuredBusinessLiveAuthority(db dal.DB, keys subscriptions.Keys) (*subscriptions.CurrentSpaceServiceAuthority, error) {
	enabled, err := BusinessLiveCheckoutEnabled()
	if err != nil || !enabled {
		return nil, err
	}
	_, authority, _, err := newBusinessLiveCurrentAuthority(db, keys)
	return authority, err
}

// BusinessProjectAccessOptions supplies the same mode-pinned native current
// owner authority used by checkout to the DataTug route composition. Empty
// configuration deliberately leaves the existing Pro-only service selected.
func BusinessProjectAccessOptions(db dal.DB) (facade4datatug.BusinessSharedProjectOptions, error) {
	if BusinessTestCheckoutEnabled() {
		_, authority, _, err := newBusinessTestCurrentAuthority(db, subscriptions.ConfigFromEnv().Test)
		if err != nil {
			return facade4datatug.BusinessSharedProjectOptions{}, err
		}
		_, reader, err := newBusinessPurchaseAccounts(db, subscriptions.ModeTest, authority, os.Getenv(BusinessTestAccountEnv))
		return facade4datatug.BusinessSharedProjectOptions{ServiceReader: reader}, err
	}
	enabled, err := BusinessLiveCheckoutEnabled()
	if err != nil || !enabled {
		return facade4datatug.BusinessSharedProjectOptions{}, err
	}
	keys := subscriptions.ConfigFromEnv().Live
	_, authority, _, err := newBusinessLiveCurrentAuthority(db, keys)
	if err != nil {
		return facade4datatug.BusinessSharedProjectOptions{}, err
	}
	_, reader, err := newBusinessPurchaseAccounts(db, subscriptions.ModeLive, authority, os.Getenv(BusinessLiveAccountEnv))
	return facade4datatug.BusinessSharedProjectOptions{ServiceReader: reader}, err
}

func BusinessLiveCheckoutHandler(db dal.DB) (http.Handler, error) {
	enabled, err := BusinessLiveCheckoutEnabled()
	if err != nil || !enabled {
		return nil, err
	}
	if BusinessTestCheckoutEnabled() {
		return nil, fmt.Errorf("%w: TEST and LIVE Business checkout cannot be armed together", errBusinessLiveCheckoutConfig)
	}
	cfg := subscriptions.ConfigFromEnv()
	client, current, purchase, err := newBusinessLiveCurrentAuthority(db, cfg.Live)
	if err != nil {
		return nil, err
	}
	service, err := newSpaceServicePurchaseServiceFunc(db, host4datatug.BusinessCheckoutCaller{},
		currentSpacePurchaseAccess{core: facade4spaceus.NewCurrentSpaceAccessAuthority()}, client,
		subscriptions.SpaceServicePurchaseConfig{Enabled: true, Mode: subscriptions.ModeLive, Purchase: purchase, CurrentReader: current})
	if err != nil {
		return nil, fmt.Errorf("configure Business LIVE checkout service: %w", err)
	}
	return subscriptions.NewSpaceServiceHTTPHandler(subscriptions.ServiceHTTPConfig{
		Enabled: true, Mode: subscriptions.ModeLive, Service: service, ServiceID: "datatug",
		CaptureReportedCheckoutIP: true,
		PublishableKey:            cfg.Live.PublishableKey,
		AllowedOrigins:            []string{TestAppOrigin, TestPublicOrigin},
	})
}

var (
	newServiceCheckoutClientFunc        = stripeplumbing.NewServiceCheckoutClient
	newCurrentSpaceServiceAuthorityFunc = subscriptions.NewCurrentSpaceServiceAuthority
	newSpaceServicePurchaseServiceFunc  = subscriptions.NewSpaceServicePurchaseService
	newServiceReceiptReconcilerFunc     = subscriptions.NewServiceReceiptReconciler
	businessUsageInvoiceMoneyRouterFunc = businessUsageInvoiceMoneyRouter
)

func configureBusinessLiveSignedEvents(db dal.DB, cfg *subscriptions.Config) error {
	enabled, err := BusinessLiveCheckoutEnabled()
	if err != nil || !enabled {
		return err
	}
	if BusinessTestCheckoutEnabled() || cfg == nil {
		return fmt.Errorf("%w: contradictory or missing host configuration", errBusinessLiveCheckoutConfig)
	}
	client, current, purchase, err := newBusinessLiveCurrentAuthority(db, cfg.Live)
	if err != nil {
		return err
	}
	receipts, err := newServiceReceiptReconcilerFunc(db, client, subscriptions.ServiceReceiptConfig{
		Enabled: true, Mode: subscriptions.ModeLive, Purchase: purchase,
	})
	if err != nil {
		return fmt.Errorf("configure Business LIVE receipt reconciler: %w", err)
	}
	usageMoney, err := businessUsageInvoiceMoneyRouterFunc(db, subscriptions.ModeLive)
	if err != nil {
		return fmt.Errorf("configure Business LIVE usage invoice router: %w", err)
	}
	signedEvents, err := subscriptions.NewServiceSignedEventService(receipts, client,
		subscriptions.ServiceSignedEventConfig{
			Enabled: true, Mode: subscriptions.ModeLive,
			BuyerPolicy: subscriptions.ServiceEventBuyerPolicyPurchaseTicket, CurrentAuthority: current,
			UsageInvoiceMoney: usageMoney,
		}, businessMoneyOptions(cfg))
	if err != nil {
		return fmt.Errorf("configure Business LIVE signed events: %w", err)
	}
	cfg.SpaceServiceSignedEvents = signedEvents
	return nil
}
