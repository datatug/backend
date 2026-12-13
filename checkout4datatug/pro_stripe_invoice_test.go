// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/exactlyonce"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
)

type invoiceFixtureTransport func(*http.Request) (*http.Response, error)

func (f invoiceFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestProInvoiceLineProofThroughPaymentusAdapter(t *testing.T) {
	const serviceLine = `{
		"parent":{"type":"subscription_item_details","subscription_item_details":{"subscription":"sub_fixture","proration":false}},
		"period":{"start":1796083200,"end":1798761600}
	}`
	const invoiceItem = `{
		"parent":{"type":"invoice_item_details"},
		"period":{"start":1798761600,"end":1801440000}
	}`
	const current = `"has_more":false,`
	const invoiceID, subID, ref = "in_fixture", "sub_fixture", "invoice_fixture"
	proration := strings.Replace(strings.Replace(serviceLine, "false", "true", 1), "1796083200", "1798675200", 1)

	cases := []struct {
		name           string
		pagination     string
		lines          string
		provesTerm     bool
		checkPreflight bool
	}{
		{name: "one recurring line", pagination: current, lines: serviceLine, provesTerm: true, checkPreflight: true},
		{name: "invoice item first", pagination: current, lines: invoiceItem + "," + serviceLine, provesTerm: true},
		{name: "proration first", pagination: current, lines: proration + "," + serviceLine, provesTerm: true},
		{name: "more lines", pagination: `"has_more":true,`, lines: serviceLine},
		{name: "missing completeness", lines: serviceLine},
		{name: "duplicate recurring lines", pagination: current, lines: serviceLine + "," + serviceLine},
		{name: "foreign subscription line", pagination: current, lines: serviceLine + "," + strings.Replace(serviceLine, subID, "sub_foreign", 1)},
		{name: "proration only", pagination: current, lines: strings.Replace(serviceLine, "false", "true", 1)},
		{name: "missing proration evidence", pagination: current, lines: strings.Replace(serviceLine, `,"proration":false`, "", 1)},
		{name: "invalid period", pagination: current, lines: strings.Replace(serviceLine, "1798761600", "1796083200", 1)},
		{name: "different term", pagination: current, lines: strings.Replace(serviceLine, "1798761600", "1801440000", 1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			owner := proOwnerMeta(proTestSpace, ref)
			ownerJSON, err := json.Marshal(owner)
			if err != nil {
				t.Fatal(err)
			}
			subBody := fmt.Sprintf(`{
				"id":%q,"status":"active","livemode":false,"customer":"cus_fixture",
				"latest_invoice":%q,"metadata":%s,
				"items":{"has_more":false,"data":[{"id":"si_fixture","current_period_start":1796083200,"current_period_end":1798761600}]}
			}`, subID, invoiceID, ownerJSON)
			invoiceBody := func(pagination, lines string) string {
				return fmt.Sprintf(`{
					"id":%q,"status":"paid","billing_reason":"subscription_cycle",
					"customer":"cus_fixture","currency":"eur","amount_due":1900,"amount_paid":1900,
					"parent":{"subscription_details":{"subscription":%q}},
					"lines":{%s"data":[%s]}
				}`, invoiceID, subID, pagination, lines)
			}
			invoice := invoiceBody(tc.pagination, tc.lines)
			client := stripeplumbing.NewClient("sk_test_fixture").
				WithAPIBase("https://stripe.invalid").
				WithHTTPClient(&http.Client{Transport: invoiceFixtureTransport(func(req *http.Request) (*http.Response, error) {
					if req.Method != http.MethodGet || req.Header.Get("Stripe-Version") != stripeplumbing.SubscriptionsAPIVersion {
						t.Fatalf("unexpected Stripe request: %s %s (API version %s)", req.Method, req.URL, req.Header.Get("Stripe-Version"))
					}
					var body string
					switch req.URL.Path {
					case "/v1/invoices/" + invoiceID:
						body = invoice
					case "/v1/subscriptions/" + subID:
						body = subBody
					default:
						t.Fatalf("unexpected Stripe path: %s", req.URL.Path)
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
				})})
			r := newProRigWithStripe(t, false, client)
			start := models4datatug.ProStart{
				V: 1, SpaceID: proTestSpace, Ref: ref, BuyerID: proTestBuyer,
				PlanID: ProMonthlyPlanID, Period: "month", Currency: "EUR", CreatedAt: r.clock.now(),
				SessionID: "cs_fixture", CustomerID: "cus_fixture",
			}
			if err := r.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProStartKey(start.SpaceID, start.Ref), &start))
			}); err != nil {
				t.Fatal(err)
			}
			event := map[string]any{
				"id":     invoiceID,
				"parent": map[string]any{"subscription_details": map[string]any{"subscription": subID, "metadata": owner}},
			}
			deliver := func() error {
				_, err := r.dispatchObj(t, "evt_fixture", "invoice.paid", event)
				return err
			}
			if !tc.provesTerm {
				if err := deliver(); !errors.Is(err, exactlyonce.ErrRefetch) {
					t.Fatalf("wanted retry for unproved term, got %v", err)
				}
				if _, exists := r.readSub(t, proTestSpace); exists {
					t.Error("unproved term wrote a subscription")
				}
				if _, exists := r.readPlan(t, proTestSpace); exists {
					t.Error("unproved term wrote a plan")
				}
				if _, exists := r.readPlanApp(t, proTestSpace); exists {
					t.Error("unproved term wrote a plan application")
				}
				// The first attempt must leave the event available for retry.
				invoice = invoiceBody(current, serviceLine)
			}
			if err := deliver(); err != nil {
				t.Fatal(err)
			}
			paidUntil := time.Unix(1798761600, 0).UTC()
			sub, _ := r.readSub(t, proTestSpace)
			plan, _ := r.readPlan(t, proTestSpace)
			app, _ := r.readPlanApp(t, proTestSpace)
			if sub.SubscriptionID != subID || sub.LastInvoiceID != invoiceID || sub.PaidUntil == nil || !sub.PaidUntil.Equal(paidUntil) ||
				plan.Plan != "pro" || plan.PaidUntil == nil || !plan.PaidUntil.Equal(paidUntil) || app.LastProPaidServiceProofID != invoiceID {
				t.Fatalf("verified term was not applied: subscription=%+v plan=%+v application=%+v", sub, plan, app)
			}
			providerSub, err := client.GetSubscription(t.Context(), subID)
			if err != nil {
				t.Fatal(err)
			}
			providerInvoice, err := client.GetInvoice(t.Context(), invoiceID)
			if err != nil {
				t.Fatal(err)
			}
			evidence := ProPaidServiceEvidence{
				Scope: proTestScope, Subscription: sub, Plan: plan, Application: app,
				StripeSubscription: providerSub, StripeInvoice: providerInvoice,
			}
			if err := CheckProPaidServiceEvidence(evidence); err != nil {
				t.Fatalf("fixture paid term did not reconcile: %v", err)
			}
			if tc.checkPreflight {
				checkProPaidServiceMismatches(t, evidence)
			}
		})
	}
}

