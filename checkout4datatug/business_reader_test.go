// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// clearReaderEnv puts the process in the state of a host that armed nothing.
func clearReaderEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		BusinessLiveCheckoutEnabledEnv, BusinessLiveAccountEnv, BusinessLiveCouponEnv,
		TestPreviewEnv, BusinessTestArmEnv, BusinessTestAccountEnv, BusinessTestCouponEnv,
		subscriptions.EnvSecretKeyLive, subscriptions.EnvSecretKeyTest,
		subscriptions.EnvPublishableKeyLive, subscriptions.EnvPublishableKeyTest,
		subscriptions.EnvWebhookSecretLive, subscriptions.EnvWebhookSecretTest,
	} {
		t.Setenv(name, "")
	}
}

func TestBusinessReaderConfigFromEnvSelectsOneArmedModeAndNeedsOnlyTheSecretKey(t *testing.T) {
	clearReaderEnv(t)
	if cfg, armed, err := BusinessReaderConfigFromEnv(); err != nil || armed || cfg != (BusinessReaderConfig{}) {
		t.Fatalf("unarmed host: %+v armed=%v err=%v", cfg, armed, err)
	}

	// LIVE needs the arm, the secret key, the account and the coupon: no
	// publishable key and no webhook secret.
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "1")
	t.Setenv(subscriptions.EnvSecretKeyLive, "sk_live_reader")
	t.Setenv(BusinessLiveAccountEnv, "acct_live_reader")
	t.Setenv(BusinessLiveCouponEnv, "coupon-live-reader")
	cfg, armed, err := BusinessReaderConfigFromEnv()
	want := BusinessReaderConfig{Mode: subscriptions.ModeLive, SecretKey: "sk_live_reader", AccountID: "acct_live_reader", CouponID: "coupon-live-reader"}
	if err != nil || !armed || cfg != want {
		t.Fatalf("LIVE config: %+v armed=%v err=%v", cfg, armed, err)
	}

	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(BusinessTestArmEnv, "1")
	t.Setenv(subscriptions.EnvSecretKeyTest, "sk_test_reader")
	t.Setenv(BusinessTestAccountEnv, "acct_test_reader")
	t.Setenv(BusinessTestCouponEnv, "coupon-test-reader")
	cfg, armed, err = BusinessReaderConfigFromEnv()
	want = BusinessReaderConfig{Mode: subscriptions.ModeTest, SecretKey: "sk_test_reader", AccountID: "acct_test_reader", CouponID: "coupon-test-reader"}
	if err != nil || !armed || cfg != want {
		t.Fatalf("TEST config: %+v armed=%v err=%v", cfg, armed, err)
	}

	// Two armed modes, or a malformed arm, never select a mode silently.
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "1")
	if cfg, armed, err := BusinessReaderConfigFromEnv(); !errors.Is(err, errBusinessReaderConfig) || armed || cfg != (BusinessReaderConfig{}) {
		t.Fatalf("both modes armed: %+v armed=%v err=%v", cfg, armed, err)
	}
	// The LIVE arm inside the TEST preview profile is refused even without the
	// TEST Business arm.
	t.Setenv(BusinessTestArmEnv, "")
	if cfg, armed, err := BusinessReaderConfigFromEnv(); !errors.Is(err, errBusinessReaderConfig) || armed || cfg != (BusinessReaderConfig{}) {
		t.Fatalf("LIVE arm in the preview profile: %+v armed=%v err=%v", cfg, armed, err)
	}
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "yes")
	if cfg, armed, err := BusinessReaderConfigFromEnv(); !errors.Is(err, errBusinessLiveCheckoutConfig) || armed || cfg != (BusinessReaderConfig{}) {
		t.Fatalf("malformed arm: %+v armed=%v err=%v", cfg, armed, err)
	}
}

