// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"os"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/subscriptions"
)

const (
	// AccountCheckoutArmEnv is the retired purchase arm. Nothing in this
	// package reads it: the Paymentus checkout switch (ext/paymentus)
	// decides whether and in which mode Pro is sold. The name stays only
	// while the host's isolated TEST preview profile still checks it.
	AccountCheckoutArmEnv = "DATATUG_PRO_CHECKOUT_ENABLED"
	// AccountPlansEnv is the comma-separated allowlist of Pro plans that
	// may start in LIVE.
	AccountPlansEnv = "DATATUG_PRO_CHECKOUT_PLANS"

	ProMonthlyPlanID = "datatug-pro-monthly"
	ProAnnualPlanID  = "datatug-pro-annual"
)

// ProCheckoutReadinessReason contains only a safe, stable configuration
// outcome. It never includes environment-variable or provider values.
type ProCheckoutReadinessReason string

const (
	// ProCheckoutReadinessDisabled is no longer returned: "disabled" is an
	// answer of the Paymentus checkout switch, not of the configuration. It
	// stays while the host's readiness report still names it.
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

// DataTugProCheckoutReadiness reports whether this host's configuration can
// serve DataTug Pro in LIVE, without exposing underlying config values. It
// says nothing about whether Pro is on sale and never returns
// ProCheckoutReadinessDisabled: the Paymentus checkout switch decides that
// for every start. A host's deploy check must therefore read the switch too,
// and report a gap here as a warning, not a failure, unless Pro sells in LIVE.
func DataTugProCheckoutReadiness() ProCheckoutReadinessReason {
	_, reason := liveProPlans()
	return reason
}

// liveProPlans is the allowlist of plans that may start in LIVE, with
// ProCheckoutReadinessReady. Otherwise it is no plans and the reason.
func liveProPlans() (map[string]bool, ProCheckoutReadinessReason) {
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

// ReviewedCheckoutSettings reports whether the given enabled Pro plans match
// the host's reviewed versioned plan settings and Paymentus catalogue grants.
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
		ProMonthlyPlanID: snapshot, ProAnnualPlanID: snapshot,
	}}
	for planID := range plans {
		plan := subscriptions.PlanByID(planID)
		if plan == nil {
			return ProCheckoutReadinessCataloguePolicyMismatch
		}
		line := subscriptions.ProductByID(plan.ProductID)
		if line == nil || line.Grants.ProtectedProjects <= 0 || line.Grants.ProtectedProjectUsers <= 0 {
			return ProCheckoutReadinessCataloguePolicyMismatch
		}
		protectedProjects := int64(line.Grants.ProtectedProjects)
		protectedProjectUsers := int64(line.Grants.ProtectedProjectUsers)
		grants := facade4datatug.PlanEffectGrants{
			Contributors: int64(line.Grants.Contributors), ProjectContributors: int64(line.Grants.ProjectContributors),
			ProtectedProjects: &protectedProjects, ProtectedProjectUsers: &protectedProjectUsers,
			AIQuestions: int64(line.Grants.AIQuestions), AIPaysFor: line.Grants.AIPaysFor,
		}
		if _, err := resolver.ResolveProLimits(planID, grants); err != nil {
			return ProCheckoutReadinessCataloguePolicyMismatch
		}
	}
	return ProCheckoutReadinessReady
}

// EnabledProPlans parses the comma-separated Pro plan allowlist.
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
		if plan != ProMonthlyPlanID && plan != ProAnnualPlanID {
			return nil, false
		}
		result[plan] = true
	}
	return result, true
}

func proPlanPeriod(planID string) (string, bool) {
	switch planID {
	case ProMonthlyPlanID:
		return "month", true
	case ProAnnualPlanID:
		return "year", true
	default:
		return "", false
	}
}

func defaultResolveProLimits(planID string) (models4datatug.PlanLimits, string, error) {
	if _, ok := proPlanPeriod(planID); !ok {
		return models4datatug.PlanLimits{}, "", facade4datatug.ErrPlanEffectUnproved
	}
	settings, err := host4datatug.ReadPlanSettings()
	if err != nil || facade4datatug.ValidatePlanConfig(settings.Config) != nil || settings.Version == "" {
		return models4datatug.PlanLimits{}, "", facade4datatug.ErrPlanEffectUnproved
	}
	return clonePlanLimits(settings.Config.ProLimits), settings.Version, nil
}

func clonePlanLimits(in models4datatug.PlanLimits) models4datatug.PlanLimits {
	out := in
	if in.ProjectContributors != nil {
		v := *in.ProjectContributors
		out.ProjectContributors = &v
	}
	if in.ProtectedProjects != nil {
		v := *in.ProtectedProjects
		out.ProtectedProjects = &v
	}
	if in.ProtectedProjectUsers != nil {
		v := *in.ProtectedProjectUsers
		out.ProtectedProjectUsers = &v
	}
	out.AIModelClasses = append([]string(nil), in.AIModelClasses...)
	return out
}
