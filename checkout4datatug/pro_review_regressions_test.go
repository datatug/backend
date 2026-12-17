// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/checkoutswitch/checkoutswitchtest"
	"github.com/sneat-co/paymentus/backend/exactlyonce"
	"github.com/sneat-co/paymentus/backend/moneymodule"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/stripesubs"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestProProviderEvidenceDefersUntilCorrectedRedelivery(t *testing.T) {
	for _, scenario := range []string{"refund-total", "missing-dispute", "foreign-dispute-movement"} {
		t.Run(scenario, func(t *testing.T) {
			r := newProRig(t, true)
			_, _, pi := startAndActivatePro(t, r, "evidence", ProMonthlyPlanID, 1900)
			before, _ := r.readPlan(t, proTestSpace)
			refund := moneymodule.Refund{ID: "re_evidence", Status: moneymodule.RefundSucceeded, Amount: 1900}
			dispute := moneymodule.Dispute{ID: "dp_evidence", Status: "lost", Amount: 1900, Currency: "EUR",
				BalanceTransactions: []moneymodule.DisputeBalanceTransaction{{ID: "txn_evidence", Amount: -1900, Currency: "EUR"}}}
			typ := "charge.dispute.closed"
			obj := map[string]any{"id": dispute.ID, "object": "dispute", "payment_intent": pi, "status": dispute.Status}
			payment := r.fake.payments[pi]
			switch scenario {
			case "refund-total":
				typ = "refund.created"
				obj = map[string]any{"id": refund.ID, "object": "refund", "payment_intent": pi, "status": refund.Status}
				r.fake.setRefund(pi, refund)
				payment.ChargeRefunded = new(int64) // Charge expansion has not caught up with the refund list.
			case "missing-dispute":
				payment.ChargeDisputed = true // Independent charge evidence cannot be erased by an empty list.
			case "foreign-dispute-movement":
				foreign := dispute
				foreign.BalanceTransactions = []moneymodule.DisputeBalanceTransaction{{ID: "txn_evidence", Amount: -1900, Currency: "USD"}}
				r.fake.setDispute(pi, foreign)
			}
			r.fake.payments[pi] = payment
			const eventID = "evt_pro_evidence"
			if res, err := r.dispatchObj(t, eventID, typ, obj); !errors.Is(err, exactlyonce.ErrRefetch) {
				t.Fatalf("incomplete evidence accepted: %+v %v", res, err)
			}
			if plan, _ := r.readPlan(t, proTestSpace); !reflect.DeepEqual(plan, before) {
				t.Fatalf("incomplete evidence changed Pro: before=%+v after=%+v", before, plan)
			}

			// Retry the same delivery after independent provider evidence catches up.
			if scenario == "refund-total" {
				payment.ChargeRefunded = &refund.Amount
				r.fake.payments[pi] = payment
			} else {
				r.fake.setDispute(pi, dispute)
			}
			if res, err := r.dispatchObj(t, eventID, typ, obj); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
				t.Fatalf("corrected redelivery: %+v %v", res, err)
			}
			after, _ := r.readPlan(t, proTestSpace)
			if after.Plan != "free" || after.Status != "ended" || after.EndedReason != "refunded" {
				t.Fatalf("verified full reversal did not end Pro: %+v", after)
			}
			if res, err := r.dispatchObj(t, eventID, typ, obj); err != nil || res.Outcome != exactlyonce.OutcomeDuplicate {
				t.Fatalf("repeated corrected delivery: %+v %v", res, err)
			}
			if plan, _ := r.readPlan(t, proTestSpace); !reflect.DeepEqual(plan, after) {
				t.Fatalf("duplicate rewrote plan: before=%+v after=%+v", after, plan)
			}
		})
	}
}