func TestNewBusinessCurrentSubscriptionReaderBindsOneModeWithoutCheckoutKeys(t *testing.T) {
	clearReaderEnv(t)
	db := sneatcoretesting.NewMemoryDB()
	live := BusinessReaderConfig{Mode: subscriptions.ModeLive, SecretKey: "sk_live_reader", AccountID: "acct_live_reader", CouponID: "coupon-live-reader"}
	reader, err := NewBusinessCurrentSubscriptionReader(db, live)
	if err != nil || reader == nil || reader.Mode() != subscriptions.ModeLive {
		t.Fatalf("LIVE reader=%v err=%v", reader, err)
	}
	test := BusinessReaderConfig{Mode: subscriptions.ModeTest, SecretKey: "sk_test_reader", AccountID: "acct_test_reader", CouponID: "coupon-test-reader"}
	reader, err = NewBusinessCurrentSubscriptionReader(db, test)
	if err != nil || reader == nil || reader.Mode() != subscriptions.ModeTest {
		t.Fatalf("TEST reader=%v err=%v", reader, err)
	}

	withMode := func(base BusinessReaderConfig, edit func(*BusinessReaderConfig)) BusinessReaderConfig {
		edit(&base)
		return base
	}
	for name, bad := range map[string]struct {
		db  dal.DB
		cfg BusinessReaderConfig
	}{
		"no database":              {nil, live},
		"unknown mode":             {db, withMode(live, func(c *BusinessReaderConfig) { c.Mode = "other" })},
		"LIVE with TEST secret":    {db, withMode(live, func(c *BusinessReaderConfig) { c.SecretKey = "sk_test_reader" })},
		"LIVE bare prefix":         {db, withMode(live, func(c *BusinessReaderConfig) { c.SecretKey = "sk_live_" })},
		"LIVE account not acct":    {db, withMode(live, func(c *BusinessReaderConfig) { c.AccountID = "cus_live_reader" })},
		"LIVE coupon with spaces":  {db, withMode(live, func(c *BusinessReaderConfig) { c.CouponID = "bad coupon" })},
		"TEST with LIVE secret":    {db, withMode(test, func(c *BusinessReaderConfig) { c.SecretKey = "sk_live_reader" })},
		"TEST bare prefix":         {db, withMode(test, func(c *BusinessReaderConfig) { c.SecretKey = "sk_test_" })},
		"TEST account not acct":    {db, withMode(test, func(c *BusinessReaderConfig) { c.AccountID = "cus_test_reader" })},
		"TEST account invalid":     {db, withMode(test, func(c *BusinessReaderConfig) { c.AccountID = "" })},
		"TEST coupon is the offer": {db, withMode(test, func(c *BusinessReaderConfig) { c.CouponID = businessOfferID })},
		"TEST coupon missing":      {db, withMode(test, func(c *BusinessReaderConfig) { c.CouponID = "" })},
	} {
		if reader, err := NewBusinessCurrentSubscriptionReader(bad.db, bad.cfg); err == nil || reader != nil {
			t.Fatalf("%s: reader=%v err=%v", name, reader, err)
		}
		if reader, ensurer, err := NewBusinessCurrentSubscriptionAccess(bad.db, bad.cfg); err == nil || reader != nil || ensurer != nil {
			t.Fatalf("%s: access construction did not fail closed", name)
		}
	}
}

func TestNewBusinessCurrentSubscriptionReaderReportsConstructionFaults(t *testing.T) {
	clearReaderEnv(t)
	db := sneatcoretesting.NewMemoryDB()
	live := BusinessReaderConfig{Mode: subscriptions.ModeLive, SecretKey: "sk_live_reader", AccountID: "acct_live_reader", CouponID: "coupon-live-reader"}
	test := BusinessReaderConfig{Mode: subscriptions.ModeTest, SecretKey: "sk_test_reader", AccountID: "acct_test_reader", CouponID: "coupon-test-reader"}

	previousAuthority := newCurrentSpaceServiceAuthorityFunc
	previousAccounts := newBusinessPurchaseAccountsFunc
	t.Cleanup(func() {
		newCurrentSpaceServiceAuthorityFunc = previousAuthority
		newBusinessPurchaseAccountsFunc = previousAccounts
	})

	authorityFault := errors.New("authority fault")
	newCurrentSpaceServiceAuthorityFunc = func(dal.DB, subscriptions.CurrentSpaceServiceGateway, subscriptions.CurrentSpaceServiceConfig) (*subscriptions.CurrentSpaceServiceAuthority, error) {
		return nil, authorityFault
	}
	for _, cfg := range []BusinessReaderConfig{live, test} {
		if reader, err := NewBusinessCurrentSubscriptionReader(db, cfg); !errors.Is(err, authorityFault) || reader != nil {
			t.Fatalf("%s authority fault: reader=%v err=%v", cfg.Mode, reader, err)
		}
	}
	newCurrentSpaceServiceAuthorityFunc = previousAuthority

	accountsFault := errors.New("purchase accounts fault")
	newBusinessPurchaseAccountsFunc = func(dal.DB, subscriptions.Mode, *subscriptions.CurrentSpaceServiceAuthority, string) (*subscriptions.PurchaseAccounts, *subscriptions.PurchaseSpaceReader, error) {
		return nil, nil, accountsFault
	}
	if reader, err := NewBusinessCurrentSubscriptionReader(db, live); !errors.Is(err, accountsFault) || reader != nil {
		t.Fatalf("purchase accounts fault: reader=%v err=%v", reader, err)
	}
}

