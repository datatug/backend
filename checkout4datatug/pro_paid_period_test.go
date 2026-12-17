// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/exactlyonce"
	"github.com/sneat-co/paymentus/backend/moneymodule"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/stripesubs"
)

func (r *proRig) sendProInvoice(t *testing.T, inv stripeplumbing.SubscriptionInvoice) {
	t.Helper()
	if err := r.deliverPaid(t, "", inv); err != nil {
		t.Fatal(err)
	}
}

func (r *proRig) deliverPaid(t *testing.T, event string, inv stripeplumbing.SubscriptionInvoice) error {
	t.Helper()
	r.fake.invoices[inv.ID] = inv
	_, err := r.dispatchObj(t, event, "invoice.paid", map[string]any{
		"id":     inv.ID,
		"parent": map[string]any{"subscription_details": map[string]any{"subscription": inv.Subscription, "metadata": inv.OwnerMetadata}},
	})
	return err
}

func TestProDelayedRenewalCannotUndoCurrentRefund(t *testing.T) {
	r := newProRig(t, true)
	subID, firstID, _ := startAndActivatePro(t, r, "first", ProMonthlyPlanID, 1900)
	delayed := proRenewal(r.fake.invoices[firstID], "in_feb")
	current := proRenewal(delayed, "in_mar")
	r.clock.advance(60*24*time.Hour + time.Minute)
	r.currentCycle(current)
	r.sendProInvoice(t, current)
	r.refundRenewal(t, current.ID)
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
	next := proRenewal(current, "in_apr")
	r.currentCycle(next)
	if _, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{"id": subID, "metadata": next.OwnerMetadata}); err != nil {
		t.Fatal(err)
	}
	assertRefunded()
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
				inv.ID = "in_historical"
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

func proRenewal(prev stripeplumbing.SubscriptionInvoice, id string) stripeplumbing.SubscriptionInvoice {
	prev.ID, prev.BillingReason = id, "subscription_cycle"
	prev.PeriodStart = prev.PeriodEnd
	prev.PeriodEnd = prev.PeriodStart.Add(30 * 24 * time.Hour)
	return prev
}

func (r *proRig) refundRenewal(t *testing.T, invoice string) {
	t.Helper()
	const pi, refund = "pi_renewal", "re_renewal"
	r.fake.payments[pi] = moneymodule.Payment{ID: pi, Captured: 1900, Currency: "EUR", Live: r.live, LatestCharge: "ch_renewal"}
	r.fake.piInvoices[pi] = []string{invoice}
	r.fake.setRefund(pi, moneymodule.Refund{ID: refund, Status: moneymodule.RefundSucceeded, Amount: 1900})
	if res, err := r.dispatchObj(t, "", "refund.created", map[string]any{
		"id": refund, "object": "refund", "payment_intent": pi, "status": "succeeded",
	}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
		t.Fatalf("renewal refund: %+v %v", res, err)
	}
}

func (r *proRig) currentCycle(inv stripeplumbing.SubscriptionInvoice) {
	sub := r.fake.subs[inv.Subscription]
	sub.LatestInvoice = inv.ID
	sub.CurrentPeriodStart, sub.CurrentPeriodEnd = inv.PeriodStart, inv.PeriodEnd
	r.fake.setSub(sub)
}

func TestProPaidInvoiceNeedsConfirmedPeriod(t *testing.T) {
	r := newProRig(t, true)
	_, first, _ := startAndActivatePro(t, r, "first", ProMonthlyPlanID, 1900)
	b := proRenewal(r.fake.invoices[first], "in_b")
	r.currentCycle(b)
	for name, change := range map[string]func(*stripeplumbing.SubscriptionInvoice){
		"missing billing reason":      func(i *stripeplumbing.SubscriptionInvoice) { i.BillingReason = "" },
		"deleted":                     func(i *stripeplumbing.SubscriptionInvoice) { i.Deleted = true },
		"no proved subscription line": func(i *stripeplumbing.SubscriptionInvoice) { i.PeriodStart, i.PeriodEnd = time.Time{}, time.Time{} },
		"wrong start":                 func(i *stripeplumbing.SubscriptionInvoice) { i.PeriodStart = i.PeriodStart.Add(-time.Hour) },
		"wrong end":                   func(i *stripeplumbing.SubscriptionInvoice) { i.PeriodEnd = i.PeriodEnd.Add(24 * time.Hour) },
	} {
		inv := b
		change(&inv)
		if err := r.deliverPaid(t, "evt_period_b", inv); !errors.Is(err, exactlyonce.ErrRefetch) {
			t.Errorf("%s: %v, want retryable refusal", name, err)
		}
	}
	if st, _ := r.readSub(t, proTestSpace); st.LastInvoiceID != first || !st.PaidUntil.Equal(b.PeriodStart) {
		t.Fatalf("unproved term granted: %+v", st)
	}
	if err := r.deliverPaid(t, "evt_period_b", b); err != nil {
		t.Fatal(err)
	}
	other := b
	other.ID = "in_other"
	r.sendProInvoice(t, other) // same term but not the subscription's latest
	if app, _ := r.readPlanApp(t, proTestSpace); app.LastProPaidServiceProofID != b.ID {
		t.Fatalf("lost confirmed invoice: %+v", app)
	}
}