// TestSupersededSubscriptionCannotOverwriteReplacement proves Review Blocker 1:
// a delayed/retried Stripe webhook for old canceled sub_1 arriving with a newer
// ObservedAt than replacement active sub_2 never overwrites sub_2, plan/current,
// or PlanApplication, and advancing to a newer subscription clears old
// PaidUntil/Limits/LimitsVersion before the replacement is paid.
func TestSupersededSubscriptionCannotOverwriteReplacement(t *testing.T) {
	r := newProRig(t, true)

	// 12:00:00 — Ann buys Pro Monthly (start_1, sub_1, €19.00/mo).
	sub1, _, _ := startAndActivatePro(t, r, "start_1", ProMonthlyPlanID, 1900)

	// 13:00:00 — sub_1 is canceled -> free/ended/canceled.
	r.clock.advance(time.Hour)
	s1 := r.fake.subs[sub1]
	s1.Status = "canceled"
	r.fake.setSub(s1)
	if res, err := r.dispatchObj(t, "", "customer.subscription.deleted", map[string]any{
		"id": sub1, "metadata": proOwnerMeta(proTestSpace, "start_1"),
	}); err != nil || res.RecordOutcome != "applied" {
		t.Fatalf("cancel sub1: %+v %v", res, err)
	}
	if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "free" || plan.Status != "ended" || plan.EndedReason != "canceled" {
		t.Fatalf("plan after sub1 cancel = %+v", plan)
	}

	// 13:05:00 — Ann starts replacement Pro Annual (start_2, sub_2, €190.00/yr).
	// Verify incomplete sub_2 clears sub_1's PaidUntil/Limits/LimitsVersion and
	// does NOT grant Pro early.
	r.clock.advance(5 * time.Minute)
	sub2, inv2, _ := startAndActivatePro(t, r, "start_2", ProAnnualPlanID, 19000)
	subAfter2, ok := r.readSub(t, proTestSpace)
	if !ok || subAfter2.SubscriptionID != sub2 || subAfter2.Generation != 2 || subAfter2.Period != "year" || subAfter2.StripeStatus != "active" {
		t.Fatalf("sub after sub2 paid = %+v", subAfter2)
	}
	planAfter2, _ := r.readPlan(t, proTestSpace)
	appAfter2, appOK := r.readPlanApp(t, proTestSpace)
	if !appOK || appAfter2.OwnerSubscriptionID != sub2 || appAfter2.LastProPlanID != ProAnnualPlanID || appAfter2.LastProPaidServiceProofID != inv2 {
		t.Fatalf("PlanApplication after sub2 paid = %+v (ok=%v)", appAfter2, appOK)
	}

	// 13:06:00 — Delayed webhook for old sub_1 arrives with ObservedAt > sub_2.StripeObservedAt!
	r.clock.advance(time.Minute)
	for _, evType := range []string{"customer.subscription.updated", "customer.subscription.deleted"} {
		res, err := r.dispatchObj(t, "", evType, map[string]any{
			"id": sub1, "metadata": proOwnerMeta(proTestSpace, "start_1"),
		})
		if err != nil || res.RecordOutcome != "superseded" {
			t.Fatalf("delayed sub1 %s = %+v %v, want superseded", evType, res, err)
		}
	}

	// Also prove a non-active subscription from a newer start cannot wipe out active sub_2.
	r.clock.advance(time.Minute)
	if _, err := r.pro.SaveCard(t.Context(), proCardRequest("start_3", true)); !errors.Is(err, ErrProAlreadySubscribed) {
		t.Fatalf("SaveCard while active: %v", err)
	}
	// Model a conflicting start saved by the previous checkout implementation.
	legacy := models4datatug.ProStart{V: 1, SpaceID: proTestSpace, Ref: "start_3", Live: true,
		BuyerID: proTestBuyer, PlanID: ProMonthlyPlanID, Period: "month", CreatedAt: r.clock.now()}
	if err := r.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProStartKey(proTestSpace, legacy.Ref), &legacy))
	}); err != nil {
		t.Fatal(err)
	}
	r.fake.setSub(stripeplumbing.Subscription{
		ID: "sub_3_incomplete", Status: "incomplete", Live: true, Metadata: proOwnerMeta(proTestSpace, "start_3"),
	})
	if res, err := r.dispatchObj(t, "", "customer.subscription.created", map[string]any{
		"id": "sub_3_incomplete", "metadata": proOwnerMeta(proTestSpace, "start_3"),
	}); err != nil || res.RecordOutcome != "superseded" {
		t.Fatalf("incomplete sub_3 while sub_2 active = %+v %v, want superseded", res, err)
	}

	// Verify sub_2, plan/current, and PlanApplication were completely untouched.
	subNow, _ := r.readSub(t, proTestSpace)
	planNow, _ := r.readPlan(t, proTestSpace)
	appNow, _ := r.readPlanApp(t, proTestSpace)
	if subNow.SubscriptionID != sub2 || subNow.Generation != 2 || subNow.Revision != subAfter2.Revision || subNow.Period != "year" {
		t.Fatalf("sub2 mutated by superseded event: got %+v, want %+v", subNow, subAfter2)
	}
	if planNow.Plan != "pro" || planNow.Status != "active" || planNow.Period != "year" || !planNow.UpdatedAt.Equal(*planAfter2.UpdatedAt) {
		t.Fatalf("plan2 mutated by superseded event: got %+v, want %+v", planNow, planAfter2)
	}
	if appNow.OwnerSubscriptionID != sub2 || appNow.SubscriptionRevision != appAfter2.SubscriptionRevision {
		t.Fatalf("PlanApplication mutated by superseded event: got %+v, want %+v", appNow, appAfter2)
	}
}

