// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"firebase.google.com/go/v4/auth"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/host4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/aicloud"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"github.com/sneat-co/sneat-go-host/firebasehost"
)

// The client below is the actual Paymentus provider adapter. Its transport
// refuses every URL not explicitly modelled by this fake; no provider network
// request can escape the test.
var _ subscriptions.StripeGateway = (*stripeplumbing.Client)(nil)

var _ subscriptions.AccountReconciliationGateway = (*stripeplumbing.Client)(nil)

type proTransport struct {
	requests  []string
	metadata  map[string]string
	phase     int
	now       time.Time
	live      bool
	planID    string
	listPrice bool
	refunds   []int64
	renewed   bool
}

// proHostPlaceID mirrors Paymentus v0.35's space-base-place-v1 identity for
// the synthetic personal Space and DataTug Pro base service used by these
// ledger fixtures. Distinct subscriptions for the same buyer share a place.
func proHostPlaceID(spaceID, serviceID string) string {
	h := sha256.New()
	for _, part := range []string{"space-base-place-v1", spaceID, serviceID} {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

type recordingPlanSink struct {
	inner    subscriptions.AccountPlanProvisioner
	effects  []subscriptions.AccountPlanEffect
	failOnce bool
}

func (s *recordingPlanSink) ApplyAccountPlan(ctx context.Context, effect subscriptions.AccountPlanEffect) error {
	s.effects = append(s.effects, effect)
	if s.failOnce {
		s.failOnce = false
		return errors.New("fake plan writer unavailable")
	}
	return s.inner.ApplyAccountPlan(ctx, effect)
}

func (p *proTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	plan := subscriptions.PlanByID(p.planID)
	if plan == nil {
		return nil, errors.New("fake plan is missing")
	}
	price := int64(plan.Amount)
	due := price * 70 / 100
	if p.listPrice {
		due = price
	}
	end := p.now.AddDate(0, 1, 0)
	if plan.Interval == "year" {
		end = p.now.AddDate(1, 0, 0)
	}
	p.requests = append(p.requests, r.Method+" "+r.URL.RequestURI())
	if r.URL.Host != "provider.invalid" {
		return nil, fmt.Errorf("unexpected provider host")
	}
	if strings.HasPrefix(r.URL.Path, "/v1/subscriptions/") || r.URL.Path == "/v1/invoices" ||
		r.URL.Path == "/v1/refunds" || r.URL.Path == "/v1/disputes" ||
		strings.HasPrefix(r.URL.Path, "/v1/payment_intents/") || strings.HasPrefix(r.URL.Path, "/v1/charges/") {
		if r.Header.Get("Stripe-Version") != "2025-06-30.basil" {
			return proResponse(r, http.StatusBadRequest, map[string]string{"error": "version required"}), nil
		}
	}
	var body any
	switch r.URL.Path {
	case "/v1/account":
		account := "acct_test"
		if p.live {
			account = "acct_live"
		}
		body = map[string]any{"id": account}
	case "/v1/prices":
		body = map[string]any{"data": []any{map[string]any{"id": "price_pro"}}}
	case "/v1/prices/price_pro":
		body = map[string]any{"id": "price_pro", "lookup_key": plan.LookupKey, "active": true, "livemode": p.live, "currency": "eur", "unit_amount": price, "tax_behavior": "inclusive", "product": map[string]any{"id": "prod-datatug-pro-v1", "metadata": map[string]any{"sneat_catalog": "datatug-pro-v1"}}, "recurring": map[string]any{"interval": plan.Interval, "interval_count": 1}}
	case "/v1/coupons/datatug-founding-30":
		body = map[string]any{"id": "datatug-founding-30", "valid": true, "livemode": p.live, "percent_off": 30, "duration": "forever", "applies_to": map[string]any{"products": []string{"prod-datatug-pro-v1"}}}
	case "/v1/customers":
		body = map[string]any{"id": "cus-buyer"}
	case "/v1/checkout/sessions":
		raw, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(raw))
		p.metadata = map[string]string{}
		for key, values := range form {
			if strings.HasPrefix(key, "metadata[") && strings.HasSuffix(key, "]") {
				p.metadata[strings.TrimSuffix(strings.TrimPrefix(key, "metadata["), "]")] = values[0]
			}
		}
		body = map[string]any{"id": "cs_1", "client_secret": "cs_secret_fake", "amount_total": due, "currency": "eur"}
	case "/v1/checkout/sessions/cs_1":
		status, payment, sub := "open", "unpaid", ""
		if p.phase != 0 {
			status, payment, sub = "complete", "paid", "sub_1"
		}
		body = map[string]any{"id": "cs_1", "client_secret": "cs_secret_fake", "status": status, "payment_status": payment, "mode": "subscription", "customer": "cus-buyer", "livemode": p.live, "metadata": p.metadata, "amount_total": due, "currency": "eur", "subscription": sub}
	case "/v1/subscriptions/sub_1":
		status, endedAt := "active", int64(0)
		if p.phase >= 2 {
			status, endedAt = "canceled", p.now.Add(2*time.Minute).Unix()
		}
		body = map[string]any{"id": "sub_1", "customer": "cus-buyer", "livemode": p.live, "status": status, "ended_at": endedAt, "metadata": p.metadata, "items": map[string]any{"has_more": false, "data": []any{map[string]any{"price": "price_pro", "quantity": 1}}}}
	case "/v1/invoices":
		if r.URL.Query().Get("expand[]") != "data.payments" {
			return proResponse(r, http.StatusBadRequest, map[string]string{"error": "expanded payments required"}), nil
		}
		basilInvoice := func(invoiceID, paymentID, lineID string, periodStart, periodEnd time.Time) map[string]any {
			discount := price - due
			discountAllocations := []any{}
			totalDiscounts := []any{}
			if discount > 0 {
				allocation := map[string]any{"amount": discount, "discount": "di_pro"}
				discountAllocations = append(discountAllocations, allocation)
				totalDiscounts = append(totalDiscounts, allocation)
			}
			billingReason := "subscription_create"
			if invoiceID == "in_renewal" {
				billingReason = "subscription_cycle"
			}
			return map[string]any{"id": invoiceID, "customer": "cus-buyer", "parent": map[string]any{"type": "subscription_details", "subscription_details": map[string]any{"subscription": "sub_1"}},
				"currency": "eur", "livemode": p.live, "status": "paid", "billing_reason": billingReason, "subtotal": price, "total": due,
				"amount_paid": due, "amount_remaining": 0, "total_discount_amounts": totalDiscounts,
				"total_taxes": []any{}, "pre_payment_credit_notes_amount": 0, "post_payment_credit_notes_amount": 0, "paid_out_of_band": false,
				"lines": map[string]any{"has_more": false, "data": []any{map[string]any{"id": lineID,
					"pricing": map[string]any{"price_details": map[string]any{"price": "price_pro"}},
					"parent":  map[string]any{"type": "subscription_item_details", "subscription_item_details": map[string]any{"subscription": "sub_1", "proration": false}},
					"period":  map[string]any{"start": periodStart.Unix(), "end": periodEnd.Unix()}, "amount": price,
					"discount_amounts": discountAllocations, "discounts": []any{}, "discountable": true}}},
				"payments": map[string]any{"has_more": false, "data": []any{map[string]any{"id": "inpay_" + paymentID, "invoice": invoiceID, "currency": "eur", "livemode": p.live, "status": "paid", "amount_paid": due,
					"payment": map[string]any{"type": "payment_intent", "payment_intent": paymentID}}}}}
		}
		invoices := []any{basilInvoice("in_1", "pi_1", "il_1", p.now, end)}
		if p.renewed {
			renewalEnd := end.AddDate(0, 1, 0)
			if plan.Interval == "year" {
				renewalEnd = end.AddDate(1, 0, 0)
			}
			invoices = append(invoices, basilInvoice("in_renewal", "pi_renewal", "il_renewal", end, renewalEnd))
		}
		body = map[string]any{"has_more": false, "data": invoices}
	case "/v1/invoices/in_1", "/v1/invoices/in_renewal":
		invoiceID, paymentID, lineID, periodStart, periodEnd := "in_1", "pi_1", "il_1", p.now, end
		if r.URL.Path == "/v1/invoices/in_renewal" {
			invoiceID, paymentID, lineID, periodStart = "in_renewal", "pi_renewal", "il_renewal", end
			periodEnd = end.AddDate(0, 1, 0)
			if plan.Interval == "year" {
				periodEnd = end.AddDate(1, 0, 0)
			}
		}
		discount := price - due
		billingReason := "subscription_create"
		if invoiceID == "in_renewal" {
			billingReason = "subscription_cycle"
		}
		body = map[string]any{"id": invoiceID, "customer": "cus-buyer", "parent": map[string]any{"subscription_details": map[string]any{"subscription": "sub_1"}}, "livemode": p.live, "status": "paid", "billing_reason": billingReason,
			"total": due, "amount_paid": due, "amount_remaining": 0, "payment_intent": paymentID, "total_discount_amounts": []any{map[string]any{"amount": discount, "discount": "di_pro"}},
			"lines": map[string]any{"has_more": false, "data": []any{map[string]any{"id": lineID, "pricing": map[string]any{"price_details": map[string]any{"price": "price_pro"}},
				"period": map[string]any{"start": periodStart.Unix(), "end": periodEnd.Unix()}, "amount": price}}}}
	case "/v1/invoice_payments":
		association := func(id, invoiceID, paymentID string) any {
			return map[string]any{"id": id, "invoice": invoiceID, "livemode": p.live, "status": "paid",
				"payment": map[string]any{"type": "payment_intent", "payment_intent": paymentID}}
		}
		data := []any{}
		if r.URL.Query().Get("invoice") == "in_1" || r.URL.Query().Get("payment[payment_intent]") == "pi_1" {
			data = append(data, association("inpay_1", "in_1", "pi_1"))
		}
		if p.renewed && (r.URL.Query().Get("invoice") == "in_renewal" || r.URL.Query().Get("payment[payment_intent]") == "pi_renewal") {
			data = append(data, association("inpay_renewal", "in_renewal", "pi_renewal"))
		}
		body = map[string]any{"has_more": false, "data": data}
	case "/v1/refunds":
		refunds := []any{}
		if r.URL.Query().Get("payment_intent") == "pi_1" {
			if len(p.refunds) != 0 {
				for i, amount := range p.refunds {
					refunds = append(refunds, map[string]any{"id": fmt.Sprintf("re_%d", i+1), "payment_intent": "pi_1", "amount": amount, "status": "succeeded"})
				}
			} else if p.phase == 3 {
				refunds = append(refunds, map[string]any{"id": "re_1", "payment_intent": "pi_1", "amount": due, "status": "succeeded"})
			}
		}
		body = map[string]any{"has_more": false, "data": refunds}
	case "/v1/disputes":
		body = map[string]any{"has_more": false, "data": []any{}}
	case "/v1/payment_intents/pi_1":
		body = map[string]any{"id": "pi_1", "status": "succeeded", "livemode": p.live, "customer": "cus-buyer", "currency": "eur", "amount_received": due, "latest_charge": "ch_1"}
	case "/v1/payment_intents/pi_renewal":
		body = map[string]any{"id": "pi_renewal", "status": "succeeded", "livemode": p.live, "customer": "cus-buyer", "currency": "eur", "amount_received": due, "latest_charge": "ch_renewal"}
	case "/v1/charges/ch_1":
		body = map[string]any{"id": "ch_1", "payment_intent": "pi_1", "paid": true, "disputed": false, "currency": "eur"}
	case "/v1/charges/ch_renewal":
		body = map[string]any{"id": "ch_renewal", "payment_intent": "pi_renewal", "paid": true, "disputed": false, "currency": "eur"}
	default:
		return proResponse(r, http.StatusNotFound, map[string]string{"error": "unexpected fake provider URL"}), nil
	}
	return proResponse(r, http.StatusOK, body), nil
}

// replacementTransport extends the real provider client's fake HTTP boundary
// with a second, list-priced subscription. A's immutable metadata and cash
// remain separately addressable after C has become the current account owner.
type replacementTransport struct {
	first          proTransport
	firstMetadata  map[string]string
	secondMetadata map[string]string
	secondPaid     bool
	secondStart    time.Time
}

func (p *replacementTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	price := int64(subscriptions.PlanByID(p.first.planID).Amount)
	if r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions" {
		response, err := p.first.RoundTrip(r)
		if err != nil || p.firstMetadata == nil {
			p.firstMetadata = maps.Clone(p.first.metadata)
			return response, err
		}
		p.secondMetadata = maps.Clone(p.first.metadata)
		return proResponse(r, http.StatusOK, map[string]any{"id": "cs_2", "client_secret": "cs_secret_second", "amount_total": price, "currency": "eur"}), nil
	}
	if r.URL.Path == "/v1/checkout/sessions/cs_1" || r.URL.Path == "/v1/subscriptions/sub_1" {
		metadata := p.first.metadata
		p.first.metadata = p.firstMetadata
		response, err := p.first.RoundTrip(r)
		p.first.metadata = metadata
		return response, err
	}
	if r.URL.Path == "/v1/checkout/sessions/cs_2" {
		status, payment, subscription := "open", "unpaid", ""
		if p.secondPaid {
			status, payment, subscription = "complete", "paid", "sub_2"
		}
		return proResponse(r, http.StatusOK, map[string]any{"id": "cs_2", "client_secret": "cs_secret_second", "status": status, "payment_status": payment, "mode": "subscription", "customer": "cus-buyer", "livemode": true, "metadata": p.secondMetadata, "amount_total": price, "currency": "eur", "subscription": subscription}), nil
	}
	if r.URL.Path == "/v1/subscriptions/sub_2" {
		return proResponse(r, http.StatusOK, map[string]any{"id": "sub_2", "customer": "cus-buyer", "livemode": true, "status": "active", "metadata": p.secondMetadata, "items": map[string]any{"has_more": false, "data": []any{map[string]any{"price": "price_pro", "quantity": 1}}}}), nil
	}
	if r.URL.Path == "/v1/invoices" && r.URL.Query().Get("subscription") == "sub_2" {
		if r.Header.Get("Stripe-Version") != "2025-06-30.basil" || r.URL.Query().Get("expand[]") != "data.payments" {
			return proResponse(r, http.StatusBadRequest, map[string]string{"error": "supported expanded invoice required"}), nil
		}
		start := p.secondStart
		invoice := map[string]any{"id": "in_2", "customer": "cus-buyer", "parent": map[string]any{"subscription_details": map[string]any{"subscription": "sub_2"}}, "currency": "eur", "livemode": true, "status": "paid", "amount_paid": price, "amount_remaining": 0, "total_taxes": []any{}, "pre_payment_credit_notes_amount": 0, "post_payment_credit_notes_amount": 0, "paid_out_of_band": false,
			"lines":    map[string]any{"has_more": false, "data": []any{map[string]any{"id": "il_2", "pricing": map[string]any{"price_details": map[string]any{"price": "price_pro"}}, "parent": map[string]any{"type": "subscription_item_details", "subscription_item_details": map[string]any{"subscription": "sub_2", "proration": false}}, "period": map[string]any{"start": start.Unix(), "end": start.AddDate(0, 1, 0).Unix()}, "amount": price}}},
			"payments": map[string]any{"has_more": false, "data": []any{map[string]any{"id": "inpay_2", "invoice": "in_2", "currency": "eur", "livemode": true, "status": "paid", "amount_paid": price, "payment": map[string]any{"type": "payment_intent", "payment_intent": "pi_2"}}}}}
		return proResponse(r, http.StatusOK, map[string]any{"has_more": false, "data": []any{invoice}}), nil
	}
	if r.URL.Path == "/v1/refunds" && r.URL.Query().Get("payment_intent") == "pi_2" {
		return proResponse(r, http.StatusOK, map[string]any{"has_more": false, "data": []any{}}), nil
	}
	if r.URL.Path == "/v1/payment_intents/pi_2" {
		return proResponse(r, http.StatusOK, map[string]any{"id": "pi_2", "status": "succeeded", "currency": "eur", "amount_received": price, "latest_charge": "ch_2"}), nil
	}
	if r.URL.Path == "/v1/charges/ch_2" {
		return proResponse(r, http.StatusOK, map[string]any{"id": "ch_2", "payment_intent": "pi_2", "paid": true, "disputed": false, "currency": "eur"}), nil
	}
	return p.first.RoundTrip(r)
}

