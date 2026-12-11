// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/exactlyonce"
	"github.com/sneat-co/paymentus/backend/moneymodule"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
)

func (r *proRig) sendProInvoice(t *testing.T, inv stripeplumbing.SubscriptionInvoice) {
	t.Helper()
	r.fake.invoices[inv.ID] = inv
	if _, err := r.dispatchObj(t, "", "invoice.paid", map[string]any{
		"id":     inv.ID,
		"parent": map[string]any{"subscription_details": map[string]any{"subscription": inv.Subscription, "metadata": inv.OwnerMetadata}},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProDelayedRenewalCannotUndoCurrentRefund(t *testing.T) {
	r := newProRig(t, true)
	subID, firstID, _ := startAndActivatePro(t, r, "first", ProMonthlyPlanID, 1900)
	renew := func(prev stripeplumbing.SubscriptionInvoice, id string) stripeplumbing.SubscriptionInvoice {
		prev.ID, prev.BillingReason = id, "subscription_cycle"
		prev.PeriodStart = prev.PeriodEnd
		prev.PeriodEnd = prev.PeriodStart.Add(30 * 24 * time.Hour)
		return prev
	}
	delayed := renew(r.fake.invoices[firstID], "in_feb")
	current := renew(delayed, "in_mar")
	r.clock.advance(60*24*time.Hour + time.Minute)
	sub := r.fake.subs[subID]
	sub.LatestInvoice = current.ID
	sub.CurrentPeriodStart, sub.CurrentPeriodEnd = current.PeriodStart, current.PeriodEnd
	r.fake.setSub(sub)
	r.sendProInvoice(t, current)
	const pi = "pi_mar"
	r.fake.payments[pi] = moneymodule.Payment{ID: pi, Captured: 1900, Currency: "EUR", Live: true, LatestCharge: "ch_mar"}
	r.fake.piInvoices[pi] = []string{current.ID}
	r.fake.setRefund(pi, moneymodule.Refund{ID: "re_full", Status: moneymodule.RefundSucceeded, Amount: 1900})
	if _, err := r.dispatchObj(t, "", "refund.created", map[string]any{"id": "re_full", "object": "refund", "payment_intent": pi, "status": "succeeded"}); err != nil {
		t.Fatal(err)
	}
	assertRefunded := func() {
		t.Helper()
		plan, _ := r.readPlan(t, proTestSpace)
		state, _ := r.readSub(t, proTestSpace)
		app, _ := r.readPlanApp(t, proTestSpace)
		if plan.Plan != "free" || plan.EndedReason != "refunded" || state.LastInvoiceID != current.ID ||
			state.LatestInvoiceID != current.ID || state.PaidUntil == nil || !state.PaidUntil.Equal(current.PeriodEnd) || app.LastProPaidServiceProofID != "" {
			t.Fatalf("refund overwritten: plan=%q, paid=%q through %v, latest=%q, proof=%q", plan.Plan, state.LastInvoiceID, state.PaidUntil, state.LatestInvoiceID, app.LastProPaidServiceProofID)
		}
	}
	assertRefunded()
	// Distinct deliveries and a replay of the refunded invoice cannot replace its proof.
	for _, inv := range []stripeplumbing.SubscriptionInvoice{delayed, current, delayed} {
		r.clock.advance(time.Minute)
		r.sendProInvoice(t, inv)
		assertRefunded()
	}
	// A later update may change the provider's latest invoice and period.
	// Neither identifies paid service until the new invoice itself is paid.
	next := renew(current, "in_apr")
	sub.LatestInvoice = next.ID
	sub.CurrentPeriodStart, sub.CurrentPeriodEnd = next.PeriodStart, next.PeriodEnd
	r.fake.setSub(sub)
	if _, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{"id": subID, "metadata": sub.Metadata}); err != nil {
		t.Fatal(err)
	}
	state, _ := r.readSub(t, proTestSpace)
	if state.LatestInvoiceID != next.ID || state.LastInvoiceID != current.ID || !state.PaidUntil.Equal(current.PeriodEnd) {
		t.Fatalf("subscription update advanced paid service: %+v", state)
	}
	r.sendProInvoice(t, next)
	plan, _ := r.readPlan(t, proTestSpace)
	if plan.Plan != "pro" || !plan.PaidUntil.Equal(next.PeriodEnd) {
		t.Fatalf("new paid period: %+v", plan)
	}
}

func TestProStatusAloneDoesNotProvePayment(t *testing.T) {
	r := newProRig(t, true)
	id := openProSetup(t, r, "first")
	if err := r.completeProSetup(t, id, "first"); err != nil {
		t.Fatal(err)
	}
	r.runTasks(t)
	for _, sub := range r.fake.subs {
		sub.Status = "active"
		sub.LatestInvoice = "in_unverified"
		sub.CurrentPeriodEnd = r.clock.now().Add(30 * 24 * time.Hour)
		r.fake.setSub(sub)
		if _, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{"id": sub.ID, "metadata": sub.Metadata}); err != nil {
			t.Fatal(err)
		}
	}
	state, exists := r.readSub(t, proTestSpace)
	plan, _ := r.readPlan(t, proTestSpace)
	app, _ := r.readPlanApp(t, proTestSpace)
	if !exists || state.LatestInvoiceID != "in_unverified" || state.PaidUntil != nil || plan.Plan == "pro" || app.LastProPaidServiceProofID != "" {
		t.Fatalf("unpaid status granted access: paidUntil=%v plan=%s proof=%q", state.PaidUntil, plan.Plan, app.LastProPaidServiceProofID)
	}
}

// A newer subscription snapshot does not contain its invoice's paid proof.
// If it wins the race, the older read needs a fresh delivery, not a stale
// acknowledgement that permanently drops the first paid period.
func TestProPaidProofRacingSubscriptionUpdate(t *testing.T) {
	r := newProRig(t, true)
	id := openProSetup(t, r, "first")
	if err := r.completeProSetup(t, id, "first"); err != nil {
		t.Fatal(err)
	}
	r.runTasks(t)
	var sub stripeplumbing.Subscription
	for _, s := range r.fake.subs {
		sub = s
	}
	sub.LatestInvoice = "in_race"
	sub.Status = "active"
	sub.CurrentPeriodStart = r.clock.now()
	sub.CurrentPeriodEnd = sub.CurrentPeriodStart.Add(30 * 24 * time.Hour)
	r.fake.setSub(sub)
	r.fake.invoices[sub.LatestInvoice] = stripeplumbing.SubscriptionInvoice{
		ID: sub.LatestInvoice, Subscription: sub.ID, Status: "paid", BillingReason: "subscription_create",
		PeriodStart: sub.CurrentPeriodStart, PeriodEnd: sub.CurrentPeriodEnd, OwnerMetadata: sub.Metadata,
	}
	// The first payment fetch pauses after reading both provider objects.
	fetched, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	r.fake.onGetSub = func(string, stripeplumbing.Subscription) {
		if first.CompareAndSwap(false, true) {
			close(fetched)
			<-release
		}
	}
	paid := func() error {
		_, err := r.dispatchObj(t, "evt_race_paid", "invoice.paid", map[string]any{
			"id": sub.LatestInvoice, "parent": map[string]any{"subscription_details": map[string]any{"subscription": sub.ID, "metadata": sub.Metadata}},
		})
		return err
	}
	done := make(chan error, 1)
	go func() { done <- paid() }()
	<-fetched
	_, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{"id": sub.ID, "metadata": sub.Metadata})
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, exactlyonce.ErrRefetch) {
		t.Fatalf("racing paid event: %v, want fresh delivery", err)
	}
	if err := paid(); err != nil {
		t.Fatal(err)
	}
	if app, ok := r.readPlanApp(t, proTestSpace); !ok || app.LastProPaidServiceProofID != sub.LatestInvoice {
		t.Fatalf("paid proof missing after fresh delivery: %+v", app)
	}
}