// TestPerInvoiceReversalIsolationAndMonth2Renewal proves Review Blocker 2:
//   - Scenario A: Month 1 full refund ends plan, then Month 2 invoice.paid on
//     the same subscription restores Pro immediately (never locked on free/ended).
//   - Scenario B: Late full refund of Month 1 after Month 2 is paid does NOT
//     revoke Month 2 access; full refund of Month 2 DOES end access.
//   - Out-of-order: Refund of Month 2 arriving before Month 2 invoice.paid does
//     not revoke Month 1, and takes effect as soon as Month 2 invoice.paid lands.
func TestPerInvoiceReversalIsolationAndMonth2Renewal(t *testing.T) {
	// Scenario A: Month 1 refund -> Month 2 renewal restores Pro on same sub_1.
	t.Run("month1-refund-then-month2-paid-restores", func(t *testing.T) {
		r := newProRig(t, true)
		subID, _, pi1 := startAndActivatePro(t, r, "start_m1", ProMonthlyPlanID, 1900)

		// Jan 5: Full refund of Month 1 (pi1 -> in_start_m1) ends Pro.
		r.clock.advance(4 * 24 * time.Hour)
		r.fake.setRefund(pi1, moneymodule.Refund{ID: "re_m1_full", Status: moneymodule.RefundSucceeded, Amount: 1900})
		if res, err := r.dispatchObj(t, "", "refund.created", map[string]any{
			"id": "re_m1_full", "object": "refund", "payment_intent": pi1, "status": "succeeded",
		}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
			t.Fatalf("month1 full refund: %+v %v", res, err)
		}
		if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "free" || plan.Status != "ended" || plan.EndedReason != "refunded" {
			t.Fatalf("plan after month1 full refund = %+v", plan)
		}

		// Feb 1: Stripe auto-renews Month 2 (in_m2, pi_m2, €19.00) on SAME subID.
		r.clock.advance(27 * 24 * time.Hour)
		periodEnd2 := r.clock.now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
		sub := r.fake.subs[subID]
		sub.Status = "active"
		sub.CurrentPeriodStart = r.clock.now().UTC().Truncate(time.Second)
		sub.CurrentPeriodEnd = periodEnd2
		sub.LatestInvoice = "in_m2"
		r.fake.setSub(sub)
		r.fake.invoices["in_m2"] = stripeplumbing.SubscriptionInvoice{
			ID: "in_m2", Subscription: subID, Status: "paid", BillingReason: "subscription_cycle",
			Currency: "EUR", AmountDue: 1900, AmountPaid: 1900,
			PeriodStart: sub.CurrentPeriodStart, PeriodEnd: periodEnd2,
			OwnerMetadata: proOwnerMeta(proTestSpace, "start_m1"),
		}
		r.fake.payments["pi_m2"] = moneymodule.Payment{ID: "pi_m2", Captured: 1900, Currency: "EUR", Live: true, LatestCharge: "ch_m2"}
		r.fake.piInvoices["pi_m2"] = []string{"in_m2"}

		if res, err := r.dispatchObj(t, "", "invoice.paid", map[string]any{
			"id": "in_m2",
			"parent": map[string]any{
				"subscription_details": map[string]any{"subscription": subID, "metadata": proOwnerMeta(proTestSpace, "start_m1")},
			},
		}); err != nil || res.RecordOutcome != "applied" {
			t.Fatalf("month2 invoice.paid: %+v %v", res, err)
		}
		plan, _ := r.readPlan(t, proTestSpace)
		if plan.Plan != "pro" || plan.Status != "active" || plan.EndedReason != "" || plan.Limits == nil || plan.Limits.AIQuestions != 500 {
			t.Fatalf("month2 renewal did not restore Pro: %+v", plan)
		}
		app, ok := r.readPlanApp(t, proTestSpace)
		if !ok || app.LastProPaidServiceProofID != "in_m2" || app.LastProProtectedProjects != 5 {
			t.Fatalf("month2 PlanApplication = %+v (ok=%v)", app, ok)
		}
	})

	// Scenario B: Month 1 paid -> Month 2 paid -> late Month 1 full refund keeps Month 2 active; Month 2 full refund ends it.
	t.Run("late-month1-refund-keeps-month2-active", func(t *testing.T) {
		r := newProRig(t, true)
		subID, _, pi1 := startAndActivatePro(t, r, "start_b1", ProMonthlyPlanID, 1900)

		// Feb 1: Month 2 paid (in_b2, pi_b2).
		r.clock.advance(30 * 24 * time.Hour)
		periodEnd2 := r.clock.now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
		sub := r.fake.subs[subID]
		sub.Status = "active"
		sub.CurrentPeriodStart = r.clock.now().UTC().Truncate(time.Second)
		sub.CurrentPeriodEnd = periodEnd2
		sub.LatestInvoice = "in_b2"
		r.fake.setSub(sub)
		r.fake.invoices["in_b2"] = stripeplumbing.SubscriptionInvoice{
			ID: "in_b2", Subscription: subID, Status: "paid", BillingReason: "subscription_cycle",
			Currency: "EUR", AmountDue: 1900, AmountPaid: 1900,
			PeriodStart: sub.CurrentPeriodStart, PeriodEnd: periodEnd2,
			OwnerMetadata: proOwnerMeta(proTestSpace, "start_b1"),
		}
		r.fake.payments["pi_b2"] = moneymodule.Payment{ID: "pi_b2", Captured: 1900, Currency: "EUR", Live: true, LatestCharge: "ch_b2"}
		r.fake.piInvoices["pi_b2"] = []string{"in_b2"}

		if res, err := r.dispatchObj(t, "", "invoice.paid", map[string]any{
			"id": "in_b2",
			"parent": map[string]any{
				"subscription_details": map[string]any{"subscription": subID, "metadata": proOwnerMeta(proTestSpace, "start_b1")},
			},
		}); err != nil || res.RecordOutcome != "applied" {
			t.Fatalf("month2 paid: %+v %v", res, err)
		}

		// Feb 5: Late full refund on Month 1 (pi1 -> in_start_b1) must NOT end paid Month 2!
		r.clock.advance(4 * 24 * time.Hour)
		r.fake.setRefund(pi1, moneymodule.Refund{ID: "re_late_m1", Status: moneymodule.RefundSucceeded, Amount: 1900})
		if res, err := r.dispatchObj(t, "", "refund.created", map[string]any{
			"id": "re_late_m1", "object": "refund", "payment_intent": pi1, "status": "succeeded",
		}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
			t.Fatalf("late month1 refund: %+v %v", res, err)
		}
		if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "pro" || plan.Status != "active" {
			t.Fatalf("late month1 refund wrongly ended paid month2: %+v", plan)
		}

		// Now full refund on Month 2 (pi_b2 -> in_b2) DOES end Month 2!
		r.clock.advance(time.Hour)
		r.fake.setRefund("pi_b2", moneymodule.Refund{ID: "re_m2_full", Status: moneymodule.RefundSucceeded, Amount: 1900})
		if res, err := r.dispatchObj(t, "", "refund.created", map[string]any{
			"id": "re_m2_full", "object": "refund", "payment_intent": "pi_b2", "status": "succeeded",
		}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
			t.Fatalf("month2 full refund: %+v %v", res, err)
		}
		if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "free" || plan.Status != "ended" || plan.EndedReason != "refunded" {
			t.Fatalf("month2 full refund did not end plan: %+v", plan)
		}
	})

	// A subscription update can name Month 2 on either side of its refund.
	// Month 1 still has a paid day left. Only invoice.paid can move its proof.
	for _, before := range []bool{false, true} {
		order := "refund-first"
		if before {
			order = "update-first"
		}
		t.Run("out-of-order-month2-refund-before-paid/"+order, func(t *testing.T) {
			r := newProRig(t, true)
			subID, first, _ := startAndActivatePro(t, r, "start_ooo", ProMonthlyPlanID, 1900)
			r.clock.advance(29 * 24 * time.Hour)
			b := proRenewal(r.fake.invoices[first], "in_ooo2")
			r.fake.invoices[b.ID] = b
			r.currentCycle(b)
			assertMonthOne := func() {
				t.Helper()
				plan, _ := r.readPlan(t, proTestSpace)
				app, _ := r.readPlanApp(t, proTestSpace)
				if plan.Plan != "pro" || plan.Status != "active" || plan.PaidUntil == nil ||
					!plan.PaidUntil.Equal(b.PeriodStart) || app.LastProPaidServiceProofID != first {
					t.Fatalf("month 2 refund affected month 1: %+v proof=%q", plan, app.LastProPaidServiceProofID)
				}
			}
			update := func() {
				t.Helper()
				if res, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
					"id": subID, "metadata": b.OwnerMetadata,
				}); err != nil || res.RecordOutcome != "applied" {
					t.Fatalf("month 2 update: %+v %v", res, err)
				}
				assertMonthOne()
			}
			if before {
				update()
			}
			r.refundRenewal(t, b.ID)
			assertMonthOne()
			update()

			// Month 2 invoice.paid must now see the existing reversal.
			r.clock.advance(time.Minute)
			if res, err := r.dispatchObj(t, "", "invoice.paid", map[string]any{
				"id": b.ID,
				"parent": map[string]any{
					"subscription_details": map[string]any{"subscription": subID, "metadata": b.OwnerMetadata},
				},
			}); err != nil || res.RecordOutcome != "applied" {
				t.Fatalf("month 2 paid: %+v %v", res, err)
			}
			if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "free" || plan.Status != "ended" || plan.EndedReason != "refunded" {
				t.Fatalf("paid month 2 ignored earlier reversal: %+v", plan)
			}
		})
	}
}

