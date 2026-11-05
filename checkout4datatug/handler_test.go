// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sneat-co/paymentus/backend/moneyevents"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type fakeTestBuyerVerifier struct{ buyer subscriptions.BuyerIdentity }

func (f fakeTestBuyerVerifier) AuthenticateCheckout(context.Context, string) (subscriptions.BuyerIdentity, error) {
	return f.buyer, nil
}

func TestBusinessCheckoutHostConstructsWithExactAppAndLocalOrigins(t *testing.T) {
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(BusinessTestArmEnv, "1")
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	t.Setenv(TestBuyerEnv, "test-buyer")
	t.Setenv(BusinessTestAccountEnv, "acct_test_reviewed")
	t.Setenv(BusinessTestCouponEnv, "datatug-business-launch-30")
	t.Setenv(subscriptions.EnvSecretKeyTest, "sk_test_fake")
	t.Setenv(subscriptions.EnvPublishableKeyTest, "pk_test_fake")
	db := sneatcoretesting.NewMemoryDB()
	h, err := BusinessTestCheckoutHandler(db)
	if err != nil || h == nil {
		t.Fatalf("Business TEST handler construction: handler=%v err=%v", h, err)
	}
	for _, origin := range []string{TestAppOrigin, TestOrigin} {
		r := httptest.NewRequest(http.MethodOptions, "/quote", nil)
		r.Header.Set("Origin", origin)
		r.Header.Set("Access-Control-Request-Method", http.MethodPost)
		r.Header.Set("Access-Control-Request-Headers", "Authorization,Content-Type")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != origin {
			t.Fatalf("Business TEST origin %q: status=%d headers=%v", origin, w.Code, w.Header())
		}
	}
	r := httptest.NewRequest(http.MethodOptions, "/quote", nil)
	r.Header.Set("Origin", TestPublicOrigin)
	r.Header.Set("Access-Control-Request-Method", http.MethodPost)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("public website origin reached Business TEST handler: status=%d", w.Code)
	}
	t.Setenv(BusinessTestArmEnv, "")
	if closed, err := BusinessTestCheckoutHandler(db); err != nil || closed != nil {
		t.Fatalf("default-closed Business TEST handler: handler=%v err=%v", closed, err)
	}
	t.Setenv(BusinessTestArmEnv, "1")
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "1")
	if mixed, err := BusinessTestCheckoutHandler(db); err == nil || mixed != nil {
		t.Fatalf("Business TEST checkout accepted the LIVE arm: handler=%v err=%v", mixed, err)
	}
}

func TestPreviewBuyerUsesVerifiedUID(t *testing.T) {
	for _, tc := range []struct {
		uid, allowed string
		want         bool
	}{
		{"uid-1", "uid-1", true},
		{"uid-2", "uid-1", false},
		{"uid-1", "", false},
	} {
		buyer, err := (TestBuyerAuthenticator{Delegate: fakeTestBuyerVerifier{buyer: subscriptions.BuyerIdentity{UserID: tc.uid}}, UID: tc.allowed}).AuthenticateCheckout(context.Background(), "signed-token")
		if (err == nil) != tc.want || (tc.want && buyer.UserID != tc.uid) || (!tc.want && buyer.UserID != "") {
			t.Fatalf("verified uid %q / allowed %q: buyer=%+v err=%v", tc.uid, tc.allowed, buyer, err)
		}
	}
	if _, err := (TestBuyerAuthenticator{UID: "uid-1"}).AuthenticateCheckout(context.Background(), "token"); err == nil {
		t.Fatal("missing verifier accepted")
	}
}

func TestBusinessTestSignedEventsBindToTheIsolatedBuyerAndMoneyPorts(t *testing.T) {
	setBusinessTestHostEnvironment(t)
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	db := sneatcoretesting.NewMemoryDB()
	cfg := subscriptions.ConfigFromEnv()
	scope := TestPreviewSignedEventScope(TestPreviewBuyerUID())
	cfg.SignedEventScope = &scope
	cfg.MoneyAllPayments = true
	cfg.MoneyTestMode = true
	cfg.MoneyStore = moneyevents.NewMemoryStore()
	cfg.MoneyNotifier = businessLiveTestNotifier{}
	cfg.MoneyRequireDeliveryReceipt = true
	cfg.MoneyDeliveryChatID = -100
	cfg.MoneyRetry = businessLiveTestRetry{}
	if err := ConfigureSignedEvents(db, &cfg); err != nil || cfg.SpaceServiceSignedEvents == nil {
		t.Fatalf("TEST signed event configuration=%+v err=%v", cfg.SpaceServiceSignedEvents, err)
	}
}

