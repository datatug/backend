// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"os"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/strongo/logus"
)

const (
	AccountCheckoutArmEnv = "DATATUG_PRO_CHECKOUT_ENABLED"
	AccountPlansEnv       = "DATATUG_PRO_CHECKOUT_PLANS"
)

// ProCheckoutReadinessReason contains only a safe, stable configuration
// outcome. It never includes environment-variable or provider values.
type ProCheckoutReadinessReason string

const (
	ProCheckoutReadinessDisabled                ProCheckoutReadinessReason = "disabled"
	ProCheckoutReadinessReady                   ProCheckoutReadinessReason = "ready"
	ProCheckoutReadinessPlanAllowlistMissing    ProCheckoutReadinessReason = "plan_allowlist_missing"
	ProCheckoutReadinessPlanAllowlistInvalid    ProCheckoutReadinessReason = "plan_allowlist_invalid"
	ProCheckoutReadinessPlanSettingsMissing     ProCheckoutReadinessReason = "plan_settings_missing"
	ProCheckoutReadinessPlanSettingsInvalid     ProCheckoutReadinessReason = "plan_settings_invalid"
	ProCheckoutReadinessPlanSettingsUnversioned ProCheckoutReadinessReason = "plan_settings_unversioned"
	ProCheckoutReadinessPlanConfigInvalid       ProCheckoutReadinessReason = "plan_config_invalid"
	ProCheckoutReadinessCataloguePolicyMismatch ProCheckoutReadinessReason = "catalogue_policy_mismatch"
)

// configureDataTugCheckout adds only the personal Pro ports to the existing
// shared checkout handler. The legacy entitlement store, provisioner, mode
// keys, gateway, notifier and other storefronts remain the caller's values.
func configureDataTugCheckout(db dal.DB, cfg *subscriptions.Config) {
	if db == nil || cfg == nil {
		return
	}
	ledger := subscriptions.NewDalgoOfferLedger(db)
	owner := subscriptions.NewDalgoAccountReconciliationStore(db)
	writer := newPlanWriter(db, owner)
	// The pinned Paymentus DAL ledger implements its paired quote lookup. A
	// dependency upgrade must preserve that package contract and its host test.
	quotes := ledger.(subscriptions.AccountQuoteLookup)
	config := &subscriptions.AccountReconciliationConfig{
		Store: owner, LegacyStore: cfg.Store, Quotes: quotes, Ledger: ledger,
		PlanSink: accountPlanSink{writer: writer}, OperatorNote: accountOperatorNote,
	}
	cfg.AccountReconciliation = config
	cfg.OfferLedger = ledger
	cfg.CheckoutAuth = host4datatug.BusinessCheckoutCaller{}
	if TestPreviewEnabled() {
		cfg.CheckoutAuth = TestBuyerAuthenticator{Delegate: cfg.CheckoutAuth, UID: os.Getenv(TestBuyerEnv)}
		scope := TestPreviewSignedEventScope(os.Getenv(TestBuyerEnv))
		cfg.SignedEventScope = &scope
	}
	cfg.CheckoutAccountsForMode = checkoutAccountResolver{db: db, activity: owner}
	cfg.AccountReadiness = accountReadiness{readiness: facade4datatug.PurchaseReadiness{
		DB: db, Owner: accountOwnerPort{source: owner}, Personal: host4datatug.PersonalOwner(),
		Config: host4datatug.PlanConfiguration(), Clock: hostClock{},
	}}
	if plans, reason := evaluateDataTugProCheckoutReadiness(); cfg.CheckoutAccountsForMode != nil && reason == ProCheckoutReadinessReady {
		cfg.EnabledAccountPlans = plans
		cfg.AccountCheckoutEnabled = true
	}
}

// DataTugProCheckoutReadiness reports the same startup configuration decision
// used to arm account checkout, without exposing the underlying values.
func DataTugProCheckoutReadiness() ProCheckoutReadinessReason {
	_, reason := evaluateDataTugProCheckoutReadiness()
	return reason
}