// TestOpenDisputeDoesNotUndoFullRefund proves Review Blocker 3:
// once a payment is 100% refunded (1900/1900), a subsequent open inquiry or
// early-fraud-warning dispute (warning_needs_response / needs_response) MUST
// keep the plan ended and never re-activate Pro for free.
func TestOpenDisputeDoesNotUndoFullRefund(t *testing.T) {
	r := newProRig(t, true)
	_, _, piID := startAndActivatePro(t, r, "start_warn", ProMonthlyPlanID, 1900)

	// Full refund ends Pro.
	r.clock.advance(time.Minute)
	r.fake.setRefund(piID, moneymodule.Refund{ID: "re_full_warn", Status: moneymodule.RefundSucceeded, Amount: 1900})
	if res, err := r.dispatchObj(t, "", "refund.created", map[string]any{
		"id": "re_full_warn", "object": "refund", "payment_intent": piID, "status": "succeeded",
	}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
		t.Fatalf("full refund: %+v %v", res, err)
	}
	if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "free" || plan.Status != "ended" || plan.EndedReason != "refunded" {
		t.Fatalf("plan after full refund = %+v", plan)
	}

	// Two days later: inquiry/warning dispute opens (status=warning_needs_response, balance_transactions=[]).
	r.clock.advance(48 * time.Hour)
	r.fake.setDispute(piID, moneymodule.Dispute{
		ID: "dp_warn_1", Status: "warning_needs_response", Amount: 1900, Currency: "EUR",
	})
	if res, err := r.dispatchObj(t, "", "charge.dispute.created", map[string]any{
		"id": "dp_warn_1", "object": "dispute", "payment_intent": piID, "status": "warning_needs_response",
	}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
		t.Fatalf("warning dispute: %+v %v", res, err)
	}
	if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "free" || plan.Status != "ended" || plan.EndedReason != "refunded" {
		t.Fatalf("open inquiry dispute re-activated fully refunded Pro plan: %+v", plan)
	}

	// Regular open dispute (status=needs_response) on top of full refund also stays ended.
	r.clock.advance(time.Hour)
	r.fake.setDispute(piID, moneymodule.Dispute{
		ID: "dp_warn_1", Status: "needs_response", Amount: 1900, Currency: "EUR",
	})
	if res, err := r.dispatchObj(t, "", "charge.dispute.updated", map[string]any{
		"id": "dp_warn_1", "object": "dispute", "payment_intent": piID, "status": "needs_response",
	}); err != nil || res.Outcome != exactlyonce.OutcomeProcessed {
		t.Fatalf("needs_response dispute: %+v %v", res, err)
	}
	if plan, _ := r.readPlan(t, proTestSpace); plan.Plan != "free" || plan.Status != "ended" || plan.EndedReason != "refunded" {
		t.Fatalf("needs_response dispute re-activated fully refunded Pro plan: %+v", plan)
	}
}

