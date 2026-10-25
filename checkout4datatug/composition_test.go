// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/paymentus/backend/moneyevents"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestBusinessAccountsCoverage(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()
	home := purchaseBillingHome{db: db}

	// 1. ReadBillingHome: user.Data == nil or MergedIntoUserID != ""
	u := newMoneyTestBuyer("merged_user", nil)
	u.Data.MergedIntoUserID = "target_user"
	err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(ctx, u.Record)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := home.ReadBillingHome(ctx, "merged_user"); !errors.Is(err, subscriptions.ErrAccountNotAdmin) {
		t.Fatalf("expected ErrAccountNotAdmin, got: %v", err)
	}

	// 2. ReadBillingHome: len(personal) > 1
	u2 := newMoneyTestBuyer("multi_personal", nil)
	u2.Data.SetSpaceBrief("p1", &dbo4userus.UserSpaceBrief{UserContactID: "c1", Roles: []string{"owner"}, SpaceBrief: dbo4spaceus.SpaceBrief{Type: coretypes.SpaceTypePersonal}})
	u2.Data.SetSpaceBrief("p2", &dbo4userus.UserSpaceBrief{UserContactID: "c2", Roles: []string{"owner"}, SpaceBrief: dbo4spaceus.SpaceBrief{Type: coretypes.SpaceTypePersonal}})
	err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(ctx, u2.Record)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := home.ReadBillingHome(ctx, "multi_personal"); !errors.Is(err, subscriptions.ErrAccountNotAdmin) {
		t.Fatalf("expected ErrAccountNotAdmin, got: %v", err)
	}

	// 3. ReadBillingHome: generic DB error (line 31)
	errHome := purchaseBillingHome{db: errTxDB{DB: db}}
	if _, err := errHome.ReadBillingHome(ctx, "some_user"); err == nil {
		t.Fatal("expected error on DB get error")
	}

	// 4. VerifyBillingHome
	if err := (purchaseBillingHome{}).VerifyBillingHome(ctx, nil, "buyer", "home"); err == nil {
		t.Fatal("expected error with nil tx")
	}

	// 5. ReadAuthorizedSpaceKind GetSpaceByID error (line 65)
	b1 := newMoneyTestBuyer("buyer1", nil)
	err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(ctx, b1.Record)
	})
	if err != nil {
		t.Fatal(err)
	}
	space, err := facade4spaceus.CreateSpace(facade.NewContextWithUserID(facade.WithSneatDB(ctx, db), "buyer1"), dto4spaceus.CreateSpaceRequest{Type: coretypes.SpaceTypeCompany, Title: "Company Space"})
	if err != nil {
		t.Fatal(err)
	}
	platform := purchaseSpacePlatform{db: db}
	secondTx := &failSecondGetTx{ReadTransaction: nil}
	err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		secondTx.ReadTransaction = tx
		_, err := platform.ReadAuthorizedSpaceKind(ctx, secondTx, "buyer1", string(space.Space.ID))
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "subsequent get failed") {
		t.Fatalf("expected subsequent get failed, getCount=%d, got: %v", secondTx.getCount, err)
	}

	// 6. newBusinessPurchaseAccounts error with nil DB (line 86)
	if _, _, err := newBusinessPurchaseAccounts(nil, subscriptions.ModeLive, nil, "acct_123"); err == nil {
		t.Fatal("expected error with nil db")
	}

	// 7. configureBusinessAccountCheckout when live and test both disabled (line 98)
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	t.Setenv(BusinessTestArmEnv, "")
	cfg := &subscriptions.Config{}
	if err := configureBusinessAccountCheckout(db, cfg); err != nil {
		t.Fatal(err)
	}

	// 8. configureBusinessAccountCheckout with ModeTest and SignedEventScope (line 127)
	testProHostSettings(t)
	t.Setenv(BusinessTestArmEnv, "1")
	t.Setenv(BusinessTestAccountEnv, "acct_test_fixed")
	t.Setenv(TestBuyerEnv, "buyer-fixed")
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(AccountCheckoutArmEnv, "1")
	t.Setenv(AccountPlansEnv, "datatug-pro-monthly,datatug-pro-annual")
	t.Setenv(subscriptions.EnvSecretKeyTest, "sk_test_fake")
	t.Setenv(subscriptions.EnvPublishableKeyTest, "pk_test_fake")
	t.Setenv(subscriptions.EnvWebhookSecretTest, "whsec_fake")
	cfgTest := &subscriptions.Config{
		Test: subscriptions.Keys{
			SecretKey: "sk_test_fake", PublishableKey: "pk_test_fake", WebhookSecret: "whsec_fake",
		},
		SignedEventScope: &subscriptions.SignedEventScope{},
	}
	if err := configureBusinessAccountCheckout(db, cfgTest); err == nil || !strings.Contains(err.Error(), "distinct configured TEST coupon") || cfgTest.AccountCheckoutEnabled || cfgTest.PurchaseAccounts != nil {
		t.Fatalf("armed TEST checkout without a configured coupon was wired: err=%v enabled=%v", err, cfgTest.AccountCheckoutEnabled)
	}

	// 9. configureBusinessAccountCheckout error from newBusinessPurchaseAccountsFunc (line 114)
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "1")
	t.Setenv(BusinessTestArmEnv, "")
	t.Setenv(BusinessLiveAccountEnv, "acct_live_fixed")
	t.Setenv(BusinessLiveCouponEnv, "coupon_live")
	prevAccFunc := newBusinessPurchaseAccountsFunc
	newBusinessPurchaseAccountsFunc = func(db dal.DB, mode subscriptions.Mode, current *subscriptions.CurrentSpaceServiceAuthority, providerAccountID string) (*subscriptions.PurchaseAccounts, *subscriptions.PurchaseSpaceReader, error) {
		return nil, nil, errors.New("accounts failed")
	}
	defer func() { newBusinessPurchaseAccountsFunc = prevAccFunc }()
	cfgLive := &subscriptions.Config{
		Live: subscriptions.Keys{SecretKey: "sk_live_fake", PublishableKey: "pk_live_fake", WebhookSecret: "whsec_fake"},
	}
	if err := configureBusinessAccountCheckout(db, cfgLive); err == nil || !strings.Contains(err.Error(), "accounts failed") {
		t.Fatalf("expected accounts failed error, got: %v", err)
	}
}

