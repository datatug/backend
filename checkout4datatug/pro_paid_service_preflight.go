// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"

	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/stripemeta"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
)

// ProPaidServiceEvidence holds one claimed Pro term for offline cutover
// reconciliation. Each key and record must come from the same datastore
// read, with all three records taken from a consistent snapshot after
// draining the old writers. The Stripe records must come from the matching
// mode's trusted Paymentus reads, using the recorded subscription ID
// and the last paid invoice ID. ReadProInvoiceSubscriptionEvidence
// supplies the invoice's captured subscription ownership separately.
type ProPaidServiceEvidence struct {
	Scope              string
	SubscriptionKey    *record.Key
	Subscription       models4datatug.ProSubscription
	PlanKey            *record.Key
	Plan               models4datatug.PlanRecord
	ApplicationKey     *record.Key
	Application        models4datatug.PlanApplication
	StripeSubscription stripeplumbing.Subscription
	StripeInvoice      stripeplumbing.SubscriptionInvoice
	StripeInvoiceOwner ProInvoiceSubscriptionEvidence
}

// ProInvoiceSubscriptionEvidence binds an invoice's captured ownership
// to the requested invoice ID, mode and parent subscription.
type ProInvoiceSubscriptionEvidence struct {
	invoiceID      string
	live           bool
	subscriptionID string
	ownerMetadata  map[string]string
}

// ReadProInvoiceSubscriptionEvidence collects one read-only input for offline
// reconciliation. Paymentus verifies the Stripe invoice's ID and mode and
// reads its parent subscription and captured parent metadata.
func ReadProInvoiceSubscriptionEvidence(ctx context.Context, client *stripeplumbing.Client, invoiceID string, live bool) (ProInvoiceSubscriptionEvidence, error) {
	if client == nil {
		return ProInvoiceSubscriptionEvidence{}, errors.New("checkout4datatug: Stripe client required for invoice subscription evidence")
	}
	subscriptionID, ownerMetadata, err := client.ReadInvoiceSubscription(ctx, invoiceID, live)
	if err != nil {
		return ProInvoiceSubscriptionEvidence{}, err
	}
	return ProInvoiceSubscriptionEvidence{
		invoiceID: invoiceID, live: live, subscriptionID: subscriptionID, ownerMetadata: ownerMetadata,
	}, nil
}

