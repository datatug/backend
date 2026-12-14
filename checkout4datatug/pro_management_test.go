// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/exactlyonce"
	"github.com/sneat-co/paymentus/backend/stripemeta"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/stripesubs"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/stretchr/testify/require"
)

func managementForRig(r *proRig) ProManagement {
	return ProManagement{
		Product: r.pro, Runner: r.runner,
		PersonalSpace: func(_ context.Context, _ dal.ReadTransaction, buyer string) (string, error) {
			if buyer == "no-personal-space" {
				return "", nil
			}
			// Deliberately resolve the same space for different callers. The
			// DAL reader must also check the subscription's stored payer.
			return proTestSpace, nil
		},
	}
}

func managementAuth(req *http.Request, _ subscriptions.Mode) (string, int, string) {
	buyer := req.Header.Get("Authorization")
	if buyer == "" {
		return "", http.StatusUnauthorized, "sign_in_required"
	}
	return buyer, 0, ""
}

func managementRequest(h http.Handler, method, uri, buyer, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, uri, strings.NewReader(body))
	req.Header.Set("Authorization", buyer)
	h.ServeHTTP(w, req)
	return w
}

func managementResponse(t *testing.T, w *httptest.ResponseRecorder, status int) map[string]any {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body.String())
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var data map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &data))
	return data
}

func listManagement(t *testing.T, h http.Handler, buyer, mode string) []any {
	t.Helper()
	data := managementResponse(t, managementRequest(h, "GET", "/subscriptions?mode="+mode, buyer, ""), 200)
	require.NotContains(t, data, "next")
	return data["items"].([]any)
}