func checkProPaidServiceMismatches(t *testing.T, evidence ProPaidServiceEvidence) {
	t.Helper()
	cases := []struct {
		name string
		edit func(*ProPaidServiceEvidence)
		want string
	}{
		{"missing subscription", func(e *ProPaidServiceEvidence) {
			e.Subscription = models4datatug.ProSubscription{}
		}, "invalid stored Pro subscription"},
		{"adjustment ID copied into latest", func(e *ProPaidServiceEvidence) {
			e.Subscription.LatestInvoiceID = "in_adjustment"
		}, "lacks a bound invoice"},
		{"plan has different paid-through date", func(e *ProPaidServiceEvidence) {
			end := e.Plan.PaidUntil.AddDate(0, 1, 0)
			e.Plan.PaidUntil = &end
		}, "plan disagrees"},
		{"application on another revision", func(e *ProPaidServiceEvidence) {
			e.Application.SubscriptionRevision--
		}, "plan application disagrees"},
		{"application has another invoice", func(e *ProPaidServiceEvidence) {
			e.Application.LastProPaidServiceProofID = "in_other"
		}, "plan application disagrees"},
		{"different mode", func(e *ProPaidServiceEvidence) {
			e.StripeSubscription.Live = true
		}, "Stripe subscription disagrees"},
		{"different scope", func(e *ProPaidServiceEvidence) {
			e.Scope = "other"
		}, "Stripe subscription disagrees"},
		{"different invoice customer", func(e *ProPaidServiceEvidence) {
			e.StripeInvoice.Customer = "cus_other"
		}, "Stripe invoice does not prove"},
		{"invoice cannot prove its period", func(e *ProPaidServiceEvidence) {
			e.StripeInvoice.PeriodStart = time.Time{}
			e.StripeInvoice.PeriodEnd = time.Time{}
		}, "Stripe invoice does not prove"},
		{"same IDs with next term's paid-through date", func(e *ProPaidServiceEvidence) {
			end := e.Subscription.PaidUntil.AddDate(0, 1, 0)
			e.Subscription.PaidUntil = &end
			e.Plan.PaidUntil = &end
		}, "Stripe invoice does not prove"},
		{"ambiguous reversal", func(e *ProPaidServiceEvidence) {
			e.Subscription.ReversedPayments = map[string]string{"pi_legacy": ""}
		}, "reversals require reconciliation"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bad := evidence
			tc.edit(&bad)
			if err := CheckProPaidServiceEvidence(bad); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}