func TestBusinessTestCheckoutCoverage(t *testing.T) {
	ctx := context.Background()
	// AuthorizePurchaseInSession with nil core
	access := currentSpacePurchaseAccess{core: nil}
	if err := access.AuthorizePurchaseInSession(ctx, nil, "s1", "a1"); !errors.Is(err, subscriptions.ErrTestServiceAccess) {
		t.Fatalf("expected ErrTestServiceAccess, got: %v", err)
	}

	// AuthorizePurchaseInSession with non-nil core (line 42)
	accessWithCore := currentSpacePurchaseAccess{core: fakeSpacePurchaseAuthority{authErr: errors.New("denied")}}
	if err := accessWithCore.AuthorizePurchaseInSession(ctx, nil, "s1", "a1"); err == nil || err.Error() != "denied" {
		t.Fatalf("expected denied error, got: %v", err)
	}

	// EligibleTESTCheckout
	elig := businessTestBuyerEligibility{uid: "uid1"}
	if ok, _ := elig.EligibleTESTCheckout(ctx, "uid1"); !ok {
		t.Fatal("expected eligible for uid1")
	}
	if ok, _ := elig.EligibleTESTCheckout(ctx, "other"); ok {
		t.Fatal("expected not eligible for other")
	}
	eligEmpty := businessTestBuyerEligibility{uid: ""}
	if ok, _ := eligEmpty.EligibleTESTCheckout(ctx, ""); ok {
		t.Fatal("expected not eligible when uid is empty")
	}

	// IssueBusinessTestAdmission nil issuer
	SetBusinessTestAdmissionIssuer(nil)
	if err := IssueBusinessTestAdmission(ctx); err == nil {
		t.Fatal("expected error with nil issuer")
	}

	// BusinessTestCheckoutHandler when disabled (line 56)
	t.Setenv(BusinessTestArmEnv, "")
	h, err := BusinessTestCheckoutHandler(nil)
	if err != nil || h != nil {
		t.Fatalf("expected nil, nil, got %v, %v", h, err)
	}

	// configureBusinessTestSignedEvents when disabled
	if err := configureBusinessTestSignedEvents(nil, nil); err != nil {
		t.Fatal("expected nil error when disabled")
	}
	// configureBusinessTestSignedEvents invalid (lines 112, 116, 120, 126, 130)
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(BusinessTestArmEnv, "1")
	if err := configureBusinessTestSignedEvents(nil, nil); err == nil {
		t.Fatal("expected error with nil cfg")
	}
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "1")
	if err := configureBusinessTestSignedEvents(nil, &subscriptions.Config{}); err == nil {
		t.Fatal("expected error when live also enabled")
	}
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
}

func TestBusinessLiveCheckoutCoverage(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()

	// validBusinessLiveIdentifier
	if validBusinessLiveIdentifier("") {
		t.Fatal("expected false for empty")
	}
	if validBusinessLiveIdentifier(strings.Repeat("a", 129)) {
		t.Fatal("expected false for > 128")
	}
	if validBusinessLiveIdentifier(" abc ") {
		t.Fatal("expected false for untrimmed")
	}
	if validBusinessLiveIdentifier("bad@char") {
		t.Fatal("expected false for special char")
	}
	if !validBusinessLiveIdentifier("valid_ID-123") {
		t.Fatal("expected true for valid identifier")
	}

	// validBusinessLiveKeys
	if validBusinessLiveKeys(subscriptions.Keys{}) {
		t.Fatal("expected false for empty keys")
	}

	// newBusinessLiveCurrentAuthority invalid (lines 64, 71)
	if _, _, _, err := newBusinessLiveCurrentAuthority(nil, subscriptions.Keys{}); err == nil {
		t.Fatal("expected error with nil db")
	}
	setBusinessLiveHostEnvironment(t)
	t.Setenv(BusinessLiveAccountEnv, "not_acct_prefix")
	if _, _, _, err := newBusinessLiveCurrentAuthority(db, subscriptions.Keys{
		SecretKey: "sk_live_123", PublishableKey: "pk_live_123", WebhookSecret: "whsec_123",
	}); err == nil {
		t.Fatal("expected error for bad account ID")
	}

	// configuredBusinessLiveAuthority (lines 106-111)
	setBusinessLiveHostEnvironment(t)
	keys := subscriptions.Keys{
		SecretKey: "sk_live_123", PublishableKey: "pk_live_123", WebhookSecret: "whsec_123",
	}
	t.Setenv(BusinessLiveAccountEnv, "acct_live_fixed")
	t.Setenv(BusinessLiveCouponEnv, "coupon-fixed")
	auth, err := configuredBusinessLiveAuthority(db, keys)
	if err != nil {
		t.Fatal(err)
	}
	if auth == nil {
		t.Fatal("expected non-nil authority")
	}

	// BusinessLiveCheckoutHandler when BusinessTestCheckoutEnabled (line 144)
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(BusinessTestArmEnv, "1")
	if _, err := BusinessLiveCheckoutHandler(db); err == nil {
		t.Fatal("expected error when test enabled")
	}
	t.Setenv(BusinessTestArmEnv, "")
	t.Setenv(TestPreviewEnv, "")

	// configureBusinessLiveSignedEvents (lines 171-176)
	if err := configureBusinessLiveSignedEvents(db, nil); err == nil {
		t.Fatal("expected error with nil cfg")
	}
	t.Setenv(BusinessTestArmEnv, "1")
	if err := configureBusinessLiveSignedEvents(db, &subscriptions.Config{}); err == nil {
		t.Fatal("expected error when test checkout enabled")
	}
	t.Setenv(BusinessTestArmEnv, "")
}

