// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/host4datatug"
	"github.com/sneat-co/paymentus/backend/moneyevents"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

const (
	// BusinessTestAccountEnv holds the fixed TEST Stripe account ID (acct_...).
	BusinessTestAccountEnv = "DATATUG_BUSINESS_STRIPE_TEST_ACCOUNT_ID"
	// BusinessTestCouponEnv holds the TEST Stripe coupon ID of the founding offer.
	BusinessTestCouponEnv = "DATATUG_BUSINESS_STRIPE_TEST_COUPON_ID"
	businessReturnURL     = "https://datatug.app/business/checkout/return"
	// BusinessServicePrefix is the path prefix, under the checkout mount, of the
	// Business space-service checkout.
	BusinessServicePrefix = "/space-service"
	// BusinessTestAdmissionTaskKey is the delayer key of IssueBusinessTestAdmission.
	BusinessTestAdmissionTaskKey = "IssueBusinessTestAdmission"
)

// currentSpacePurchaseAccess only translates IDs and the already-owned DAL
// transaction into Core's purchase authority; no role or money policy lives
// in this host.
type currentSpacePurchaseAccess struct {
	core contract4spaceus.SpacePurchaseAuthority
}

func (a currentSpacePurchaseAccess) AuthorizePurchaseInSession(ctx context.Context, tx dal.ReadTransaction, spaceID, actorID string) error {
	if a.core == nil {
		return subscriptions.ErrTestServiceAccess
	}
	return a.core.AuthorizePurchaseInSession(ctx, tx, coretypes.SpaceID(spaceID), actorID)
}

// The process's already-reviewed TEST UID is the only buyer eligible for this
// exercise; a request body, email or Space selection cannot broaden it.
type businessTestBuyerEligibility struct{ uid string }

func (e businessTestBuyerEligibility) EligibleTESTCheckout(_ context.Context, actorID string) (bool, error) {
	return e.uid != "" && actorID == e.uid, nil
}

var (
	newBusinessTestCurrentAuthorityFunc = newBusinessTestCurrentAuthority
	newTestServiceAdmissionIssuerFunc   = subscriptions.NewTestServiceAdmissionIssuer
	newServiceSignedEventServiceFunc    = subscriptions.NewServiceSignedEventService
)

// BusinessTestCheckoutHandler creates a handler only on the isolated TEST
// process with its separate arm. It performs no provider request at startup.
func BusinessTestCheckoutHandler(db dal.DB) (http.Handler, error) {
	if !BusinessTestCheckoutEnabled() {
		return nil, nil
	}
	accountID := os.Getenv(BusinessTestAccountEnv)
	cfg := subscriptions.ConfigFromEnv()
	if db == nil || accountID == "" || cfg.Test.SecretKey == "" || cfg.Test.PublishableKey == "" {
		return nil, errors.New("business TEST checkout host configuration incomplete")
	}
	gateway, current, purchase, err := newBusinessTestCurrentAuthorityFunc(db, cfg.Test)
	if err != nil {
		return nil, err
	}
	service, err := newSpaceServicePurchaseServiceFunc(db, host4datatug.BusinessCheckoutCaller{},
		currentSpacePurchaseAccess{core: facade4spaceus.NewCurrentSpaceAccessAuthority()}, gateway,
		subscriptions.SpaceServicePurchaseConfig{
			Enabled: true, Mode: subscriptions.ModeTest,
			Purchase:        purchase,
			TestEligibility: businessTestBuyerEligibility{uid: TestPreviewBuyerUID()},
			CurrentReader:   current,
		})
	if err != nil {
		return nil, err
	}
	return subscriptions.NewSpaceServiceHTTPHandler(subscriptions.ServiceHTTPConfig{
		Enabled: true, Mode: subscriptions.ModeTest, Service: service, ServiceID: "datatug",
		CaptureReportedCheckoutIP: true,
		PublishableKey:            cfg.Test.PublishableKey,
		AllowedOrigins:            []string{TestAppOrigin, TestOrigin},
	})
}