type e2ePersonalDirectory struct {
	buyer string
	space string
}

func (d e2ePersonalDirectory) PersonalAccount(_ context.Context, userID string) (facade4datatug.PersonalAccount, error) {
	if userID != d.buyer {
		return facade4datatug.PersonalAccount{}, facade4datatug.ErrSharedProjectUnauthorized
	}
	return facade4datatug.PersonalAccount{ID: d.space, Title: "Ann Personal"}, nil
}

func (d e2ePersonalDirectory) ReadPersonalAccount(ctx context.Context, _ dal.ReadTransaction, userID string) (facade4datatug.PersonalAccount, error) {
	return d.PersonalAccount(ctx, userID)
}

type e2ePersonalOwner struct {
	buyer string
	space string
}

func (o e2ePersonalOwner) VerifyPersonalOwner(_ context.Context, _ dal.ReadTransaction, actor, payer string) error {
	if actor != o.buyer || payer != o.space {
		return facade4datatug.ErrSharedProjectUnauthorized
	}
	return nil
}

type e2eCreateAuthority struct{ now func() time.Time }

func (a e2eCreateAuthority) PrepareSharedProjectCreate(_ context.Context, b facade4datatug.SharedProjectCreateBinding) (facade4datatug.PreparedSharedProjectCreate, error) {
	return facade4datatug.PreparedSharedProjectCreate{Binding: b, IssuedAt: a.now().UTC(), Validator: a}, nil
}

func (e2eCreateAuthority) ValidateSharedProjectCreateInTransaction(context.Context, dal.ReadwriteTransaction, facade4datatug.SharedProjectCreateBinding, time.Time) error {
	return nil
}

type e2eIDGen struct{ n int }

func (g *e2eIDGen) NewID(context.Context) (string, error) {
	g.n++
	return fmt.Sprintf("proj-%d", g.n), nil
}

type e2ePlanClock struct{ now func() time.Time }

func (c e2ePlanClock) Now() time.Time { return c.now() }

type e2eReadinessOwner struct {
	facade4datatug.PlanEffectOwnerPort
	owner interface {
		ReadOwner(context.Context, dal.ReadTransaction, string, string, string) (facade4datatug.PlanOwnerFence, error)
	}
}

func (o e2eReadinessOwner) ReadOwner(ctx context.Context, tx dal.ReadTransaction, mode, family, account string) (facade4datatug.PlanOwnerFence, error) {
	return o.owner.ReadOwner(ctx, tx, mode, family, account)
}

type e2eProjectContact struct {
	contract4linkage.WithRelatedAndIDs
	UserID string `json:"userID,omitempty" firestore:"userID,omitempty"`
	Active bool   `json:"active" firestore:"active"`
}

type e2eProjectContactPort struct{}

func (e2eProjectContactPort) ReadCurrentProjectContact(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (facade4datatug.ProjectContactState, error) {
	r, _ := models4datatug.NewProjectContactLinkageRecord(ref)
	value := new(e2eProjectContact)
	err := tx.Get(ctx, record.NewRecordWithData(r.Key(), value))
	if record.IsNotFound(err) {
		return facade4datatug.ProjectContactState{Ref: ref}, nil
	}
	return facade4datatug.ProjectContactState{Ref: ref, Exists: err == nil, Active: value.Active, UserID: value.UserID}, err
}

func (e2eProjectContactPort) ResolveProjectOwnerContact(_ context.Context, _ dal.ReadTransaction, b facade4datatug.SharedProjectCreateBinding) (contract4linkage.RelationshipEntityRef, error) {
	return contract4linkage.RelationshipEntityRef{
		SpaceID: coretypes.SpaceID(b.SpaceID),
		ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: "contact-ann"},
	}, nil
}

