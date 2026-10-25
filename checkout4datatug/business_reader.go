// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"errors"
	"os"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/subscriptions"
)

// BusinessReaderConfig is everything the read-only Business current
// subscription reader needs. Unlike the checkout host it does not need the
// Stripe publishable key or the webhook secret, because the reader never opens
// a checkout session and never receives a webhook.
type BusinessReaderConfig struct {
	// Mode is subscriptions.ModeLive or subscriptions.ModeTest.
	Mode subscriptions.Mode
	// SecretKey is the Stripe secret key: sk_live_... for LIVE, sk_test_... for TEST.
	SecretKey string
	// AccountID is the fixed Stripe account ID (acct_...) of the mode.
	AccountID string
	// CouponID is the Stripe coupon ID of the founding offer in the mode.
	CouponID string
}

var errBusinessReaderConfig = errors.New("DataTug Business current subscription reader configuration is invalid")

// BusinessReaderConfigFromEnv reads the reader configuration from the process
// environment. armed is false, with no error, when neither Business arm is set.
//
// The environment variables it reads:
//
//	LIVE: DATATUG_BUSINESS_LIVE_CHECKOUT_ENABLED=1, STRIPE_SECRET_KEY_LIVE,
//	      DATATUG_BUSINESS_STRIPE_LIVE_ACCOUNT_ID, DATATUG_BUSINESS_STRIPE_LIVE_COUPON_ID
//	TEST: DATATUG_STRIPE_TEST_PREVIEW=1, DATATUG_BUSINESS_TEST_CHECKOUT_ENABLED=1,
//	      STRIPE_SECRET_KEY_TEST, DATATUG_BUSINESS_STRIPE_TEST_ACCOUNT_ID,
//	      DATATUG_BUSINESS_STRIPE_TEST_COUPON_ID
//
// Arming both modes, or the LIVE arm inside the isolated TEST preview profile,
// is a configuration error. The values themselves are
// validated by NewBusinessCurrentSubscriptionReader.
func BusinessReaderConfigFromEnv() (cfg BusinessReaderConfig, armed bool, err error) {
	live, err := BusinessLiveCheckoutEnabled()
	if err != nil {
		return cfg, false, err
	}
	test := BusinessTestCheckoutEnabled()
	switch {
	case live && (test || TestPreviewEnabled()):
		// A process on the isolated TEST preview profile never reads LIVE, even
		// when the TEST Business arm is unset.
		return cfg, false, errBusinessReaderConfig
	case test:
		return BusinessReaderConfig{
			Mode:      subscriptions.ModeTest,
			SecretKey: os.Getenv(subscriptions.EnvSecretKeyTest),
			AccountID: os.Getenv(BusinessTestAccountEnv),
			CouponID:  os.Getenv(BusinessTestCouponEnv),
		}, true, nil
	case live:
		return BusinessReaderConfig{
			Mode:      subscriptions.ModeLive,
			SecretKey: os.Getenv(subscriptions.EnvSecretKeyLive),
			AccountID: os.Getenv(BusinessLiveAccountEnv),
			CouponID:  os.Getenv(BusinessLiveCouponEnv),
		}, true, nil
	}
	return cfg, false, nil
}

// NewBusinessCurrentSubscriptionReader returns the read-only reader of a
// Space's current Business subscription for hosts that do not take payments.
// It performs no provider request at construction and never mounts a checkout
// route or webhook. Every value is validated before any client is built.
func NewBusinessCurrentSubscriptionReader(db dal.DB, cfg BusinessReaderConfig) (*subscriptions.PurchaseSpaceReader, error) {
	reader, _, _, err := newBusinessCurrentSubscriptionComponents(db, cfg)
	return reader, err
}

// NewBusinessCurrentSubscriptionAccess composes a provider-free reader and a
// separate bounded, GET-only evidence capability. Construction performs no
// database or provider reads; explicit authorized commands invoke the ensurer.
func NewBusinessCurrentSubscriptionAccess(db dal.DB, cfg BusinessReaderConfig) (*subscriptions.PurchaseSpaceReader, facade4datatug.BusinessSpaceEvidenceEnsurer, error) {
	reader, current, client, err := newBusinessCurrentSubscriptionComponents(db, cfg)
	if err != nil {
		return nil, nil, err
	}
	recovery, err := newBusinessAccountExpiryRecoveryFunc(subscriptions.AccountExpiredSessionRecoveryConfig{
		Enabled: true, Mode: cfg.Mode, Current: current, Gateway: client,
	})
	if err != nil {
		return nil, nil, err
	}
	ensurer, err := newBusinessEvidenceEnsurerFunc(subscriptions.PurchaseSpaceEvidenceEnsurerConfig{
		Reader: reader, Legacy: current, Gateway: stripeplumbing.NewClient(cfg.SecretKey),
		Quotes: subscriptions.NewDalgoOfferLedger(db).(subscriptions.AccountQuoteLookup), Timeout: 10 * time.Second,
		AccountExpiryRecovery: recovery,
	})
	if err != nil {
		return nil, nil, err
	}
	return reader, ensurer, nil
}

var newBusinessEvidenceEnsurerFunc = subscriptions.NewPurchaseSpaceEvidenceEnsurer
var newBusinessAccountExpiryRecoveryFunc = subscriptions.NewAccountExpiredSessionRecovery

func newBusinessCurrentSubscriptionComponents(db dal.DB, cfg BusinessReaderConfig) (*subscriptions.PurchaseSpaceReader, *subscriptions.CurrentSpaceServiceAuthority, *stripeplumbing.ServiceCheckoutClient, error) {
	if db == nil {
		return nil, nil, nil, errBusinessReaderConfig
	}
	var current *subscriptions.CurrentSpaceServiceAuthority
	var client *stripeplumbing.ServiceCheckoutClient
	var purchase subscriptions.ServicePurchaseConfig
	var err error
	switch cfg.Mode {
	case subscriptions.ModeLive:
		client, current, purchase, err = buildBusinessLiveCurrentAuthority(db, cfg.SecretKey, cfg.AccountID, cfg.CouponID)
	case subscriptions.ModeTest:
		if !strings.HasPrefix(cfg.SecretKey, "sk_test_") || len(cfg.SecretKey) <= len("sk_test_") ||
			!validBusinessLiveIdentifier(cfg.AccountID) || !strings.HasPrefix(cfg.AccountID, "acct_") {
			return nil, nil, nil, errBusinessReaderConfig
		}
		if err = validateBusinessTestCouponID(cfg.CouponID); err != nil {
			return nil, nil, nil, err
		}
		client, current, purchase, err = buildBusinessTestCurrentAuthority(db, cfg.SecretKey, cfg.AccountID, cfg.CouponID)
	default:
		return nil, nil, nil, errBusinessReaderConfig
	}
	if err != nil {
		return nil, nil, nil, err
	}
	_, reader, err := newBusinessPurchaseAccountsFunc(db, cfg.Mode, current, purchase.ProviderAccountID)
	return reader, current, client, err
}