func businessTestPurchaseConfig(accountID, couponID string) subscriptions.ServicePurchaseConfig {
	return subscriptions.ServicePurchaseConfig{
		ServiceID: "datatug", StorefrontID: "datatug", ProductID: "datatug-business-usage",
		CatalogueVersion: "datatug-business-usage-v1", PlanIDs: TestPreviewBusinessPlanIDs(),
		ProviderAccountID: accountID, OwnerFamily: businessOfferFamily, Currency: "eur",
		Offer:  businessOfferSpec(couponID),
		Return: subscriptions.ServiceReturnContract{ID: "datatug-business-return-v1", URL: businessReturnURL},
	}
}

func ConfiguredBusinessTestCouponID() (string, error) {
	couponID := os.Getenv(BusinessTestCouponEnv)
	if err := validateBusinessTestCouponID(couponID); err != nil {
		return "", err
	}
	return couponID, nil
}

func validateBusinessTestCouponID(couponID string) error {
	proOffer := subscriptions.OfferByID(businessOfferID)
	if !validBusinessLiveIdentifier(couponID) || couponID == businessOfferID || proOffer == nil || couponID == proOffer.CouponID {
		return errors.New("business TEST checkout requires a distinct configured TEST coupon")
	}
	return nil
}

// configureBusinessTestSignedEvents binds the released TEST receipt and signed
// event rails to the same database, account, buyer and purchase contract used
// by the HTTP checkout handler. Constructors are local-only and make no
// provider requests.
func configureBusinessTestSignedEvents(db dal.DB, cfg *subscriptions.Config) error {
	if !BusinessTestCheckoutEnabled() {
		return nil
	}
	if db == nil || cfg == nil || cfg.Test.SecretKey == "" || cfg.SignedEventScope == nil || cfg.SignedEventScope.Validate() != nil ||
		cfg.SignedEventScope.Mode != subscriptions.ModeTest || cfg.SignedEventScope.BuyerID != TestPreviewBuyerUID() {
		return errors.New("business TEST signed event configuration incomplete")
	}
	client, current, purchase, err := newBusinessTestCurrentAuthorityFunc(db, cfg.Test)
	if err != nil {
		return err
	}
	receipts, err := newServiceReceiptReconcilerFunc(db, client, subscriptions.ServiceReceiptConfig{
		Enabled: true, Mode: subscriptions.ModeTest, Purchase: purchase,
	})
	if err != nil {
		return err
	}
	usageMoney, err := businessUsageInvoiceMoneyRouterFunc(db, subscriptions.ModeTest)
	if err != nil {
		return fmt.Errorf("configure Business TEST usage invoice router: %w", err)
	}
	signedEvents, err := newServiceSignedEventServiceFunc(receipts, client,
		subscriptions.ServiceSignedEventConfig{Enabled: true, Mode: subscriptions.ModeTest, BuyerID: TestPreviewBuyerUID(), CurrentAuthority: current, UsageInvoiceMoney: usageMoney}, businessMoneyOptions(cfg))
	if err != nil {
		return err
	}
	cfg.SpaceServiceSignedEvents = signedEvents
	return nil
}

// The isolated TEST process uses the same native signed-owner projection as
// LIVE. Construction binds mode and account without reading the provider.
func newBusinessTestCurrentAuthority(db dal.DB, keys subscriptions.Keys) (*stripeplumbing.ServiceCheckoutClient, *subscriptions.CurrentSpaceServiceAuthority, subscriptions.ServicePurchaseConfig, error) {
	var empty subscriptions.ServicePurchaseConfig
	live, err := BusinessLiveCheckoutEnabled()
	if err != nil || live || !BusinessTestCheckoutEnabled() || db == nil ||
		!strings.HasPrefix(keys.SecretKey, "sk_test_") || len(keys.SecretKey) <= len("sk_test_") {
		return nil, nil, empty, errors.New("business TEST current authority requires an isolated TEST binding")
	}
	accountID := os.Getenv(BusinessTestAccountEnv)
	if !validBusinessLiveIdentifier(accountID) || !strings.HasPrefix(accountID, "acct_") {
		return nil, nil, empty, errors.New("business TEST current authority account is invalid")
	}
	couponID, err := ConfiguredBusinessTestCouponID()
	if err != nil {
		return nil, nil, empty, err
	}
	return buildBusinessTestCurrentAuthority(db, keys.SecretKey, accountID, couponID)
}

