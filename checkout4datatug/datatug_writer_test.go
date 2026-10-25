// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestAccountEffectRoundTripPreservesAcceptedSemanticFact(t *testing.T) {
	utc := time.Date(2026, 10, 6, 12, 30, 0, 0, time.UTC)
	full := subscriptions.AccountPlanEffect{
		Fence:   subscriptions.AccountOwnerFence{Mode: subscriptions.ModeTest, Family: "datatug", AccountID: "p1", OwnerSubscriptionID: "s1", OwnerGeneration: 2, SubscriptionRevision: 3},
		BuyerID: "u1", AccountKind: subscriptions.AccountKindPersonal, PlaceID: "place-personal-u1-pro", PlanID: "datatug-pro-monthly", Tier: "pro", Period: "month", Status: "active",
		LastPaidEnd: utc.AddDate(0, 1, 0), ScheduledEnd: utc.AddDate(0, 2, 0), EffectiveEnd: utc.AddDate(0, 3, 0),
		PaidService: true, AppliedPercent: 30, LaunchGrant: true,
		Grants: subscriptions.Grants{Contributors: 2, ProjectContributors: 5, ProtectedProjects: 5, ProtectedProjectUsers: 5, AIQuestions: 500, AIPaysFor: subscriptions.AIPaysForOwner},
		Payments: []subscriptions.ConfirmedPayment{{
			Mode: "test", Provider: "stripe", InvoiceID: "i1", PaymentID: "pi1", SubscriptionID: "s1", AccountID: "p1", Currency: "EUR",
			ReceivedCents: 1000, CashConfirmed: true, RefundsKnown: true, DisputeResolved: true,
			Lines:   []subscriptions.ConfirmedServiceLine{{ID: "l1", ProductFamily: "datatug", StartUTC: utc, EndUTC: utc.AddDate(0, 1, 0), CashCents: 1000, RetainedTaxCents: 200, RetainedTaxKnown: true}},
			Refunds: []subscriptions.ConfirmedRefund{{ID: "r1", GrossCents: 100, LineGrossCents: map[string]int64{"l1": 100}, AttributionKnown: true}},
		}},
		CashBasisKnown: true, MoneyIngestEpoch: 4, ObservedAt: utc, CheckoutStartedAt: utc.Add(-time.Hour), QuoteKey: "q1", PaidServiceProofID: "i1",
		BasisOnly: true, SourceSubscriptionID: "s0", SourceRevision: 2, SourcePaidService: false, SourceQuoteKey: "q0", SourcePaidServiceProofID: "i0",
		LastServiceRefund:  &subscriptions.ServiceRefundProof{Known: true, HasPaidServiceInvoice: true, InvoiceID: "i1", ServiceStartUTC: utc, ServiceEndUTC: utc.AddDate(0, 1, 0), RefundedInFull: false},
		TerminalFullRefund: true,
	}
	for _, original := range []subscriptions.AccountPlanEffect{full, {Payments: []subscriptions.ConfirmedPayment{{Lines: []subscriptions.ConfirmedServiceLine{}, Refunds: []subscriptions.ConfirmedRefund{}}}}} {
		got, err := accountEffect(planEffect(original))
		if err != nil || !reflect.DeepEqual(got, original) {
			t.Errorf("accepted effect changed on roundtrip:\n got %#v\nwant %#v", got, original)
		}
		originalJSON, originalErr := json.Marshal(original)
		convertedJSON, convertedErr := json.Marshal(got)
		if originalErr != nil || convertedErr != nil || string(originalJSON) != string(convertedJSON) {
			t.Errorf("accepted effect JSON changed on roundtrip: %s -> %s (%v, %v)", originalJSON, convertedJSON, originalErr, convertedErr)
		}
	}
}

