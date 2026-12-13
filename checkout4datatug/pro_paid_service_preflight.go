// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"errors"

	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/stripemeta"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
)

// ProPaidServiceEvidence holds one claimed Pro term for offline cutover
// reconciliation. The product records should come from a consistent snapshot
// after draining the old writers. The Stripe records should come from the
// matching mode's trusted Paymentus G7 reads, using the recorded subscription
// ID and the last paid invoice ID.
type ProPaidServiceEvidence struct {
	Scope              string
	Subscription       models4datatug.ProSubscription
	Plan               models4datatug.PlanRecord
	Application        models4datatug.PlanApplication
	StripeSubscription stripeplumbing.Subscription
	StripeInvoice      stripeplumbing.SubscriptionInvoice
}

// CheckProPaidServiceEvidence compares one stored claim with its verified
// invoice. A matching term still requires separate inventory of starts,
// tasks and provider subscriptions, and reconciliation of provider reversals.
// The check does not change checkout readiness or write any records.
func CheckProPaidServiceEvidence(e ProPaidServiceEvidence) error {
	sub, plan, app := e.Subscription, e.Plan, e.Application
	period, knownPlan := proPlanPeriod(sub.PlanID)
	if sub.V != 1 || sub.SpaceID == "" || sub.Ref == "" || sub.SubscriptionID == "" ||
		sub.Generation <= 0 || sub.Revision <= 0 || !knownPlan || sub.Period != period {
		return errors.New("checkout4datatug: invalid stored Pro subscription owner or plan")
	}
	if !boundProPeriod(sub) || sub.PaidUntil.IsZero() {
		return errors.New("checkout4datatug: stored Pro service period lacks a bound invoice")
	}
	if plan.V != 1 || plan.Plan != "pro" || plan.Period != period || plan.PaidUntil == nil || !plan.PaidUntil.Equal(*sub.PaidUntil) {
		return errors.New("checkout4datatug: plan disagrees with stored Pro service period")
	}
	if app.V != 1 || app.Mode != proMode(sub.Live) || app.Family != ProProductID || app.AccountID != sub.SpaceID ||
		app.OwnerSubscriptionID != sub.SubscriptionID || app.OwnerGeneration != sub.Generation ||
		app.SubscriptionRevision != sub.Revision || app.LastProSubscriptionID != sub.SubscriptionID ||
		app.LastProOwnerGeneration != sub.Generation || app.LastProQuoteKey != sub.Ref ||
		app.LastProPlanID != sub.PlanID || app.LastProPaidServiceProofID != sub.LastInvoiceID {
		return errors.New("checkout4datatug: plan application disagrees with stored Pro service proof")
	}
	provider, invoice := e.StripeSubscription, e.StripeInvoice
	md := provider.Metadata
	if provider.ID != sub.SubscriptionID || provider.Live != sub.Live || provider.Customer == "" ||
		e.Scope == "" || md[stripemeta.KeyProduct] != ProProductID || md[stripemeta.KeyScope] != e.Scope ||
		md[stripemeta.KeySpace] != sub.SpaceID || md[stripemeta.KeyRef] != sub.Ref {
		return errors.New("checkout4datatug: Stripe subscription disagrees with stored Pro owner")
	}
	if invoice.ID != sub.LastInvoiceID || invoice.Subscription != provider.ID || invoice.Customer != provider.Customer ||
		invoice.Deleted || invoice.Status != "paid" || !proSubscriptionBillingReason(invoice.BillingReason) ||
		invoice.PeriodStart.IsZero() || !invoice.PeriodEnd.After(invoice.PeriodStart) || !invoice.PeriodEnd.Equal(*sub.PaidUntil) {
		return errors.New("checkout4datatug: Stripe invoice does not prove stored Pro service period")
	}
	if len(sub.ReversedPayments) > 0 {
		return errors.New("checkout4datatug: stored Pro reversals require reconciliation")
	}
	return nil
}
