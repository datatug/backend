// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/exactlyonce"
	"github.com/sneat-co/paymentus/backend/moneymodule"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/stretchr/testify/require"
)

const unknownManagementDate = "0001-01-01T00:00:00Z"

func TestProManagementRejectsLegacyPaidThroughWithMatchingIDs(t *testing.T) {
	r := newProRig(t, true)
	_, first, _ := startAndActivatePro(t, r, "manage_legacy_paid", ProMonthlyPlanID, 1900)
	b := proRenewal(r.fake.invoices[first], "in_unpaid")
	r.currentCycle(b)
	r.legacyInvoiceState(t, first, b.PeriodEnd)

	h := managementForRig(r).Handler(managementAuth)
	item := listManagement(t, h, proTestBuyer, "live")[0].(map[string]any)
	require.Equal(t, "check_status", item["status"])
	require.Equal(t, unknownManagementDate, item["paidThroughUTC"])
	require.Equal(t, true, item["canCancel"])
}

func TestProManagementHeldLiveHidesCoherentLegacyPaidThrough(t *testing.T) {
	r := newProRig(t, true)
	_, first, _ := startAndActivatePro(t, r, "manage_coherent_legacy", ProMonthlyPlanID, 1900)
	b := proRenewal(r.fake.invoices[first], "in_unpaid")
	r.currentCycle(b)

	// The prior writer projected B's end onto both records but retained
	// A in both invoice IDs and in the matching application receipt.
	r.legacyInvoiceState(t, first, b.PeriodEnd)
	plan, exists := r.readPlan(t, proTestSpace)
	require.True(t, exists)
	plan.PaidUntil = &b.PeriodEnd
	require.NoError(t, r.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewCurrentPlanKey(proTestSpace), &plan))
	}))
	sub := r.readSubOrZero(t, proTestSpace)
	app, exists := r.readPlanApp(t, proTestSpace)
	require.True(t, exists)
	require.True(t, boundProPeriod(sub))
	require.True(t, matchesProStoredPlanPeriod(sub, plan))
	require.True(t, matchesProStoredApplication(sub, app, "live"))
	require.Equal(t, first, app.LastProPaidServiceProofID)
	require.Equal(t, "2027-02-04", sub.PaidUntil.Format(time.DateOnly))

	r.pro.liveReady = false
	h := managementForRig(r).Handler(managementAuth)
	for _, collection := range []string{"", models4datatug.PlanCollection, models4datatug.PlanApplicationCollection} {
		if collection != "" {
			r.pro.db = proManagementReadFailureDB{DB: r.db, collection: collection}
		}
		item := listManagement(t, h, proTestBuyer, "live")[0].(map[string]any)
		require.Equal(t, "check_status", item["status"])
		require.Equal(t, unknownManagementDate, item["paidThroughUTC"])
		require.Equal(t, unknownManagementDate, item["scheduledEndUTC"])
		require.Equal(t, true, item["canCancel"])
	}
}

