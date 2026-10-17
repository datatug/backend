// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"testing"
	"time"

	"github.com/sneat-co/paymentus/backend/moneyevents"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type businessLiveTestNotifier struct{}

func (businessLiveTestNotifier) NotifyMoneyEvent(context.Context, moneyevents.Event) error {
	return nil
}
func (businessLiveTestNotifier) NotifyMoneyEventWithReceipt(context.Context, moneyevents.Event) (moneyevents.DeliveryReceipt, error) {
	return moneyevents.DeliveryReceipt{ChatID: -100, MessageID: 1}, nil
}

type businessLiveTestRetry struct{}

func (businessLiveTestRetry) ScheduleMoneyRetry(context.Context, time.Duration) error { return nil }

func setBusinessLiveHostEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "1")
	t.Setenv(BusinessLiveAccountEnv, "acct_live_reviewed")
	t.Setenv(BusinessLiveCouponEnv, "datatug-business-launch-30")
	t.Setenv(subscriptions.EnvSecretKeyLive, "sk_live_reviewed")
	t.Setenv(subscriptions.EnvPublishableKeyLive, "pk_live_reviewed")
	t.Setenv(subscriptions.EnvWebhookSecretLive, "whsec_reviewed")
	t.Setenv(TestPreviewEnv, "")
	t.Setenv(BusinessTestArmEnv, "")
	SetBusinessTestAdmissionConfig(subscriptions.TestServiceAdmissionIssuerConfig{})
	SetBusinessTestAdmissionIssuer(nil)
	t.Cleanup(func() {
		SetBusinessTestAdmissionConfig(subscriptions.TestServiceAdmissionIssuerConfig{})
		SetBusinessTestAdmissionIssuer(nil)
	})
}

func TestBusinessLiveCompositionDefaultsClosedAndRequiresExplicitBindings(t *testing.T) {
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	t.Setenv(BusinessLiveAccountEnv, "")
	t.Setenv(BusinessLiveCouponEnv, "")
	options, err := BusinessProjectAccessOptions(sneatcoretesting.NewMemoryDB())
	if err != nil || options.ServiceReader != nil {
		t.Fatalf("default-disabled project access options=%+v err=%v", options, err)
	}
	if handler, err := BusinessLiveCheckoutHandler(sneatcoretesting.NewMemoryDB()); err != nil || handler != nil {
		t.Fatalf("default-disabled handler=%v err=%v", handler, err)
	}

	t.Setenv(BusinessLiveCheckoutEnabledEnv, "true")
	if _, err := BusinessLiveCheckoutEnabled(); err == nil {
		t.Fatal("malformed LIVE arm was accepted")
	}
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "1")
	if _, err := BusinessProjectAccessOptions(sneatcoretesting.NewMemoryDB()); err == nil {
		t.Fatal("armed LIVE composition accepted missing account, coupon, and Stripe bindings")
	}
}

func TestBusinessLiveCompositionUsesFixedLiveReaderAndSignedPurchaseTickets(t *testing.T) {
	setBusinessLiveHostEnvironment(t)
	t.Setenv(BusinessUsageEnabledEnv, "1")
	t.Setenv(BusinessUsageLiveProductEnv, "prod_live_reviewed")
	db := sneatcoretesting.NewMemoryDB()
	options, err := BusinessProjectAccessOptions(db)
	if err != nil || options.ServiceReader == nil || options.ServiceReader.Mode() != subscriptions.ModeLive {
		t.Fatalf("LIVE project reader=%+v err=%v", options.ServiceReader, err)
	}
	handler, err := BusinessLiveCheckoutHandler(db)
	if err != nil || handler == nil {
		t.Fatalf("LIVE checkout handler=%v err=%v", handler, err)
	}
	cfg := subscriptions.ConfigFromEnv()
	cfg.MoneyAllPayments = true
	cfg.MoneyStore = moneyevents.NewMemoryStore()
	cfg.MoneyNotifier = businessLiveTestNotifier{}
	cfg.MoneyRequireDeliveryReceipt = true
	cfg.MoneyDeliveryChatID = -100
	cfg.MoneyRetry = businessLiveTestRetry{}
	if err := configureBusinessLiveSignedEvents(db, &cfg); err != nil || cfg.SpaceServiceSignedEvents == nil {
		t.Fatalf("LIVE signed event configuration=%+v err=%v", cfg.SpaceServiceSignedEvents, err)
	}

	// The host never allows a request/profile to select another provider mode.
	t.Setenv(subscriptions.EnvSecretKeyLive, "sk_test_misbound")
	if _, err := BusinessLiveCheckoutHandler(db); err == nil {
		t.Fatal("TEST credential under LIVE binding was accepted")
	}
	t.Setenv(subscriptions.EnvSecretKeyLive, "sk_live_reviewed")
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(BusinessTestArmEnv, "1")
	if _, err := BusinessLiveCheckoutHandler(db); err == nil {
		t.Fatal("TEST and LIVE Business arms were accepted together")
	}
}

func TestBusinessLivePurchaseConfigIsBaseOnlyAndUsesConfiguredCoupon(t *testing.T) {
	purchase := businessLivePurchaseConfig("acct_live_reviewed", "business-coupon-configured-by-host")
	proOffer := subscriptions.OfferByID("datatug-founding")
	if proOffer == nil {
		t.Fatal("native Pro founding offer is missing")
	}
	if purchase.ProductID != "datatug-business-usage" || purchase.ProviderAccountID != "acct_live_reviewed" ||
		purchase.Offer.ID != proOffer.ID || purchase.Offer.Family != proOffer.Family || purchase.Offer.PercentOff != proOffer.PercentOff || purchase.Offer.Places != proOffer.Places ||
		purchase.Offer.CouponID != "business-coupon-configured-by-host" || purchase.Offer.CouponID == proOffer.CouponID || purchase.Offer.CouponID == purchase.Offer.ID ||
		purchase.Offer.Family != purchase.OwnerFamily || purchase.Currency != "eur" || purchase.Return.URL != businessReturnURL {
		t.Fatalf("host offer %+v does not preserve native Pro pool policy %+v or Business coupon isolation", purchase.Offer, proOffer)
	}
}