func TestProtectedGrantTranslationPreservesMalformedAndLegacyPairs(t *testing.T) {
	for _, pair := range [][2]int64{{0, 0}, {5, 5}, {5, 0}, {0, 5}, {-1, 5}} {
		original := subscriptions.AccountPlanEffect{Grants: subscriptions.Grants{ProtectedProjects: pair[0], ProtectedProjectUsers: pair[1]}}
		neutral := planEffect(original)
		if pair == [2]int64{} {
			if neutral.Grants.ProtectedProjects != nil || neutral.Grants.ProtectedProjectUsers != nil {
				t.Fatalf("legacy pair became explicit: %+v", neutral.Grants)
			}
		} else if neutral.Grants.ProtectedProjects == nil || neutral.Grants.ProtectedProjectUsers == nil ||
			*neutral.Grants.ProtectedProjects != pair[0] || *neutral.Grants.ProtectedProjectUsers != pair[1] {
			t.Fatalf("protected pair collapsed: %+v", neutral.Grants)
		}
		got, err := accountEffect(neutral)
		if err != nil || got.Grants.ProtectedProjects != pair[0] || got.Grants.ProtectedProjectUsers != pair[1] {
			t.Fatalf("protected pair roundtrip %+v: %+v %v", pair, got.Grants, err)
		}
	}
	five := int64(5)
	for _, grants := range []facade4datatug.PlanEffectGrants{{ProtectedProjects: &five}, {ProtectedProjectUsers: &five}} {
		partial := facade4datatug.AccountPlanEffect{Grants: grants}
		if _, err := accountEffect(partial); err == nil {
			t.Fatalf("partial backend pair collapsed to legacy: %+v", grants)
		}
		if err := (accountOwnerPort{}).VerifyCurrentEffect(context.Background(), nil, partial); err == nil {
			t.Fatal("partial pair reached accepted-effect verification")
		}
		if err := (accountOwnerPort{}).ReconcileMoney(context.Background(), nil, partial); err == nil {
			t.Fatal("partial pair reached money-fence reconciliation")
		}
	}
	forward := planEffect(subscriptions.AccountPlanEffect{Grants: subscriptions.Grants{ProtectedProjects: 5, ProtectedProjectUsers: 5}})
	*forward.Grants.ProtectedProjects = 6
	if *forward.Grants.ProtectedProjectUsers != 5 {
		t.Fatal("protected pair shares one pointer")
	}
}

func TestEnabledProPlansAreExplicitAndBounded(t *testing.T) {
	for _, value := range []string{"", "datatug-team-monthly", "datatug-pro-monthly,datatug-team-monthly", "datatug-pro-monthly,"} {
		if got := EnabledProPlans(value); len(got) != 0 {
			t.Errorf("%q enabled plans: %v", value, got)
		}
	}
	got := EnabledProPlans("datatug-pro-monthly, datatug-pro-annual")
	if len(got) != 2 || !got["datatug-pro-monthly"] || !got["datatug-pro-annual"] {
		t.Fatalf("Pro allowlist: %v", got)
	}
}