func TestProManagementVerifiedCancellationWithoutPaidAccess(t *testing.T) {
	r := newProRig(t, false)
	id, _, _ := startAndActivatePro(t, r, "manage_no_paid_end", ProMonthlyPlanID, 1900)
	r.refundRenewal(t, r.readSubOrZero(t, proTestSpace).LastInvoiceID)
	rewriteManagementSub(t, r, func(s *models4datatug.ProSubscription) { s.PaidUntil = nil })

	h := managementForRig(r).Handler(managementAuth)
	item := listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)
	require.Equal(t, unknownManagementDate, item["paidThroughUTC"])
	require.Equal(t, true, item["canCancel"])

	provider := r.fake.subs[id]
	provider.CancelAtPeriodEnd = true
	provider.CancelAt = time.Time{}
	provider.CurrentPeriodStart = time.Time{}
	r.fake.setSub(provider)
	_, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
		"id": id, "metadata": proOwnerMeta(proTestSpace, "manage_no_paid_end"),
	})
	require.NoError(t, err)
	state := r.readSubOrZero(t, proTestSpace)
	require.NotNil(t, state.EndsAt)
	require.True(t, provider.CurrentPeriodEnd.Equal(*state.EndsAt))
	item = listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)
	require.Equal(t, "cancellation_scheduled", item["status"])
	require.Equal(t, unknownManagementDate, item["paidThroughUTC"])
	require.Equal(t, unknownManagementDate, item["scheduledEndUTC"])
	require.Equal(t, false, item["canCancel"])

	provider.CurrentPeriodStart, provider.CurrentPeriodEnd = time.Time{}, time.Time{}
	r.clock.advance(time.Minute)
	r.fake.setSub(provider)
	_, err = r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
		"id": id, "metadata": provider.Metadata,
	})
	require.NoError(t, err)
	require.Nil(t, r.readSubOrZero(t, proTestSpace).EndsAt)
	item = listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)
	require.Equal(t, "check_status", item["status"])
	require.Equal(t, unknownManagementDate, item["paidThroughUTC"])
	require.Equal(t, unknownManagementDate, item["scheduledEndUTC"])
}

func TestProManagementRequiresCurrentApplicationProof(t *testing.T) {
	r := newProRig(t, false)
	startAndActivatePro(t, r, "manage_paid_receipt", ProMonthlyPlanID, 1900)
	h := managementForRig(r).Handler(managementAuth)
	key := models4datatug.NewPlanApplicationKey("test", ProProductID, proTestSpace)
	app, exists := r.readPlanApp(t, proTestSpace)
	require.True(t, exists)

	app.SubscriptionRevision++
	require.NoError(t, r.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(key, &app))
	}))
	item := listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)
	require.Equal(t, "check_status", item["status"])
	require.Equal(t, unknownManagementDate, item["paidThroughUTC"])

	require.NoError(t, r.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, key)
	}))
	item = listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)
	require.Equal(t, "check_status", item["status"])
	require.Equal(t, unknownManagementDate, item["paidThroughUTC"])
	require.Equal(t, true, item["canCancel"])
}

func TestProManagementCompletedCancellationNeedsVerifiedSchedule(t *testing.T) {
	for _, tc := range []struct {
		name      string
		scheduled bool
	}{
		{name: "verified renewal is still active"},
		{name: "scheduled without a confirmed billing date", scheduled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newProRig(t, false)
			subID, first, _ := startAndActivatePro(t, r, "manage_reconcile", ProMonthlyPlanID, 1900)
			if tc.scheduled {
				r.refundRenewal(t, first)
			}
			h := managementForRig(r).Handler(managementAuth)
			item := listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)
			id := item["accountId"].(string)
			tasks := len(r.queue.list())
			require.Equal(t, "cancellation_resolving", managementResponse(t, cancelManagement(h, proTestBuyer, "test", id), 409)["code"])
			r.runTasks(t)
			require.Len(t, r.fake.updates, 1)
			require.True(t, r.fake.updates[0].CancelAtPeriodEnd)
			completed := r.clock.now()

			// A later provider fact may report renewal still active after
			// an out-of-band reopening, or have no trustworthy billing
			// date for the schedule. Neither case proves cancellation.
			provider := r.fake.subs[subID]
			provider.CancelAtPeriodEnd = tc.scheduled
			provider.CancelAt = time.Time{}
			if tc.scheduled {
				provider.CurrentPeriodStart, provider.CurrentPeriodEnd = time.Time{}, time.Time{}
			}
			r.fake.setSub(provider)
			_, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
				"id": subID, "metadata": proOwnerMeta(proTestSpace, "manage_reconcile"),
			})
			require.NoError(t, err)
			projected := r.readSubOrZero(t, proTestSpace)
			require.True(t, projected.StripeObservedAt.After(completed))
			require.Nil(t, projected.EndsAt)

			item = listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)
			require.Equal(t, unknownManagementDate, item["scheduledEndUTC"])
			if tc.scheduled {
				require.Equal(t, unknownManagementDate, item["paidThroughUTC"])
			}
			for range 2 {
				require.Equal(t, "cancellation_reconciliation_required", managementResponse(t, cancelManagement(h, proTestBuyer, "test", id), 409)["code"])
			}
			require.Len(t, r.queue.list(), tasks+1)
			require.Len(t, r.fake.updates, 1)
		})
	}
}