func TestDatatugSweepCoverage(t *testing.T) {
	prevDB := getSneatDB
	t.Cleanup(func() { getSneatDB = prevDB })

	ctx := context.Background()

	// 1. Sweep db error
	getSneatDB = func(ctx context.Context) (dal.DB, error) {
		return nil, errors.New("db error")
	}
	if _, err := sweepForTest(ctx, time.Now()); err == nil {
		t.Fatal("expected error")
	}

	// 2. Sweep config error
	db := sneatcoretesting.NewMemoryDB()
	getSneatDB = func(ctx context.Context) (dal.DB, error) {
		return db, nil
	}
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "invalid")
	if _, err := sweepForTest(ctx, time.Now()); err == nil {
		t.Fatal("expected config error")
	}

	// 3. runWithTimeout bad arguments
	s := &businessRefreshSweep{}
	if _, _, _, err := s.runWithTimeout(ctx, nil, 0); !errors.Is(err, subscriptions.ErrCurrentSpaceServiceUnavailable) {
		t.Fatalf("expected ErrCurrentSpaceServiceUnavailable, got: %v", err)
	}

	// 4. canceled ctx before or during runWithTimeout
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	auth := &fakeCurrentRefreshAuthority{}
	if _, _, _, err := s.runWithTimeout(canceledCtx, auth, time.Minute); err == nil {
		t.Fatal("expected canceled context error")
	}

	// 5. ListDueCurrentSpaceServiceRefresh error (lines 75-76)
	errAuth := &errAuthority{listErr: errors.New("list failed")}
	if _, _, _, err := s.runWithTimeout(ctx, errAuth, time.Minute); err == nil {
		t.Fatal("expected list error")
	}

	// 6. RefreshCurrentSpaceService transient returns errBusinessRefreshRetry (lines 87-89, 103-104)
	scope := subscriptions.ServicePurchaseScope{Mode: subscriptions.ModeLive, SpaceID: "space-1", ServiceID: "datatug"}
	transientAuth := &fakeTransientAuthority{work: subscriptions.CurrentSpaceServiceRefreshWork{Scope: scope}}
	s2 := &businessRefreshSweep{}
	if _, _, _, err := s2.runWithTimeout(ctx, transientAuth, time.Minute); !errors.Is(err, errBusinessRefreshRetry) {
		t.Fatalf("expected errBusinessRefreshRetry, got: %v", err)
	}

	// 7. Sweep with configured authority (lines 142-148)
	setBusinessLiveHostEnvironment(t)
	t.Setenv(BusinessLiveAccountEnv, "acct_live_fixed")
	t.Setenv(BusinessLiveCouponEnv, "coupon-fixed")
	t.Setenv(subscriptions.EnvSecretKeyLive, "sk_live_fixed")
	t.Setenv(subscriptions.EnvPublishableKeyLive, "pk_live_fixed")
	t.Setenv(subscriptions.EnvWebhookSecretLive, "whsec_fixed")
	if result, err := sweepForTest(ctx, time.Now().UTC()); !errors.Is(err, subscriptions.ErrServiceEventUnavailable) || result != nil {
		t.Fatalf("LIVE sweep without a receipt-capable money channel: result=%v err=%v", result, err)
	}
}

func TestBusinessUsageCoverage(t *testing.T) {
	// BusinessUsageRuntime env errors
	t.Setenv(BusinessUsageEnabledEnv, "invalid")
	if _, err := BusinessUsageRuntime(nil); err == nil {
		t.Fatal("expected error for invalid env")
	}

	// newBusinessUsageInvoiceProvider invalid mode or product
	if _, _, err := newBusinessUsageInvoiceProvider(nil, contract4paymentus.Mode("unknown"), ""); err == nil {
		t.Fatal("expected error for unknown mode")
	}

	// businessUsageInvoiceMoneyRouter with disabled runtime
	t.Setenv(BusinessUsageEnabledEnv, "0")
	router, err := businessUsageInvoiceMoneyRouter(nil, subscriptions.ModeLive)
	if err != nil || router != nil {
		t.Fatalf("expected nil router, got router=%v err=%v", router, err)
	}
}