func proResponse(request *http.Request, status int, value any) *http.Response {
	raw, _ := json.Marshal(value)
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d fake", status), Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(raw))), Request: request}
}

func TestMalformedCompleteSellingSettingsNeverReachProvider(t *testing.T) {
	testProHostSettings(t)
	base := os.Getenv(host4datatug.PlanSettingsEnv)
	for _, tc := range []struct {
		name  string
		alter func(*host4datatug.PlanSettings)
	}{
		{"daily limit", func(s *host4datatug.PlanSettings) { s.Config.DailyLimit = 0 }},
		{"free models", func(s *host4datatug.PlanSettings) { s.Config.FreeModels = nil }},
		{"pro models", func(s *host4datatug.PlanSettings) { s.Config.ProModels = nil }},
		{"pro catalogue grants", func(s *host4datatug.PlanSettings) { s.Config.ProLimits.AIQuestions-- }},
		{"missing protected projects", func(s *host4datatug.PlanSettings) { s.Config.ProLimits.ProtectedProjects = nil }},
		{"wrong protected users", func(s *host4datatug.PlanSettings) { *s.Config.ProLimits.ProtectedProjectUsers = 4 }},
		{"free protected projects", func(s *host4datatug.PlanSettings) { *s.Config.FreeFirstMonthLimits.ProtectedProjects = 1 }},
		{"project guest proof", func(s *host4datatug.PlanSettings) { s.ProjectGuestsKnown = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var settings host4datatug.PlanSettings
			if err := json.Unmarshal([]byte(base), &settings); err != nil {
				t.Fatal(err)
			}
			tc.alter(&settings)
			raw, err := json.Marshal(settings)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(host4datatug.PlanSettingsEnv, string(raw))
			t.Setenv(AccountCheckoutArmEnv, "1")
			t.Setenv(AccountPlansEnv, "datatug-pro-monthly,datatug-pro-annual")
			db := sneatcoretesting.NewMemoryDB()
			cfg := configuredCheckout(db)
			if cfg.AccountReconciliation == nil || cfg.AccountCheckoutEnabled {
				t.Fatal("unproved settings enabled a payable Pro form or removed retry ports")
			}
			transport := &proTransport{now: time.Now().UTC(), planID: "datatug-pro-monthly"}
			client := stripeplumbing.NewClient("sk_test_fake").WithAPIBase("https://provider.invalid").WithHTTPClient(&http.Client{Transport: transport})
			cfg.Test = subscriptions.Keys{SecretKey: "sk_test_fake", WebhookSecret: "whsec_fake", PublishableKey: "pk_test_fake"}
			cfg.Gateway = func(subscriptions.Mode, subscriptions.Keys) subscriptions.StripeGateway { return client }
			h := host4datatug.WithRemoteClient(http.StripPrefix(mountPrefix, subscriptions.Handler(cfg)))
			r := httptest.NewRequest(http.MethodPost, "https://datatug.app/v0/checkout/session", strings.NewReader(`{"site":"datatug","plan":"datatug-pro-monthly","mode":"test"}`))
			r.Header.Set("Authorization", "Bearer fake-token")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusServiceUnavailable || len(transport.requests) != 0 {
				t.Fatalf("invalid settings reached provider: %d %v", w.Code, transport.requests)
			}
		})
	}
}

