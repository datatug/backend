// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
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