func TestBusinessLiveAndTestCheckoutFullCoverage(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()

	// --- business_live_checkout.go ---
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "1")
	t.Setenv(BusinessLiveAccountEnv, "acct_live_fixed")
	t.Setenv(BusinessLiveCouponEnv, "coupon_live")
	t.Setenv(BusinessTestArmEnv, "")
	liveKeys := subscriptions.Keys{
		SecretKey: "sk_live_fake", PublishableKey: "pk_live_fake", WebhookSecret: "whsec_fake",
	}

	prevClientFunc := newServiceCheckoutClientFunc
	prevAuthFunc := newCurrentSpaceServiceAuthorityFunc
	prevPurchaseFunc := newSpaceServicePurchaseServiceFunc
	prevReconcilerFunc := newServiceReceiptReconcilerFunc
	prevUsageRouterFunc := businessUsageInvoiceMoneyRouterFunc
	prevTestAuthFunc := newBusinessTestCurrentAuthorityFunc
	prevSignedEventServiceFunc := newServiceSignedEventServiceFunc
	prevIssuerFunc := newTestServiceAdmissionIssuerFunc

	t.Cleanup(func() {
		newServiceCheckoutClientFunc = prevClientFunc
		newCurrentSpaceServiceAuthorityFunc = prevAuthFunc
		newSpaceServicePurchaseServiceFunc = prevPurchaseFunc
		newServiceReceiptReconcilerFunc = prevReconcilerFunc
		businessUsageInvoiceMoneyRouterFunc = prevUsageRouterFunc
		newBusinessTestCurrentAuthorityFunc = prevTestAuthFunc
		newServiceSignedEventServiceFunc = prevSignedEventServiceFunc
		newTestServiceAdmissionIssuerFunc = prevIssuerFunc
	})

	// 1. newBusinessLiveCurrentAuthority: newServiceCheckoutClientFunc error (line 75)
	newServiceCheckoutClientFunc = func(client *stripeplumbing.Client, mode stripeplumbing.ServiceMode) (*stripeplumbing.ServiceCheckoutClient, error) {
		return nil, errors.New("client error")
	}
	if _, _, _, err := newBusinessLiveCurrentAuthority(db, liveKeys); err == nil || !strings.Contains(err.Error(), "client error") {
		t.Fatalf("expected client error, got: %v", err)
	}
	newServiceCheckoutClientFunc = prevClientFunc

	// 2. newBusinessLiveCurrentAuthority: newCurrentSpaceServiceAuthorityFunc error (line 82)
	newCurrentSpaceServiceAuthorityFunc = func(db dal.DB, gateway subscriptions.CurrentSpaceServiceGateway, cfg subscriptions.CurrentSpaceServiceConfig) (*subscriptions.CurrentSpaceServiceAuthority, error) {
		return nil, errors.New("authority error")
	}
	if _, _, _, err := newBusinessLiveCurrentAuthority(db, liveKeys); err == nil || !strings.Contains(err.Error(), "authority error") {
		t.Fatalf("expected authority error, got: %v", err)
	}
	newCurrentSpaceServiceAuthorityFunc = prevAuthFunc

	// 3. BusinessLiveCheckoutHandler: newSpaceServicePurchaseServiceFunc error (line 156)
	newSpaceServicePurchaseServiceFunc = func(db dal.DB, auth subscriptions.CheckoutAuthenticator, access subscriptions.SpacePurchaseAccess, gateway subscriptions.ServiceCheckoutGateway, cfg subscriptions.SpaceServicePurchaseConfig) (*subscriptions.SpaceServicePurchaseService, error) {
		return nil, errors.New("purchase service error")
	}
	t.Setenv(subscriptions.EnvSecretKeyLive, "sk_live_fake")
	t.Setenv(subscriptions.EnvPublishableKeyLive, "pk_live_fake")
	t.Setenv(subscriptions.EnvWebhookSecretLive, "whsec_fake")
	if _, err := BusinessLiveCheckoutHandler(db); err == nil || !strings.Contains(err.Error(), "purchase service error") {
		t.Fatalf("expected purchase service error, got: %v", err)
	}
	newSpaceServicePurchaseServiceFunc = prevPurchaseFunc

	// 4. configureBusinessLiveSignedEvents: newBusinessLiveCurrentAuthority error (line 184)
	cfgLive := &subscriptions.Config{
		Live: subscriptions.Keys{SecretKey: "sk_live_bad"},
	}
	if err := configureBusinessLiveSignedEvents(db, cfgLive); err == nil {
		t.Fatal("expected error on invalid live keys")
	}

	// 5. configureBusinessLiveSignedEvents: newServiceReceiptReconcilerFunc error (line 190)
	cfgLive.Live = liveKeys
	newServiceReceiptReconcilerFunc = func(db dal.DB, gateway subscriptions.ServiceReceiptGateway, cfg subscriptions.ServiceReceiptConfig) (*subscriptions.ServiceReceiptReconciler, error) {
		return nil, errors.New("reconciler error")
	}
	if err := configureBusinessLiveSignedEvents(db, cfgLive); err == nil || !strings.Contains(err.Error(), "reconciler error") {
		t.Fatalf("expected reconciler error, got: %v", err)
	}
	newServiceReceiptReconcilerFunc = prevReconcilerFunc

	// 6. configureBusinessLiveSignedEvents: businessUsageInvoiceMoneyRouterFunc error (line 194)
	businessUsageInvoiceMoneyRouterFunc = func(db dal.DB, mode subscriptions.Mode) (subscriptions.UsageInvoiceMoneyRouter, error) {
		return nil, errors.New("usage router error")
	}
	if err := configureBusinessLiveSignedEvents(db, cfgLive); err == nil || !strings.Contains(err.Error(), "usage router error") {
		t.Fatalf("expected usage router error, got: %v", err)
	}
	businessUsageInvoiceMoneyRouterFunc = prevUsageRouterFunc

	// --- business_test_checkout.go ---
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	t.Setenv(BusinessTestArmEnv, "1")
	t.Setenv(BusinessTestAccountEnv, "acct_test_fixed")
	t.Setenv(BusinessTestCouponEnv, "coupon_test_distinct")
	t.Setenv(TestBuyerEnv, "buyer-fixed")
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(subscriptions.EnvSecretKeyTest, "sk_test_fake")
	t.Setenv(subscriptions.EnvPublishableKeyTest, "pk_test_fake")
	t.Setenv(subscriptions.EnvWebhookSecretTest, "whsec_fake")
	testKeys := subscriptions.Keys{
		SecretKey: "sk_test_fake", PublishableKey: "pk_test_fake", WebhookSecret: "whsec_fake",
	}

	// 7. BusinessTestCheckoutHandler: newBusinessTestCurrentAuthorityFunc error (line 66)
	newBusinessTestCurrentAuthorityFunc = func(db dal.DB, keys subscriptions.Keys) (*stripeplumbing.ServiceCheckoutClient, *subscriptions.CurrentSpaceServiceAuthority, subscriptions.ServicePurchaseConfig, error) {
		return nil, nil, subscriptions.ServicePurchaseConfig{}, errors.New("test authority error")
	}
	if _, err := BusinessTestCheckoutHandler(db); err == nil || !strings.Contains(err.Error(), "test authority error") {
		t.Fatalf("expected test authority error, got: %v", err)
	}

	// 8. BusinessTestCheckoutHandler: newSpaceServicePurchaseServiceFunc error (line 77)
	newBusinessTestCurrentAuthorityFunc = prevTestAuthFunc
	newSpaceServicePurchaseServiceFunc = func(db dal.DB, auth subscriptions.CheckoutAuthenticator, access subscriptions.SpacePurchaseAccess, gateway subscriptions.ServiceCheckoutGateway, cfg subscriptions.SpaceServicePurchaseConfig) (*subscriptions.SpaceServicePurchaseService, error) {
		return nil, errors.New("test purchase service error")
	}
	if _, err := BusinessTestCheckoutHandler(db); err == nil || !strings.Contains(err.Error(), "test purchase service error") {
		t.Fatalf("expected test purchase service error, got: %v", err)
	}
	newSpaceServicePurchaseServiceFunc = prevPurchaseFunc

	// 9. configureBusinessTestSignedEvents: newBusinessTestCurrentAuthorityFunc error (line 120)
	scope := TestPreviewSignedEventScope("buyer-fixed")
	cfgTestEvents := &subscriptions.Config{
		Test:             testKeys,
		SignedEventScope: &scope,
	}
	newBusinessTestCurrentAuthorityFunc = func(db dal.DB, keys subscriptions.Keys) (*stripeplumbing.ServiceCheckoutClient, *subscriptions.CurrentSpaceServiceAuthority, subscriptions.ServicePurchaseConfig, error) {
		return nil, nil, subscriptions.ServicePurchaseConfig{}, errors.New("test authority error 2")
	}
	if err := configureBusinessTestSignedEvents(db, cfgTestEvents); err == nil || !strings.Contains(err.Error(), "test authority error 2") {
		t.Fatalf("expected test authority error 2, got: %v", err)
	}
	newBusinessTestCurrentAuthorityFunc = prevTestAuthFunc

	// 10. configureBusinessTestSignedEvents: newServiceReceiptReconcilerFunc error (line 126)
	newServiceReceiptReconcilerFunc = func(db dal.DB, gateway subscriptions.ServiceReceiptGateway, cfg subscriptions.ServiceReceiptConfig) (*subscriptions.ServiceReceiptReconciler, error) {
		return nil, errors.New("test reconciler error")
	}
	if err := configureBusinessTestSignedEvents(db, cfgTestEvents); err == nil || !strings.Contains(err.Error(), "test reconciler error") {
		t.Fatalf("expected test reconciler error, got: %v", err)
	}
	newServiceReceiptReconcilerFunc = prevReconcilerFunc

	// 11. configureBusinessTestSignedEvents: businessUsageInvoiceMoneyRouterFunc error (line 130)
	businessUsageInvoiceMoneyRouterFunc = func(db dal.DB, mode subscriptions.Mode) (subscriptions.UsageInvoiceMoneyRouter, error) {
		return nil, errors.New("test usage router error")
	}
	if err := configureBusinessTestSignedEvents(db, cfgTestEvents); err == nil || !strings.Contains(err.Error(), "test usage router error") {
		t.Fatalf("expected test usage router error, got: %v", err)
	}
	businessUsageInvoiceMoneyRouterFunc = prevUsageRouterFunc

	// 12. configureBusinessTestSignedEvents: newServiceSignedEventServiceFunc error (line 135)
	newServiceSignedEventServiceFunc = func(receipts *subscriptions.ServiceReceiptReconciler, client subscriptions.ServiceEventGateway, cfg subscriptions.ServiceSignedEventConfig, options moneyevents.Options) (*subscriptions.ServiceSignedEventService, error) {
		return nil, errors.New("signed event service error")
	}
	if err := configureBusinessTestSignedEvents(db, cfgTestEvents); err == nil || !strings.Contains(err.Error(), "signed event service error") {
		t.Fatalf("expected signed event service error, got: %v", err)
	}
	newServiceSignedEventServiceFunc = prevSignedEventServiceFunc

	// 13. newBusinessTestCurrentAuthority: accountID without acct_ prefix (line 152)
	t.Setenv(BusinessTestAccountEnv, "invalid_no_prefix")
	if _, _, _, err := newBusinessTestCurrentAuthority(db, testKeys); err == nil || !strings.Contains(err.Error(), "current authority account is invalid") {
		t.Fatalf("expected account invalid error, got: %v", err)
	}
	t.Setenv(BusinessTestAccountEnv, "acct_test_fixed")

	// 14. newBusinessTestCurrentAuthority: newServiceCheckoutClientFunc error (line 160)
	newServiceCheckoutClientFunc = func(client *stripeplumbing.Client, mode stripeplumbing.ServiceMode) (*stripeplumbing.ServiceCheckoutClient, error) {
		return nil, errors.New("test client error")
	}
	if _, _, _, err := newBusinessTestCurrentAuthority(db, testKeys); err == nil || !strings.Contains(err.Error(), "test client error") {
		t.Fatalf("expected test client error, got: %v", err)
	}
	newServiceCheckoutClientFunc = prevClientFunc

	// 15. newBusinessTestCurrentAuthority: newCurrentSpaceServiceAuthorityFunc error (line 166)
	newCurrentSpaceServiceAuthorityFunc = func(db dal.DB, gateway subscriptions.CurrentSpaceServiceGateway, cfg subscriptions.CurrentSpaceServiceConfig) (*subscriptions.CurrentSpaceServiceAuthority, error) {
		return nil, errors.New("test authority error 3")
	}
	if _, _, _, err := newBusinessTestCurrentAuthority(db, testKeys); err == nil || !strings.Contains(err.Error(), "test authority error 3") {
		t.Fatalf("expected test authority error 3, got: %v", err)
	}
	newCurrentSpaceServiceAuthorityFunc = prevAuthFunc

	// 16. ConfigureBusinessTestAdmission: identity mismatch (line 196)
	SetBusinessTestAdmissionConfig(validAdmissionConfigFromEnv())
	t.Setenv(BusinessTestAccountEnv, "acct_different")
	if err := ConfigureBusinessTestAdmission(db); err == nil || !strings.Contains(err.Error(), "startup identity changed") {
		t.Fatalf("expected identity changed error, got: %v", err)
	}
	t.Setenv(BusinessTestAccountEnv, "acct_test_fixed")

	// 17. ConfigureBusinessTestAdmission: newTestServiceAdmissionIssuerFunc error (line 204)
	newTestServiceAdmissionIssuerFunc = func(db dal.DB, eligibility subscriptions.TestCheckoutEligibility, access subscriptions.SpacePurchaseAccess, now func() time.Time, config subscriptions.TestServiceAdmissionIssuerConfig) (*subscriptions.TestServiceAdmissionIssuer, error) {
		return nil, errors.New("issuer error")
	}
	if err := ConfigureBusinessTestAdmission(db); err == nil || !strings.Contains(err.Error(), "issuer error") {
		t.Fatalf("expected issuer error, got: %v", err)
	}
	newTestServiceAdmissionIssuerFunc = prevIssuerFunc

	// 18. IssueBusinessTestAdmission: when issuer configured (lines 216-217)
	if err := ConfigureBusinessTestAdmission(db); err != nil {
		t.Fatalf("failed ConfigureBusinessTestAdmission: %v", err)
	}
	if !BusinessTestAdmissionIssuerReady() {
		t.Fatal("configured admission issuer is not ready")
	}
	if err := IssueBusinessTestAdmission(ctx); !errors.Is(err, subscriptions.ErrTestServiceAdmission) {
		t.Fatalf("admission without proved inventory evidence was issued: %v", err)
	}
	SetBusinessTestAdmissionIssuer(nil)
	if BusinessTestAdmissionIssuerReady() {
		t.Fatal("cleared admission issuer is still ready")
	}
}