func TestProDelayedPaymentProblemsDoNotOverrideFreshInvoice(t *testing.T) {
	for _, event := range []string{"invoice.payment_failed", "invoice.payment_action_required"} {
		for _, scenario := range []string{"now-paid", "previous-period"} {
			t.Run(event+"/"+scenario, func(t *testing.T) {
				r := newProRig(t, true)
				subID, invoiceID, _ := startAndActivatePro(t, r, "first", ProMonthlyPlanID, 1900)
				if scenario == "previous-period" {
					old := r.fake.invoices[invoiceID]
					old.ID, old.Status = "in_previous", "open"
					old.PeriodEnd = old.PeriodStart
					old.PeriodStart = old.PeriodEnd.Add(-30 * 24 * time.Hour)
					r.fake.invoices[old.ID] = old
					invoiceID = old.ID
				}
				if _, err := r.dispatchObj(t, "", event, map[string]any{
					"id": invoiceID, "parent": map[string]any{"subscription_details": map[string]any{"subscription": subID, "metadata": proOwnerMeta(proTestSpace, "first")}},
				}); err != nil {
					t.Fatal(err)
				}
				if sub, _ := r.readSub(t, proTestSpace); sub.LastPaymentFailed || sub.ActionRequiredInvoiceID != "" {
					t.Fatalf("obsolete payment instruction: %+v", sub)
				}
			})
		}
	}
}

func TestProLegacySubscriptionPeriodNeedsFirstPaidProof(t *testing.T) {
	for _, scenario := range []string{"current", "refunded", "older-period"} {
		t.Run(scenario, func(t *testing.T) {
			r := newProRig(t, true)
			_, invoiceID, pi := startAndActivatePro(t, r, "first", ProMonthlyPlanID, 1900)
			// Pre-fix subscription.updated stored a period even without invoice.paid.
			state, _ := r.readSub(t, proTestSpace)
			state.LastInvoiceID = ""
			if scenario == "refunded" {
				state.ReversedPayments = map[string]string{pi: invoiceID}
			}
			if err := r.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProSubscriptionKey(proTestSpace, true), &state))
			}); err != nil {
				t.Fatal(err)
			}
			inv := r.fake.invoices[invoiceID]
			if scenario == "older-period" {
				inv.PeriodEnd = inv.PeriodStart
				inv.PeriodStart = inv.PeriodEnd.Add(-30 * 24 * time.Hour)
			}
			r.sendProInvoice(t, inv)
			state, _ = r.readSub(t, proTestSpace)
			plan, _ := r.readPlan(t, proTestSpace)
			app, _ := r.readPlanApp(t, proTestSpace)
			if scenario == "older-period" {
				if state.LastInvoiceID != "" || app.LastProPaidServiceProofID != "" {
					t.Fatalf("older invoice accepted: %+v", state)
				}
				return
			}
			if state.LastInvoiceID != invoiceID {
				t.Fatalf("first paid proof lost: %+v", state)
			}
			if scenario == "refunded" {
				if plan.Plan != "free" || plan.EndedReason != "refunded" || app.LastProPaidServiceProofID != "" {
					t.Fatalf("refunded proof restored access: %+v", plan)
				}
			} else if plan.Plan != "pro" || app.LastProPaidServiceProofID != invoiceID {
				t.Fatalf("verified service not restored: %+v", app)
			}
		})
	}
}
