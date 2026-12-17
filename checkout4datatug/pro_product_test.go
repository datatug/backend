// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/capabilities"
	"github.com/sneat-co/paymentus/backend/checkoutswitch/checkoutswitchtest"
	"github.com/sneat-co/paymentus/backend/exactlyonce"
	"github.com/sneat-co/paymentus/backend/moneymodule"
	"github.com/sneat-co/paymentus/backend/paymentreversal"
	"github.com/sneat-co/paymentus/backend/stripeevents"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/stripesubs"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func startAndActivatePro(t *testing.T, r *proRig, ref, planID string, amountMinor int64) (subID, invID, piID string) {
	t.Helper()
	period, _ := proPlanPeriod(planID)
	price := stripeplumbing.SubscriptionPrice{
		Currency: "EUR", ProductID: "prod_datatug_pro", UnitAmount: amountMinor, Interval: period, IntervalCount: 1,
	}
	req := ProCheckoutRequest{
		SpaceID: proTestSpace, BuyerID: proTestBuyer, Ref: ref, PlanID: planID, Live: r.live,
		Price: price, Coupon: "datatug-founding-30", Founding: true,
		SuccessURL: "https://datatug.app/pricing/return", CancelURL: "https://datatug.app/pricing",
		RequestID: "req_" + ref,
	}
	checkout, err := r.pro.SaveCard(context.Background(), req)
	if err != nil || checkout.ID == "" || checkout.URL == "" {
		t.Fatalf("SaveCard: %+v %v", checkout, err)
	}
	// Repeat SaveCard with identical terms is idempotent; different terms are refused.
	if _, err := r.pro.SaveCard(context.Background(), req); err != nil {
		t.Fatalf("idempotent SaveCard: %v", err)
	}
	conflict := req
	conflict.UnitAmountOrNil(amountMinor + 100)
	if _, err := r.pro.SaveCard(context.Background(), conflict); !errors.Is(err, ErrProStartInvalid) {
		t.Fatalf("conflicting SaveCard = %v, want ErrProStartInvalid", err)
	}

	if r.onAdmitted != nil {
		r.onAdmitted()
	}

	// Setup-mode Checkout completes -> Ready records session & enqueues subscription_create.
	res, err := r.dispatchObj(t, "", "checkout.session.completed", map[string]any{
		"id": checkout.ID, "mode": "setup", "metadata": proOwnerMeta(proTestSpace, ref),
	})
	if err != nil || res.RecordOutcome != stripesubs.OutcomeStartQueued {
		t.Fatalf("setup completed: %+v %v", res, err)
	}
	start := r.readStart(t, proTestSpace, ref)
	if start.SessionID != checkout.ID || start.CustomerID == "" {
		t.Fatalf("start after Ready: %+v", start)
	}

	// Run subscription_create task -> creates subscription with NO trial (charged at once).
	r.runTasks(t)
	if len(r.fake.creates) == 0 {
		t.Fatal("subscription_create did not call Stripe")
	}
	createdReq := r.fake.creates[len(r.fake.creates)-1]
	if !createdReq.TrialEnd.IsZero() {
		t.Fatalf("DataTug Pro must have no trial, got TrialEnd=%v", createdReq.TrialEnd)
	}
	if createdReq.PaymentMethod == "" || createdReq.Price.UnitAmount != amountMinor {
		t.Fatalf("created subscription request = %+v", createdReq)
	}
	for id, sub := range r.fake.subs {
		if sub.Metadata["ref"] == ref {
			subID = id
			break
		}
	}
	if subID == "" {
		t.Fatal("created subscription not found")
	}

	// customer.subscription.created (started) while still incomplete does NOT grant Pro.
	if res, err := r.dispatchObj(t, "", "customer.subscription.created", map[string]any{
		"id": subID, "metadata": proOwnerMeta(proTestSpace, ref),
	}); err != nil || res.RecordOutcome != "applied" {
		t.Fatalf("started: %+v %v", res, err)
	}
	if plan, exists := r.readPlan(t, proTestSpace); exists && plan.Plan == "pro" && r.readSubOrZero(t, proTestSpace).Generation == 1 {
		t.Fatalf("incomplete subscription granted Pro prematurely: %+v", plan)
	}

	// Stripe charges at once -> invoice.paid grants Pro.
	periodEnd := r.clock.now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	sub := r.fake.subs[subID]
	sub.Status = "active"
	sub.CurrentPeriodStart = r.clock.now().UTC().Truncate(time.Second)
	sub.CurrentPeriodEnd = periodEnd
	invID = "in_" + ref
	piID = "pi_" + stripUnderscores(ref)
	sub.LatestInvoice = invID
	r.fake.setSub(sub)
	r.fake.invoices[invID] = stripeplumbing.SubscriptionInvoice{
		ID: invID, Subscription: subID, Status: "paid", BillingReason: "subscription_create",
		Currency: "EUR", AmountDue: amountMinor, AmountPaid: amountMinor,
		PeriodStart: sub.CurrentPeriodStart, PeriodEnd: periodEnd,
		OwnerMetadata: proOwnerMeta(proTestSpace, ref),
	}
	// Subscription invoice PaymentIntent carries NO metadata directly on PI:
	// Stripe's invoice_payments -> subscription chain resolves the owner.
	r.fake.payments[piID] = moneymodule.Payment{
		ID: piID, Captured: amountMinor, Currency: "EUR", Live: r.live, LatestCharge: "ch_" + ref,
	}
	r.fake.piInvoices[piID] = []string{invID}

	if res, err := r.dispatchObj(t, "evt_paid_"+ref, "invoice.paid", map[string]any{
		"id": invID,
		"parent": map[string]any{
			"subscription_details": map[string]any{
				"subscription": subID,
				"metadata":     proOwnerMeta(proTestSpace, ref),
			},
		},
	}); err != nil || res.RecordOutcome != "applied" {
		t.Fatalf("invoice.paid: %+v %v", res, err)
	}
	return subID, invID, piID
}

func (req *ProCheckoutRequest) UnitAmountOrNil(v int64) { req.Price.UnitAmount = v }

func stripUnderscores(s string) string {
	out := make([]byte, 0, len(s))
	for i := range len(s) {
		if s[i] != '_' {
			out = append(out, s[i])
		}
	}
	return string(out)
}

func (r *proRig) readSubOrZero(t *testing.T, space string) models4datatug.ProSubscription {
	t.Helper()
	s, _ := r.readSub(t, space)
	return s
}