func TestBusinessUsageFullCoverage(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()

	// 1. newBusinessUsageInvoiceProvider with empty productID (line 34)
	client, err := stripeplumbing.NewServiceCheckoutClient(stripeplumbing.NewClient("sk_test_fake"), stripeplumbing.ServiceModeTest)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := newBusinessUsageInvoiceProvider(client, contract4paymentus.ModeTest, ""); err == nil {
		t.Fatal("expected error on empty productID")
	}

	// 2. newBusinessUsageInvoiceProvider: newStripeUsageInvoiceProviderFunc error (line 40)
	prevStripeProviderFunc := newStripeUsageInvoiceProviderFunc
	newStripeUsageInvoiceProviderFunc = func(client *stripeplumbing.ServiceCheckoutClient, policies []contract4paymentus.UsageInvoiceStripeTaxPolicy) (contract4paymentus.UsageInvoiceProvider, error) {
		return nil, errors.New("stripe usage provider error")
	}
	defer func() { newStripeUsageInvoiceProviderFunc = prevStripeProviderFunc }()
	if _, _, err := newBusinessUsageInvoiceProvider(client, contract4paymentus.ModeTest, businessUsageTestProductID); err == nil || !strings.Contains(err.Error(), "stripe usage provider error") {
		t.Fatalf("expected stripe usage provider error, got: %v", err)
	}
	newStripeUsageInvoiceProviderFunc = prevStripeProviderFunc

	// 3. BusinessUsageRuntime: authority error (line 45)
	t.Setenv(BusinessUsageEnabledEnv, "1")
	t.Setenv(BusinessTestArmEnv, "1")
	t.Setenv(BusinessTestAccountEnv, "acct_test_fixed")
	t.Setenv(BusinessTestCouponEnv, "coupon_test_distinct")
	t.Setenv(TestBuyerEnv, "buyer-fixed")
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(subscriptions.EnvSecretKeyTest, "sk_test_fake")
	t.Setenv(subscriptions.EnvPublishableKeyTest, "pk_test_fake")
	t.Setenv(subscriptions.EnvWebhookSecretTest, "whsec_fake")
	prevTestAuthFunc := newBusinessTestCurrentAuthorityFunc
	newBusinessTestCurrentAuthorityFunc = func(db dal.DB, keys subscriptions.Keys) (*stripeplumbing.ServiceCheckoutClient, *subscriptions.CurrentSpaceServiceAuthority, subscriptions.ServicePurchaseConfig, error) {
		return nil, nil, subscriptions.ServicePurchaseConfig{}, errors.New("auth error in usage")
	}
	if _, err := BusinessUsageRuntime(db); err == nil || !strings.Contains(err.Error(), "auth error in usage") {
		t.Fatalf("expected auth error in usage, got: %v", err)
	}
	newBusinessTestCurrentAuthorityFunc = prevTestAuthFunc

	// 4. BusinessUsageRuntime: newBusinessUsageRuntimeFunc error (line 65)
	prevRuntimeFunc := newBusinessUsageRuntimeFunc
	newBusinessUsageRuntimeFunc = func(options facade4datatug.BusinessUsageRuntimeOptions) (*facade4datatug.BusinessUsageRuntime, error) {
		return nil, errors.New("runtime construct error")
	}
	defer func() { newBusinessUsageRuntimeFunc = prevRuntimeFunc }()
	if _, err := BusinessUsageRuntime(db); err == nil || !strings.Contains(err.Error(), "runtime construct error") {
		t.Fatalf("expected runtime construct error, got: %v", err)
	}
	newBusinessUsageRuntimeFunc = prevRuntimeFunc

	// 5. businessUsageInvoiceMoneyRouter: BusinessUsageRuntime error (line 75)
	newBusinessTestCurrentAuthorityFunc = func(db dal.DB, keys subscriptions.Keys) (*stripeplumbing.ServiceCheckoutClient, *subscriptions.CurrentSpaceServiceAuthority, subscriptions.ServicePurchaseConfig, error) {
		return nil, nil, subscriptions.ServicePurchaseConfig{}, errors.New("auth error in usage 2")
	}
	if _, err := businessUsageInvoiceMoneyRouter(db, subscriptions.ModeTest); err == nil || !strings.Contains(err.Error(), "auth error in usage 2") {
		t.Fatalf("expected auth error in usage 2, got: %v", err)
	}
	newBusinessTestCurrentAuthorityFunc = prevTestAuthFunc

	// 6. businessUsageInvoiceMoneyRouter: mode mismatch (line 81)
	if _, err := businessUsageInvoiceMoneyRouter(db, subscriptions.ModeLive); err == nil || !strings.Contains(err.Error(), "router mode is unavailable") {
		t.Fatalf("expected router mode is unavailable, got: %v", err)
	}

	// 7. businessUsageInvoiceMoneyRouter: newDalgoUsageInvoiceMoneyRouterFunc error (line 85)
	prevRouterFunc := newDalgoUsageInvoiceMoneyRouterFunc
	newDalgoUsageInvoiceMoneyRouterFunc = func(service subscriptions.UsageInvoiceService, mode subscriptions.Mode) (subscriptions.UsageInvoiceMoneyRouter, error) {
		return nil, errors.New("router build error")
	}
	defer func() { newDalgoUsageInvoiceMoneyRouterFunc = prevRouterFunc }()
	if _, err := businessUsageInvoiceMoneyRouter(db, subscriptions.ModeTest); err == nil || !strings.Contains(err.Error(), "router build error") {
		t.Fatalf("expected router build error, got: %v", err)
	}
}