func TestProHostReopenedOfferProtectsQuoteForNewBuyer(t *testing.T) {
	registerContactusForPersonalAccountTests()
	testProHostSettings(t)
	t.Setenv(AccountCheckoutArmEnv, "1")
	t.Setenv(AccountPlansEnv, "datatug-pro-monthly")
	previousToken, previousInfo := firebasehost.NewFirebaseAuthToken, sneatauth.GetUserInfo
	t.Cleanup(func() { firebasehost.NewFirebaseAuthToken, sneatauth.GetUserInfo = previousToken, previousInfo })
	firebasehost.NewFirebaseAuthToken = func(context.Context, firebasehost.TokenStrProvider, bool) (*auth.Token, error) {
		return &auth.Token{UID: "buyer"}, nil
	}
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "buyer", Email: "buyer@example.test"}, ProviderUserInfo: []*sneatauth.AuthProviderUserInfo{{UID: "google-buyer", ProviderID: "google.com", Email: "buyer@example.test"}}, EmailVerified: true}, nil
	}
	db := sneatcoretesting.NewMemoryDB()
	now := time.Now().UTC().Truncate(time.Second)
	cfg := configuredCheckout(db)
	for i := 0; i < 30; i++ {
		buyer := fmt.Sprintf("existing-%02d", i)
		fact := subscriptions.ReconciledSubscription{Mode: subscriptions.ModeLive, Family: "datatug", BuyerID: buyer, PlaceID: proHostPlaceID("personal-"+buyer, "datatug-pro"), SubscriptionID: "sub-" + buyer, Revision: 1, PaidService: true, ObservedAt: now}
		if err := cfg.OfferLedger.ApplyReconciledSubscription(context.Background(), fact); err != nil {
			t.Fatal(err)
		}
	}
	other := subscriptions.ReconciledSubscription{Mode: subscriptions.ModeLive, Family: "datatug", BuyerID: "existing-29", PlaceID: proHostPlaceID("personal-existing-29", "datatug-pro"), SubscriptionID: "sub-second", Revision: 1, PaidService: true, ObservedAt: now}
	if err := cfg.OfferLedger.ApplyReconciledSubscription(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	snapshot, err := cfg.OfferLedger.Snapshot(context.Background(), subscriptions.ModeLive, subscriptions.Offers[0])
	if err != nil || snapshot.ActiveBuyers != 30 || snapshot.FirstFilledAt.IsZero() {
		t.Fatalf("first fill does not count distinct buyers: %+v %v", snapshot, err)
	}
	// A refunded subscription releases its paid-service claim immediately,
	// while the buyer still counts through a second qualifying subscription.
	refundedLive := subscriptions.ReconciledSubscription{Mode: subscriptions.ModeLive, Family: "datatug", BuyerID: "existing-29", PlaceID: proHostPlaceID("personal-existing-29", "datatug-pro"), SubscriptionID: "sub-existing-29", Revision: 2, PaidService: false, ObservedAt: now.Add(time.Minute)}
	if err := cfg.OfferLedger.ApplyReconciledSubscription(context.Background(), refundedLive); err != nil {
		t.Fatal(err)
	}
	snapshot, err = cfg.OfferLedger.Snapshot(context.Background(), subscriptions.ModeLive, subscriptions.Offers[0])
	if err != nil || snapshot.ActiveBuyers != 30 {
		t.Fatalf("refund released a buyer with another paid subscription: %+v %v", snapshot, err)
	}
	ended := subscriptions.ReconciledSubscription{Mode: subscriptions.ModeLive, Family: "datatug", BuyerID: "existing-29", PlaceID: proHostPlaceID("personal-existing-29", "datatug-pro"), SubscriptionID: "sub-existing-29", Revision: 3, ObservedAt: now.Add(2 * time.Minute)}
	if err := cfg.OfferLedger.ApplyReconciledSubscription(context.Background(), ended); err != nil {
		t.Fatal(err)
	}
	snapshot, err = cfg.OfferLedger.Snapshot(context.Background(), subscriptions.ModeLive, subscriptions.Offers[0])
	if err != nil || snapshot.ActiveBuyers != 30 {
		t.Fatalf("buyer with another paid subscription released capacity: %+v %v", snapshot, err)
	}
	ended.SubscriptionID = "sub-second"
	if err := cfg.OfferLedger.ApplyReconciledSubscription(context.Background(), ended); err != nil {
		t.Fatal(err)
	}
	snapshot, err = cfg.OfferLedger.Snapshot(context.Background(), subscriptions.ModeLive, subscriptions.Offers[0])
	if err != nil || snapshot.ActiveBuyers != 29 || snapshot.FirstFilledAt.IsZero() {
		t.Fatalf("terminal last paid service did not reopen one place: %+v %v", snapshot, err)
	}
	transport := &proTransport{now: now, live: true, planID: "datatug-pro-monthly"}
	client := stripeplumbing.NewClient("sk_test_fake").WithAPIBase("https://provider.invalid").WithHTTPClient(&http.Client{Transport: transport})
	cfg.Live = subscriptions.Keys{SecretKey: "sk_test_fake", WebhookSecret: "whsec_fake", PublishableKey: "pk_test_fake"}
	cfg.Gateway = func(subscriptions.Mode, subscriptions.Keys) subscriptions.StripeGateway { return client }
	cfg.Now = func() time.Time { return now }
	h := host4datatug.WithRemoteClient(http.StripPrefix(mountPrefix, subscriptions.Handler(cfg)))
	r := httptest.NewRequest(http.MethodPost, "https://datatug.app/v0/checkout/session", strings.NewReader(`{"site":"datatug","plan":"datatug-pro-monthly","mode":"live"}`))
	r.Header.Set("Authorization", "Bearer fake-token")
	r.Header.Set("Origin", "https://datatug.app")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"reserved":true`) {
		t.Fatalf("reopened offer quote: %d %s", w.Code, w.Body.String())
	}
	snapshot, err = cfg.OfferLedger.Snapshot(context.Background(), subscriptions.ModeLive, subscriptions.Offers[0])
	if err != nil || snapshot.ActiveBuyers != 29 || snapshot.ProtectedReservations != 1 || snapshot.FirstFilledAt.IsZero() {
		t.Fatalf("new buyer's shown offer was not protected: %+v %v", snapshot, err)
	}
}

func TestProHostReplacementKeepsCurrentCPlanAndRevisesOldACash(t *testing.T) {
	registerContactusForPersonalAccountTests()
	testProHostSettings(t)
	t.Setenv(AccountCheckoutArmEnv, "1")
	t.Setenv(AccountPlansEnv, "datatug-pro-monthly")
	previousToken, previousInfo := firebasehost.NewFirebaseAuthToken, sneatauth.GetUserInfo
	t.Cleanup(func() { firebasehost.NewFirebaseAuthToken, sneatauth.GetUserInfo = previousToken, previousInfo })
	firebasehost.NewFirebaseAuthToken = func(context.Context, firebasehost.TokenStrProvider, bool) (*auth.Token, error) {
		return &auth.Token{UID: "buyer"}, nil
	}
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "buyer", Email: "buyer@example.test"}, ProviderUserInfo: []*sneatauth.AuthProviderUserInfo{{UID: "google-buyer", ProviderID: "google.com", Email: "buyer@example.test"}}, EmailVerified: true}, nil
	}
	db := sneatcoretesting.NewMemoryDB()
	// Paymentus's preflight independently compares terminal ownership with the
	// real clock. Keep the synthetic A lifecycle in the past, then move the
	// injected handler clock forward monotonically through C and the refund.
	baseNow := time.Now().UTC().Add(-time.Hour).Truncate(time.Hour)
	currentNow := baseNow
	cfg := configuredCheckout(db)
	for i := 0; i < 30; i++ {
		buyer := fmt.Sprintf("existing-%02d", i)
		if err := cfg.OfferLedger.ApplyReconciledSubscription(context.Background(), subscriptions.ReconciledSubscription{
			Mode: subscriptions.ModeLive, Family: "datatug", BuyerID: buyer, PlaceID: proHostPlaceID("personal-"+buyer, "datatug-pro"), SubscriptionID: "sub-" + buyer,
			Revision: 1, PaidService: true, ObservedAt: baseNow,
		}); err != nil {
			t.Fatal(err)
		}
	}
	provider := &replacementTransport{first: proTransport{now: baseNow, live: true, planID: "datatug-pro-monthly", listPrice: true}}
	client := stripeplumbing.NewClient("sk_test_fake").WithAPIBase("https://provider.invalid").WithHTTPClient(&http.Client{Transport: provider})
	keys := subscriptions.Keys{SecretKey: "sk_test_fake", WebhookSecret: "whsec_fake", PublishableKey: "pk_test_fake"}
	cfg.Live = keys
	cfg.Gateway = func(subscriptions.Mode, subscriptions.Keys) subscriptions.StripeGateway { return client }
	cfg.Now = func() time.Time { return currentNow }
	h := host4datatug.WithRemoteClient(http.StripPrefix(mountPrefix, subscriptions.Handler(cfg)))
	request := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://datatug.app"+mountPrefix+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer fake-token")
		r.Header.Set("Origin", "https://datatug.app")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	postEvent := func(id, kind, object string) *httptest.ResponseRecorder {
		t.Helper()
		payload := fmt.Sprintf(`{"id":%q,"type":%q,"livemode":true,"created":%d,"data":{"object":%s}}`, id, kind, currentNow.Unix(), object)
		r := httptest.NewRequest(http.MethodPost, "https://datatug.app/v0/checkout/webhook/stripe/live", strings.NewReader(payload))
		r.Header.Set("Stripe-Signature", signedFakeEvent(keys.WebhookSecret, currentNow, []byte(payload)))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	quoteBody := `{"site":"datatug","plan":"datatug-pro-monthly","mode":"live"}`
	aQuote := request(http.MethodPost, "/session", quoteBody)
	if aQuote.Code != http.StatusOK || !strings.Contains(aQuote.Body.String(), `"sessionId":"cs_1"`) || !strings.Contains(aQuote.Body.String(), `"kind":"none"`) {
		t.Fatalf("list-priced A quote: %d %s", aQuote.Code, aQuote.Body.String())
	}
	var issued struct{ AccountID string }
	if err := json.Unmarshal(aQuote.Body.Bytes(), &issued); err != nil || issued.AccountID == "" {
		t.Fatalf("A account: %+v %v", issued, err)
	}
	provider.first.phase = 1
	if w := postEvent("evt_A_paid", "invoice.paid", `{"id":"in_1","parent":{"subscription_details":{"subscription":"sub_1"}}}`); w.Code != http.StatusOK {
		t.Fatalf("A payment: %d %s", w.Code, w.Body.String())
	}
	readPlan := func() models4datatug.PlanRecord {
		t.Helper()
		var plan models4datatug.PlanRecord
		if err := db.Get(context.Background(), record.NewRecordWithData(models4datatug.NewCurrentPlanKey(issued.AccountID), &plan)); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	readOwner := func() subscriptions.AccountOwnerFence {
		t.Helper()
		var owner subscriptions.AccountOwnerFence
		if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			var err error
			owner, err = cfg.AccountReconciliation.Store.ReadAccountOwner(ctx, tx, subscriptions.ModeLive, "datatug", issued.AccountID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return owner
	}
	if got := readPlan(); got.Plan != "pro" || readOwner().OwnerSubscriptionID != "sub_1" {
		t.Fatalf("A not current: %+v owner=%+v", got, readOwner())
	}
	provider.first.phase = 2
	currentNow = baseNow.Add(2 * time.Minute)
	if w := postEvent("evt_A_ended", "customer.subscription.deleted", `{"id":"sub_1"}`); w.Code != http.StatusOK {
		t.Fatalf("A terminal: %d %s", w.Code, w.Body.String())
	}
	if got := readPlan(); got.Plan != "free" {
		t.Fatalf("ended A still grants Pro: %+v", got)
	}
	currentNow = baseNow.Add(3 * time.Minute)
	provider.secondStart = currentNow
	cQuote := request(http.MethodPost, "/session", quoteBody)
	if cQuote.Code != http.StatusOK || !strings.Contains(cQuote.Body.String(), `"sessionId":"cs_2"`) || !strings.Contains(cQuote.Body.String(), `"kind":"none"`) {
		t.Fatalf("list-priced C replacement: %d %s", cQuote.Code, cQuote.Body.String())
	}
	if w := request(http.MethodGet, "/session-status?site=datatug&mode=live&session_id=cs_2", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ready":false`) {
		t.Fatalf("old A could make C ready before payment: %d %s", w.Code, w.Body.String())
	}
	provider.secondPaid = true
	if w := postEvent("evt_C_paid", "invoice.paid", `{"id":"in_2","parent":{"subscription_details":{"subscription":"sub_2"}}}`); w.Code != http.StatusOK {
		t.Fatalf("C payment: %d %s", w.Code, w.Body.String())
	}
	if got := readPlan(); got.Plan != "pro" || readOwner().OwnerSubscriptionID != "sub_2" {
		t.Fatalf("C not current: %+v owner=%+v", got, readOwner())
	}
	period := baseNow.Format("2006-01")
	moneyKey := models4datatug.NewPaidMoneyMonthKey("live", "datatug", issued.AccountID, period)
	var beforeRefund models4datatug.PaidMoneyMonth
	if err := db.Get(context.Background(), record.NewRecordWithData(moneyKey, &beforeRefund)); err != nil || beforeRefund.BasisMicroEUR <= 0 {
		t.Fatalf("A+C money basis: %+v %v", beforeRefund, err)
	}
	provider.first.phase = 3
	currentNow = baseNow.Add(4 * time.Minute)
	reviewedSettings := os.Getenv(host4datatug.PlanSettingsEnv)
	t.Setenv(host4datatug.PlanSettingsEnv, "")
	if w := postEvent("evt_A_refund", "refund.updated", `{"id":"re_1","payment_intent":"pi_1"}`); w.Code != http.StatusOK {
		t.Fatalf("late A refund: %d %s", w.Code, w.Body.String())
	}
	t.Setenv(host4datatug.PlanSettingsEnv, reviewedSettings)
	var afterRefund models4datatug.PaidMoneyMonth
	if err := db.Get(context.Background(), record.NewRecordWithData(moneyKey, &afterRefund)); err != nil {
		t.Fatal(err)
	}
	cPrice := int64(subscriptions.PlanByID("datatug-pro-monthly").Amount)
	cOnly, err := aicloud.AllocatePaidMonths(aicloud.ConfirmedPayment{
		Mode: "live", Provider: "stripe", InvoiceID: "in_2", PaymentID: "pi_2", SubscriptionID: "sub_2",
		AccountID: issued.AccountID, Currency: "EUR", ReceivedCents: cPrice,
		CashConfirmed: true, RefundsKnown: true, DisputeResolved: true,
		Lines: []aicloud.PaidServiceLine{{ID: "il_2", ProductFamily: "datatug", StartUTC: provider.secondStart, EndUTC: provider.secondStart.AddDate(0, 1, 0), CashCents: cPrice, RetainedTaxKnown: true}},
	}, "datatug")
	if err != nil || cOnly[period] <= 0 || afterRefund.BasisMicroEUR != cOnly[period] || beforeRefund.BasisMicroEUR <= afterRefund.BasisMicroEUR {
		t.Fatalf("late A refund did not leave exact C-only cash: before=%+v after=%+v C=%v err=%v", beforeRefund, afterRefund, cOnly, err)
	}
	if got := readPlan(); got.Plan != "pro" || readOwner().OwnerSubscriptionID != "sub_2" {
		t.Fatalf("late A refund replaced C entitlement: %+v owner=%+v", got, readOwner())
	}
	if w := request(http.MethodGet, "/session-status?site=datatug&mode=live&session_id=cs_2", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ready":true`) {
		t.Fatalf("C return not correlated ready after old refund: %d %s", w.Code, w.Body.String())
	}
	if w := request(http.MethodGet, "/session-status?site=datatug&mode=live&session_id=cs_1", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ready":false`) {
		t.Fatalf("old A return spuriously ready after C: %d %s", w.Code, w.Body.String())
	}
}