// TestProBuyerAccessesProtectedProjectAndPurchaseReadiness proves Review Blocker 4
// end-to-end (and runs against the real Firestore emulator via TestDataTugProFirestoreEmulator):
// a buyer who activates Pro via ProProduct (with ZERO hand-seeding of PlanApplication)
// passes BOTH facade4datatug.PurchaseReadiness and facade4datatug.NewPaidSharedProjectService
// protected-project creation via host4datatug.ProjectAccountOwner, loses access on full
// refund, and regains access when the refund fails or Month 2 renews.
func TestProBuyerAccessesProtectedProjectAndPurchaseReadiness(t *testing.T) {
	t.Setenv(host4datatug.PlanSettingsEnv, validPlanSettingsJSON(t))
	settings, err := host4datatug.ReadPlanSettings()
	if err != nil {
		t.Fatalf("ReadPlanSettings: %v", err)
	}

	r := newProRig(t, true)
	// Use defaultResolveProLimits (real host4datatug.ReadPlanSettings) to prove production wiring.
	r.pro.resolveLimits = defaultResolveProLimits

	const projectSpace = "team-space-1"
	// Seed ONLY the protected project quota and owner contact — NEVER hand-seed PlanApplication!
	if err := r.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		q := models4datatug.ProtectedProjectQuota{
			Version: 1, Mode: "live", Product: ProProductID, PayerID: proTestSpace,
			BasisDigest: "verified-complete-empty-inventory", Revision: 1,
		}
		qr, _ := models4datatug.NewProtectedProjectQuotaRecord("live", ProProductID, proTestSpace)
		if err := tx.Set(ctx, record.NewRecordWithData(qr.Key(), &q)); err != nil {
			return err
		}
		contactRef := contract4linkage.RelationshipEntityRef{
			SpaceID: coretypes.SpaceID(projectSpace),
			ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: "contact-ann"},
		}
		cr, _ := models4datatug.NewProjectContactLinkageRecord(contactRef)
		contact := &e2eProjectContact{
			WithRelatedAndIDs: contract4linkage.WithRelatedAndIDs{
				WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}},
			},
			UserID: proTestBuyer,
			Active: true,
		}
		return tx.Set(ctx, record.NewRecordWithData(cr.Key(), contact))
	}); err != nil {
		t.Fatal(err)
	}

	ownerPort := host4datatug.ProjectAccountOwner(r.db)
	readiness := facade4datatug.PurchaseReadiness{
		DB:       r.db,
		Owner:    e2eReadinessOwner{owner: ownerPort},
		Personal: e2ePersonalOwner{buyer: proTestBuyer, space: proTestSpace},
		Config:   host4datatug.PlanConfiguration(),
		Clock:    e2ePlanClock{now: r.clock.now},
	}
	paidSvc, err := facade4datatug.NewPaidSharedProjectService(
		r.db, &e2eIDGen{}, e2eCreateAuthority{now: r.clock.now}, r.clock.now,
		facade4datatug.PaidSharedProjectOptions{
			Version:   settings.Version,
			Mode:      "live",
			Product:   ProProductID,
			Config:    settings.Config,
			Directory: e2ePersonalDirectory{buyer: proTestBuyer, space: proTestSpace},
			Personal:  e2ePersonalOwner{buyer: proTestBuyer, space: proTestSpace},
			Owner:     ownerPort,
			ContactLinks: &facade4datatug.PaidProjectOwnerLinksOptions{
				Roles:    facade4datatug.ProjectRoleCatalog{Version: "1", Roles: []string{"owner", "editor", "viewer"}, OwnerRole: "owner"},
				Owner:    e2eProjectContactPort{},
				Contacts: e2eProjectContactPort{},
			},
		},
	)
	if err != nil {
		t.Fatalf("NewPaidSharedProjectService: %v", err)
	}

	createProtected := func(cmdID, title string) error {
		_, err := paidSvc.Create(context.Background(), facade4datatug.SharedProjectCreateCommand{
			ActorID:   proTestBuyer,
			SpaceID:   projectSpace,
			CommandID: cmdID,
			Title:     title,
		})
		return err
	}

	// 1. Before Pro activation: protected project creation is denied.
	if err := createProtected("op-before", "Before Pro"); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("create before Pro = %v, want ErrSharedProjectUnauthorized", err)
	}

	// 2. Activate Pro via ProProduct (G7 SaveCard -> Ready -> subscription_create -> invoice.paid).
	subID, invID, piID := startAndActivatePro(t, r, "start_e2e", ProMonthlyPlanID, 1900)
	readyReq := facade4datatug.PurchaseReadinessRequest{
		BuyerID: proTestBuyer, Mode: "live", SiteID: "datatug", Family: ProProductID,
		AccountID: proTestSpace, SubscriptionID: subID, QuoteKey: "start_e2e",
		SessionID: "cs_any", PlanID: ProMonthlyPlanID,
	}
	if ready, err := readiness.ReadyForPurchase(context.Background(), readyReq); err != nil || !ready {
		t.Fatalf("ReadyForPurchase after Pro activation = (%v, %v), want (true, nil)", ready, err)
	}
	if err := createProtected("op-active-1", "Protected Project 1"); err != nil {
		t.Fatalf("G7 Pro buyer locked out of protected project creation: %v", err)
	}

	// 3. Full refund ends Pro -> both PurchaseReadiness and protected project creation are denied.
	r.clock.advance(time.Minute)
	r.fake.setRefund(piID, moneymodule.Refund{ID: "re_e2e_full", Status: moneymodule.RefundSucceeded, Amount: 1900})
	if _, err := r.dispatchObj(t, "", "refund.created", map[string]any{
		"id": "re_e2e_full", "object": "refund", "payment_intent": piID, "status": "succeeded",
	}); err != nil {
		t.Fatalf("full refund: %v", err)
	}
	if ready, err := readiness.ReadyForPurchase(context.Background(), readyReq); err != nil || ready {
		t.Fatalf("ReadyForPurchase after full refund = (%v, %v), want (false, nil)", ready, err)
	}
	if err := createProtected("op-refunded", "After Refund"); err == nil {
		t.Fatal("protected project creation succeeded after full refund")
	}

	// 4. Failed refund restores Pro -> both PurchaseReadiness and protected project creation succeed again!
	r.clock.advance(time.Minute)
	r.fake.setRefund(piID, moneymodule.Refund{ID: "re_e2e_full", Status: moneymodule.RefundFailed, Amount: 1900})
	if _, err := r.dispatchObj(t, "", "refund.failed", map[string]any{
		"id": "re_e2e_full", "object": "refund", "payment_intent": piID, "status": "failed",
	}); err != nil {
		t.Fatalf("failed refund: %v", err)
	}
	if ready, err := readiness.ReadyForPurchase(context.Background(), readyReq); err != nil || !ready {
		t.Fatalf("ReadyForPurchase after failed refund = (%v, %v), want (true, nil)", ready, err)
	}
	if err := createProtected("op-restored", "Protected Project 2"); err != nil {
		t.Fatalf("protected project creation after G2 restore failed: %v", err)
	}

	// 5. A live hold still records status and adjustment reversals. Neither
	// can disconnect the existing paid project grant from its owner.
	r.pro.liveReady = false
	unchanged := r.unchangedService(t)
	checkAccess := func(step string) {
		t.Helper()
		unchanged()
		if ready, err := readiness.ReadyForPurchase(t.Context(), readyReq); err != nil || !ready {
			t.Errorf("%s lost purchase readiness: %v, %v", step, ready, err)
		}
		if err := createProtected("op-held-"+step, "Protected after "+step); err != nil {
			t.Errorf("%s blocked protected project creation: %v", step, err)
		}
	}
	adjustment := r.fake.invoices[invID]
	adjustment.ID, adjustment.BillingReason = "in_adjustment", "subscription_update"
	r.fake.invoices[adjustment.ID] = adjustment
	r.currentCycle(adjustment)
	previous, _ := r.readSub(t, proTestSpace)
	r.clock.advance(time.Minute)
	if _, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{"id": subID, "metadata": adjustment.OwnerMetadata}); err != nil {
		t.Fatal(err)
	}
	if current, _ := r.readSub(t, proTestSpace); !current.StripeObservedAt.After(previous.StripeObservedAt) {
		t.Fatal("held status did not advance observation time")
	}
	checkAccess("status")
	r.refundRenewal(t, adjustment.ID)
	if current, _ := r.readSub(t, proTestSpace); current.ReversedPayments["pi_renewal"] != adjustment.ID {
		t.Fatal("held adjustment reversal was not recorded")
	}
	checkAccess("adjustment")
}