func evaluateDataTugProCheckoutReadiness() (map[string]bool, ProCheckoutReadinessReason) {
	if os.Getenv(AccountCheckoutArmEnv) != "1" {
		return nil, ProCheckoutReadinessDisabled
	}
	value := os.Getenv(AccountPlansEnv)
	if value == "" {
		return nil, ProCheckoutReadinessPlanAllowlistMissing
	}
	plans, ok := parseEnabledProPlans(value)
	if !ok {
		return nil, ProCheckoutReadinessPlanAllowlistInvalid
	}
	if reason := reviewedCheckoutSettingsReason(plans); reason != ProCheckoutReadinessReady {
		return nil, reason
	}
	return plans, ProCheckoutReadinessReady
}

func ReviewedCheckoutSettings(plans map[string]bool) bool {
	return reviewedCheckoutSettingsReason(plans) == ProCheckoutReadinessReady
}

func reviewedCheckoutSettingsReason(plans map[string]bool) ProCheckoutReadinessReason {
	if len(plans) == 0 {
		return ProCheckoutReadinessPlanAllowlistInvalid
	}
	if os.Getenv(host4datatug.PlanSettingsEnv) == "" {
		return ProCheckoutReadinessPlanSettingsMissing
	}
	settings, err := host4datatug.ReadPlanSettings()
	if err != nil {
		if strings.Contains(err.Error(), "unversioned") {
			return ProCheckoutReadinessPlanSettingsUnversioned
		}
		return ProCheckoutReadinessPlanSettingsInvalid
	}
	if facade4datatug.ValidatePlanConfig(settings.Config) != nil {
		return ProCheckoutReadinessPlanConfigInvalid
	}
	snapshot := facade4datatug.ProLimitsSnapshot{Version: settings.Version, ProjectGuestsKnown: settings.ProjectGuestsKnown, Limits: settings.Config.ProLimits}
	resolver := facade4datatug.ConfiguredProLimits{ByPlanID: map[string]facade4datatug.ProLimitsSnapshot{
		"datatug-pro-monthly": snapshot, "datatug-pro-annual": snapshot,
	}}
	for planID := range plans {
		plan := subscriptions.PlanByID(planID)
		if plan == nil {
			return ProCheckoutReadinessCataloguePolicyMismatch
		}
		line := subscriptions.ProductByID(plan.ProductID)
		// A current sale must carry both catalogue grants. The backend's nil/nil
		// fallback exists for already accepted pre-upgrade effects only.
		if line == nil || line.Grants.ProtectedProjects <= 0 || line.Grants.ProtectedProjectUsers <= 0 {
			return ProCheckoutReadinessCataloguePolicyMismatch
		}
		protectedProjects, protectedProjectUsers := planProtectedGrantPair(line.Grants.ProtectedProjects, line.Grants.ProtectedProjectUsers)
		grants := facade4datatug.PlanEffectGrants{
			Contributors: int64(line.Grants.Contributors), ProjectContributors: int64(line.Grants.ProjectContributors),
			ProtectedProjects: protectedProjects, ProtectedProjectUsers: protectedProjectUsers,
			AIQuestions: int64(line.Grants.AIQuestions), AIPaysFor: line.Grants.AIPaysFor,
		}
		if _, err := resolver.ResolveProLimits(planID, grants); err != nil {
			return ProCheckoutReadinessCataloguePolicyMismatch
		}
	}
	return ProCheckoutReadinessReady
}

func EnabledProPlans(value string) map[string]bool {
	plans, ok := parseEnabledProPlans(value)
	if !ok {
		return map[string]bool{}
	}
	return plans
}

func parseEnabledProPlans(value string) (map[string]bool, bool) {
	result := map[string]bool{}
	if value == "" {
		return result, false
	}
	for _, part := range strings.Split(value, ",") {
		plan := strings.TrimSpace(part)
		if plan != "datatug-pro-monthly" && plan != "datatug-pro-annual" {
			return nil, false
		}
		result[plan] = true
	}
	return result, len(result) > 0
}

func accountOperatorNote(ctx context.Context, kind, referenceID string) error {
	// The durable Paymentus journal remains the actionable work item. This
	// private operator signal carries only opaque references, never cash or PII.
	logus.Errorf(ctx, "DataTug checkout financial reference requires reconciliation: kind=%s reference=%s", kind, referenceID)
	return nil
}
