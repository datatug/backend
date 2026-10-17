// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"testing"

	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestBusinessUsageTESTCompositionRequiresNativeFixedModeAuthority(t *testing.T) {
	setBusinessTestHostEnvironment(t)
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	t.Setenv(BusinessTestAccountEnv, "acct_test_reviewed")
	db := sneatcoretesting.NewMemoryDB()
	keys := subscriptions.Keys{SecretKey: "sk_test_reviewed"}
	client, current, purchase, err := newBusinessTestCurrentAuthority(db, keys)
	if err != nil || current == nil || current.Mode() != subscriptions.ModeTest || purchase.ProviderAccountID != "acct_test_reviewed" {
		t.Fatalf("TEST native authority=%v purchase=%+v err=%v", current, purchase, err)
	}
	provider, policies, err := newBusinessUsageInvoiceProvider(client, contract4paymentus.ModeTest, businessUsageTestProductID)
	if err != nil || provider == nil || len(policies) != 1 {
		t.Fatalf("TEST provider=%v policies=%+v err=%v", provider, policies, err)
	}
	policy := policies[0]
	canonical, err := policy.CanonicalBinding()
	if err != nil || canonical != policy.Binding || policy.Mode != contract4paymentus.ModeTest ||
		policy.Binding.ProviderProductID != businessUsageTestProductID || policy.TaxCode != businessUsageApprovedTaxCode || policy.TaxBehavior != "inclusive" || policy.Currency != "EUR" {
		t.Fatalf("policy does not retain exact approved TEST terms: %+v err=%v", policy, err)
	}
	if authority, err := configuredBusinessCurrentAuthority(db, subscriptions.Config{Test: keys}); err != nil || authority == nil || authority.Mode() != subscriptions.ModeTest {
		t.Fatalf("refresh did not select the TEST native authority: %v %v", authority, err)
	}
	if _, _, _, err := newBusinessTestCurrentAuthority(db, subscriptions.Keys{SecretKey: "sk_live_misbound"}); err == nil {
		t.Fatal("TEST authority accepted a LIVE credential")
	}
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "1")
	if client, current, _, err := newBusinessTestCurrentAuthority(db, keys); err == nil || client != nil || current != nil {
		t.Fatalf("TEST purchase composition accepted a LIVE checkout arm: client=%v current=%v err=%v", client, current, err)
	}
	if _, err := configuredBusinessCurrentAuthority(db, subscriptions.Config{Test: keys}); err == nil {
		t.Fatal("refresh accepted mixed TEST/LIVE arms")
	}
}

func TestBusinessUsageProviderRejectsMixedModeAndMissingProducts(t *testing.T) {
	client, err := stripeplumbing.NewServiceCheckoutClient(stripeplumbing.NewClient("sk_test_reviewed"), stripeplumbing.ServiceModeTest)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []contract4paymentus.Mode{contract4paymentus.ModeLive, "unknown"} {
		if _, _, err := newBusinessUsageInvoiceProvider(client, mode, businessUsageTestProductID); err == nil {
			t.Fatalf("TEST client accepted mode %q", mode)
		}
	}
	for _, product := range []string{"", "invalid"} {
		if _, _, err := newBusinessUsageInvoiceProvider(client, contract4paymentus.ModeTest, product); err == nil {
			t.Fatalf("provider accepted product %q", product)
		}
	}
	live, err := stripeplumbing.NewServiceCheckoutClient(stripeplumbing.NewClient("sk_live_reviewed"), stripeplumbing.ServiceModeLive)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := newBusinessUsageInvoiceProvider(live, contract4paymentus.ModeLive, businessUsageTestProductID); err == nil {
		t.Fatal("LIVE provider accepted the configured TEST catalogue product")
	}
}