func signedFakeEvent(secret string, now time.Time, payload []byte) string {
	stamp := fmt.Sprint(now.Unix())
	message := append([]byte(stamp+"."), payload...)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(message)
	return "t=" + stamp + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}

func TestProHostSignedCheckoutReachesRealPlanWriter(t *testing.T) {
	registerContactusForPersonalAccountTests()
	for _, tc := range []struct {
		name, plan string
		live       bool
	}{
		{"monthly live", "datatug-pro-monthly", true},
		{"annual live", "datatug-pro-annual", true},
		{"monthly test isolated", "datatug-pro-monthly", false},
	} {
		t.Run(tc.name, func(t *testing.T) { proHostSignedJourney(t, tc.plan, tc.live) })
	}
}

func proHostSignedJourney(t *testing.T, planID string, live bool) {
	testProHostSettings(t)
	t.Setenv(AccountCheckoutArmEnv, "1")
	t.Setenv(AccountPlansEnv, planID)
	mode := "test"
	if live {
		mode = "live"
	}
	previousToken, previousInfo := firebasehost.NewFirebaseAuthToken, sneatauth.GetUserInfo
	t.Cleanup(func() { firebasehost.NewFirebaseAuthToken, sneatauth.GetUserInfo = previousToken, previousInfo })
	firebasehost.NewFirebaseAuthToken = func(context.Context, firebasehost.TokenStrProvider, bool) (*auth.Token, error) {
		return &auth.Token{UID: "buyer"}, nil
	}
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "buyer", Email: "buyer@example.test"}, ProviderUserInfo: []*sneatauth.AuthProviderUserInfo{{UID: "google-buyer", ProviderID: "google.com", Email: "buyer@example.test"}}, EmailVerified: true}, nil
	}
	db := sneatcoretesting.NewMemoryDB()
	now := time.Now().UTC().Truncate(time.Second)
	transport := &proTransport{now: now, live: live, planID: planID}
	client := stripeplumbing.NewClient("sk_test_fake").WithAPIBase("https://provider.invalid").WithHTTPClient(&http.Client{Transport: transport})
	cfg := configuredCheckout(db)
	sink := &recordingPlanSink{inner: cfg.AccountReconciliation.PlanSink}
	cfg.AccountReconciliation.PlanSink = sink
	keys := subscriptions.Keys{SecretKey: "sk_test_fake", WebhookSecret: "whsec_fake", PublishableKey: "pk_test_fake"}
	if live {
		cfg.Live = keys
	} else {
		cfg.Test = keys
	}
	cfg.Gateway = func(subscriptions.Mode, subscriptions.Keys) subscriptions.StripeGateway { return client }
	cfg.Now = func() time.Time { return now }
	if !cfg.AccountCheckoutEnabled || cfg.CheckoutAccountsForMode == nil || cfg.CheckoutAccounts != nil || cfg.AccountReconciliation.LegacyStore != cfg.Store {
		t.Fatal("mode-aware account checkout or retry ports not bound")
	}
	h := host4datatug.WithRemoteClient(http.StripPrefix(mountPrefix, subscriptions.Handler(cfg)))
	request := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://datatug.app"+mountPrefix+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer fake-token")
		r.Header.Set("Origin", "https://datatug.app")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	closed := cfg
	closed.AccountCheckoutEnabled = false
	closedHandler := host4datatug.WithRemoteClient(http.StripPrefix(mountPrefix, subscriptions.Handler(closed)))
	closedRequest := httptest.NewRequest(http.MethodPost, "https://datatug.app/v0/checkout/session", strings.NewReader(fmt.Sprintf(`{"site":"datatug","plan":%q,"mode":%q}`, planID, mode)))
	closedRequest.Header.Set("Authorization", "Bearer fake-token")
	closedReply := httptest.NewRecorder()
	closedHandler.ServeHTTP(closedReply, closedRequest)
	if closedReply.Code != http.StatusServiceUnavailable || len(transport.requests) != 0 {
		t.Fatalf("closed arm reached provider: %d %v", closedReply.Code, transport.requests)
	}
	invited := request(http.MethodPost, "/session", fmt.Sprintf(`{"site":"datatug","plan":%q,"mode":%q,"invitationId":"unbound-invite"}`, planID, mode))
	if invited.Code != http.StatusConflict || !strings.Contains(invited.Body.String(), "invitation_unavailable") || len(transport.requests) != 0 {
		t.Fatalf("unbound invitation reached provider: %d %s requests=%v", invited.Code, invited.Body.String(), transport.requests)
	}
	quote := request(http.MethodPost, "/session", fmt.Sprintf(`{"site":"datatug","plan":%q,"mode":%q}`, planID, mode))
	if quote.Code != http.StatusOK {
		t.Fatalf("checkout %d %s", quote.Code, quote.Body.String())
	}
	var issued struct{ SessionID, AccountID string }
	if err := json.Unmarshal(quote.Body.Bytes(), &issued); err != nil || issued.SessionID != "cs_1" || issued.AccountID == "" {
		t.Fatalf("issued quote: %+v %v", issued, err)
	}
	if transport.metadata["accountId"] != issued.AccountID || transport.metadata["quote"] == "" {
		t.Fatalf("provider metadata lost trusted account/quote: %v", transport.metadata)
	}
	formsAfterQuote := 0
	for _, call := range transport.requests {
		if call == "POST /v1/checkout/sessions" {
			formsAfterQuote++
		}
	}
	replayed := request(http.MethodPost, "/session", fmt.Sprintf(`{"site":"datatug","plan":%q,"mode":%q}`, planID, mode))
	formsAfterReplay := 0
	for _, call := range transport.requests {
		if call == "POST /v1/checkout/sessions" {
			formsAfterReplay++
		}
	}
	if replayed.Code != http.StatusOK || !strings.Contains(replayed.Body.String(), `"sessionId":"cs_1"`) || formsAfterReplay != formsAfterQuote {
		t.Fatalf("quoted form changed on replay: %d %s requests=%v", replayed.Code, replayed.Body.String(), transport.requests)
	}
	openSweep := &AccountSweep{}
	openReport, openErr := openSweep.Run(context.Background(), now.Add(time.Minute), db, cfg, func(_ subscriptions.Mode, keys subscriptions.Keys) subscriptions.StripeGateway {
		if keys.SecretKey == "" {
			return nil
		}
		return client
	})
	if !errors.Is(openErr, ErrAccountSweepRetry) || openReport.Retryable == 0 {
		t.Fatalf("open payable form released without provider terminal proof: %+v %v", openReport, openErr)
	}
	if marked, ok := openErr.(interface{ Retryable() bool }); !ok || !marked.Retryable() || openReport.Failed != 0 || errors.Is(openErr, ErrAccountSweepFailed) {
		t.Fatalf("still-resolving checkout must be warning-level retryable work: %+v %v", openReport, openErr)
	}
	reconcileAccountWork = func(context.Context, *subscriptions.AccountReconciliationConfig, subscriptions.StripeGateway, subscriptions.AccountReconciliationWork, time.Time) error {
		return subscriptions.ErrUntrustedFact
	}
	failedReport, failedErr := (&AccountSweep{}).Run(context.Background(), now.Add(time.Minute), db, cfg, func(subscriptions.Mode, subscriptions.Keys) subscriptions.StripeGateway { return client })
	reconcileAccountWork = subscriptions.ReconcileAccountWork
	if !errors.Is(failedErr, ErrAccountSweepFailed) || failedReport.Failed == 0 || failedErr.Error() != ErrAccountSweepRetry.Error()+"\n"+ErrAccountSweepFailed.Error() {
		t.Fatalf("non-resolving reconciliation failure must stay error-level: %+v %v", failedReport, failedErr)
	}
	if marked, ok := failedErr.(interface{ Retryable() bool }); ok && marked.Retryable() {
		t.Fatal("joined failure must not be marked retryable")
	}
	transport.phase = 1
	sink.failOnce = true
	payload := fmt.Sprintf(`{"id":"evt_paid","type":"invoice.paid","livemode":%t,"created":%d,"data":{"object":{"id":"in_1","parent":{"subscription_details":{"subscription":"sub_1"}}}}}`, live, now.Unix())
	webhook := httptest.NewRequest(http.MethodPost, "https://datatug.app/v0/checkout/webhook/stripe/"+mode, strings.NewReader(payload))
	webhook.Header.Set("Stripe-Signature", signedFakeEvent(keys.WebhookSecret, now, []byte(payload)))
	got := httptest.NewRecorder()
	h.ServeHTTP(got, webhook)
	if got.Code != http.StatusInternalServerError {
		t.Fatalf("failed plan write was not retried: %d %s", got.Code, got.Body.String())
	}
	sweep := &AccountSweep{}
	retryCfg := cfg
	if !live {
		// A previously accepted test effect still finishes if its mode key is
		// temporarily unavailable; provider-reading work stays retryable.
		retryCfg.Test = subscriptions.Keys{}
	}
	report, err := sweep.Run(context.Background(), now.Add(time.Minute), db, retryCfg, func(_ subscriptions.Mode, keys subscriptions.Keys) subscriptions.StripeGateway {
		if keys.SecretKey == "" {
			return nil
		}
		return client
	})
	if err != nil || report.Attempted == 0 || report.Retryable != 0 {
		t.Fatalf("durable fake retry: %+v %v", report, err)
	}
	status := request(http.MethodGet, "/session-status?site=datatug&mode="+mode+"&session_id="+issued.SessionID, "")
	if status.Code != http.StatusOK {
		t.Fatalf("purchase status %d %s", status.Code, status.Body.String())
	}
	if !strings.Contains(status.Body.String(), `"ready":true`) {
		var plan models4datatug.PlanRecord
		planKey := models4datatug.NewCurrentPlanKey(issued.AccountID)
		if !live {
			planKey = models4datatug.NewTestPlanKey(issued.AccountID)
		}
		planErr := db.Get(context.Background(), record.NewRecordWithData(planKey, &plan))
		var owner subscriptions.AccountOwnerFence
		ownerErr := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			var err error
			owner, err = cfg.AccountReconciliation.Store.ReadAccountOwner(ctx, tx, subscriptions.Mode(mode), "datatug", issued.AccountID)
			return err
		})
		var all []subscriptions.AccountReconciliationWork
		for cursor, steps := "", 0; steps < 8; steps++ {
			work, next, scanErr := subscriptions.ScanAccountReconciliationWork(context.Background(), db, subscriptions.Mode(mode), "datatug", cursor, 100)
			if scanErr != nil {
				t.Fatal(scanErr)
			}
			all = append(all, work...)
			if next == "" {
				break
			}
			cursor = next
		}
		t.Fatalf("purchase is not correlated ready: %s plan=%+v planErr=%v owner=%+v ownerErr=%v work=%+v effects=%+v requests=%v", status.Body.String(), plan, planErr, owner, ownerErr, all, sink.effects, transport.requests)
	}
	disabled := cfg
	disabled.EnabledAccountPlans = nil
	disabled.AccountCheckoutEnabled = false
	disabledHandler := host4datatug.WithRemoteClient(http.StripPrefix(mountPrefix, subscriptions.Handler(disabled)))
	disabledStatus := httptest.NewRecorder()
	disabledRequest := httptest.NewRequest(http.MethodGet, "https://datatug.app/v0/checkout/session-status?site=datatug&mode="+mode+"&session_id="+issued.SessionID, nil)
	disabledRequest.Header.Set("Authorization", "Bearer fake-token")
	disabledRequest.Header.Set("Origin", "https://datatug.app")
	disabledHandler.ServeHTTP(disabledStatus, disabledRequest)
	if disabledStatus.Code != http.StatusOK || !strings.Contains(disabledStatus.Body.String(), `"ready":true`) {
		t.Fatalf("historical payable status lost after new checkout arm closed: %d %s", disabledStatus.Code, disabledStatus.Body.String())
	}
	var currentPlan models4datatug.PlanRecord
	planKey := models4datatug.NewCurrentPlanKey(issued.AccountID)
	if !live {
		planKey = models4datatug.NewTestPlanKey(issued.AccountID)
	}
	if err := db.Get(context.Background(), record.NewRecordWithData(planKey, &currentPlan)); err != nil || currentPlan.Plan != "pro" {
		t.Fatalf("plan written through the library: %+v %v", currentPlan, err)
	}
	if len(transport.requests) < 8 {
		t.Fatalf("provider facts were not read: %v", transport.requests)
	}
	if live && planID == "datatug-pro-monthly" {
		// A later terminal provider fact must still reach the writer after an
		// operator removes current selling settings; the old paid quote is
		// already committed and must not depend on today's Pro arm.
		t.Setenv(host4datatug.PlanSettingsEnv, "")
		transport.phase = 2
		terminalPayload := fmt.Sprintf(`{"id":"evt_ended","type":"customer.subscription.deleted","livemode":true,"created":%d,"data":{"object":{"id":"sub_1"}}}`, now.Add(2*time.Minute).Unix())
		terminalRequest := httptest.NewRequest(http.MethodPost, "https://datatug.app/v0/checkout/webhook/stripe/live", strings.NewReader(terminalPayload))
		terminalRequest.Header.Set("Stripe-Signature", signedFakeEvent(keys.WebhookSecret, now.Add(2*time.Minute), []byte(terminalPayload)))
		terminalReply := httptest.NewRecorder()
		h.ServeHTTP(terminalReply, terminalRequest)
		if terminalReply.Code != http.StatusOK {
			t.Fatalf("historical terminal reconciliation after settings removal: %d %s", terminalReply.Code, terminalReply.Body.String())
		}
		var terminal models4datatug.PlanRecord
		if err := db.Get(context.Background(), record.NewRecordWithData(models4datatug.NewCurrentPlanKey(issued.AccountID), &terminal)); err != nil || terminal.Plan != "free" {
			t.Fatalf("terminal plan after settings removal: %+v %v", terminal, err)
		}
		period := now.Format("2006-01")
		moneyKey := models4datatug.NewPaidMoneyMonthKey(mode, "datatug", issued.AccountID, period)
		var beforeRefund models4datatug.PaidMoneyMonth
		if err := db.Get(context.Background(), record.NewRecordWithData(moneyKey, &beforeRefund)); err != nil || beforeRefund.BasisMicroEUR <= 0 {
			t.Fatalf("paid basis before refund: %+v %v", beforeRefund, err)
		}
		transport.phase = 3
		refundPayload := fmt.Sprintf(`{"id":"evt_refund","type":"refund.updated","livemode":true,"created":%d,"data":{"object":{"id":"re_1","payment_intent":"pi_1"}}}`, now.Add(3*time.Minute).Unix())
		refundRequest := httptest.NewRequest(http.MethodPost, "https://datatug.app/v0/checkout/webhook/stripe/live", strings.NewReader(refundPayload))
		refundRequest.Header.Set("Stripe-Signature", signedFakeEvent(keys.WebhookSecret, now.Add(3*time.Minute), []byte(refundPayload)))
		refundReply := httptest.NewRecorder()
		h.ServeHTTP(refundReply, refundRequest)
		if refundReply.Code != http.StatusOK {
			t.Fatalf("historical refund after settings removal: %d %s", refundReply.Code, refundReply.Body.String())
		}
		var afterRefund models4datatug.PaidMoneyMonth
		if err := db.Get(context.Background(), record.NewRecordWithData(moneyKey, &afterRefund)); err != nil || afterRefund.BasisMicroEUR != 0 {
			t.Fatalf("fully refunded basis still available: before=%+v after=%+v err=%v", beforeRefund, afterRefund, err)
		}
	}
}