func legacyProRenewal(t *testing.T) (*proRig, string, stripeplumbing.SubscriptionInvoice) {
	t.Helper()
	r := newProRig(t, true)
	_, first, _ := startAndActivatePro(t, r, "first", ProMonthlyPlanID, 1900)
	b := proRenewal(r.fake.invoices[first], "in_b")
	r.fake.invoices[b.ID] = b
	r.currentCycle(b)
	r.clock.advance(30*24*time.Hour + time.Minute)
	// The old subscription.updated wrote B's dates and kept A as paid proof.
	r.legacyInvoiceState(t, b.ID, b.PeriodEnd)
	if _, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{"id": b.Subscription, "metadata": b.OwnerMetadata}); err != nil {
		t.Fatal(err)
	}
	if app, _ := r.readPlanApp(t, proTestSpace); app.LastProPaidServiceProofID != "" {
		t.Errorf("prior invoice projected as payment for later service: %+v", app)
	}
	if plan, _ := r.readPlan(t, proTestSpace); plan.Plan == "pro" && plan.PaidUntil.Equal(b.PeriodEnd) {
		t.Error("legacy status alone extended Pro")
	}
	return r, first, b
}

func TestProLegacyReversedTermStaysClosed(t *testing.T) {
	for _, reversed := range []string{"prior", "renewal"} {
		t.Run(reversed, func(t *testing.T) {
			r, first, b := legacyProRenewal(t)
			rev := b.ID
			if reversed == "prior" {
				rev = first
			}
			r.refundRenewal(t, rev)
			err := r.deliverPaid(t, "evt_legacy_b", b)
			if reversed == "prior" {
				if !errors.Is(err, exactlyonce.ErrRefetch) {
					t.Fatalf("ambiguous reversed term consumed: %v", err)
				}
			} else if st, _ := r.readSub(t, proTestSpace); err != nil || st.LastInvoiceID != b.ID {
				t.Fatalf("verified reversed renewal was not bound: %q, %v", st.LastInvoiceID, err)
			}
			r.sendProInvoice(t, r.fake.invoices[first])
			plan, _ := r.readPlan(t, proTestSpace)
			app, _ := r.readPlanApp(t, proTestSpace)
			if plan.Plan != "free" || plan.EndedReason != "refunded" || app.LastProPaidServiceProofID != "" {
				t.Fatalf("reversed term regranted: %+v proof=%q", plan, app.LastProPaidServiceProofID)
			}
		})
	}
}

func TestProLegacyPeriodAheadOfPaidProof(t *testing.T) {
	r, first, b := legacyProRenewal(t)
	if err := r.deliverPaid(t, "evt_legacy_b", b); err != nil {
		t.Errorf("verified renewal failed to repair legacy projection: %v", err)
	}
	if app, _ := r.readPlanApp(t, proTestSpace); app.LastProPaidServiceProofID != b.ID {
		t.Errorf("legacy paid term still lacks its proof: %+v", app)
	}
	r.refundRenewal(t, b.ID)
	assertRevoked := func() {
		t.Helper()
		plan, _ := r.readPlan(t, proTestSpace)
		app, _ := r.readPlanApp(t, proTestSpace)
		if plan.Plan != "free" || plan.EndedReason != "refunded" || app.LastProPaidServiceProofID != "" {
			t.Fatalf("refunded term still active: %+v proof=%q", plan, app.LastProPaidServiceProofID)
		}
	}
	assertRevoked()
	r.sendProInvoice(t, b)
	assertRevoked()
	r.sendProInvoice(t, r.fake.invoices[first])
	assertRevoked()
	c := proRenewal(b, "in_c")
	r.currentCycle(c)
	if _, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{"id": b.Subscription, "metadata": b.OwnerMetadata}); err != nil {
		t.Fatal(err)
	}
	assertRevoked()
	r.sendProInvoice(t, c)
	if app, _ := r.readPlanApp(t, proTestSpace); app.LastProPaidServiceProofID != c.ID {
		t.Fatalf("new period did not restore service: %+v", app)
	}
}