// CheckProPaidServiceEvidence verifies the invoice period in one stored
// claim. A match proves that term's invoice period only. Verify current
// entitlement, inventory of starts, tasks and provider subscriptions, and
// provider reversals separately. The check is offline and read-only.
func CheckProPaidServiceEvidence(e ProPaidServiceEvidence) error {
	sub, plan, app := e.Subscription, e.Plan, e.Application
	period, knownPlan := proPlanPeriod(sub.PlanID)
	if sub.V != 1 || sub.SpaceID == "" || sub.Ref == "" || sub.SubscriptionID == "" ||
		sub.Generation <= 0 || sub.Revision <= 0 || !knownPlan || sub.Period != period {
		return errors.New("checkout4datatug: invalid stored Pro subscription owner or plan")
	}
	mode := proMode(sub.Live)
	if !record.EqualKeys(e.SubscriptionKey, models4datatug.NewProSubscriptionKey(sub.SpaceID, sub.Live)) ||
		!record.EqualKeys(e.PlanKey, planKeyForMode(sub.SpaceID, sub.Live)) ||
		!record.EqualKeys(e.ApplicationKey, models4datatug.NewPlanApplicationKey(mode, ProProductID, sub.SpaceID)) {
		return errors.New("checkout4datatug: snapshot keys disagree with stored Pro space or mode")
	}
	if !boundProPeriod(sub) || sub.PaidUntil.IsZero() {
		return errors.New("checkout4datatug: stored Pro service period lacks a bound invoice")
	}
	if !matchesProStoredPlanPeriod(sub, plan) {
		return errors.New("checkout4datatug: plan disagrees with stored Pro service period")
	}
	if !matchesProStoredApplication(sub, app, mode) {
		return errors.New("checkout4datatug: plan application disagrees with stored Pro service proof")
	}
	provider, invoice := e.StripeSubscription, e.StripeInvoice
	if provider.ID != sub.SubscriptionID || provider.Live != sub.Live || provider.Customer == "" ||
		e.Scope == "" {
		return errors.New("checkout4datatug: Stripe subscription disagrees with stored Pro owner")
	}
	if provider.LatestInvoice == "" || provider.CurrentPeriodStart.IsZero() || !provider.CurrentPeriodEnd.After(provider.CurrentPeriodStart) {
		return errors.New("checkout4datatug: Stripe subscription lacks a verified current period or latest invoice")
	}
	if invoice.ID != sub.LastInvoiceID || invoice.Subscription != provider.ID || invoice.Customer != provider.Customer ||
		invoice.Deleted || invoice.Status != "paid" || !proSubscriptionBillingReason(invoice.BillingReason) ||
		invoice.PeriodStart.IsZero() || !invoice.PeriodEnd.After(invoice.PeriodStart) || !invoice.PeriodEnd.Equal(*sub.PaidUntil) {
		return errors.New("checkout4datatug: Stripe invoice does not prove stored Pro service period")
	}
	captured := e.StripeInvoiceOwner
	if captured.invoiceID != sub.LastInvoiceID || captured.live != sub.Live || captured.subscriptionID != sub.SubscriptionID {
		return errors.New("checkout4datatug: captured Stripe invoice evidence disagrees with stored invoice, mode or subscription")
	}
	completeInvoiceOwner := true
	for _, owner := range [...]struct{ key, want string }{
		{stripemeta.KeyProduct, ProProductID},
		{stripemeta.KeyScope, e.Scope},
		{stripemeta.KeySpace, sub.SpaceID},
		{stripemeta.KeyRef, sub.Ref},
	} {
		if provider.Metadata[owner.key] != owner.want {
			return errors.New("checkout4datatug: Stripe subscription disagrees with stored Pro owner")
		}
		value, present := captured.ownerMetadata[owner.key]
		g7Value, g7Present := invoice.OwnerMetadata[owner.key]
		if (present && value != owner.want) || (g7Present && g7Value != owner.want) {
			return errors.New("checkout4datatug: Stripe invoice metadata disagrees with stored Pro owner")
		}
		completeInvoiceOwner = completeInvoiceOwner && present
	}
	// Subscription metadata can change while the same invoice remains
	// latest. Without captured invoice ownership, require manual proof.
	if !completeInvoiceOwner {
		return errors.New("checkout4datatug: manual corroboration required for incomplete Stripe invoice ownership evidence")
	}
	// A later adjustment may be latest during this same term. A subsequent
	// unpaid renewal can move the subscription period past the proved term.
	latest := invoice.ID == provider.LatestInvoice
	historical := !latest && !invoice.PeriodEnd.After(provider.CurrentPeriodStart)
	if !historical && !proInvoiceMatchesCurrentPeriod(invoice, provider) {
		return errors.New("checkout4datatug: Stripe invoice period disagrees with Stripe subscription")
	}
	if len(sub.ReversedPayments) > 0 {
		return errors.New("checkout4datatug: stored Pro reversals require reconciliation")
	}
	return nil
}

// The plan independently projects the paid-through date, while the
// application supplies the exact provenance of the applied term.
func matchesProStoredPlanPeriod(sub models4datatug.ProSubscription, plan models4datatug.PlanRecord) bool {
	return plan.V == 1 && plan.Plan == "pro" && plan.Period == sub.Period && plan.PaidUntil != nil && sub.PaidUntil != nil && plan.PaidUntil.Equal(*sub.PaidUntil)
}

func matchesProStoredApplication(sub models4datatug.ProSubscription, app models4datatug.PlanApplication, mode string) bool {
	return app.V == 1 && app.Mode == mode && app.Family == ProProductID && app.AccountID == sub.SpaceID &&
		app.OwnerSubscriptionID == sub.SubscriptionID && app.OwnerGeneration == sub.Generation &&
		app.SubscriptionRevision == sub.Revision && app.LastProSubscriptionID == sub.SubscriptionID &&
		app.LastProOwnerGeneration == sub.Generation && app.LastProQuoteKey == sub.Ref &&
		app.LastProPlanID == sub.PlanID && app.LastProPaidServiceProofID == sub.LastInvoiceID
}