func TestDataTugProFullLifecycleAndG2Policy(t *testing.T) {
	r := newProRig(t, true)

	// Seed existing AIExtraQuestions on plan/current to verify it is preserved across facts and reversals.
	if err := r.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewCurrentPlanKey(proTestSpace), &models4datatug.PlanRecord{
			V: 1, Plan: "free", Status: "none", Period: "none", AIExtraQuestions: 42,
		}))
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Pro start -> paid (1900 EUR cents = €19.00) -> entitlement active.
	subID, invID, piID := startAndActivatePro(t, r, "start_1", ProMonthlyPlanID, 1900)
	plan, exists := r.readPlan(t, proTestSpace)
	if !exists || plan.Plan != "pro" || plan.Status != "active" || plan.Period != "month" ||
		!plan.Founding || plan.PaidUntil == nil || plan.Limits == nil || plan.Limits.AIQuestions != 500 ||
		plan.AIExtraQuestions != 42 || plan.StripeObservedAt == nil {
		t.Fatalf("plan after paid = %+v (exists=%v)", plan, exists)
	}
	subState, ok := r.readSub(t, proTestSpace)
	if !ok || subState.SubscriptionID != subID || subState.LastInvoiceID != invID || subState.Generation != 1 || subState.StripeObservedAt.IsZero() {
		t.Fatalf("subState after paid = %+v", subState)
	}

	// Resend of invoice.paid is deduplicated with no second apply.
	if res, err := r.dispatchObj(t, "evt_paid_start_1", "invoice.paid", map[string]any{
		"id": invID,
		"parent": map[string]any{
			"subscription_details": map[string]any{"subscription": subID, "metadata": proOwnerMeta(proTestSpace, "start_1")},
		},
	}); err != nil || res.Outcome != exactlyonce.OutcomeDuplicate {
		t.Fatalf("duplicate paid = %+v %v", res, err)
	}

	// 2. G2 Partial refund (500 of 1900): entitlement stays active, no note, no plan rewrite.
	paidUpdatedAt := *plan.UpdatedAt
	r.clock.advance(time.Minute)
	r.fake.setRefund(piID, moneymodule.Refund{ID: "re_partial_1", Status: moneymodule.RefundSucceeded, Amount: 500})
	if res, err := r.dispatchObj(t, "", "refund.created", map[string]any{
		"id": "re_partial_1", "object": "refund", "payment_intent": piID, "status": "succeeded",
	}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
		t.Fatalf("partial refund: %+v %v", res, err)
	}
	plan, _ = r.readPlan(t, proTestSpace)
	if plan.Plan != "pro" || plan.Status != "active" || !plan.UpdatedAt.Equal(paidUpdatedAt) {
		t.Fatalf("partial refund altered active plan: %+v", plan)
	}

	// 3. G2 Full refund (additional 1400 -> total 1900 of 1900, ratio == 1): plan ends with EndedReason="refunded".
	r.clock.advance(time.Minute)
	r.fake.setRefund(piID, moneymodule.Refund{ID: "re_full_2", Status: moneymodule.RefundSucceeded, Amount: 1400})
	if res, err := r.dispatchObj(t, "", "refund.created", map[string]any{
		"id": "re_full_2", "object": "refund", "payment_intent": piID, "status": "succeeded",
	}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
		t.Fatalf("full refund: %+v %v", res, err)
	}
	plan, _ = r.readPlan(t, proTestSpace)
	if plan.Plan != "free" || plan.Status != "ended" || plan.Period != "none" || plan.EndedReason != "refunded" || plan.Limits != nil || plan.AIExtraQuestions != 42 {
		t.Fatalf("full refund did not end plan: %+v", plan)
	}

	// 4. G2 Failed refund (re_full_2 fails -> total falls to 500/1900 < 1): plan is restored!
	r.clock.advance(time.Minute)
	r.fake.setRefund(piID, moneymodule.Refund{ID: "re_full_2", Status: moneymodule.RefundFailed, Amount: 1400})
	if res, err := r.dispatchObj(t, "", "refund.failed", map[string]any{
		"id": "re_full_2", "object": "refund", "payment_intent": piID, "status": "failed",
	}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
		t.Fatalf("failed refund: %+v %v", res, err)
	}
	plan, _ = r.readPlan(t, proTestSpace)
	if plan.Plan != "pro" || plan.Status != "active" || plan.Period != "month" || plan.EndedReason != "" || plan.Limits == nil || plan.Limits.AIQuestions != 500 || plan.AIExtraQuestions != 42 {
		t.Fatalf("failed refund did not restore Pro plan: %+v", plan)
	}

	// 5. G2 Open dispute (funds withdrawn -1900, status="needs_response"): plan stays on!
	r.clock.advance(time.Minute)
	r.fake.setDispute(piID, moneymodule.Dispute{
		ID: "dp_1", Status: "needs_response", Amount: 1900, Currency: "EUR",
		BalanceTransactions: []moneymodule.DisputeBalanceTransaction{{ID: "txn_1", Amount: -1900, Fee: 1500, Net: -3400}},
	})
	if res, err := r.dispatchObj(t, "", "charge.dispute.created", map[string]any{
		"id": "dp_1", "object": "dispute", "payment_intent": piID, "status": "needs_response",
	}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
		t.Fatalf("open dispute: %+v %v", res, err)
	}
	plan, _ = r.readPlan(t, proTestSpace)
	if plan.Plan != "pro" || plan.Status != "active" {
		t.Fatalf("open dispute must keep DataTug Pro active, got %+v", plan)
	}

	// 6. G2 Lost dispute (status="lost"): plan ends!
	r.clock.advance(time.Minute)
	r.fake.setDispute(piID, moneymodule.Dispute{
		ID: "dp_1", Status: "lost", Amount: 1900, Currency: "EUR",
		BalanceTransactions: []moneymodule.DisputeBalanceTransaction{{ID: "txn_1", Amount: -1900, Fee: 1500, Net: -3400}},
	})
	if res, err := r.dispatchObj(t, "", "charge.dispute.closed", map[string]any{
		"id": "dp_1", "object": "dispute", "payment_intent": piID, "status": "lost",
	}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
		t.Fatalf("lost dispute: %+v %v", res, err)
	}
	plan, _ = r.readPlan(t, proTestSpace)
	if plan.Plan != "free" || plan.Status != "ended" || plan.EndedReason != "refunded" {
		t.Fatalf("lost dispute did not end plan: %+v", plan)
	}

	// 7. G2 Won dispute on appeal (status="won", funds reinstated +1900): plan is restored!
	r.clock.advance(time.Minute)
	r.fake.setDispute(piID, moneymodule.Dispute{
		ID: "dp_1", Status: "won", Amount: 1900, Currency: "EUR",
		BalanceTransactions: []moneymodule.DisputeBalanceTransaction{
			{ID: "txn_1", Amount: -1900, Fee: 1500, Net: -3400},
			{ID: "txn_2", Amount: 1900, Fee: 0, Net: 1900},
		},
	})
	if res, err := r.dispatchObj(t, "", "charge.dispute.funds_reinstated", map[string]any{
		"id": "dp_1", "object": "dispute", "payment_intent": piID, "status": "won",
	}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
		t.Fatalf("won dispute: %+v %v", res, err)
	}
	plan, _ = r.readPlan(t, proTestSpace)
	if plan.Plan != "pro" || plan.Status != "active" || plan.Limits == nil || plan.Limits.AIQuestions != 500 {
		t.Fatalf("won dispute did not restore plan: %+v", plan)
	}

	// 8. G7 Facts: payment_failed, action_required (+ HostedInvoiceURL), cancelled at period end, ended.
	r.clock.advance(time.Minute)
	sub := r.fake.subs[subID]
	sub.Status = "past_due"
	sub.LatestInvoice = "in_fail"
	r.fake.setSub(sub)
	r.fake.invoices["in_fail"] = stripeplumbing.SubscriptionInvoice{
		ID: "in_fail", Subscription: subID, Status: "open", Currency: "EUR", AmountDue: 1900,
		OwnerMetadata: proOwnerMeta(proTestSpace, "start_1"),
	}
	if _, err := r.dispatchObj(t, "", "invoice.payment_failed", map[string]any{
		"id": "in_fail", "parent": map[string]any{"subscription_details": map[string]any{"subscription": subID, "metadata": proOwnerMeta(proTestSpace, "start_1")}},
	}); err != nil {
		t.Fatalf("payment_failed: %v", err)
	}
	if s, _ := r.readSub(t, proTestSpace); !s.LastPaymentFailed || s.StripeStatus != "past_due" {
		t.Fatalf("sub after payment_failed: %+v", s)
	}
	if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "pro" || plan.Status != "past_due" {
		t.Fatalf("plan after payment_failed: %+v", plan)
	}

	r.clock.advance(time.Minute)
	sub.LatestInvoice = "in_sca"
	r.fake.setSub(sub)
	r.fake.invoices["in_sca"] = stripeplumbing.SubscriptionInvoice{
		ID: "in_sca", Subscription: subID, Status: "open", Currency: "EUR", AmountDue: 1900,
		OwnerMetadata: proOwnerMeta(proTestSpace, "start_1"),
	}
	r.fake.hostedInvoices["in_sca"] = stripeplumbing.HostedInvoice{
		ID: "in_sca", Subscription: subID, Status: "open", Live: true, URL: "https://invoice.stripe.com/in_sca",
		Owner: proOwnerMeta(proTestSpace, "start_1"),
	}
	if _, err := r.dispatchObj(t, "", "invoice.payment_action_required", map[string]any{
		"id": "in_sca", "parent": map[string]any{"subscription_details": map[string]any{"subscription": subID, "metadata": proOwnerMeta(proTestSpace, "start_1")}},
	}); err != nil {
		t.Fatalf("action_required: %v", err)
	}
	if s, _ := r.readSub(t, proTestSpace); s.ActionRequiredInvoiceID != "in_sca" {
		t.Fatalf("sub after action_required: %+v", s)
	}
	cmd := stripesubs.Command{Space: proTestSpace, Ref: "start_1", Live: true, Subscription: subID}
	url, err := r.pro.HostedInvoiceURL(context.Background(), cmd, "in_sca")
	if err != nil || url != "https://invoice.stripe.com/in_sca" {
		t.Fatalf("HostedInvoiceURL: %q %v", url, err)
	}
	if _, err := r.pro.UpdateCard(context.Background(), stripesubs.UpdateCardRequest{
		Command: cmd, Currency: "EUR", SuccessURL: "https://datatug.app/ok", RequestID: "req_card_1",
	}); err != nil {
		t.Fatalf("UpdateCard: %v", err)
	}
	if _, err := r.pro.Cancel(context.Background(), r.runner, "cmd_datatugprocancel1", cmd, true); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	r.runTasks(t)

	// Cancelled at period end -> stays Pro active with EndsAt = PaidUntil, clears failure/SCA flags when active.
	r.clock.advance(time.Minute)
	sub = r.fake.subs[subID]
	sub.Status = "active"
	sub.CancelAtPeriodEnd = true
	r.fake.setSub(sub)
	if _, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
		"id": subID, "metadata": proOwnerMeta(proTestSpace, "start_1"),
	}); err != nil {
		t.Fatalf("cancelled at period end: %v", err)
	}
	plan, _ = r.readPlan(t, proTestSpace)
	if plan.Plan != "pro" || plan.Status != "active" || plan.EndsAt == nil || !plan.EndsAt.Equal(*plan.PaidUntil) {
		t.Fatalf("plan after cancel_at_period_end: %+v", plan)
	}
	if s, _ := r.readSub(t, proTestSpace); s.LastPaymentFailed || s.ActionRequiredInvoiceID != "" {
		t.Fatalf("active update did not clear failure flags: %+v", s)
	}

	// Explicit CancelAt overrides EndsAt.
	r.clock.advance(time.Minute)
	explicitEnd := plan.PaidUntil.Add(-24 * time.Hour)
	sub.CancelAt = explicitEnd
	r.fake.setSub(sub)
	if _, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
		"id": subID, "metadata": proOwnerMeta(proTestSpace, "start_1"),
	}); err != nil {
		t.Fatalf("explicit CancelAt: %v", err)
	}
	if plan, _ := r.readPlan(t, proTestSpace); plan.EndsAt == nil || !plan.EndsAt.Equal(explicitEnd) {
		t.Fatalf("explicit CancelAt not applied: %+v", plan)
	}

	// Subscription deleted (ended) -> Free ended with EndedReason="canceled".
	r.clock.advance(time.Minute)
	sub.Status = "canceled"
	r.fake.setSub(sub)
	if _, err := r.dispatchObj(t, "", "customer.subscription.deleted", map[string]any{
		"id": subID, "metadata": proOwnerMeta(proTestSpace, "start_1"),
	}); err != nil {
		t.Fatalf("deleted: %v", err)
	}
	plan, _ = r.readPlan(t, proTestSpace)
	if plan.Plan != "free" || plan.Status != "ended" || plan.EndedReason != "canceled" || plan.Limits != nil {
		t.Fatalf("plan after deleted: %+v", plan)
	}

	// 9. Replacement annual subscription (19000 EUR cents = €190.00): increments Generation,
	// and a late full refund on the OLD piID (start_1) must NOT end start_2!
	r.clock.advance(time.Minute)
	sub2ID, _, _ := startAndActivatePro(t, r, "start_2", ProAnnualPlanID, 19000)
	if s, _ := r.readSub(t, proTestSpace); s.SubscriptionID != sub2ID || s.Generation != 2 || s.Period != "year" {
		t.Fatalf("replacement sub = %+v", s)
	}
	r.clock.advance(time.Minute)
	r.fake.setRefund(piID, moneymodule.Refund{ID: "re_late_old", Status: moneymodule.RefundSucceeded, Amount: 1400})
	if _, err := r.dispatchObj(t, "", "refund.created", map[string]any{
		"id": "re_late_old", "object": "refund", "payment_intent": piID, "status": "succeeded",
	}); err != nil {
		t.Fatalf("late refund on superseded sub: %v", err)
	}
	if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "pro" || plan.Status != "active" || plan.Period != "year" {
		t.Fatalf("late refund on superseded subscription ended replacement plan: %+v", plan)
	}
}