func TestProPaidRenewalBehindAdjustment(t *testing.T) {
	r := newProRig(t, true)
	id, first, _ := startAndActivatePro(t, r, "first", ProMonthlyPlanID, 1900)
	b := proRenewal(r.fake.invoices[first], "in_b")
	r.currentCycle(b)
	sub := r.fake.subs[id]
	sub.LatestInvoice = "in_adjustment"
	r.fake.setSub(sub)
	adjustment := b
	adjustment.ID, adjustment.BillingReason = sub.LatestInvoice, "subscription_update"
	if err := r.deliverPaid(t, "", adjustment); err != nil {
		t.Errorf("adjustment: %v", err)
	}
	if app, _ := r.readPlanApp(t, proTestSpace); app.LastProPaidServiceProofID != first {
		t.Fatal("an adjustment replaced paid service")
	}
	bad := b
	bad.PeriodStart = time.Time{}
	if err := r.deliverPaid(t, "evt_renewal", bad); !errors.Is(err, exactlyonce.ErrRefetch) {
		t.Errorf("incomplete renewal consumed: %v", err)
	}
	if err := r.deliverPaid(t, "evt_renewal", b); err != nil {
		t.Fatal(err)
	}
	st, _ := r.readSub(t, proTestSpace)
	if st.LastInvoiceID != b.ID || st.LatestInvoiceID != b.ID || !st.PaidUntil.Equal(b.PeriodEnd) {
		t.Fatalf("renewal behind adjustment: %+v", st)
	}
	r.refundRenewal(t, b.ID)
	if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "free" || plan.EndedReason != "refunded" {
		t.Fatalf("renewal refund missed: %+v", plan)
	}
}

func TestProInvalidLiveConfigHoldsUnprovedPaidInvoice(t *testing.T) {
	r := newProRig(t, true)
	_, first, _ := startAndActivatePro(t, r, "first", ProMonthlyPlanID, 1900)
	b := proRenewal(r.fake.invoices[first], "in_b")
	r.currentCycle(b)
	// First-line periods from v0.111.0 can match the subscription exactly.
	r.pro.liveReady = false
	if err := r.deliverPaid(t, "evt_unproved", b); !errors.Is(err, ErrProLiveNotReady) {
		t.Error("live paid invoice accepted without line proof")
	}
	if app, _ := r.readPlanApp(t, proTestSpace); app.LastProPaidServiceProofID != first {
		t.Errorf("unproved term granted: %+v", app)
	}
	r.refundRenewal(t, first)
	if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "free" || plan.EndedReason != "refunded" {
		t.Fatal("the hold blocked a live refund")
	}
	cmd := stripesubs.Command{Space: proTestSpace, Ref: "first", Live: true, Subscription: b.Subscription}
	if _, err := r.pro.Cancel(t.Context(), r.runner, "cmd_datatugcutover123", cmd, true); err != nil {
		t.Fatal(err)
	}
	r.runTasks(t)
	if !r.fake.subs[b.Subscription].CancelAtPeriodEnd {
		t.Fatal("the hold blocked cancellation")
	}
	// The gate must not consume the event ID. A later deployment with
	// trusted invoice lines can accept the same renewal.
	r.pro.liveReady = true
	if err := r.deliverPaid(t, "evt_unproved", b); err != nil {
		t.Fatal(err)
	}
	if app, _ := r.readPlanApp(t, proTestSpace); app.LastProPaidServiceProofID != b.ID {
		t.Fatal("held invoice could not be redelivered")
	}
}

// Seed the two combinations the old writer could commit without changing
// the independently projected plan or its application receipt.
func (r *proRig) legacyInvoiceState(t *testing.T, latest string, end time.Time) {
	t.Helper()
	sub, _ := r.readSub(t, proTestSpace)
	sub.LatestInvoiceID, sub.PaidUntil = latest, &end
	if err := r.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProSubscriptionKey(proTestSpace, r.live), &sub))
	}); err != nil {
		t.Fatal(err)
	}
}