type typedNilDB struct{ dal.DB }

// TestReviewMinorFixesAndCostTips covers the non-blocking review bugs and cost tips:
//   - typed-nil dal.DB in AssertSameDB returns ErrDatabaseMismatch without panicking
//   - nil MoneyStripe with custom Disputes is not wrapped into non-nil interface
//   - SaveCard currency fallback to req.Price.Currency, consistency check, IntervalCount preserved
//   - bounded ProProduct.owners cache evicts oldest entries cleanly
//   - currentInvoiceReversed with LatestInvoiceID fallback & buildProPlanApplication proof requirements
func TestReviewMinorFixesAndCostTips(t *testing.T) {
	// Typed-nil dal.DB in AssertSameDB -> ErrDatabaseMismatch (no panic).
	var nilPtr *typedNilDB
	if err := AssertSameDB(nilPtr, nilPtr); !errors.Is(err, ErrDatabaseMismatch) {
		t.Fatalf("typed-nil AssertSameDB = %v, want ErrDatabaseMismatch", err)
	}

	// Nil MoneyStripe with non-nil Disputes fails closed in moneymodule.New instead of wrapping nil.
	db := sneatcoretesting.NewInMemoryTestDB()
	fake := newFakeProStripe(false)
	if _, err := NewProProduct(ProProductConfig{
		PlanDB: db, DispatcherDB: db, Scope: "prod", Switch: checkoutswitchtest.Test,
		Stripe:   func(bool) stripesubs.Stripe { return fake },
		Disputes: moneymodule.StripeDisputes{Stripe: fake},
	}); err == nil || errors.Is(err, stripesubs.ErrConfig) {
		t.Fatalf("nil MoneyStripe with custom Disputes = %v, want moneymodule's refusal", err)
	}

	// SaveCard inline currency fallback, mismatch rejection, interval check, and IntervalCount preservation.
	r := newProRig(t, false)
	usdCheckout, err := r.pro.SaveCard(context.Background(), ProCheckoutRequest{
		SpaceID: proTestSpace, BuyerID: proTestBuyer, Ref: "start_usd", PlanID: ProMonthlyPlanID,
		Price:      stripeplumbing.SubscriptionPrice{Currency: "usd", ProductID: "prod_pro", UnitAmount: 2100, Interval: "month", IntervalCount: 2},
		SuccessURL: "https://datatug.app/ok", RequestID: "req_usd",
	})
	if err != nil || usdCheckout.ID == "" {
		t.Fatalf("inline USD SaveCard: %+v %v", usdCheckout, err)
	}
	if st := r.readStart(t, proTestSpace, "start_usd"); st.Currency != "USD" || st.IntervalCount != 2 {
		t.Fatalf("inline USD start = %+v, want Currency=USD IntervalCount=2", st)
	}
	_ = r.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		terms, err := r.pro.readTerms(ctx, tx, stripesubs.Start{Space: proTestSpace, Ref: "start_usd", Live: false})
		if err != nil || terms.Price.Currency != "USD" || terms.Price.IntervalCount != 2 {
			t.Fatalf("readTerms inline USD = %+v %v", terms, err)
		}
		return nil
	})
	// Inline price with IntervalCount==0 defaults to 1.
	if _, err := r.pro.SaveCard(context.Background(), ProCheckoutRequest{
		SpaceID: proTestSpace, BuyerID: proTestBuyer, Ref: "start_ic0", PlanID: ProMonthlyPlanID,
		Price:      stripeplumbing.SubscriptionPrice{Currency: "EUR", ProductID: "prod_pro", UnitAmount: 1900, Interval: "month"},
		SuccessURL: "https://datatug.app/ok", RequestID: "req_ic0",
	}); err != nil {
		t.Fatalf("inline IntervalCount=0 SaveCard: %v", err)
	}
	// Legacy stored ProStart with IntervalCount==0 still defaults to 1 in readTerms.
	if err := r.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		st := r.readStart(t, proTestSpace, "start_ic0")
		st.IntervalCount = 0
		return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProStartKey(proTestSpace, "start_ic0"), &st))
	}); err != nil {
		t.Fatal(err)
	}
	_ = r.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		terms, err := r.pro.readTerms(ctx, tx, stripesubs.Start{Space: proTestSpace, Ref: "start_ic0", Live: false})
		if err != nil || terms.Price.IntervalCount != 1 {
			t.Fatalf("readTerms IntervalCount=0 fallback = %+v %v", terms, err)
		}
		return nil
	})
	// Reject mismatched Currency or Interval or negative IntervalCount.
	for name, req := range map[string]ProCheckoutRequest{
		"currency mismatch": {
			SpaceID: proTestSpace, BuyerID: proTestBuyer, Ref: "bad_cur", PlanID: ProMonthlyPlanID, Currency: "EUR",
			Price: stripeplumbing.SubscriptionPrice{Currency: "USD", ProductID: "p", UnitAmount: 1900, Interval: "month"}, SuccessURL: "https://x", RequestID: "r1",
		},
		"interval mismatch": {
			SpaceID: proTestSpace, BuyerID: proTestBuyer, Ref: "bad_int", PlanID: ProMonthlyPlanID,
			Price: stripeplumbing.SubscriptionPrice{Currency: "EUR", ProductID: "p", UnitAmount: 1900, Interval: "year"}, SuccessURL: "https://x", RequestID: "r2",
		},
		"negative interval count": {
			SpaceID: proTestSpace, BuyerID: proTestBuyer, Ref: "bad_ic", PlanID: ProMonthlyPlanID,
			Price: stripeplumbing.SubscriptionPrice{Currency: "EUR", ProductID: "p", UnitAmount: 1900, Interval: "month", IntervalCount: -1}, SuccessURL: "https://x", RequestID: "r3",
		},
	} {
		if _, err := r.pro.SaveCard(context.Background(), req); !errors.Is(err, ErrProStartInvalid) {
			t.Errorf("%s: err = %v, want ErrProStartInvalid", name, err)
		}
	}

	// Bounded owner cache eviction + ensureOriginOwner merge behavior.
	r.pro.maxOwners = 2
	r.pro.rememberPayment("pi_c1", proPaymentOwner{SpaceID: "sp1", Ref: "r1", InvoiceID: "in1", Live: true})
	r.pro.recordRefundOut("pi_c1", 500)
	r.pro.ensureOriginOwner("pi_c1", "sp1", "r1", true)
	if got, ok := r.pro.lookupOwner("pi_c1"); !ok || got.InvoiceID != "in1" || got.RefundOut != 500 {
		t.Fatalf("ensureOriginOwner clobbered cached InvoiceID/RefundOut: %+v", got)
	}
	// Merge into empty SpaceID/Ref entry (e.g. if created blank).
	r.pro.rememberPayment("pi_c2", proPaymentOwner{InvoiceID: "in2", RefundOut: 700})
	r.pro.ensureOriginOwner("pi_c2", "sp2", "r2", false)
	if got, ok := r.pro.lookupOwner("pi_c2"); !ok || got.SpaceID != "sp2" || got.Ref != "r2" || got.InvoiceID != "in2" || got.RefundOut != 700 {
		t.Fatalf("ensureOriginOwner merge failed: %+v", got)
	}
	// Adding 3rd entry evicts oldest (pi_c1).
	r.pro.ensureOriginOwner("pi_c3", "sp3", "r3", true)
	if _, ok := r.pro.lookupOwner("pi_c1"); ok {
		t.Fatal("oldest owner cache entry pi_c1 was not evicted")
	}
	if _, ok := r.pro.lookupOwner("pi_c3"); !ok {
		t.Fatal("newest owner cache entry pi_c3 missing")
	}

	// Direct-unit coverage for currentInvoiceReversed LatestInvoiceID fallback and buildProPlanApplication proof requirements.
	if !currentInvoiceReversed(models4datatug.ProSubscription{LatestInvoiceID: "in_latest", ReversedPayments: map[string]string{"pi_1": "in_latest"}}) {
		t.Fatal("currentInvoiceReversed missed LatestInvoiceID fallback")
	}
	five := int64(5)
	proRes := facade4datatug.PlanStateResult{
		Outcome: "write",
		Record:  &models4datatug.PlanRecord{Plan: "pro", Limits: &models4datatug.PlanLimits{ProtectedProjects: &five, ProtectedProjectUsers: &five}},
	}
	if app := buildProPlanApplication(models4datatug.ProSubscription{SubscriptionID: "sub_fb", LatestInvoiceID: "in_fb"}, proRes); app.LastProPaidServiceProofID != "" {
		t.Fatalf("unverified latest invoice used as proof = %q", app.LastProPaidServiceProofID)
	}
	if app := buildProPlanApplication(models4datatug.ProSubscription{SubscriptionID: "sub_fb"}, proRes); app.LastProPaidServiceProofID != "" {
		t.Fatalf("subscription ID used as proof = %q", app.LastProPaidServiceProofID)
	}
}