func TestProManagementQualifiedScheduledAccessEnd(t *testing.T) {
	r := newProRig(t, false)
	id, _, _ := startAndActivatePro(t, r, "manage_proved_end", ProMonthlyPlanID, 1900)
	provider := r.fake.subs[id]
	provider.CancelAtPeriodEnd = true
	r.fake.setSub(provider)
	_, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
		"id": id, "metadata": proOwnerMeta(proTestSpace, "manage_proved_end"),
	})
	require.NoError(t, err)
	item := listManagement(t, managementForRig(r).Handler(managementAuth), proTestBuyer, "test")[0].(map[string]any)
	require.Equal(t, "cancellation_scheduled", item["status"])
	want := provider.CurrentPeriodEnd.UTC().Format(time.RFC3339)
	require.Equal(t, want, item["paidThroughUTC"])
	require.Equal(t, want, item["scheduledEndUTC"])
}

func TestProManagementPreservesVerifiedCancellationWithIncompleteDates(t *testing.T) {
	r := newProRig(t, false)
	subID, invoiceID, _ := startAndActivatePro(t, r, "manage_incomplete_stop", ProMonthlyPlanID, 1900)
	h := managementForRig(r).Handler(managementAuth)
	dispatchUpdate := func(provider stripeplumbing.Subscription) {
		t.Helper()
		r.clock.advance(time.Minute)
		r.fake.setSub(provider)
		_, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
			"id": subID, "metadata": provider.Metadata,
		})
		require.NoError(t, err)
	}
	assertSchedule := func(end, paidThrough time.Time) {
		t.Helper()
		item := listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)
		require.Equal(t, "cancellation_scheduled", item["status"])
		require.Equal(t, false, item["canCancel"])
		require.Equal(t, end.Format(time.RFC3339), item["scheduledEndUTC"])
		require.Equal(t, paidThrough.Format(time.RFC3339), item["paidThroughUTC"])
	}

	provider := r.fake.subs[subID]
	firstEnd := provider.CurrentPeriodEnd
	provider.CancelAtPeriodEnd = true
	dispatchUpdate(provider)
	assertSchedule(firstEnd, firstEnd)

	provider.CurrentPeriodEnd = time.Time{}
	dispatchUpdate(provider)
	assertSchedule(firstEnd, firstEnd)

	provider.CurrentPeriodStart = time.Time{}
	dispatchUpdate(provider)
	assertSchedule(firstEnd, firstEnd)

	// An explicit provider date can change even without period boundaries.
	provider.CancelAt = firstEnd.Add(-time.Hour)
	dispatchUpdate(provider)
	assertSchedule(provider.CancelAt, firstEnd)

	// Stripe can replace the explicit stop with the period end when the
	// subscription snapshot omits the period start.
	provider.CancelAt = time.Time{}
	provider.CurrentPeriodEnd = firstEnd
	dispatchUpdate(provider)
	assertSchedule(firstEnd, firstEnd)

	// A later proved paid term uses its own cancellation date.
	next := proRenewal(r.fake.invoices[invoiceID], "in_manage_renewed")
	r.clock.advance(30 * 24 * time.Hour)
	r.currentCycle(next)
	r.sendProInvoice(t, next)
	assertSchedule(next.PeriodEnd, next.PeriodEnd)

	provider = r.fake.subs[subID]
	provider.CancelAtPeriodEnd = false
	dispatchUpdate(provider)
	item := listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)
	require.Equal(t, "active", item["status"])
	require.Equal(t, true, item["canCancel"])
	require.Equal(t, unknownManagementDate, item["scheduledEndUTC"])
	require.Equal(t, next.PeriodEnd.Format(time.RFC3339), item["paidThroughUTC"])
}