func TestDatatugSweepFullCoverage(t *testing.T) {
	ctx := context.Background()
	sweep := &businessRefreshSweep{}

	// 1. runWithTimeout: cancelled ctx before start (line 71)
	cancCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, _, err := sweep.runWithTimeout(cancCtx, mockSweepAuthority{}, time.Second); err == nil {
		t.Fatal("expected error on cancelled context")
	}

	// 2. runWithTimeout: list error (line 75)
	if _, _, _, err := sweep.runWithTimeout(ctx, mockSweepAuthority{listErr: errors.New("list failed")}, time.Second); err == nil {
		t.Fatal("expected error on list error")
	}

	// 3. runWithTimeout: cancel after list (line 78)
	liveCtx, liveCancel := context.WithCancel(ctx)
	auth3 := mockSweepAuthority{cancelAfterList: true, cancelFunc: liveCancel}
	if _, _, _, err := sweep.runWithTimeout(liveCtx, auth3, time.Second); err == nil {
		t.Fatal("expected error on cancel after list")
	}

	// 4. runWithTimeout: cancel in loop (lines 83, 91)
	liveCtx4, liveCancel4 := context.WithCancel(ctx)
	auth4 := mockSweepAuthority{cancelInLoop: true, cancelFunc: liveCancel4}
	if _, _, _, err := sweep.runWithTimeout(liveCtx4, auth4, time.Second); err == nil {
		t.Fatal("expected error on cancel in loop")
	}

	// Sweep coverage
	db := sneatcoretesting.NewMemoryDB()
	prevDB := getSneatDB
	getSneatDB = func(ctx context.Context) (dal.DB, error) { return db, nil }
	defer func() { getSneatDB = prevDB }()

	// Sweep: the TEST arm without the preview profile stays closed
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	t.Setenv(BusinessTestArmEnv, "1")
	t.Setenv(BusinessTestAccountEnv, "invalid")
	if result, err := sweepForTest(ctx, time.Now()); err != nil {
		t.Fatalf("TEST arm without the preview profile must stay closed: %v", err)
	} else if report, ok := result.(AccountSweepReport); !ok || report.ConfiguredModes != 0 || report.Attempted != 0 || report.BusinessUsage != nil {
		t.Fatalf("closed TEST arm swept: %+v", result)
	}

	// Sweep: an armed TEST profile cannot attach signed events without a money channel
	t.Setenv(BusinessTestAccountEnv, "acct_test_fixed")
	t.Setenv(BusinessTestCouponEnv, "coupon_test_distinct")
	t.Setenv(TestBuyerEnv, "buyer-fixed")
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(subscriptions.EnvSecretKeyTest, "sk_test_fake")
	t.Setenv(subscriptions.EnvPublishableKeyTest, "pk_test_fake")
	t.Setenv(subscriptions.EnvWebhookSecretTest, "whsec_fake")
	t.Setenv(BusinessUsageEnabledEnv, "1")
	if result, err := sweepForTest(ctx, time.Now()); !errors.Is(err, subscriptions.ErrServiceEventUnavailable) || result != nil {
		t.Fatalf("TEST sweep without a receipt-capable money channel: result=%v err=%v", result, err)
	}

	// Sweep: a malformed usage arm fails the composition
	t.Setenv(BusinessUsageEnabledEnv, "invalid")
	if result, err := sweepForTest(ctx, time.Now()); err == nil || !strings.Contains(err.Error(), "business usage activation must be empty") || result != nil {
		t.Fatalf("malformed usage arm was swept: result=%v err=%v", result, err)
	}
}