func TestBusinessCurrentSubscriptionReaderReadsLikeTheCheckoutHostReader(t *testing.T) {
	clearReaderEnv(t)
	registerContactusForPersonalAccountTests()
	db := sneatcoretesting.NewMemoryDB()
	scope := subscriptions.ServicePurchaseScope{Mode: subscriptions.ModeLive, SpaceID: "space-without-owner", ServiceID: "datatug"}

	// LIVE: the reader built from the secret key alone and the checkout host's
	// reader (built from all three keys) answer the same read-only question
	// with the same result.
	setBusinessLiveHostEnvironment(t)
	hostOptions, err := BusinessProjectAccessOptions(db)
	if err != nil || hostOptions.ServiceReader == nil {
		t.Fatalf("checkout host reader=%v err=%v", hostOptions.ServiceReader, err)
	}
	cfg, armed, err := BusinessReaderConfigFromEnv()
	if err != nil || !armed {
		t.Fatalf("reader config: %+v armed=%v err=%v", cfg, armed, err)
	}
	reader, err := NewBusinessCurrentSubscriptionReader(db, cfg)
	if err != nil {
		t.Fatal(err)
	}
	read := func(r interface {
		ReadCurrentSpaceServiceAccess(context.Context, dal.ReadTransaction, subscriptions.ServicePurchaseScope) (subscriptions.CurrentSpaceServiceAccess, error)
	}, scope subscriptions.ServicePurchaseScope) error {
		return db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := r.ReadCurrentSpaceServiceAccess(ctx, tx, scope)
			return err
		})
	}
	want := read(hostOptions.ServiceReader, scope)
	// A fresh database holds no provider namespace, so both readers fail closed
	// instead of inventing access. A paid subscription cannot be seeded from
	// outside Paymentus: its signed-provenance proof chain is internal.
	if !errors.Is(want, subscriptions.ErrCurrentSpaceServiceUnavailable) {
		t.Fatalf("checkout host reader on an empty database: %v", want)
	}
	got := read(reader, scope)
	var gotEvidence, wantEvidence *subscriptions.CurrentSpaceEvidenceError
	if !errors.Is(got, subscriptions.ErrCurrentSpaceServiceUnavailable) ||
		!errors.As(got, &gotEvidence) || !errors.As(want, &wantEvidence) ||
		gotEvidence.Stage != wantEvidence.Stage || gotEvidence.Reason != wantEvidence.Reason ||
		gotEvidence.Stage != "current_read" || gotEvidence.Reason != "namespace" {
		t.Fatalf("secret-key-only reader answered %v, the checkout host reader %v", got, want)
	}
	// A scope of another mode is never answered by this reader.
	if err := read(reader, subscriptions.ServicePurchaseScope{Mode: subscriptions.ModeTest, SpaceID: "space-without-owner", ServiceID: "datatug"}); !errors.Is(err, subscriptions.ErrUntrustedFact) {
		t.Fatalf("TEST scope on a LIVE reader: %v", err)
	}
}

// No database operation can escape construction through this intentionally
// empty embedded port. Any accidental startup read or transaction panics.
type businessConstructorNoReadsDB struct{ dal.DB }
type businessConstructorTransport func(*http.Request) (*http.Response, error)