func TestProManagementRefetchesContradictoryCancellationBounds(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		endKnown     bool
	}{
		{name: "start at the previous stop", status: "active"},
		{name: "inverted provider period", status: "active", endKnown: true},
		{name: "trialing with an inverted period", status: "trialing", endKnown: true},
		{name: "past due with an inverted period", status: "past_due", endKnown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newProRig(t, false)
			subID, _, _ := startAndActivatePro(t, r, "manage_conflicting_stop", ProMonthlyPlanID, 1900)
			provider := r.fake.subs[subID]
			firstEnd := provider.CurrentPeriodEnd
			provider.CancelAtPeriodEnd = true
			r.fake.setSub(provider)
			object := map[string]any{"id": subID, "metadata": provider.Metadata}
			_, err := r.dispatchObj(t, "", "customer.subscription.updated", object)
			require.NoError(t, err)
			before := r.readSubOrZero(t, proTestSpace)

			// A past stop cannot supply the end for a period starting at it.
			provider.Status = tc.status
			provider.CurrentPeriodStart = firstEnd
			provider.CurrentPeriodEnd = time.Time{}
			if tc.endKnown {
				provider.CurrentPeriodEnd = firstEnd.Add(-time.Hour)
			}
			r.clock.advance(time.Minute)
			r.fake.setSub(provider)
			const eventID = "evt_manage_conflicting_stop"
			_, err = r.dispatchObj(t, eventID, "customer.subscription.updated", object)
			require.ErrorIs(t, err, exactlyonce.ErrRefetch)
			require.Equal(t, before, r.readSubOrZero(t, proTestSpace))

			// Corrected evidence for the same delivery advances the schedule
			// without extending the independently verified paid term.
			provider.CurrentPeriodEnd = firstEnd.Add(30 * 24 * time.Hour)
			r.fake.setSub(provider)
			_, err = r.dispatchObj(t, eventID, "customer.subscription.updated", object)
			require.NoError(t, err)
			after := r.readSubOrZero(t, proTestSpace)
			require.NotNil(t, after.EndsAt)
			require.True(t, provider.CurrentPeriodEnd.Equal(*after.EndsAt))
			require.Equal(t, before.PaidUntil, after.PaidUntil)
		})
	}
}

func TestProManagementPreservesVerifiedStopAfterPaidTerm(t *testing.T) {
	r := newProRig(t, false)
	subID, _, _ := startAndActivatePro(t, r, "manage_stop_boundary", ProMonthlyPlanID, 1900)
	provider := r.fake.subs[subID]
	end := provider.CurrentPeriodEnd
	provider.CancelAtPeriodEnd = true
	r.fake.setSub(provider)
	object := map[string]any{"id": subID, "metadata": provider.Metadata}
	_, err := r.dispatchObj(t, "", "customer.subscription.updated", object)
	require.NoError(t, err)

	provider.CurrentPeriodStart, provider.CurrentPeriodEnd = time.Time{}, time.Time{}
	r.fake.setSub(provider)
	r.clock.advance(end.Sub(r.clock.now()))
	_, err = r.dispatchObj(t, "", "customer.subscription.updated", object)
	require.NoError(t, err)
	after := r.readSubOrZero(t, proTestSpace)
	require.NotNil(t, after.EndsAt)
	require.True(t, end.Equal(*after.EndsAt))
	plan, exists := r.readPlan(t, proTestSpace)
	require.True(t, exists)
	require.Equal(t, after.EndsAt, plan.EndsAt)
	require.Equal(t, after.PaidUntil, plan.PaidUntil)

	// A fresh start at the stored cutoff contradicts the inferred end.
	provider.CurrentPeriodStart = end
	r.fake.setSub(provider)
	_, err = r.dispatchObj(t, "", "customer.subscription.updated", object)
	require.ErrorIs(t, err, exactlyonce.ErrRefetch)
	require.Equal(t, after, r.readSubOrZero(t, proTestSpace))
}