func TestStaleStripeObservedAtSkippedAndConcurrentFactsConverge(t *testing.T) {
	r := newProRig(t, false) // TEST mode writes plan/test, never plan/current.
	subID, _, _ := startAndActivatePro(t, r, "start_test_1", ProMonthlyPlanID, 1900)

	// Confirm TEST mode wrote plan/test and left plan/current absent.
	var livePlan models4datatug.PlanRecord
	if err := r.db.Get(context.Background(), record.NewRecordWithData(models4datatug.NewCurrentPlanKey(proTestSpace), &livePlan)); !record.IsNotFound(err) {
		t.Fatalf("TEST mode leaked into plan/current: %+v %v", livePlan, err)
	}

	// Forced interleave: event A fetches at T1 (past_due), event B fetches at T2 > T1 (active)
	// and commits first; then A resumes and is skipped as OutcomeStale with 0 writes.
	aFetched, releaseA := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	r.fake.onGetSub = func(string, stripeplumbing.Subscription) {
		if first.CompareAndSwap(false, true) {
			close(aFetched)
			<-releaseA
		}
	}
	sub := r.fake.subs[subID]
	sub.Status = "past_due"
	r.fake.setSub(sub)

	errCh := make(chan error, 1)
	var aRes stripeevents.Result
	go func() {
		var err error
		aRes, err = r.dispatchObj(t, "evt_stale_a", "customer.subscription.updated", map[string]any{
			"id": subID, "metadata": proOwnerMeta(proTestSpace, "start_test_1"),
		})
		errCh <- err
	}()
	<-aFetched
	r.clock.advance(5 * time.Second)
	sub.Status = "active"
	r.fake.setSub(sub)
	if bRes, err := r.dispatchObj(t, "evt_fresh_b", "customer.subscription.updated", map[string]any{
		"id": subID, "metadata": proOwnerMeta(proTestSpace, "start_test_1"),
	}); err != nil || bRes.RecordOutcome != "applied" {
		t.Fatalf("fresh B: %+v %v", bRes, err)
	}
	afterB, _ := r.readSub(t, proTestSpace)
	close(releaseA)
	if err := <-errCh; err != nil || aRes.RecordOutcome != stripesubs.OutcomeStale {
		t.Fatalf("stale A = %+v %v, want OutcomeStale", aRes, err)
	}
	afterA, _ := r.readSub(t, proTestSpace)
	if afterA.StripeStatus != "active" || !afterA.StripeObservedAt.Equal(afterB.StripeObservedAt) || afterA.Revision != afterB.Revision {
		t.Fatalf("stale A modified stored state: before=%+v after=%+v", afterB, afterA)
	}

	// Concurrent facts converge to the latest observation without error.
	r.fake.onGetSub = nil
	r.clock.advance(time.Second)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := range 4 {
		wg.Go(func() {
			_, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
				"id": subID, "metadata": proOwnerMeta(proTestSpace, "start_test_1"),
			})
			if err != nil {
				errs <- err
			}
		})
		_ = i
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent fact failed: %v", err)
	}
	if plan, ok := r.readPlan(t, proTestSpace); !ok || plan.Plan != "pro" || plan.Status != "active" {
		t.Fatalf("plan after concurrent facts: %+v", plan)
	}
}