func TestReviewedCheckoutSettingsReasonCoverage(t *testing.T) {
	// len(plans) == 0 (line 104)
	if r := reviewedCheckoutSettingsReason(map[string]bool{}); r != ProCheckoutReadinessPlanAllowlistInvalid {
		t.Fatalf("expected ProCheckoutReadinessPlanAllowlistInvalid, got %v", r)
	}
}

func TestCheckoutRemainingCoverage100(t *testing.T) {
	// 1. business_test_checkout.go:68
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(BusinessTestArmEnv, "1")
	t.Setenv(BusinessTestAccountEnv, "")
	if _, err := BusinessTestCheckoutHandler(nil); err == nil || !strings.Contains(err.Error(), "host configuration incomplete") {
		t.Fatalf("expected host configuration incomplete, got %v", err)
	}

	// 2. business_test_checkout.go:195 (admission disabled)
	SetBusinessTestAdmissionConfig(subscriptions.TestServiceAdmissionIssuerConfig{Enabled: false})
	if err := ConfigureBusinessTestAdmission(nil); err != nil {
		t.Fatalf("expected nil for disabled admission, got %v", err)
	}

	// 3. business_test_checkout.go:198 (admission enabled but preview disabled)
	SetBusinessTestAdmissionConfig(subscriptions.TestServiceAdmissionIssuerConfig{Enabled: true})
	t.Setenv(TestPreviewEnv, "")
	if err := ConfigureBusinessTestAdmission(nil); err == nil {
		t.Fatal("expected error when preview disabled")
	}

	// 4. business_usage_runtime.go:57 (provider construct error)
	prevProviderFunc := newStripeUsageInvoiceProviderFunc
	t.Cleanup(func() { newStripeUsageInvoiceProviderFunc = prevProviderFunc })
	newStripeUsageInvoiceProviderFunc = func(client *stripeplumbing.ServiceCheckoutClient, policies []contract4paymentus.UsageInvoiceStripeTaxPolicy) (contract4paymentus.UsageInvoiceProvider, error) {
		return nil, errors.New("provider err")
	}
	t.Setenv(BusinessUsageEnabledEnv, "1")
	t.Setenv(BusinessTestArmEnv, "1")
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(TestBuyerEnv, "buyer-fixed")
	t.Setenv(BusinessTestAccountEnv, "acct_test_fixed")
	t.Setenv(BusinessTestCouponEnv, "coupon_test_distinct")
	t.Setenv(subscriptions.EnvSecretKeyTest, "sk_test_fake")
	t.Setenv(subscriptions.EnvPublishableKeyTest, "pk_test_fake")
	db := sneatcoretesting.NewMemoryDB()
	if _, err := BusinessUsageRuntime(db); err == nil || !strings.Contains(err.Error(), "provider err") {
		t.Fatalf("expected provider err, got %v", err)
	}
	newStripeUsageInvoiceProviderFunc = prevProviderFunc

	// 5. datatug_sweep.go:83 and 95 (runWithTimeout context cancel)
	prevTimeout := contextWithTimeout
	t.Cleanup(func() { contextWithTimeout = prevTimeout })

	// line 83: cancel on 3rd Err() call when item in work
	cCtx83 := &countedCtx{Context: context.Background(), target: 3}
	contextWithTimeout = func(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
		return cCtx83, func() {}
	}
	sweep83 := &businessRefreshSweep{}
	if _, _, _, err := sweep83.runWithTimeout(context.Background(), mockSweepAuthority{}, time.Second); err != context.Canceled {
		t.Fatalf("expected context.Canceled on line 83, got %v", err)
	}

	// line 95: cancel on 3rd Err() call when work is empty
	cCtx95 := &countedCtx{Context: context.Background(), target: 3}
	contextWithTimeout = func(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
		return cCtx95, func() {}
	}
	sweep95 := &businessRefreshSweep{}
	if _, _, _, err := sweep95.runWithTimeout(context.Background(), mockSweepAuthority{emptyList: true}, time.Second); err != context.Canceled {
		t.Fatalf("expected context.Canceled on line 95, got %v", err)
	}
	contextWithTimeout = prevTimeout

	// 6. datatug_sweep.go:145, 147-152, 155, 158-161 (Sweep seams)
	prevAuthFunc := configuredBusinessCurrentAuthorityFunc
	prevUsageFunc := businessUsageRuntimeFunc
	prevGetDB := getSneatDB
	t.Cleanup(func() {
		configuredBusinessCurrentAuthorityFunc = prevAuthFunc
		businessUsageRuntimeFunc = prevUsageFunc
		getSneatDB = prevGetDB
	})
	getSneatDB = func(ctx context.Context) (dal.DB, error) { return sneatcoretesting.NewMemoryDB(), nil }

	// line 145: authorityErr != nil
	t.Setenv(BusinessTestArmEnv, "")
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	configuredBusinessCurrentAuthorityFunc = func(db dal.DB, cfg subscriptions.Config) (currentServiceRefreshAuthority, error) {
		return nil, errors.New("auth fail")
	}
	if _, err := sweepForTest(context.Background(), time.Now()); err == nil || !strings.Contains(err.Error(), "auth fail") {
		t.Fatalf("expected auth fail, got %v", err)
	}

	// lines 147-152 and 155: authority != nil and usageErr != nil
	configuredBusinessCurrentAuthorityFunc = func(db dal.DB, cfg subscriptions.Config) (currentServiceRefreshAuthority, error) {
		return mockSweepAuthority{emptyList: true}, nil
	}
	businessUsageRuntimeFunc = func(db dal.DB) (*facade4datatug.BusinessUsageRuntime, error) {
		return nil, errors.New("usage fail")
	}
	if _, err := sweepForTest(context.Background(), time.Now()); err == nil || !strings.Contains(err.Error(), "usage fail") {
		t.Fatalf("expected usage fail, got %v", err)
	}

	// lines 158-161: usage != nil
	setBusinessTestHostEnvironment(t)
	t.Setenv(BusinessUsageEnabledEnv, "1")
	realRuntime, err := BusinessUsageRuntime(db)
	if err != nil || realRuntime == nil {
		t.Fatalf("failed to construct real usage runtime: %v", err)
	}
	configuredBusinessCurrentAuthorityFunc = func(db dal.DB, cfg subscriptions.Config) (currentServiceRefreshAuthority, error) {
		return nil, nil
	}
	businessUsageRuntimeFunc = func(db dal.DB) (*facade4datatug.BusinessUsageRuntime, error) {
		return realRuntime, nil
	}
	t.Setenv(BusinessTestArmEnv, "")
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	res, _ := sweepForTest(context.Background(), time.Now())
	rep, ok := res.(AccountSweepReport)
	if !ok || rep.BusinessUsage == nil {
		t.Fatalf("expected rep.BusinessUsage populated, got %+v", res)
	}

	// 7. datatug_sweep.go:132 (default configuredBusinessCurrentAuthorityFunc returns non-nil auth)
	configuredBusinessCurrentAuthorityFunc = prevAuthFunc
	setBusinessTestHostEnvironment(t)
	auth, err := configuredBusinessCurrentAuthorityFunc(db, subscriptions.ConfigFromEnv())
	if err != nil || auth == nil {
		t.Fatalf("expected non-nil authority, got %v, %v", auth, err)
	}
}