func (f businessConstructorTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBusinessCurrentSubscriptionAccessConstructsOfflineForBothModes(t *testing.T) {
	clearReaderEnv(t)
	previousClient := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: businessConstructorTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("provider call during construction")
		return nil, errors.New("forbidden startup call")
	})}
	t.Cleanup(func() { http.DefaultClient = previousClient })
	previousEnsurer := newBusinessEvidenceEnsurerFunc
	previousRecovery := newBusinessAccountExpiryRecoveryFunc
	t.Cleanup(func() {
		newBusinessEvidenceEnsurerFunc = previousEnsurer
		newBusinessAccountExpiryRecoveryFunc = previousRecovery
	})
	for _, mode := range []subscriptions.Mode{subscriptions.ModeTest, subscriptions.ModeLive} {
		t.Run(string(mode), func(t *testing.T) {
			cfg := BusinessReaderConfig{Mode: mode, SecretKey: "sk_" + string(mode) + "_reader", AccountID: "acct_reader", CouponID: "coupon-reader"}
			called := 0
			var captured subscriptions.PurchaseSpaceEvidenceEnsurerConfig
			var recoveryConfig subscriptions.AccountExpiredSessionRecoveryConfig
			var recovery *subscriptions.AccountExpiredSessionRecovery
			recoveryCalls := 0
			newBusinessAccountExpiryRecoveryFunc = func(c subscriptions.AccountExpiredSessionRecoveryConfig) (*subscriptions.AccountExpiredSessionRecovery, error) {
				recoveryCalls++
				recoveryConfig = c
				var err error
				recovery, err = previousRecovery(c)
				return recovery, err
			}
			// The compatibility reader must not construct the recovery capability.
			if oldReader, err := NewBusinessCurrentSubscriptionReader(businessConstructorNoReadsDB{}, cfg); err != nil || oldReader == nil || recoveryCalls != 0 {
				t.Fatal("read-only constructor enabled expiry recovery")
			}
			newBusinessEvidenceEnsurerFunc = func(c subscriptions.PurchaseSpaceEvidenceEnsurerConfig) (*subscriptions.PurchaseSpaceEvidenceEnsurer, error) {
				called++
				captured = c
				return previousEnsurer(c)
			}
			reader, ensurer, err := NewBusinessCurrentSubscriptionAccess(businessConstructorNoReadsDB{}, cfg)
			if err != nil || reader == nil || ensurer == nil || reader.Mode() != mode || called != 1 {
				t.Fatalf("offline construction failed: mode=%s err=%v calls=%d", mode, err, called)
			}
			if captured.Reader != reader || captured.Legacy.Mode() != mode || captured.Gateway == nil || captured.Quotes == nil || captured.Timeout != 10*time.Second {
				t.Fatal("reader/legacy/gateway/quote/timeout binding lost")
			}
			if recoveryCalls != 1 || recovery == nil || captured.AccountExpiryRecovery != recovery ||
				!recoveryConfig.Enabled || recoveryConfig.Mode != mode || recoveryConfig.Current != captured.Legacy ||
				recoveryConfig.Gateway == nil || recoveryConfig.Gateway.Mode() != stripeplumbing.ServiceMode(mode) {
				t.Fatal("explicit mode/current/gateway recovery binding lost")
			}
		})
	}
}

func TestBusinessCurrentSubscriptionAccessPreservesConstructorErrors(t *testing.T) {
	clearReaderEnv(t)
	previousAuthority := newCurrentSpaceServiceAuthorityFunc
	previousAccounts := newBusinessPurchaseAccountsFunc
	previousEnsurer := newBusinessEvidenceEnsurerFunc
	previousRecovery := newBusinessAccountExpiryRecoveryFunc
	t.Cleanup(func() {
		newCurrentSpaceServiceAuthorityFunc = previousAuthority
		newBusinessPurchaseAccountsFunc = previousAccounts
		newBusinessEvidenceEnsurerFunc = previousEnsurer
		newBusinessAccountExpiryRecoveryFunc = previousRecovery
	})
	fault := errors.New("private constructor failure")
	for _, stage := range []string{"authority", "accounts", "recovery", "ensurer"} {
		for _, mode := range []subscriptions.Mode{subscriptions.ModeTest, subscriptions.ModeLive} {
			t.Run(stage+"/"+string(mode), func(t *testing.T) {
				newCurrentSpaceServiceAuthorityFunc = previousAuthority
				newBusinessPurchaseAccountsFunc = previousAccounts
				newBusinessEvidenceEnsurerFunc = previousEnsurer
				newBusinessAccountExpiryRecoveryFunc = previousRecovery
				switch stage {
				case "authority":
					newCurrentSpaceServiceAuthorityFunc = func(dal.DB, subscriptions.CurrentSpaceServiceGateway, subscriptions.CurrentSpaceServiceConfig) (*subscriptions.CurrentSpaceServiceAuthority, error) {
						return nil, fault
					}
				case "accounts":
					newBusinessPurchaseAccountsFunc = func(dal.DB, subscriptions.Mode, *subscriptions.CurrentSpaceServiceAuthority, string) (*subscriptions.PurchaseAccounts, *subscriptions.PurchaseSpaceReader, error) {
						return nil, nil, fault
					}
				case "recovery":
					newBusinessAccountExpiryRecoveryFunc = func(subscriptions.AccountExpiredSessionRecoveryConfig) (*subscriptions.AccountExpiredSessionRecovery, error) {
						return nil, fault
					}
				case "ensurer":
					newBusinessEvidenceEnsurerFunc = func(subscriptions.PurchaseSpaceEvidenceEnsurerConfig) (*subscriptions.PurchaseSpaceEvidenceEnsurer, error) {
						return nil, fault
					}
				}
				cfg := BusinessReaderConfig{Mode: mode, SecretKey: "sk_" + string(mode) + "_reader", AccountID: "acct_reader", CouponID: "coupon-reader"}
				reader, ensurer, err := NewBusinessCurrentSubscriptionAccess(businessConstructorNoReadsDB{}, cfg)
				if !errors.Is(err, fault) || reader != nil || ensurer != nil {
					t.Fatalf("%s/%s failure lost or partial capability returned", stage, mode)
				}
			})
		}
	}
}