func TestAssertSameDBAndNewProProductValidation(t *testing.T) {
	db1 := sneatcoretesting.NewInMemoryTestDB()
	db2 := sneatcoretesting.NewInMemoryTestDB()
	if err := AssertSameDB(db1, db1); err != nil {
		t.Fatalf("same DB rejected: %v", err)
	}
	if err := AssertSameDB(nil, db1); !errors.Is(err, ErrDatabaseMismatch) {
		t.Fatalf("nil planDB = %v", err)
	}
	if err := AssertSameDB(db1, nil); !errors.Is(err, ErrDatabaseMismatch) {
		t.Fatalf("nil dispatcherDB = %v", err)
	}
	if err := AssertSameDB(db1, db2); !errors.Is(err, ErrDatabaseMismatch) {
		t.Fatalf("different DB instances = %v", err)
	}
	type uncomparableDB struct {
		dal.DB
		_ []string
	}
	u := uncomparableDB{DB: db1}
	if err := AssertSameDB(u, u); !errors.Is(err, ErrDatabaseMismatch) {
		t.Fatalf("uncomparable DB = %v", err)
	}

	// NewProProduct enforces same-DB assertion, scope, Stripe, and derives adapters from *stripeplumbing.Client.
	if _, err := NewProProduct(ProProductConfig{PlanDB: db1, DispatcherDB: db2, Scope: "prod", Switch: checkoutswitchtest.Test, Stripe: func(bool) stripesubs.Stripe { return newFakeProStripe(false) }}); !errors.Is(err, ErrDatabaseMismatch) {
		t.Fatalf("mismatched DBs = %v", err)
	}
	if _, err := NewProProduct(ProProductConfig{PlanDB: db1, DispatcherDB: db1, Switch: checkoutswitchtest.Test}); !errors.Is(err, stripesubs.ErrConfig) {
		t.Fatalf("missing scope/stripe = %v", err)
	}
	origNewProd := newCapabilityProduct
	boom := errors.New("capability registration failed")
	newCapabilityProduct = func(capabilities.Spec) (*capabilities.Product, error) { return nil, boom }
	fake := newFakeProStripe(false)
	if _, err := NewProProduct(ProProductConfig{
		PlanDB: db1, DispatcherDB: db1, Scope: "prod", Switch: checkoutswitchtest.Test,
		Stripe: func(bool) stripesubs.Stripe { return fake }, MoneyStripe: fake,
		Disputes: moneymodule.StripeDisputes{Stripe: fake},
	}); !errors.Is(err, boom) {
		newCapabilityProduct = origNewProd
		t.Fatalf("capabilities.NewProduct err = %v", err)
	}
	newCapabilityProduct = origNewProd
	// Missing disputes when using fake non-Client Stripe fails closed in moneymodule.New.
	if _, err := NewProProduct(ProProductConfig{PlanDB: db1, DispatcherDB: db1, Scope: "prod", Switch: checkoutswitchtest.Test, Stripe: func(bool) stripesubs.Stripe { return newFakeProStripe(false) }}); err == nil || errors.Is(err, stripesubs.ErrConfig) {
		t.Fatalf("missing Disputes = %v, want moneymodule's refusal", err)
	}
	// Invalid stripesubs config (scope bad/invalid? no, Stripe returns *stripeplumbing.Client derives MoneyStripe/Disputes/Parents automatically).
	testClient := stripeplumbing.NewClient("sk_test_1234567890")
	liveClient := stripeplumbing.NewClient("sk_live_1234567890")
	pro, err := NewProProduct(ProProductConfig{
		PlanDB: db1, DispatcherDB: db1, Scope: "prod", Switch: checkoutswitchtest.Test,
		Stripe: func(live bool) stripesubs.Stripe {
			if live {
				return liveClient
			}
			return testClient
		},
	})
	if err != nil || pro.Product() == nil || pro.Module() == nil || pro.Money() == nil {
		t.Fatalf("auto-derived *stripeplumbing.Client product = %v %v", pro, err)
	}
	// Single-mode *stripeplumbing.Client covers the nil branch in derived parents func.
	_, _, parents := resolveMoneyAdapters(ProProductConfig{
		Stripe: func(live bool) stripesubs.Stripe {
			if live {
				return nil
			}
			return testClient
		},
	})
	if parents("", false) == nil || parents("", true) != nil {
		t.Fatal("resolveMoneyAdapters single-mode parents mismatch")
	}
}

func TestBusinessCheckoutComingSoon(t *testing.T) {
	h := BusinessCheckoutHandler()
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodOptions} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(method, BusinessServicePrefix+"/checkout", nil)
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s status = %d, want 503", method, rr.Code)
		}
		if rr.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s Cache-Control = %q", method, rr.Header().Get("Cache-Control"))
		}
		var body map[string]string
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || body["code"] != "coming_soon" || body["message"] == "" {
			t.Fatalf("%s body = %q", method, rr.Body.String())
		}
	}
	opts, err := BusinessProjectAccessOptions(sneatcoretesting.NewInMemoryTestDB())
	if err != nil || opts.ServiceReader != nil {
		t.Fatalf("BusinessProjectAccessOptions = %+v %v", opts, err)
	}
}