func cancelManagement(h http.Handler, buyer, mode, id string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"mode":%q,"accountId":%q,"confirm":true}`, mode, id)
	return managementRequest(h, "POST", "/subscription/cancel", buyer, body)
}

func TestProManagementLifecycle(t *testing.T) {
	r := newProRig(t, true)
	subID, _, _ := startAndActivatePro(t, r, "manage_paid", ProMonthlyPlanID, 1900)
	sub := r.readSubOrZero(t, proTestSpace)
	r.pro.liveReady = false
	h := managementForRig(r).Handler(managementAuth)
	initialTasks := len(r.queue.list())

	items := listManagement(t, h, proTestBuyer, "live")
	require.Len(t, items, 1)
	item := items[0].(map[string]any)
	id := item["accountId"].(string)
	require.NotEqual(t, proTestSpace, id)
	require.NotContains(t, id, subID)
	require.Equal(t, "check_status", item["status"])
	require.Equal(t, "personal", item["kind"])
	require.Equal(t, proTestSpace, item["spaceID"])
	require.Equal(t, ProMonthlyPlanID, item["planId"])
	require.Equal(t, unknownManagementDate, item["paidThroughUTC"])
	require.Equal(t, "0001-01-01T00:00:00Z", item["firstPaidUTC"])
	require.Equal(t, "0001-01-01T00:00:00Z", item["scheduledEndUTC"])
	require.NotContains(t, item, "sessionId")
	require.Equal(t, false, item["priceConfirmed"])
	require.Equal(t, 0.0, item["regularMinor"])
	require.Equal(t, 0.0, item["renewalMinor"])
	require.Equal(t, 0.0, item["discountPercent"])
	require.Equal(t, false, item["canTransfer"])
	require.Equal(t, true, item["canCancel"])

	require.Empty(t, listManagement(t, h, "other-buyer", "live"))
	require.Empty(t, listManagement(t, h, "no-personal-space", "live"))
	require.Empty(t, listManagement(t, h, proTestBuyer, "test"))
	detailURL := "/subscription?mode=live&account_id=" + id
	require.Equal(t, item, managementResponse(t, managementRequest(h, "GET", detailURL, proTestBuyer, ""), 200))
	require.Equal(t, "not_found", managementResponse(t, managementRequest(h, "GET", detailURL, "other-buyer", ""), 404)["code"])
	require.Equal(t, "not_found", managementResponse(t, cancelManagement(h, "other-buyer", "live", id), 404)["code"])
	require.Equal(t, "not_found", managementResponse(t, cancelManagement(h, proTestBuyer, "test", id), 404)["code"])
	require.Len(t, r.queue.list(), initialTasks)
	require.Equal(t, sub, r.readSubOrZero(t, proTestSpace))

	var requests sync.WaitGroup
	responses := make([]*httptest.ResponseRecorder, 8)
	for i := range responses {
		requests.Go(func() { responses[i] = cancelManagement(h, proTestBuyer, "live", id) })
	}
	requests.Wait()
	for _, response := range responses {
		queued := managementResponse(t, response, 409)
		require.Equal(t, "cancellation_resolving", queued["code"])
	}
	tasks := r.queue.list()
	require.Len(t, tasks, initialTasks+1)
	require.Equal(t, stripesubs.EffectCancel, tasks[initialTasks].Ref.Effect)
	require.Empty(t, r.fake.updates)
	require.Equal(t, sub, r.readSubOrZero(t, proTestSpace))
	// A queued task has no task receipt yet, so detail still omits the code.
	require.Equal(t, item, managementResponse(t, managementRequest(h, "GET", detailURL, proTestBuyer, ""), 200))
	r.runTasks(t)
	require.Len(t, r.fake.updates, 1)
	require.True(t, r.fake.updates[0].CancelAtPeriodEnd)
	require.Equal(t, []any{item}, listManagement(t, h, proTestBuyer, "live"))
	resolving := managementResponse(t, managementRequest(h, "GET", detailURL, proTestBuyer, ""), 200)
	require.Equal(t, "cancellation_reconciliation_required", resolving["cancellationCode"])
	delete(resolving, "cancellationCode")
	require.Equal(t, item, resolving)
	require.Equal(t, "cancellation_reconciliation_required", managementResponse(t, cancelManagement(h, proTestBuyer, "live", id), 409)["code"])

	_, err := r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
		"id": subID, "metadata": proOwnerMeta(proTestSpace, sub.Ref),
	})
	require.NoError(t, err)
	scheduled := managementResponse(t, managementRequest(h, "GET", detailURL, proTestBuyer, ""), 200)
	require.Equal(t, "cancellation_scheduled", scheduled["status"])
	require.Equal(t, unknownManagementDate, scheduled["scheduledEndUTC"])
	require.Equal(t, false, scheduled["canCancel"])
	require.NotContains(t, scheduled, "cancellationCode")
	require.Equal(t, scheduled, managementResponse(t, cancelManagement(h, proTestBuyer, "live", id), 200))
	require.Len(t, r.queue.list(), initialTasks+1)

	ended := r.fake.subs[subID]
	ended.Status = "canceled"
	r.fake.setSub(ended)
	_, err = r.dispatchObj(t, "", "customer.subscription.deleted", map[string]any{
		"id": subID, "metadata": proOwnerMeta(proTestSpace, sub.Ref),
	})
	require.NoError(t, err)
	endedItem := managementResponse(t, managementRequest(h, "GET", detailURL, proTestBuyer, ""), 200)
	require.Equal(t, "ended", endedItem["status"])
	require.NotContains(t, endedItem, "cancellationCode")
	require.Equal(t, "cannot_cancel", managementResponse(t, cancelManagement(h, proTestBuyer, "live", id), 409)["code"])
}

func TestProManagementRejectsReplacement(t *testing.T) {
	r := newProRig(t, false)
	firstID, _, _ := startAndActivatePro(t, r, "manage_old", ProMonthlyPlanID, 1900)
	h := managementForRig(r).Handler(managementAuth)
	old := listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)["accountId"].(string)
	oldSub := r.fake.subs[firstID]
	oldSub.Status = "canceled"
	oldSub.CancelAtPeriodEnd = true
	r.fake.setSub(oldSub)
	_, err := r.dispatchObj(t, "", "customer.subscription.deleted", map[string]any{
		"id": firstID, "metadata": proOwnerMeta(proTestSpace, "manage_old"),
	})
	require.NoError(t, err)
	require.NotNil(t, r.readSubOrZero(t, proTestSpace).EndsAt)
	startAndActivatePro(t, r, "manage_new", ProAnnualPlanID, 19000)
	require.Nil(t, r.readSubOrZero(t, proTestSpace).EndsAt)
	replacement := listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)
	require.NotEqual(t, old, replacement["accountId"])
	require.Equal(t, ProAnnualPlanID, replacement["planId"])

	tasks := len(r.queue.list())
	require.Equal(t, "not_found", managementResponse(t, cancelManagement(h, proTestBuyer, "test", old), 404)["code"])
	require.Len(t, r.queue.list(), tasks)
	require.Empty(t, r.fake.updates)
}

func rewriteManagementSub(t *testing.T, r *proRig, mutate func(*models4datatug.ProSubscription)) {
	t.Helper()
	sub := r.readSubOrZero(t, proTestSpace)
	mutate(&sub)
	require.NoError(t, r.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProSubscriptionKey(proTestSpace, r.live), &sub))
	}))
}

func TestProManagementRequestContract(t *testing.T) {
	h := ProManagement{}.Handler(managementAuth)
	for _, tc := range []struct {
		method, path, body string
		code               string
	}{
		{"GET", "/subscriptions", "", "bad_request"},
		{"GET", "/subscriptions?mode=test;after=invalid", "", "bad_request"},
		{"GET", "/subscriptions?mode=test&mode=live", "", "bad_request"},
		{"GET", "/subscriptions?mode=test&buyer=other", "", "bad_request"},
		{"GET", "/subscriptions?mode=test&after=../bad", "", "bad_request"},
		{"GET", "/subscriptions?mode=prod", "", "unknown_mode"},
		{"GET", "/subscription?mode=test", "", "bad_request"},
		{"POST", "/subscription/cancel?mode=test", "{}", "bad_request"},
		{"POST", "/subscription/cancel?", "{}", "bad_request"},
		{"POST", "/subscription/cancel", "[1]", "bad_request"},
		{"POST", "/subscription/cancel", "{:", "bad_request"},
		{"POST", "/subscription/cancel", "{", "bad_request"},
		{"POST", "/subscription/cancel", `{"mode":"test"`, "bad_request"},
		{"POST", "/subscription/cancel", `{"mode":"test","confirm":"true","accountId":"id"}`, "bad_request"},
		{"POST", "/subscription/cancel", `{"Mode":"test","confirm":true,"accountId":"id"}`, "bad_request"},
		{"POST", "/subscription/cancel", `{"mode":"test","confirm":false,"confirm":true,"accountId":"id"}`, "bad_request"},
		{"POST", "/subscription/cancel", `{"mode":"live","mode":"test","confirm":true,"accountId":"id"}`, "bad_request"},
		{"POST", "/subscription/cancel", `{"mode":"test","confirm":true,"accountId":"id","spaceID":"victim"}`, "bad_request"},
		{"POST", "/subscription/cancel", `{"mode":"test","accountId":"id"}`, "bad_request"},
		{"POST", "/subscription/cancel", `{"mode":"test","confirm":true,"accountId":""}`, "bad_request"},
		{"POST", "/subscription/cancel", `{"mode":"test","confirm":false,"accountId":"id"}`, "bad_request"},
		{"POST", "/subscription/cancel", `{"mode":"test","confirm":true,"accountId":"id"} {}`, "bad_request"},
		{"POST", "/subscription/cancel", `{"mode":"test","confirm":true,"accountId":"id"}` + strings.Repeat(" ", maxProManagementBody), "bad_request"},
	} {
		t.Run(tc.method+tc.path+tc.body[:min(len(tc.body), 65)], func(t *testing.T) {
			require.Equal(t, tc.code, managementResponse(t, managementRequest(h, tc.method, tc.path, proTestBuyer, tc.body), 400)["code"])
		})
	}

	body := `{"mode":"test","confirm":true,"accountId":"dtpro_` + strings.Repeat("a", 64) + `"}`
	req := httptest.NewRequest("POST", "/v0/checkout/subscription/cancel", strings.NewReader(body))
	mode, ok := ProManagementRequestMode(req, "/subscription/cancel")
	require.True(t, ok)
	require.Equal(t, subscriptions.ModeTest, mode)
	restored, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, body, string(restored))
	req = httptest.NewRequest("GET", "/v0/checkout/subscription?mode=test&account_id=foreign", nil)
	_, ok = ProManagementRequestMode(req, "/subscription")
	require.False(t, ok)

	_, ok = ProManagementRequestMode(req, "/subscription/transfer")
	require.False(t, ok)
	req = httptest.NewRequest("POST", "/v0/checkout/subscription/cancel", nil)
	req.Body = nil
	_, ok = ProManagementRequestMode(req, "/subscription/cancel")
	require.False(t, ok)
}

func TestProManagementReadAndCancelRefusals(t *testing.T) {
	r := newProRig(t, false)
	startAndActivatePro(t, r, "manage_errors", ProMonthlyPlanID, 1900)
	m := managementForRig(r)
	h := m.Handler(managementAuth)
	id := listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)["accountId"].(string)
	listPath := "/subscriptions?mode=test"
	detailPath := "/subscription?mode=test&account_id=" + id
	require.Equal(t, "not_found", managementResponse(t, managementRequest(h, "GET", "/subscription?mode=test&account_id=../../other", proTestBuyer, ""), 404)["code"])
	require.Equal(t, []any{}, managementResponse(t, managementRequest(h, "GET", listPath+"&after=billing_next", proTestBuyer, ""), 200)["items"])
	require.Equal(t, "sign_in_required", managementResponse(t, managementRequest(h, "GET", listPath, "", ""), 401)["code"])
	require.Equal(t, "not_available", managementResponse(t, managementRequest(m.Handler(nil), "GET", listPath, proTestBuyer, ""), 503)["code"])

	denied := m.Handler(func(_ *http.Request, mode subscriptions.Mode) (string, int, string) {
		require.Equal(t, subscriptions.ModeLive, mode)
		return "", 403, "live_not_allowed"
	})
	require.Equal(t, "live_not_allowed", managementResponse(t, managementRequest(denied, "GET", "/subscriptions?mode=live", proTestBuyer, ""), 403)["code"])
	blank := m.Handler(func(*http.Request, subscriptions.Mode) (string, int, string) { return " ", 0, "" })
	require.Equal(t, "sign_in_required", managementResponse(t, managementRequest(blank, "GET", listPath, proTestBuyer, ""), 401)["code"])

	for name, resolver := range map[string]func(context.Context, dal.ReadTransaction, string) (string, error){
		"missing adapter": nil,
		"storage failure": func(context.Context, dal.ReadTransaction, string) (string, error) {
			return "", errors.New("private storage detail")
		},
		"invalid internal key": func(context.Context, dal.ReadTransaction, string) (string, error) {
			return "../other", nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			broken := m
			broken.PersonalSpace = resolver
			closed := broken.Handler(managementAuth)
			require.Equal(t, "not_available", managementResponse(t, managementRequest(closed, "GET", listPath, proTestBuyer, ""), 503)["code"])
			require.Equal(t, "not_available", managementResponse(t, managementRequest(closed, "GET", detailPath, proTestBuyer, ""), 503)["code"])
		})
	}
	m.Runner = nil
	require.Equal(t, "not_available", managementResponse(t, cancelManagement(m.Handler(managementAuth), proTestBuyer, "test", id), 503)["code"])
}

func TestProManagementUnverifiedBindings(t *testing.T) {
	r := newProRig(t, false)
	startAndActivatePro(t, r, "manage_unverified", ProMonthlyPlanID, 1900)
	h := managementForRig(r).Handler(managementAuth)
	good := r.readSubOrZero(t, proTestSpace)
	for name, mutate := range map[string]func(*models4datatug.ProSubscription){
		"record belongs to another space": func(s *models4datatug.ProSubscription) { s.SpaceID = "another_space" },
		"record belongs to another mode":  func(s *models4datatug.ProSubscription) { s.Live = true },
		"business":                        func(s *models4datatug.ProSubscription) { s.PlanID = "datatug-business-usage-monthly" },
		"pending":                         func(s *models4datatug.ProSubscription) { s.SubscriptionID = "" },
		"unobserved":                      func(s *models4datatug.ProSubscription) { s.StripeObservedAt = time.Time{} },
		"no correlated start":             func(s *models4datatug.ProSubscription) { s.Ref = "missing_start" },
	} {
		t.Run(name, func(t *testing.T) {
			rewriteManagementSub(t, r, func(s *models4datatug.ProSubscription) {
				*s = good
				mutate(s)
			})
			require.Empty(t, listManagement(t, h, proTestBuyer, "test"))
		})
	}
	rewriteManagementSub(t, r, func(s *models4datatug.ProSubscription) { *s = good })
	start := r.readStart(t, proTestSpace, good.Ref)
	start.BuyerID = "another-buyer"
	require.NoError(t, r.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProStartKey(proTestSpace, good.Ref), &start))
	}))
	require.Empty(t, listManagement(t, h, proTestBuyer, "test"))
}

func TestProManagementUnknownPaidAccessDoesNotChangeBillingAuthority(t *testing.T) {
	r := newProRig(t, false)
	startAndActivatePro(t, r, "manage_reversal", ProMonthlyPlanID, 1900)
	h := managementForRig(r).Handler(managementAuth)
	rewriteManagementSub(t, r, func(s *models4datatug.ProSubscription) {
		s.ReversedPayments = map[string]string{"pi_reversal": s.LastInvoiceID}
	})
	item := listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)
	require.Equal(t, "0001-01-01T00:00:00Z", item["paidThroughUTC"])
	require.Equal(t, "check_status", item["status"])
	require.Equal(t, true, item["canCancel"])
	require.Equal(t, "cancellation_resolving", managementResponse(t, cancelManagement(h, proTestBuyer, "test", item["accountId"].(string)), 409)["code"])
}

type proManagementReadFailureDB struct {
	dal.DB
	collection string
}

func (d proManagementReadFailureDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, options ...dal.TransactionOption) error {
	return d.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(ctx, proManagementReadFailureTx{ReadTransaction: tx, collection: d.collection})
	}, options...)
}

type proManagementReadFailureTx struct {
	dal.ReadTransaction
	collection string
}

func (tx proManagementReadFailureTx) Get(ctx context.Context, rec record.Record) error {
	if rec.Key().Collection() == tx.collection || rec.Key().ID == tx.collection {
		return errors.New("internal read failure")
	}
	return tx.ReadTransaction.Get(ctx, rec)
}

func TestProManagementDataErrorsFailClosed(t *testing.T) {
	r := newProRig(t, false)
	startAndActivatePro(t, r, "manage_data_errors", ProMonthlyPlanID, 1900)
	for _, col := range []string{models4datatug.ProSubscriptionCollection, models4datatug.ProStartsCollection, models4datatug.PlanCollection, models4datatug.PlanApplicationCollection} {
		r.pro.db = proManagementReadFailureDB{DB: r.db, collection: col}
		m := managementForRig(r)
		response := managementRequest(m.Handler(managementAuth), "GET", "/subscriptions?mode=test", proTestBuyer, "")
		require.Equal(t, "not_available", managementResponse(t, response, 503)["code"])
	}
}

func TestProManagementReadDefinitiveCancellationTaskOutcome(t *testing.T) {
	r := newProRig(t, false)
	subID, _, _ := startAndActivatePro(t, r, "manage_cancel_refusal", ProMonthlyPlanID, 1900)
	m := managementForRig(r)
	h := m.Handler(managementAuth)
	id := listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)["accountId"].(string)
	before := len(r.queue.list())
	require.Equal(t, "cancellation_resolving", managementResponse(t, cancelManagement(h, proTestBuyer, "test", id), 409)["code"])
	tasks := r.queue.list()
	require.Len(t, tasks, before+1)

	// A definitive provider-ownership refusal is persisted by the genuine
	// G7 runner. A POST retry must expose it rather than enqueue again.
	provider := r.fake.subs[subID]
	provider.Metadata[stripemeta.KeyRef] = "different_owner"
	r.fake.setSub(provider)
	r.runTasks(t)
	detailURL := "/subscription?mode=test&account_id=" + id
	require.Equal(t, "cancellation_failed", managementResponse(t, managementRequest(h, "GET", detailURL, proTestBuyer, ""), 200)["cancellationCode"])
	require.Equal(t, "cancellation_failed", managementResponse(t, cancelManagement(h, proTestBuyer, "test", id), 409)["code"])
	require.Len(t, r.queue.list(), before+1)
	require.Empty(t, r.fake.updates)

	r.pro.db = proManagementReadFailureDB{DB: r.db, collection: tasks[before].Ref.ID()}
	require.Equal(t, "not_available", managementResponse(t, cancelManagement(h, proTestBuyer, "test", id), 503)["code"])
	require.Equal(t, map[string]any{"code": "not_available"}, managementResponse(t, managementRequest(h, "GET", detailURL, proTestBuyer, ""), 503))
	require.NotContains(t, listManagement(t, h, proTestBuyer, "test")[0].(map[string]any), "cancellationCode")
	require.Equal(t, map[string]any{"code": "sign_in_required"}, managementResponse(t, managementRequest(h, "GET", detailURL, "", ""), 401))
	require.Equal(t, map[string]any{"code": "not_found"}, managementResponse(t, managementRequest(h, "GET", detailURL, "other-buyer", ""), 404))
	wrongID := "dtpro_" + strings.Repeat("a", 64)
	wrongIDURL := "/subscription?mode=test&account_id=" + wrongID
	require.Equal(t, map[string]any{"code": "not_found"}, managementResponse(t, managementRequest(h, "GET", wrongIDURL, proTestBuyer, ""), 404))
	wrongModeURL := "/subscription?mode=live&account_id=" + id
	require.Equal(t, map[string]any{"code": "not_found"}, managementResponse(t, managementRequest(h, "GET", wrongModeURL, proTestBuyer, ""), 404))

	for _, status := range []string{"canceled", "unknown"} {
		rewriteManagementSub(t, r, func(s *models4datatug.ProSubscription) { s.StripeStatus = status })
		item := managementResponse(t, managementRequest(h, "GET", detailURL, proTestBuyer, ""), 200)
		require.NotContains(t, item, "cancellationCode")
		require.Equal(t, false, item["canCancel"])
	}
}

func TestProManagementReadClaimedAndOperatorClosedCancellation(t *testing.T) {
	r := newProRig(t, false)
	subID, _, _ := startAndActivatePro(t, r, "manage_cancel_claimed", ProMonthlyPlanID, 1900)
	m := managementForRig(r)
	h := m.Handler(managementAuth)
	item := listManagement(t, h, proTestBuyer, "test")[0].(map[string]any)
	id := item["accountId"].(string)
	sub := r.readSubOrZero(t, proTestSpace)
	before := len(r.queue.list())
	require.Equal(t, "cancellation_resolving", managementResponse(t, cancelManagement(h, proTestBuyer, "test", id), 409)["code"])
	tasks := r.queue.list()
	require.Len(t, tasks, before+1)

	// Outside the idempotency window, the runner persists the claim before
	// calling the provider. A provider error leaves that claim unresolved.
	r.clock.advance(exactlyonce.IdempotencyWindow + time.Hour)
	provider := r.fake.subs[subID]
	delete(r.fake.subs, subID)
	result, err := r.runner.Run(t.Context(), tasks[before].Ref)
	require.NoError(t, err)
	require.Equal(t, exactlyonce.OutcomeExecuting, result.Outcome)
	r.fake.setSub(provider)
	r.fake.onGetSub = func(string, stripeplumbing.Subscription) { t.Error("management read consulted the provider") }

	m.Runner = nil
	readOnly := m.Handler(managementAuth)
	detailURL := "/subscription?mode=test&account_id=" + id
	item["cancellationCode"] = "cancellation_resolving"
	for range 2 {
		require.Equal(t, item, managementResponse(t, managementRequest(readOnly, "GET", detailURL, proTestBuyer, ""), 200))
	}
	require.Equal(t, "cancellation_resolving", managementResponse(t, cancelManagement(h, proTestBuyer, "test", id), 409)["code"])

	// Closing the task is an operator decision. The buyer's status and dates
	// still come from the stored subscription, even if the reason claims success.
	require.NoError(t, r.runner.MarkDone(t.Context(), tasks[before].Ref.ID(), "operator", "cancellation confirmed"))
	item["cancellationCode"] = "cancellation_reconciliation_required"
	require.Equal(t, item, managementResponse(t, managementRequest(readOnly, "GET", detailURL, proTestBuyer, ""), 200))
	require.Equal(t, "cancellation_reconciliation_required", managementResponse(t, cancelManagement(h, proTestBuyer, "test", id), 409)["code"])
	require.Equal(t, tasks, r.queue.list())
	require.Empty(t, r.fake.updates)
	require.Equal(t, sub, r.readSubOrZero(t, proTestSpace))

	r.fake.onGetSub = nil
	provider.CancelAtPeriodEnd = true
	r.fake.setSub(provider)
	_, err = r.dispatchObj(t, "", "customer.subscription.updated", map[string]any{
		"id": subID, "metadata": proOwnerMeta(proTestSpace, sub.Ref),
	})
	require.NoError(t, err)
	scheduled := managementResponse(t, managementRequest(readOnly, "GET", detailURL, proTestBuyer, ""), 200)
	require.Equal(t, "cancellation_scheduled", scheduled["status"])
	require.Equal(t, provider.CurrentPeriodEnd.UTC().Format(time.RFC3339), scheduled["scheduledEndUTC"])
	require.NotContains(t, scheduled, "cancellationCode")
	require.Equal(t, scheduled, managementResponse(t, cancelManagement(h, proTestBuyer, "test", id), 200))
	require.Equal(t, tasks, r.queue.list())
	require.Empty(t, r.fake.updates)
}

func TestProManagementCancellationTaskCodes(t *testing.T) {
	require.Equal(t, "cancellation_outdated", proCancellationTaskCode(stripesubs.OutcomeOutdated))
	require.Equal(t, "cancellation_reconciliation_required", proCancellationTaskCode(stripesubs.OutcomeBound))
	require.Equal(t, "cancellation_reconciliation_required", proCancellationTaskCode(stripesubs.OutcomeUpdated))
	require.Equal(t, "cancellation_failed", proCancellationTaskCode(stripesubs.OutcomeRefused))
}