func TestDataTugProCheckoutReadinessUsesSafeReasonCodes(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		t.Setenv(AccountCheckoutArmEnv, "0")
		t.Setenv(AccountPlansEnv, "datatug-pro-monthly")
		t.Setenv(host4datatug.PlanSettingsEnv, "sensitive-settings")
		if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessDisabled {
			t.Fatalf("readiness=%q, want disabled", got)
		}
	})
	t.Run("missing allowlist", func(t *testing.T) {
		t.Setenv(AccountCheckoutArmEnv, "1")
		t.Setenv(AccountPlansEnv, "")
		if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessPlanAllowlistMissing {
			t.Fatalf("readiness=%q, want missing allowlist", got)
		}
	})
	t.Run("invalid allowlist", func(t *testing.T) {
		t.Setenv(AccountCheckoutArmEnv, "1")
		t.Setenv(AccountPlansEnv, "datatug-pro-monthly,datatug-team-monthly")
		if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessPlanAllowlistInvalid {
			t.Fatalf("readiness=%q, want invalid allowlist", got)
		}
	})
	t.Run("missing settings", func(t *testing.T) {
		t.Setenv(AccountCheckoutArmEnv, "1")
		t.Setenv(AccountPlansEnv, "datatug-pro-monthly")
		t.Setenv(host4datatug.PlanSettingsEnv, "")
		if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessPlanSettingsMissing {
			t.Fatalf("readiness=%q, want missing settings", got)
		}
	})
	t.Run("malformed settings", func(t *testing.T) {
		t.Setenv(AccountCheckoutArmEnv, "1")
		t.Setenv(AccountPlansEnv, "datatug-pro-monthly")
		t.Setenv(host4datatug.PlanSettingsEnv, `{"private":"do-not-report"`)
		if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessPlanSettingsInvalid {
			t.Fatalf("readiness=%q, want invalid settings", got)
		}
	})
	t.Run("unversioned settings", func(t *testing.T) {
		t.Setenv(AccountCheckoutArmEnv, "1")
		t.Setenv(AccountPlansEnv, "datatug-pro-monthly")
		testProHostSettings(t)
		var settings host4datatug.PlanSettings
		if err := json.Unmarshal([]byte(os.Getenv(host4datatug.PlanSettingsEnv)), &settings); err != nil {
			t.Fatal(err)
		}
		settings.Version = ""
		raw, err := json.Marshal(settings)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(host4datatug.PlanSettingsEnv, string(raw))
		if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessPlanSettingsUnversioned {
			t.Fatalf("readiness=%q, want unversioned settings", got)
		}
	})
	t.Run("invalid plan config", func(t *testing.T) {
		t.Setenv(AccountCheckoutArmEnv, "1")
		t.Setenv(AccountPlansEnv, "datatug-pro-monthly")
		testProHostSettings(t)
		var settings host4datatug.PlanSettings
		if err := json.Unmarshal([]byte(os.Getenv(host4datatug.PlanSettingsEnv)), &settings); err != nil {
			t.Fatal(err)
		}
		settings.Config.DailyLimit = 0
		raw, err := json.Marshal(settings)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(host4datatug.PlanSettingsEnv, string(raw))
		if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessPlanConfigInvalid {
			t.Fatalf("readiness=%q, want invalid plan config", got)
		}
	})
	t.Run("catalogue mismatch", func(t *testing.T) {
		t.Setenv(AccountCheckoutArmEnv, "1")
		t.Setenv(AccountPlansEnv, "datatug-pro-monthly")
		testProHostSettings(t)
		plan := subscriptions.PlanByID("datatug-pro-monthly")
		if plan == nil {
			t.Fatal("released DataTug Pro catalogue absent")
		}
		productID := plan.ProductID
		plan.ProductID = "missing-product"
		t.Cleanup(func() { plan.ProductID = productID })
		if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessCataloguePolicyMismatch {
			t.Fatalf("readiness=%q, want catalogue mismatch", got)
		}
	})
	t.Run("ready", func(t *testing.T) {
		t.Setenv(AccountCheckoutArmEnv, "1")
		t.Setenv(AccountPlansEnv, "datatug-pro-monthly,datatug-pro-annual")
		testProHostSettings(t)
		if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessReady {
			t.Fatalf("readiness=%q, want ready", got)
		}
	})
}

func TestReviewedCheckoutSettingsRefuseUnmappedCatalogue(t *testing.T) {
	testProHostSettings(t)
	if ReviewedCheckoutSettings(map[string]bool{"missing-plan": true}) {
		t.Fatal("unmapped paid plan admitted")
	}
	plan := subscriptions.PlanByID("datatug-pro-monthly")
	if plan == nil {
		t.Fatal("released DataTug Pro catalogue absent")
	}
	productID := plan.ProductID
	plan.ProductID = "missing-product"
	t.Cleanup(func() { plan.ProductID = productID })
	if ReviewedCheckoutSettings(map[string]bool{plan.ID: true}) {
		t.Fatal("paid plan with unknown product admitted")
	}
	plan.ProductID = productID
	product := subscriptions.ProductByID(productID)
	if product == nil {
		t.Fatal("current Pro product is missing")
	}
	grants := product.Grants
	t.Cleanup(func() { product.Grants = grants })
	for _, pair := range [][2]int64{{0, 0}, {5, 0}, {0, 5}, {-1, 5}, {5, -1}, {4, 5}} {
		product.Grants.ProtectedProjects, product.Grants.ProtectedProjectUsers = pair[0], pair[1]
		if ReviewedCheckoutSettings(map[string]bool{plan.ID: true}) {
			t.Fatalf("invalid current catalogue protected pair %+v admitted", pair)
		}
	}
}