func TestOwnRecordMissingAndRefusalAndErrors(t *testing.T) {
	r := newProRig(t, false)

	// Invalid SaveCard requests refused.
	if _, err := r.pro.SaveCard(context.Background(), ProCheckoutRequest{}); !errors.Is(err, ErrProStartInvalid) {
		t.Fatalf("empty SaveCard = %v", err)
	}
	// Price by Stripe Price ID works too.
	priceIDReq := ProCheckoutRequest{
		SpaceID: proTestSpace, BuyerID: proTestBuyer, Ref: "start_price_id", PlanID: ProMonthlyPlanID,
		Price:      stripeplumbing.SubscriptionPrice{Price: "price_pro_monthly"},
		SuccessURL: "https://datatug.app/ok", RequestID: "req_price_id",
	}
	checkout, err := r.pro.SaveCard(context.Background(), priceIDReq)
	if err != nil {
		t.Fatalf("PriceID SaveCard: %v", err)
	}

	// Missing ProStart record -> 5xx (AC own-record-missing-is-5xx), nothing written.
	r.fake.sessions["cs_orphan"] = stripeplumbing.SetupSession{
		ID: "cs_orphan", Mode: "setup", Status: "complete", Live: false,
		Customer: "cus_1", PaymentMethod: "pm_1", Metadata: proOwnerMeta(proTestSpace, "missing_ref"),
	}
	if _, err := r.dispatchObj(t, "", "checkout.session.completed", map[string]any{
		"id": "cs_orphan", "mode": "setup", "metadata": proOwnerMeta(proTestSpace, "missing_ref"),
	}); !errors.Is(err, ErrProStartNotFound) {
		t.Fatalf("missing start on Ready = %v, want ErrProStartNotFound", err)
	}

	// Refused hook records RefusalCode on ProStart when Stripe returns 4xx refusal on create.
	r.fake.createErr = &stripeplumbing.APIError{Method: "POST", Path: "/v1/subscriptions", StatusCode: 402, Body: `{"error":{"type":"card_error","code":"card_declined"}}`}
	if _, err := r.dispatchObj(t, "", "checkout.session.completed", map[string]any{
		"id": checkout.ID, "mode": "setup", "metadata": proOwnerMeta(proTestSpace, "start_price_id"),
	}); err != nil {
		t.Fatalf("setup completed for refusal: %v", err)
	}
	r.runTasks(t)
	if st := r.readStart(t, proTestSpace, "start_price_id"); st.RefusalCode != "card_declined" {
		t.Fatalf("RefusalCode = %q, want card_declined", st.RefusalCode)
	}
	r.fake.createErr = nil

	// Fact referencing missing ProStart -> ErrProStartNotFound (5xx).
	r.fake.subs["sub_orphan"] = stripeplumbing.Subscription{
		ID: "sub_orphan", Status: "active", Live: false, Metadata: proOwnerMeta(proTestSpace, "missing_ref"),
	}
	if _, err := r.dispatchObj(t, "", "customer.subscription.created", map[string]any{
		"id": "sub_orphan", "metadata": proOwnerMeta(proTestSpace, "missing_ref"),
	}); !errors.Is(err, ErrProStartNotFound) {
		t.Fatalf("missing start on fact = %v", err)
	}

	// Mismatched Live flag on stored ProStart -> ErrProStartInvalid.
	wrongModeStart := models4datatug.ProStart{V: 1, SpaceID: proTestSpace, Ref: "wrong_mode", Live: true, PlanID: ProMonthlyPlanID, Period: "month"}
	if err := r.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProStartKey(proTestSpace, "wrong_mode"), &wrongModeStart))
	}); err != nil {
		t.Fatal(err)
	}
	r.fake.subs["sub_wrong_mode"] = stripeplumbing.Subscription{
		ID: "sub_wrong_mode", Status: "active", Live: false, Metadata: proOwnerMeta(proTestSpace, "wrong_mode"),
	}
	if _, err := r.dispatchObj(t, "", "customer.subscription.created", map[string]any{
		"id": "sub_wrong_mode", "metadata": proOwnerMeta(proTestSpace, "wrong_mode"),
	}); !errors.Is(err, ErrProStartInvalid) {
		t.Fatalf("wrong mode start = %v", err)
	}

	// Unsupported Stripe status -> refused by projectProPlanRecord.
	if _, err := projectProPlanRecord(models4datatug.ProSubscription{Period: "month", StripeStatus: "weird_status"}, models4datatug.PlanRecord{}, proBaseNow); !errors.Is(err, ErrProStartInvalid) {
		t.Fatalf("weird status = %v", err)
	}

	// Neither date source alone is enough. An already-proved term cannot
	// acquire a different proof just because Stripe's latest ID changed.
	end := proBaseNow.Add(24 * time.Hour)
	inv := stripeplumbing.SubscriptionInvoice{ID: "in_paid", Subscription: "sub_paid", Status: "paid", BillingReason: "subscription_create", PeriodStart: proBaseNow, PeriodEnd: end}
	f := stripesubs.Fact{Kind: stripesubs.KindPaid, Invoice: &inv, Subscription: stripeplumbing.Subscription{ID: inv.Subscription, LatestInvoice: inv.ID}}
	if ok, err := advancesPaidService(models4datatug.ProSubscription{}, f); ok || !errors.Is(err, exactlyonce.ErrRefetch) {
		t.Fatalf("invoice accepted without subscription period: %v, %v", ok, err)
	}
	f.Subscription.CurrentPeriodStart, f.Subscription.CurrentPeriodEnd = inv.PeriodStart, end
	if ok, err := advancesPaidService(models4datatug.ProSubscription{LastInvoiceID: "in_another", PaidUntil: &end}, f); ok || !errors.Is(err, exactlyonce.ErrRefetch) {
		t.Fatalf("same-period proof replaced: %v, %v", ok, err)
	}

	// G2 policy errors: unknown payment owner, missing ProSubscription, ReadPayment error, Parent error, ReadRefund/CreateRefund pass-through.
	if _, err := r.pro.originLegs(context.Background(), nil, moneymodule.Payment{ID: "pi_nospace"}); !errors.Is(err, ErrProPaymentOwnerUnknown) {
		t.Fatalf("originLegs without space = %v", err)
	}
	r.fake.payments["pi_nosub"] = moneymodule.Payment{ID: "pi_nosub", Captured: 1900, Currency: "EUR", Live: false, Metadata: proOwnerMeta("space_missing", "ref_missing")}
	r.fake.setRefund("pi_nosub", moneymodule.Refund{ID: "re_nosub", Status: moneymodule.RefundSucceeded, Amount: 1900})
	if _, err := r.dispatchObj(t, "", "refund.created", map[string]any{
		"id": "re_nosub", "object": "refund", "payment_intent": "pi_nosub", "status": "succeeded",
	}); !errors.Is(err, ErrProStartNotFound) {
		t.Fatalf("missing ProSubscription in policy = %v", err)
	}
	if err := r.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := r.pro.loadPolicy(ctx, tx, moneymodule.PaymentState{PaymentID: "pi_unseenowner"})
		if !errors.Is(err, ErrProPaymentOwnerUnknown) {
			t.Fatalf("unseen owner = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// proMoneyStripe error, ReadSubscriptionMetadata fallback, ListRefunds error & pass-through methods
	r.fake.readPayErr = errors.New("stripe down")
	ms := proMoneyStripe{
		Stripe:          r.fake,
		parents:         func(string, bool) stripeevents.Parents { return r.fake },
		recordPayment:   r.pro.rememberPayment,
		recordRefundOut: r.pro.recordRefundOut,
	}
	if _, err := ms.ReadPayment(context.Background(), "", "pi_nosub", false); err == nil {
		t.Fatal("ReadPayment error swallowed")
	}
	r.fake.readPayErr = nil
	r.fake.payments["pi_parenterr"] = moneymodule.Payment{ID: "pi_parenterr", Captured: 1900, Currency: "EUR"}
	r.fake.parentErr = errors.New("parents down")
	if _, err := ms.ReadPayment(context.Background(), "", "pi_parenterr", false); err == nil {
		t.Fatal("parent error swallowed")
	}
	r.fake.parentErr = nil
	r.fake.piInvoices["pi_parenterr"] = []string{"in_parenterr"}
	r.fake.readInvSubErr = errors.New("inv sub down")
	if _, err := ms.ReadPayment(context.Background(), "", "pi_parenterr", false); err == nil {
		t.Fatal("ReadInvoiceSubscription error swallowed")
	}
	r.fake.readInvSubErr = nil
	r.fake.invoices["in_parenterr"] = stripeplumbing.SubscriptionInvoice{ID: "in_parenterr", Subscription: "sub_parenterr"}
	r.fake.readSubMetaErr = errors.New("sub meta down")
	if _, err := ms.ReadPayment(context.Background(), "", "pi_parenterr", false); err == nil {
		t.Fatal("ReadSubscriptionMetadata error swallowed")
	}
	r.fake.readSubMetaErr = nil
	r.fake.readPaymentMetaCalls = 0
	// Subscription metadata fallback when invoice has empty OwnerMetadata (and no metadata returns nil)
	r.fake.subs["sub_parenterr"] = stripeplumbing.Subscription{ID: "sub_parenterr", Metadata: map[string]string{}}
	if _, err := ms.ReadPayment(context.Background(), "", "pi_parenterr", false); err != nil {
		t.Fatalf("empty sub metadata should not error: %v", err)
	}
	r.fake.subs["sub_parenterr"] = stripeplumbing.Subscription{ID: "sub_parenterr", Metadata: proOwnerMeta(proTestSpace, "ref_submeta")}
	gotPay, err := ms.ReadPayment(context.Background(), "", "pi_parenterr", false)
	if err != nil || gotPay.Metadata["space"] != proTestSpace {
		t.Fatalf("sub metadata fallback = %+v %v", gotPay, err)
	}
	if r.fake.readPaymentMetaCalls != 0 {
		t.Fatalf("ReadPaymentMetadata called %d times, want 0", r.fake.readPaymentMetaCalls)
	}
	r.fake.listRefundsErr = errors.New("refunds down")
	if _, err := ms.ListRefunds(context.Background(), "", "pi_nosub", false); err == nil {
		t.Fatal("ListRefunds error swallowed")
	}
	r.fake.listRefundsErr = nil
	if _, err := ms.ReadRefund(context.Background(), "", "re_nosub", false); err != nil {
		t.Fatalf("ReadRefund pass-through: %v", err)
	}
	if _, err := ms.CreateRefund(context.Background(), "", false, moneymodule.NewRefund{Amount: 100}, "rr_1"); err != nil {
		t.Fatalf("CreateRefund pass-through: %v", err)
	}
}

func TestProRefundObservationUsesUncappedPaymentusRefunds(t *testing.T) {
	r := newProRig(t, true)
	const pi = "pi_pro_observed"
	r.pro.rememberPayment(pi, proPaymentOwner{SpaceID: proTestSpace, Live: true})
	ms := proMoneyStripe{Stripe: r.fake, recordRefundOut: r.pro.recordRefundOut}
	r.fake.refunds[pi] = []moneymodule.Refund{
		{Status: moneymodule.RefundSucceeded, Amount: 1000},
		{Status: moneymodule.RefundPending, Amount: 600, Request: "rr_same"},
		{Status: moneymodule.RefundRequiresAction, Amount: 350, Request: "rr_same"},
		{Status: moneymodule.RefundFailed, Amount: 2000},
		{Status: moneymodule.RefundCanceled, Amount: 2000},
		{Status: "unknown", Amount: 2000},
		{Status: moneymodule.RefundSucceeded, Amount: -100},
	}
	// Re-reading the same snapshot replaces the total. A failed refund
	// restores access even when a pending dispute fills the capped target.
	for _, want := range []int64{1950, 1950, 1600} {
		if want == 1600 {
			r.fake.refunds[pi][2].Status = moneymodule.RefundFailed
		}
		if got, err := ms.ListRefunds(t.Context(), "", pi, true); err != nil || len(got) != len(r.fake.refunds[pi]) {
			t.Fatalf("refund snapshot changed: %v %v", got, err)
		}
		owner, _ := r.pro.lookupOwner(pi)
		state := moneymodule.PaymentState{Captured: 1900, TargetOut: 1900, DisputeOpen: true}
		if owner.RefundOut != want || proPlanRights(state, owner.RefundOut).Ended != (want >= state.Captured) {
			t.Fatalf("expected refund total %d during inquiry, got %+v", want, owner)
		}
	}
}

func TestProPlanRightsMutationChecks(t *testing.T) {
	// Mutation checks proving the exact G2 policy truth table for DataTug Pro:
	cases := []struct {
		name      string
		state     moneymodule.PaymentState
		refundOut int64
		wantEnded bool
	}{
		{"partial refund 500/1900 keeps access", moneymodule.PaymentState{Captured: 1900, TargetOut: 500, OutsideOut: 500}, 500, false},
		{"full refund 1900/1900 ends plan", moneymodule.PaymentState{Captured: 1900, TargetOut: 1900, OutsideOut: 1900}, 1900, true},
		{"full refund 1900/1900 + open inquiry dispute stays ended", moneymodule.PaymentState{Captured: 1900, TargetOut: 1900, OutsideOut: 1900, DisputeOpen: true}, 1900, true},
		{"partial refund 500/1900 + open dispute keeps access", moneymodule.PaymentState{Captured: 1900, TargetOut: 1900, OutsideOut: 1900, DisputeOpen: true}, 500, false},
		{"failed refund 0/1900 restores plan", moneymodule.PaymentState{Captured: 1900, TargetOut: 0}, 0, false},
		{"open dispute with funds withdrawn stays active", moneymodule.PaymentState{Captured: 1900, TargetOut: 1900, OutsideOut: 1900, DisputeOpen: true}, 0, false},
		{"lost dispute ends plan", moneymodule.PaymentState{Captured: 1900, TargetOut: 1900, OutsideOut: 1900, DisputeLost: true}, 0, true},
		{"won dispute restores plan", moneymodule.PaymentState{Captured: 1900, TargetOut: 0}, 0, false},
		{"full out-of-band refund ends plan", moneymodule.PaymentState{Captured: 1900, TargetOut: 1900, OutOfBand: map[string]int64{"oob_one": 1900}}, 0, true},
	}
	for _, tc := range cases {
		got := proPlanRights(tc.state, tc.refundOut)
		if got.Ended != tc.wantEnded || got.Frozen {
			t.Errorf("%s: got Ended=%v Frozen=%v, want Ended=%v Frozen=false", tc.name, got.Ended, got.Frozen, tc.wantEnded)
		}
	}
}

type failGetTx struct {
	dal.ReadwriteTransaction
	failAt int
	gets   int
	setAt  int
	sets   int
	err    error
}

func (f *failGetTx) Get(ctx context.Context, r record.Record) error {
	f.gets++
	if f.failAt > 0 && f.gets == f.failAt {
		return f.err
	}
	return f.ReadwriteTransaction.Get(ctx, r)
}

func (f *failGetTx) Set(ctx context.Context, r record.Record) error {
	f.sets++
	if f.setAt > 0 && f.sets == f.setAt {
		return f.err
	}
	return f.ReadwriteTransaction.Set(ctx, r)
}

type wrapFaultDB struct {
	dal.DB
	wrap func(dal.ReadwriteTransaction) dal.ReadwriteTransaction
}

func (w wrapFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, opts ...dal.TransactionOption) error {
	return w.DB.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return f(txCtx, w.wrap(tx))
	}, opts...)
}