func TestBusinessTestPurchaseUsesSharedFoundingPolicyWithIsolatedCoupon(t *testing.T) {
	proOffer := subscriptions.OfferByID(businessOfferID)
	if proOffer == nil {
		t.Fatal("native Pro founding offer is missing")
	}
	const accountID = "acct_test_reviewed"
	const couponID = "datatug-business-launch-30"
	purchase := businessTestPurchaseConfig(accountID, couponID)
	if purchase.ServiceID != "datatug" || purchase.ProductID != "datatug-business-usage" ||
		purchase.ProviderAccountID != accountID || purchase.OwnerFamily != proOffer.Family || purchase.Currency != "eur" ||
		!slices.Equal(purchase.PlanIDs, TestPreviewBusinessPlanIDs()) ||
		purchase.Offer.ID != proOffer.ID || purchase.Offer.Family != proOffer.Family ||
		purchase.Offer.PercentOff != proOffer.PercentOff || purchase.Offer.Places != proOffer.Places ||
		purchase.Offer.CouponID != couponID || purchase.Offer.CouponID == proOffer.CouponID ||
		purchase.Return.URL != businessReturnURL {
		t.Fatalf("Business TEST purchase does not preserve the shared offer policy and distinct Business coupon: purchase=%+v proOffer=%+v", purchase, proOffer)
	}
	for _, tc := range []struct {
		planID        string
		listMinor     int
		dueAfterOffer int
	}{
		{planID: "datatug-business-usage-monthly", listMinor: 19900, dueAfterOffer: 13930},
		{planID: "datatug-business-usage-annual", listMinor: 199000, dueAfterOffer: 139300},
	} {
		plan := subscriptions.PlanByID(tc.planID)
		if plan == nil {
			t.Fatalf("Business TEST plan %q is missing from the current catalogue", tc.planID)
		}
		wantDue := plan.Amount * (100 - purchase.Offer.PercentOff) / 100
		if !slices.Contains(purchase.PlanIDs, tc.planID) || plan.Amount != tc.listMinor || wantDue != tc.dueAfterOffer {
			t.Fatalf("Business TEST plan %q offer quote: plan=%+v due=%d want list=%d due=%d", tc.planID, plan, wantDue, tc.listMinor, tc.dueAfterOffer)
		}
	}
}

type markerPlanSink struct{}

func (markerPlanSink) ApplyAccountPlan(context.Context, subscriptions.AccountPlanEffect) error {
	return nil
}

func TestBusinessTestAccountCheckoutArmsPurchaseAccountsPlansAndSink(t *testing.T) {
	setBusinessTestHostEnvironment(t)
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	db := sneatcoretesting.NewMemoryDB()
	scope := TestPreviewSignedEventScope(TestPreviewBuyerUID())
	cfg := subscriptions.ConfigFromEnv()
	cfg.SignedEventScope = &scope
	cfg.AccountReconciliation = &subscriptions.AccountReconciliationConfig{PlanSink: markerPlanSink{}}
	if err := configureBusinessAccountCheckout(db, &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.AccountCheckoutEnabled || cfg.PurchaseAccounts == nil {
		t.Fatalf("Business TEST account checkout was not armed: enabled=%v accounts=%v", cfg.AccountCheckoutEnabled, cfg.PurchaseAccounts)
	}
	for _, planID := range TestPreviewBusinessPlanIDs() {
		if !cfg.EnabledAccountPlans[planID] {
			t.Fatalf("Business plan %q is not enabled: %v", planID, cfg.EnabledAccountPlans)
		}
		if !slices.Contains(cfg.SignedEventScope.PlanIDs, planID) {
			t.Fatalf("Business plan %q is missing from the signed-event scope: %v", planID, cfg.SignedEventScope.PlanIDs)
		}
	}
	offers := cfg.AccountProductOffers[subscriptions.ModeTest]["datatug-business-usage"]
	if offers.CouponID != "datatug-business-launch-30" || len(cfg.AccountProductOffers[subscriptions.ModeLive]) != 0 {
		t.Fatalf("Business offer is not isolated to TEST: %+v", cfg.AccountProductOffers)
	}
	router, ok := cfg.AccountReconciliation.PlanSink.(subscriptions.AccountPlanRouter)
	if !ok || router[subscriptions.AccountKindPersonal] != (markerPlanSink{}) || router[subscriptions.AccountKindOrganisation] != cfg.PurchaseAccounts {
		t.Fatalf("plan sink is not routed by account kind: %T %v", cfg.AccountReconciliation.PlanSink, router)
	}
}