func TestNewProWriterRefusesMalformedCurrentSettings(t *testing.T) {
	testProHostSettings(t)
	var settings host4datatug.PlanSettings
	if err := json.Unmarshal([]byte(os.Getenv(host4datatug.PlanSettingsEnv)), &settings); err != nil {
		t.Fatal(err)
	}
	settings.Config.DailyLimit = 0
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(host4datatug.PlanSettingsEnv, string(raw))
	if _, err := (reviewedProLimits{}).ResolveProLimits("datatug-pro-monthly", facadePlanGrants()); err == nil {
		t.Fatal("malformed but versioned settings allowed a new Pro effect")
	}
}

func TestReviewedProLimitsAllowsAcceptedLegacyGrantPair(t *testing.T) {
	testProHostSettings(t)
	legacy := facadePlanGrants()
	legacy.ProtectedProjects, legacy.ProtectedProjectUsers = nil, nil
	snapshot, err := (reviewedProLimits{}).ResolveProLimits("datatug-pro-monthly", legacy)
	if err != nil || snapshot.Limits.ProtectedProjects == nil || snapshot.Limits.ProtectedProjectUsers == nil ||
		*snapshot.Limits.ProtectedProjects != 5 || *snapshot.Limits.ProtectedProjectUsers != 5 {
		t.Fatalf("accepted pre-upgrade grant cannot first-apply: %+v %v", snapshot, err)
	}
}

func TestPaidAllocatorAttributesConfirmedRefundsWithoutGuessing(t *testing.T) {
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	payment := facade4datatug.PlanPayment{
		Mode: "test", Provider: "stripe", InvoiceID: "in_1", PaymentID: "pi_1",
		SubscriptionID: "sub_1", AccountID: "personal_1", Currency: "EUR",
		ReceivedCents: 1000, CashConfirmed: true, RefundsKnown: true, DisputeResolved: true,
		Lines:   []facade4datatug.PlanPaymentLine{{ID: "line_1", ProductFamily: "datatug", StartUTC: start, EndUTC: start.AddDate(0, 1, 0), CashCents: 1000, RetainedTaxKnown: true}},
		Refunds: []facade4datatug.PlanRefund{{ID: "re_1", GrossCents: 200, LineGrossCents: map[string]int64{"line_1": 200}, AttributionKnown: true}},
	}
	got, err := (paidAllocator{}).AllocatePaidMonths(payment, "datatug")
	if err != nil || got["2026-10"] != 8_000_000 {
		t.Fatalf("retained cash allocation: %v %v", got, err)
	}
	if _, err := (paidAllocator{}).AllocatePaidMonths(payment, "wrong-family"); err != nil {
		t.Fatalf("other-family allocation should be known zero: %v", err)
	}
}

func TestHistoricalReconciliationPortsRemainBoundWhenSellingSettingsDisappear(t *testing.T) {
	t.Setenv(host4datatug.PlanSettingsEnv, "")
	t.Setenv(AccountCheckoutArmEnv, "1")
	t.Setenv(AccountPlansEnv, "datatug-pro-monthly")
	db := sneatcoretesting.NewMemoryDB()
	cfg := configuredCheckout(db)
	if cfg.AccountReconciliation == nil || cfg.AccountReconciliation.Store == nil || cfg.AccountReconciliation.PlanSink == nil || cfg.AccountReconciliation.LegacyStore != cfg.Store {
		t.Fatal("pending historical payment effects lost their same-store retry ports")
	}
	if _, err := (reviewedProLimits{}).ResolveProLimits("datatug-pro-monthly", facadePlanGrants()); err == nil {
		t.Fatal("new Pro effect accepted without reviewed settings")
	}
}

func TestCheckoutConfigNilInputsAndOpaqueOperatorWork(t *testing.T) {
	configureDataTugCheckout(nil, nil)
	cfg := subscriptions.Config{}
	configureDataTugCheckout(nil, &cfg)
	if cfg.AccountReconciliation != nil || cfg.AccountCheckoutEnabled {
		t.Fatal("nil DB unexpectedly armed checkout")
	}
	if err := accountOperatorNote(context.Background(), "unmapped_financial_quarantine", "opaque_fake_ref"); err != nil {
		t.Fatal(err)
	}
}

func facadePlanGrants() facade4datatug.PlanEffectGrants {
	five := int64(5)
	return facade4datatug.PlanEffectGrants{Contributors: 1, ProjectContributors: 5, ProtectedProjects: &five, ProtectedProjectUsers: &five, AIQuestions: 500, AIPaysFor: "owner"}
}