func (r *proRig) unchangedService(t *testing.T) func() {
	t.Helper()
	before, _ := r.readPlan(t, proTestSpace)
	proof, _ := r.readPlanApp(t, proTestSpace)
	return func() {
		t.Helper()
		after, _ := r.readPlan(t, proTestSpace)
		app, _ := r.readPlanApp(t, proTestSpace)
		owner, _ := r.readSub(t, proTestSpace)
		if owner.SubscriptionID != app.OwnerSubscriptionID || owner.Generation != app.OwnerGeneration || owner.Revision != app.SubscriptionRevision {
			t.Errorf("held service lost its owner: subscription=%s/%d/%d application=%s/%d/%d",
				owner.SubscriptionID, owner.Generation, owner.Revision, app.OwnerSubscriptionID, app.OwnerGeneration, app.SubscriptionRevision)
		}
		if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(proof, app) {
			t.Errorf("held projection changed: %s through %v (%s) -> %s through %v (%s)", before.Plan, before.PaidUntil, proof.LastProPaidServiceProofID, after.Plan, after.PaidUntil, app.LastProPaidServiceProofID)
		}
	}
}

func TestProHoldCannotExtendLegacyMatchingIDs(t *testing.T) {
	r := newProRig(t, true)
	id, first, _ := startAndActivatePro(t, r, "first", ProMonthlyPlanID, 1900)
	b := proRenewal(r.fake.invoices[first], "in_unpaid")
	r.currentCycle(b)
	// Base chose B's current end on subscription.updated, then reset both
	// invoice IDs to A on a delayed paid event while keeping B's end.
	r.legacyInvoiceState(t, first, b.PeriodEnd)
	r.pro.liveReady = false
	assertCurrent := r.unchangedService(t)
	if _, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{"id": id, "metadata": b.OwnerMetadata}); err != nil {
		t.Fatal(err)
	}
	assertCurrent()

	// G2 may end paid A. A failed refund must not restore an unpaid B.
	r.refundRenewal(t, first)
	if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "free" || plan.EndedReason != "refunded" || !plan.PaidUntil.Equal(b.PeriodStart) {
		t.Fatalf("current service refund changed the paid period: %+v", plan)
	}
	assertEnded := r.unchangedService(t)
	r.fake.setRefund("pi_renewal", moneymodule.Refund{ID: "re_renewal", Status: moneymodule.RefundFailed, Amount: 1900})
	if res, err := r.dispatchObj(t, "", "refund.failed", map[string]any{
		"id": "re_renewal", "object": "refund", "payment_intent": "pi_renewal", "status": "failed",
	}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
		t.Fatalf("refund correction: %+v %v", res, err)
	}
	if sub, _ := r.readSub(t, proTestSpace); len(sub.ReversedPayments) != 0 {
		t.Fatal("failed refund stayed reversed")
	}
	assertEnded()
}

func TestProLegacyAdjustmentRefundKeepsPaidService(t *testing.T) {
	r := newProRig(t, true)
	id, first, _ := startAndActivatePro(t, r, "first", ProMonthlyPlanID, 1900)
	a := r.fake.invoices[first]
	c := a
	c.ID, c.BillingReason = "in_adjustment", "subscription_update"
	r.fake.invoices[c.ID] = c
	r.currentCycle(c)
	r.legacyInvoiceState(t, c.ID, a.PeriodEnd)
	r.pro.liveReady = false
	assertCurrent := r.unchangedService(t)
	r.refundRenewal(t, c.ID)
	assertCurrent()
	state, _ := r.readSub(t, proTestSpace)
	if state.ReversedPayments["pi_renewal"] != c.ID || state.LastInvoiceID != first || state.LatestInvoiceID != c.ID {
		t.Fatalf("lost legacy reconciliation evidence: %+v", state)
	}

	// Once the hold ends, a verified replay of paid A can repair the owner
	// even while the provider still names the refunded adjustment as latest.
	r.pro.liveReady = true
	r.sendProInvoice(t, a)
	state, _ = r.readSub(t, proTestSpace)
	app, _ := r.readPlanApp(t, proTestSpace)
	plan, _ := r.readPlan(t, proTestSpace)
	if state.SubscriptionID != id || state.LatestInvoiceID != first || state.LastInvoiceID != first ||
		app.LastProPaidServiceProofID != first || plan.Plan != "pro" || !plan.PaidUntil.Equal(a.PeriodEnd) {
		t.Fatalf("paid replay failed to bind service: latest=%q proof=%q plan=%+v", state.LatestInvoiceID, app.LastProPaidServiceProofID, plan)
	}
}