func TestProManagementHonorsEndedAccessDespiteScheduleConflict(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		endKnown     bool
		delta        time.Duration
	}{
		{name: "canceled with start only", status: "canceled"},
		{name: "canceled with inverted bounds", status: "canceled", endKnown: true, delta: -time.Hour},
		{name: "canceled with equal bounds", status: "canceled", endKnown: true},
		{name: "unpaid with equal bounds", status: "unpaid", endKnown: true},
		{name: "paused with equal bounds", status: "paused", endKnown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newProRig(t, false)
			subID, _, paymentID := startAndActivatePro(t, r, "manage_terminal_stop", ProMonthlyPlanID, 1900)
			provider := r.fake.subs[subID]
			firstEnd := provider.CurrentPeriodEnd
			provider.CancelAtPeriodEnd = true
			r.fake.setSub(provider)
			object := map[string]any{"id": subID, "metadata": provider.Metadata}
			_, err := r.dispatchObj(t, "", "customer.subscription.updated", object)
			require.NoError(t, err)

			const refundID = "re_manage_terminal"
			refund := func(event, status string) {
				t.Helper()
				r.clock.advance(time.Minute)
				r.fake.setRefund(paymentID, moneymodule.Refund{ID: refundID, Status: status, Amount: 1900})
				_, err := r.dispatchObj(t, "", event, map[string]any{
					"id": refundID, "object": "refund", "payment_intent": paymentID, "status": status,
				})
				require.NoError(t, err)
			}
			refund("refund.created", moneymodule.RefundPending)
			require.NotEmpty(t, r.readSubOrZero(t, proTestSpace).ReversedPayments)

			provider.Status = tc.status
			provider.CurrentPeriodStart = firstEnd
			provider.CurrentPeriodEnd = time.Time{}
			if tc.endKnown {
				provider.CurrentPeriodEnd = firstEnd.Add(tc.delta)
			}
			r.clock.advance(time.Minute)
			r.fake.setSub(provider)
			event := "customer.subscription.updated"
			if tc.status == "canceled" {
				event = "customer.subscription.deleted"
			}
			_, err = r.dispatchObj(t, "", event, object)
			require.NoError(t, err)
			stopped := r.readSubOrZero(t, proTestSpace)
			require.Equal(t, tc.status, stopped.StripeStatus)
			require.Nil(t, stopped.EndsAt)

			refund("refund.failed", moneymodule.RefundFailed)
			require.Empty(t, r.readSubOrZero(t, proTestSpace).ReversedPayments)
			plan, exists := r.readPlan(t, proTestSpace)
			require.True(t, exists)
			require.Equal(t, "free", plan.Plan)
			require.Equal(t, "ended", plan.Status)
			require.Equal(t, tc.status, plan.EndedReason)

			if tc.status != "canceled" {
				require.NoError(t, r.db.RunReadonlyTransaction(t.Context(), func(ctx context.Context, tx dal.ReadTransaction) error {
					_, busy, err := proStartOwner(ctx, tx, models4datatug.ProStart{SpaceID: proTestSpace})
					require.True(t, busy, "a resumable provider subscription must still block replacement")
					return err
				}))
				return
			}
			startAndActivatePro(t, r, "manage_after_terminal", ProAnnualPlanID, 19000)
			replacement := r.readSubOrZero(t, proTestSpace)
			require.Equal(t, "manage_after_terminal", replacement.Ref)
			require.Nil(t, replacement.EndsAt)
		})
	}
}