func TestBusinessProjectAccessUsesOnlyArmedServerMode(t *testing.T) {
	setBusinessTestHostEnvironment(t)
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	db := sneatcoretesting.NewMemoryDB()
	options, err := BusinessProjectAccessOptions(db)
	if err != nil || options.ServiceReader == nil || options.ServiceReader.Mode() != contract4paymentus.ModeTest {
		t.Fatalf("isolated TEST project authority=%v err=%v", options.ServiceReader, err)
	}
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "1")
	if rejected, err := BusinessProjectAccessOptions(db); err == nil || rejected.ServiceReader != nil {
		t.Fatalf("mixed arms exposed project authority=%v err=%v", rejected.ServiceReader, err)
	}
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	t.Setenv(BusinessTestArmEnv, "")
	if disabled, err := BusinessProjectAccessOptions(db); err != nil || disabled.ServiceReader != nil {
		t.Fatalf("disabled checkout exposed project authority=%v err=%v", disabled.ServiceReader, err)
	}
}

func TestBusinessUsageRuntimeDefaultsOffAndPinsTestAuthorities(t *testing.T) {
	setBusinessTestHostEnvironment(t)
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	t.Setenv(BusinessUsageEnabledEnv, "")
	db := sneatcoretesting.NewMemoryDB()
	if runtime, err := BusinessUsageRuntime(db); err != nil || runtime != nil {
		t.Fatalf("checkout alone activated usage: runtime=%v err=%v", runtime, err)
	}
	if router, err := businessUsageInvoiceMoneyRouter(db, subscriptions.ModeTest); err != nil || router != nil {
		t.Fatalf("checkout alone activated invoice-money routing: router=%v err=%v", router, err)
	}
	t.Setenv(BusinessUsageEnabledEnv, "1")
	runtime, err := BusinessUsageRuntime(db)
	if err != nil || runtime == nil || runtime.Access.Mode() != contract4paymentus.ModeTest || runtime.Activity == nil || runtime.Worker == nil || runtime.PayerAuthority == nil {
		t.Fatalf("strict TEST usage composition unavailable: runtime=%v err=%v", runtime, err)
	}
	router, err := businessUsageInvoiceMoneyRouter(db, subscriptions.ModeTest)
	if err != nil || router == nil || router.Mode() != subscriptions.ModeTest {
		t.Fatalf("TEST usage invoice router=%v err=%v", router, err)
	}
	if wrongMode, err := businessUsageInvoiceMoneyRouter(db, subscriptions.ModeLive); err == nil || wrongMode != nil {
		t.Fatalf("TEST runtime produced LIVE invoice router=%v err=%v", wrongMode, err)
	}
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "1")
	if runtime, err := BusinessUsageRuntime(db); err == nil || runtime != nil {
		t.Fatalf("mixed arms activated usage: runtime=%v err=%v", runtime, err)
	}
	t.Setenv(BusinessLiveCheckoutEnabledEnv, "")
	t.Setenv(BusinessTestArmEnv, "")
	if runtime, err := BusinessUsageRuntime(db); err == nil || runtime != nil {
		t.Fatalf("usage without checkout mode activated: runtime=%v err=%v", runtime, err)
	}
	t.Setenv(BusinessUsageEnabledEnv, "invalid")
	if runtime, err := BusinessUsageRuntime(db); err == nil || runtime != nil {
		t.Fatalf("invalid usage arm activated: runtime=%v err=%v", runtime, err)
	}
}

func TestBusinessUsageInvoiceMoneyRouterUsesFixedLiveMode(t *testing.T) {
	setBusinessLiveHostEnvironment(t)
	t.Setenv(BusinessUsageEnabledEnv, "1")
	t.Setenv(BusinessUsageLiveProductEnv, "prod_live_reviewed")
	router, err := businessUsageInvoiceMoneyRouter(sneatcoretesting.NewMemoryDB(), subscriptions.ModeLive)
	if err != nil || router == nil || router.Mode() != subscriptions.ModeLive {
		t.Fatalf("LIVE usage invoice router=%v err=%v", router, err)
	}
	if wrongMode, err := businessUsageInvoiceMoneyRouter(sneatcoretesting.NewMemoryDB(), subscriptions.ModeTest); err == nil || wrongMode != nil {
		t.Fatalf("LIVE runtime produced TEST invoice router=%v err=%v", wrongMode, err)
	}
}