// buildBusinessTestCurrentAuthority binds the TEST provider client and the
// mode-pinned current-service authority from already validated values. It
// makes no provider request.
func buildBusinessTestCurrentAuthority(db dal.DB, secretKey, accountID, couponID string) (*stripeplumbing.ServiceCheckoutClient, *subscriptions.CurrentSpaceServiceAuthority, subscriptions.ServicePurchaseConfig, error) {
	var empty subscriptions.ServicePurchaseConfig
	client, err := newServiceCheckoutClientFunc(stripeplumbing.NewClient(secretKey), stripeplumbing.ServiceModeTest)
	if err != nil {
		return nil, nil, empty, err
	}
	purchase := businessTestPurchaseConfig(accountID, couponID)
	current, err := newCurrentSpaceServiceAuthorityFunc(db, client, subscriptions.CurrentSpaceServiceConfig{
		Enabled: true, Mode: subscriptions.ModeTest, Purchase: purchase, MaxEvidenceAge: businessCurrentEvidenceMaxAge,
	})
	return client, current, purchase, err
}

func configuredBusinessCurrentAuthority(db dal.DB, cfg subscriptions.Config) (*subscriptions.CurrentSpaceServiceAuthority, error) {
	if BusinessTestCheckoutEnabled() {
		_, current, _, err := newBusinessTestCurrentAuthority(db, cfg.Test)
		return current, err
	}
	return configuredBusinessLiveAuthority(db, cfg.Live)
}

var businessTestAdmissionIssuer *subscriptions.TestServiceAdmissionIssuer

// BusinessTestAdmissionIssuerReady reports whether the admission issuer has
// been constructed by ConfigureBusinessTestAdmission.
func BusinessTestAdmissionIssuerReady() bool { return businessTestAdmissionIssuer != nil }

// SetBusinessTestAdmissionIssuer replaces the admission issuer; hosts clear it
// at startup.
func SetBusinessTestAdmissionIssuer(issuer *subscriptions.TestServiceAdmissionIssuer) {
	businessTestAdmissionIssuer = issuer
}

// ConfigureBusinessTestAdmission constructs the released Paymentus issuer
// after the shared DAL provider is initialized. All evidence policy and the
// transaction that records the fact remain inside Paymentus.
func ConfigureBusinessTestAdmission(db dal.DB) error {
	SetBusinessTestAdmissionIssuer(nil)
	if !BusinessTestAdmissionEnabled() {
		return nil
	}
	if !TestPreviewEnabled() || !BusinessTestCheckoutEnabled() || db == nil {
		return errors.New("business TEST admission requires the initialized isolated TEST checkout host")
	}
	config := ConfiguredBusinessTestAdmissionConfig()
	if config.ProviderAccountID != os.Getenv(BusinessTestAccountEnv) || config.BuyerID != TestPreviewBuyerUID() {
		return errors.New("business TEST admission startup identity changed after configuration")
	}
	issuer, err := newTestServiceAdmissionIssuerFunc(db,
		businessTestBuyerEligibility{uid: config.BuyerID},
		currentSpacePurchaseAccess{core: facade4spaceus.NewCurrentSpaceAccessAuthority()},
		func() time.Time { return time.Now().UTC() }, config,
	)
	if err != nil {
		return err
	}
	SetBusinessTestAdmissionIssuer(issuer)
	return nil
}

// IssueBusinessTestAdmission is a zero-argument Cloud Tasks worker. Its
// reviewed Space, buyer and inventory facts are frozen at startup.
func IssueBusinessTestAdmission(ctx context.Context) error {
	if businessTestAdmissionIssuer == nil {
		return errors.New("business TEST admission issuer is unavailable")
	}
	_, err := businessTestAdmissionIssuer.Issue(ctx)
	return err
}

func businessMoneyOptions(cfg *subscriptions.Config) moneyevents.Options {
	return moneyevents.Options{
		Store: cfg.MoneyStore, AllPayments: cfg.MoneyAllPayments, TestPayments: cfg.MoneyTestMode,
		Notifier: cfg.MoneyNotifier, CRM: cfg.MoneyCRM, Retry: cfg.MoneyRetry,
		Logf: cfg.MoneyLogf, Errorf: cfg.MoneyErrorf,
		RequireDeliveryReceipt: cfg.MoneyRequireDeliveryReceipt, ExpectedDeliveryChatID: cfg.MoneyDeliveryChatID,
		Now: cfg.Now,
	}
}