func TestProManagementProjectsIncompleteStatusDespiteScheduleConflict(t *testing.T) {
	for _, status := range []string{"incomplete", "incomplete_expired"} {
		t.Run(status, func(t *testing.T) {
			r := newProRig(t, false)
			sessionID := openProSetup(t, r, "manage_incomplete_conflict")
			require.NoError(t, r.completeProSetup(t, sessionID, "manage_incomplete_conflict"))
			r.runTasks(t)
			require.Len(t, r.fake.subs, 1)
			for id, provider := range r.fake.subs {
				provider.Status = status
				provider.CancelAtPeriodEnd = true
				provider.CurrentPeriodStart, provider.CurrentPeriodEnd = proBaseNow, proBaseNow
				r.fake.setSub(provider)
				_, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
					"id": id, "metadata": provider.Metadata,
				})
				require.NoError(t, err)
			}
			sub := r.readSubOrZero(t, proTestSpace)
			require.Equal(t, status, sub.StripeStatus)
			require.Nil(t, sub.EndsAt)
			require.Nil(t, sub.PaidUntil)
			_, exists := r.readPlan(t, proTestSpace)
			require.False(t, exists, "an incomplete subscription must leave plan access unchanged")
		})
	}
}

func TestProManagementDropsUnprovedStopBeforeRefundRecovery(t *testing.T) {
	for _, tc := range []struct {
		name           string
		explicit       bool
		changedInvoice bool
	}{
		{name: "bound paid period end"},
		{name: "superseded explicit early stop", explicit: true},
		{name: "different provider invoice", changedInvoice: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newProRig(t, false)
			subID, _, paymentID := startAndActivatePro(t, r, "manage_stop_refund", ProMonthlyPlanID, 1900)
			provider := r.fake.subs[subID]
			paidThrough := provider.CurrentPeriodEnd
			earlyStop := paidThrough.Add(-7 * 24 * time.Hour)
			provider.CancelAtPeriodEnd = !tc.explicit
			if tc.explicit {
				provider.CancelAt = earlyStop
			}
			update := func() {
				t.Helper()
				r.clock.advance(time.Minute)
				r.fake.setSub(provider)
				_, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
					"id": subID, "metadata": provider.Metadata,
				})
				require.NoError(t, err)
			}
			update()
			require.NotNil(t, r.readSubOrZero(t, proTestSpace).EndsAt)

			refund := func(event, status string) {
				t.Helper()
				const refundID = "re_manage_stop_refund"
				r.clock.advance(time.Minute)
				r.fake.setRefund(paymentID, moneymodule.Refund{ID: refundID, Status: status, Amount: 1900})
				_, err := r.dispatchObj(t, "", event, map[string]any{
					"id": refundID, "object": "refund", "payment_intent": paymentID, "status": status,
				})
				require.NoError(t, err)
			}
			refund("refund.created", moneymodule.RefundPending)
			plan, exists := r.readPlan(t, proTestSpace)
			require.True(t, exists)
			require.Equal(t, "free", plan.Plan)
			require.NotEmpty(t, r.readSubOrZero(t, proTestSpace).ReversedPayments)

			provider.CancelAt = time.Time{}
			provider.CancelAtPeriodEnd = true
			provider.CurrentPeriodStart, provider.CurrentPeriodEnd = time.Time{}, time.Time{}
			if tc.changedInvoice {
				provider.LatestInvoice = "in_unproved_renewal"
			}
			update()
			r.clock.advance(earlyStop.Add(time.Hour).Sub(r.clock.now()))
			refund("refund.failed", moneymodule.RefundFailed)
			require.Empty(t, r.readSubOrZero(t, proTestSpace).ReversedPayments)

			plan, exists = r.readPlan(t, proTestSpace)
			require.True(t, exists)
			require.Equal(t, "pro", plan.Plan)
			require.NotNil(t, plan.PaidUntil)
			require.True(t, paidThrough.Equal(*plan.PaidUntil))
			if tc.explicit || tc.changedInvoice {
				require.Nil(t, plan.EndsAt)
			} else {
				require.NotNil(t, plan.EndsAt)
				require.True(t, paidThrough.Equal(*plan.EndsAt))
			}
			item := listManagement(t, managementForRig(r).Handler(managementAuth), proTestBuyer, "test")[0].(map[string]any)
			require.Equal(t, paidThrough.Format(time.RFC3339), item["paidThroughUTC"])
		})
	}
}