func TestProProductStorageFaultBranches(t *testing.T) {
	boom := errors.New("db fault")
	r := newProRig(t, true)
	subID, _, piID := startAndActivatePro(t, r, "start_fault", ProMonthlyPlanID, 1900)

	// SaveCard DB read error
	origDB := r.pro.db
	for _, failAt := range []int{1, 2} {
		r.pro.db = wrapFaultDB{DB: origDB, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &failGetTx{ReadwriteTransaction: tx, failAt: failAt, err: boom}
		}}
		if _, err := r.pro.SaveCard(t.Context(), proCardRequest("start_fault_2", true)); !errors.Is(err, boom) {
			t.Fatalf("SaveCard read %d: %v", failAt, err)
		}
	}
	r.pro.db = origDB

	// readTerms missing start
	_ = r.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := r.pro.readTerms(ctx, tx, stripesubs.Start{Space: proTestSpace, Ref: "absent", Live: true}); !errors.Is(err, ErrProStartNotFound) {
			t.Fatalf("readTerms absent = %v", err)
		}
		if _, err := r.pro.loadRefused(ctx, tx, stripesubs.Refusal{Start: stripesubs.Start{Space: proTestSpace, Ref: "absent", Live: true}, Code: "x"}); !errors.Is(err, ErrProStartNotFound) {
			t.Fatalf("loadRefused absent = %v", err)
		}
		return nil
	})

	// loadFact storage & resolveLimits faults
	fact := stripesubs.Fact{
		Kind: stripesubs.KindUpdated, Start: stripesubs.Start{Space: proTestSpace, Ref: "start_fault", Live: true},
		Subscription: stripeplumbing.Subscription{ID: subID, Status: "active"}, ObservedAt: r.clock.now(),
	}
	for _, failGet := range []int{1, 2, 3} {
		_ = r.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			ftx := &failGetTx{ReadwriteTransaction: tx, failAt: failGet, err: boom}
			if _, err := r.pro.loadFact(ctx, ftx, fact); !errors.Is(err, boom) {
				t.Fatalf("loadFact failGet=%d got %v", failGet, err)
			}
			return nil
		})
	}
	origResolve := r.pro.resolveLimits
	r.pro.resolveLimits = func(string) (models4datatug.PlanLimits, string, error) {
		return models4datatug.PlanLimits{}, "", boom
	}
	_ = r.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := r.pro.loadFact(ctx, tx, fact); !errors.Is(err, boom) {
			t.Fatalf("loadFact resolveLimits err = %v", err)
		}
		return nil
	})
	r.pro.resolveLimits = func(string) (models4datatug.PlanLimits, string, error) {
		return testProLimits(), "", nil
	}
	_ = r.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := r.pro.loadFact(ctx, tx, fact); !errors.Is(err, facade4datatug.ErrPlanEffectUnproved) {
			t.Fatalf("loadFact empty limitsVersion = %v", err)
		}
		return nil
	})
	r.pro.resolveLimits = origResolve

	// applyFact Set errors (1st Set = ProSubscription, 2nd Set = PlanRecord, 3rd Set = PlanApplication) and invalid status
	_ = r.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		st, err := r.pro.loadFact(ctx, tx, fact)
		if err != nil {
			t.Fatal(err)
		}
		for _, failSet := range []int{1, 2, 3} {
			ftx := &failGetTx{ReadwriteTransaction: tx, setAt: failSet, err: boom}
			if err := r.pro.applyFact(ctx, ftx, st, &capabilities.Draft{}, nil); !errors.Is(err, boom) {
				t.Fatalf("applyFact failSet=%d got %v", failSet, err)
			}
		}
		badFact := st
		badFact.fact.Subscription.Status = "unknown_status"
		if err := r.pro.applyFact(ctx, tx, badFact, &capabilities.Draft{}, nil); !errors.Is(err, ErrProStartInvalid) {
			t.Fatalf("applyFact bad status = %v", err)
		}
		return nil
	})

	// loadPolicy and applyPolicy storage faults (both cached-owner and S1-fallback paths)
	state := moneymodule.PaymentState{PaymentID: piID, Captured: 1900, TargetOut: 1900, ObservedAt: r.clock.now()}
	// Uncached -> reads S1 first (failGet=1 hits S1).
	r.pro.ownersMu.Lock()
	delete(r.pro.owners, piID)
	r.pro.ownersMu.Unlock()
	_ = r.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		ftx := &failGetTx{ReadwriteTransaction: tx, failAt: 1, err: boom}
		if _, err := r.pro.loadPolicy(ctx, ftx, state); !errors.Is(err, boom) {
			t.Fatalf("loadPolicy S1 failGet=1 got %v", err)
		}
		return nil
	})
	// Cached -> skips S1 (failGet=1 hits ProSubscription, failGet=2 hits PlanRecord).
	r.pro.rememberPayment(piID, proPaymentOwner{SpaceID: proTestSpace, Ref: "start_fault", Live: true, RefundOut: 1900})
	for _, failGet := range []int{1, 2} {
		_ = r.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			ftx := &failGetTx{ReadwriteTransaction: tx, failAt: failGet, err: boom}
			if _, err := r.pro.loadPolicy(ctx, ftx, state); !errors.Is(err, boom) {
				t.Fatalf("loadPolicy cached failGet=%d got %v", failGet, err)
			}
			return nil
		})
	}
	_ = r.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		// Seed S1 and evict cache so loadPolicy exercises s1.Exists() == true fallback path.
		s1, err := paymentreversal.Load(ctx, tx, piID)
		if err != nil {
			t.Fatal(err)
		}
		if err := s1.Create(paymentreversal.Header{Product: ProProductID, SpaceID: proTestSpace, Live: true}); err != nil {
			t.Fatal(err)
		}
		if err := s1.Write(ctx, tx); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	r.pro.ownersMu.Lock()
	delete(r.pro.owners, piID)
	r.pro.ownersMu.Unlock()
	_ = r.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		pst, err := r.pro.loadPolicy(ctx, tx, state)
		if err != nil {
			t.Fatal(err)
		}
		ftx := &failGetTx{ReadwriteTransaction: tx, setAt: 1, err: boom}
		if err := r.pro.applyPolicy(ctx, ftx, pst, &capabilities.Draft{}, nil); !errors.Is(err, boom) {
			t.Fatalf("applyPolicy set err = %v", err)
		}
		return nil
	})
}

