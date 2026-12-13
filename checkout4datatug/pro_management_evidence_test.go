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
	r.pro.liveReady = false

	h := managementForRig(r).Handler(managementAuth)
	item := listManagement(t, h, proTestBuyer, "live")[0].(map[string]any)
	require.Equal(t, "check_status", item["status"])
	require.Equal(t, unknownManagementDate, item["paidThroughUTC"])
	require.Equal(t, true, item["canCancel"])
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