type errGetTx struct{ dal.ReadTransaction }

func (errGetTx) Get(ctx context.Context, record record.Record) error {
	return errors.New("simulated record get error")
}

type errTxDB struct{ dal.DB }

func (e errTxDB) RunReadonlyTransaction(ctx context.Context, f func(context.Context, dal.ReadTransaction) error, options ...dal.TransactionOption) error {
	return e.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(ctx, errGetTx{ReadTransaction: tx})
	}, options...)
}

type failSecondGetTx struct {
	dal.ReadTransaction
	getCount int
}

func (t *failSecondGetTx) Get(ctx context.Context, record record.Record) error {
	t.getCount++
	if t.getCount >= 1 {
		return errors.New("subsequent get failed")
	}
	return t.ReadTransaction.Get(ctx, record)
}

type fakeSpacePurchaseAuthority struct {
	authErr error
}

func (f fakeSpacePurchaseAuthority) AuthorizePurchaseInSession(ctx context.Context, tx dal.ReadSession, spaceID coretypes.SpaceID, actorID string) error {
	return f.authErr
}

type errAuthority struct {
	fakeCurrentRefreshAuthority
	listErr error
}

func (e *errAuthority) ListDueCurrentSpaceServiceRefresh(ctx context.Context, cursor string, limit int) ([]subscriptions.CurrentSpaceServiceRefreshWork, string, error) {
	if e.listErr != nil {
		return nil, "", e.listErr
	}
	return e.fakeCurrentRefreshAuthority.ListDueCurrentSpaceServiceRefresh(ctx, cursor, limit)
}

type fakeTransientAuthority struct {
	work subscriptions.CurrentSpaceServiceRefreshWork
}

func (f *fakeTransientAuthority) ListDueCurrentSpaceServiceRefresh(_ context.Context, cursor string, limit int) ([]subscriptions.CurrentSpaceServiceRefreshWork, string, error) {
	return []subscriptions.CurrentSpaceServiceRefreshWork{f.work}, "", nil
}

func (f *fakeTransientAuthority) RefreshCurrentSpaceService(ctx context.Context, _ subscriptions.ServicePurchaseScope) (subscriptions.CurrentSpaceServiceRefreshResult, error) {
	return subscriptions.CurrentSpaceServiceRefreshResult{Status: subscriptions.CurrentSpaceServiceRefreshTransient}, nil
}

type mockSweepAuthority struct {
	cancelAfterList bool
	cancelInLoop    bool
	emptyList       bool
	listErr         error
	cancelFunc      context.CancelFunc
}

func (m mockSweepAuthority) ListDueCurrentSpaceServiceRefresh(ctx context.Context, cursor string, limit int) ([]subscriptions.CurrentSpaceServiceRefreshWork, string, error) {
	if m.listErr != nil {
		return nil, "", m.listErr
	}
	if m.cancelAfterList && m.cancelFunc != nil {
		m.cancelFunc()
	}
	if m.emptyList {
		return nil, "", nil
	}
	return []subscriptions.CurrentSpaceServiceRefreshWork{{Scope: subscriptions.ServicePurchaseScope{SpaceID: "s1"}}}, "", nil
}

func (m mockSweepAuthority) RefreshCurrentSpaceService(ctx context.Context, scope subscriptions.ServicePurchaseScope) (subscriptions.CurrentSpaceServiceRefreshResult, error) {
	if m.cancelInLoop && m.cancelFunc != nil {
		m.cancelFunc()
	}
	return subscriptions.CurrentSpaceServiceRefreshResult{Status: subscriptions.CurrentSpaceServiceRefreshRefreshed}, nil
}

type countedCtx struct {
	context.Context
	call   int
	target int
}

func (c *countedCtx) Err() error {
	c.call++
	if c.call == c.target {
		return context.Canceled
	}
	return nil
}