func validPlanSettingsJSON(t *testing.T) string {
	t.Helper()
	zero, five := int64(0), int64(5)
	settings := struct {
		Version            string                    `json:"version"`
		ProjectGuestsKnown bool                      `json:"projectGuestsKnown"`
		Config             facade4datatug.PlanConfig `json:"config"`
	}{
		Version:            "v2026-12-06",
		ProjectGuestsKnown: true,
		Config: facade4datatug.PlanConfig{
			FreeFirstMonthLimits: models4datatug.PlanLimits{Contributors: 1, ProjectGuests: 0, ProtectedProjects: &zero, ProtectedProjectUsers: &zero, AIQuestions: 50, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"},
			FreeLaterMonthLimits: models4datatug.PlanLimits{Contributors: 1, ProjectGuests: 0, ProtectedProjects: &zero, ProtectedProjectUsers: &zero, AIQuestions: 10, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"},
			ProLimits:            models4datatug.PlanLimits{Contributors: 1, ProjectGuests: 5, ProjectContributors: &five, ProtectedProjects: &five, ProtectedProjectUsers: &five, AIQuestions: 500, AIModelClasses: []string{"fast", "reasoning"}, AIPaysFor: "owner"},
			FreeModels:           []facade4datatug.PlanModel{{ID: "m-fast", Class: "fast", Weight: 1, Default: true}},
			ProModels:            []facade4datatug.PlanModel{{ID: "m-fast", Class: "fast", Weight: 1, Default: true}, {ID: "m-reason", Class: "reasoning", Weight: 2}},
			DailyLimit:           100,
			UpgradeURL:           "https://datatug.app/pricing",
		},
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestConfigReadinessAndTestProfile(t *testing.T) {
	t.Setenv(AccountCheckoutArmEnv, "") // the retired arm has no say
	t.Setenv(AccountPlansEnv, "")
	if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessPlanAllowlistMissing {
		t.Fatalf("missing allowlist = %q", got)
	}
	t.Setenv(AccountPlansEnv, "invalid-plan")
	if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessPlanAllowlistInvalid {
		t.Fatalf("invalid allowlist = %q", got)
	}
	if len(EnabledProPlans("invalid-plan")) != 0 || len(EnabledProPlans("")) != 0 {
		t.Fatal("EnabledProPlans accepted invalid input")
	}
	if len(EnabledProPlans(ProMonthlyPlanID+", "+ProAnnualPlanID)) != 2 {
		t.Fatal("EnabledProPlans did not parse both plans")
	}
	if ReviewedCheckoutSettings(nil) {
		t.Fatal("empty plans accepted")
	}
	t.Setenv(AccountPlansEnv, ProMonthlyPlanID+","+ProAnnualPlanID)
	t.Setenv(host4datatug.PlanSettingsEnv, "")
	if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessPlanSettingsMissing {
		t.Fatalf("missing settings = %q", got)
	}
	t.Setenv(host4datatug.PlanSettingsEnv, "{bad-json")
	if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessPlanSettingsInvalid {
		t.Fatalf("invalid settings = %q", got)
	}
	t.Setenv(host4datatug.PlanSettingsEnv, `{"projectGuestsKnown":true}`)
	if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessPlanSettingsUnversioned {
		t.Fatalf("unversioned settings = %q", got)
	}
	t.Setenv(host4datatug.PlanSettingsEnv, `{"version":"v1","projectGuestsKnown":true}`)
	if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessPlanConfigInvalid {
		t.Fatalf("invalid config = %q", got)
	}

	// Catalogue mismatch cases
	t.Setenv(host4datatug.PlanSettingsEnv, validPlanSettingsJSON(t))
	if got := reviewedCheckoutSettingsReason(map[string]bool{"nonexistent-plan": true}); got != ProCheckoutReadinessCataloguePolicyMismatch {
		t.Fatalf("unknown plan = %q", got)
	}
	if got := reviewedCheckoutSettingsReason(map[string]bool{"datatug-team-monthly": true}); got != ProCheckoutReadinessCataloguePolicyMismatch {
		t.Fatalf("plan without protected grants = %q", got)
	}
	// Mismatched AIQuestions against catalogue
	zero, five := int64(0), int64(5)
	mismatchSettings, _ := json.Marshal(struct {
		Version            string                    `json:"version"`
		ProjectGuestsKnown bool                      `json:"projectGuestsKnown"`
		Config             facade4datatug.PlanConfig `json:"config"`
	}{
		Version: "v1", ProjectGuestsKnown: true,
		Config: facade4datatug.PlanConfig{
			FreeFirstMonthLimits: models4datatug.PlanLimits{Contributors: 1, ProtectedProjects: &zero, ProtectedProjectUsers: &zero, AIQuestions: 50, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"},
			FreeLaterMonthLimits: models4datatug.PlanLimits{Contributors: 1, ProtectedProjects: &zero, ProtectedProjectUsers: &zero, AIQuestions: 10, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"},
			ProLimits:            models4datatug.PlanLimits{Contributors: 1, ProjectContributors: &five, ProtectedProjects: &five, ProtectedProjectUsers: &five, AIQuestions: 999, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"},
			FreeModels:           []facade4datatug.PlanModel{{ID: "m", Class: "fast", Weight: 1, Default: true}},
			ProModels:            []facade4datatug.PlanModel{{ID: "m", Class: "fast", Weight: 1, Default: true}},
			DailyLimit:           100, UpgradeURL: "https://datatug.app/pricing",
		},
	})
	t.Setenv(host4datatug.PlanSettingsEnv, string(mismatchSettings))
	if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessCataloguePolicyMismatch {
		t.Fatalf("mismatched grants = %q", got)
	}

	// A valid allowlist and plan settings are all that LIVE readiness needs.
	t.Setenv(host4datatug.PlanSettingsEnv, validPlanSettingsJSON(t))
	if got := DataTugProCheckoutReadiness(); got != ProCheckoutReadinessReady {
		t.Fatalf("valid configuration = %q", got)
	}
	if !ReviewedCheckoutSettings(map[string]bool{ProMonthlyPlanID: true}) {
		t.Fatal("ReviewedCheckoutSettings false for valid settings")
	}
	limits, version, err := defaultResolveProLimits(ProMonthlyPlanID)
	if err != nil || version != "v2026-12-06" || limits.AIQuestions != 500 || *limits.ProtectedProjects != 5 {
		t.Fatalf("defaultResolveProLimits = %+v %q %v", limits, version, err)
	}
	if _, _, err := defaultResolveProLimits("bad-plan"); !errors.Is(err, facade4datatug.ErrPlanEffectUnproved) {
		t.Fatalf("bad plan defaultResolveProLimits = %v", err)
	}
	t.Setenv(host4datatug.PlanSettingsEnv, "")
	if _, _, err := defaultResolveProLimits(ProMonthlyPlanID); !errors.Is(err, facade4datatug.ErrPlanEffectUnproved) {
		t.Fatalf("missing settings defaultResolveProLimits = %v", err)
	}

	// TestProfile helpers & TestBuyerAuthenticator
	t.Setenv(TestPreviewEnv, "1")
	t.Setenv(TestBuyerEnv, "uid-allowed")
	if !TestPreviewEnabled() || TestPreviewBuyerUID() != "uid-allowed" || len(TestPreviewProPlanIDs()) != 2 {
		t.Fatal("TestPreview helpers mismatch")
	}
	auth := TestBuyerAuthenticator{
		Delegate: fakeCheckoutAuth{id: "uid-allowed"},
		UID:      "uid-allowed",
	}
	if buyer, err := auth.AuthenticateCheckout(context.Background(), "tok"); err != nil || buyer.UserID != "uid-allowed" {
		t.Fatalf("allowed buyer: %+v %v", buyer, err)
	}
	auth.Delegate = fakeCheckoutAuth{id: "uid-other"}
	if _, err := auth.AuthenticateCheckout(context.Background(), "tok"); err == nil {
		t.Fatal("foreign buyer allowed")
	}
	if _, err := (TestBuyerAuthenticator{}).AuthenticateCheckout(context.Background(), "tok"); err == nil {
		t.Fatal("empty TestBuyerAuthenticator allowed")
	}
}

type fakeCheckoutAuth struct {
	id  string
	err error
}

func (f fakeCheckoutAuth) AuthenticateCheckout(context.Context, string) (subscriptions.BuyerIdentity, error) {
	return subscriptions.BuyerIdentity{UserID: f.id}, f.err
}
