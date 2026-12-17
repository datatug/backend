// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/host4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/checkoutswitch"
	"github.com/sneat-co/paymentus/backend/exactlyonce"
	"github.com/sneat-co/paymentus/backend/moneymodule"
	"github.com/sneat-co/paymentus/backend/stripemeta"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/stripesubs"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"github.com/stretchr/testify/require"
)

// noWriteProDB fails the test when a read-write transaction opens.
type noWriteProDB struct {
	dal.DB
	t *testing.T
}

func (d noWriteProDB) RunReadwriteTransaction(context.Context, dal.RWTxWorker, ...dal.TransactionOption) error {
	d.t.Helper()
	d.t.Error("a refused start opened a write transaction")
	return errors.New("no writes expected")
}

// requireRefusedWithoutWrites expects SaveCard to refuse req before it opens
// a transaction or calls Stripe in either mode. It returns that refusal.
func (r *proRig) requireRefusedWithoutWrites(t *testing.T, req ProCheckoutRequest, want ...error) error {
	t.Helper()
	db, before := r.pro.db, r.fakes.calls()
	r.pro.db = noWriteProDB{DB: db, t: t}
	_, err := r.pro.SaveCard(t.Context(), req)
	r.pro.db = db
	require.Error(t, err)
	for _, target := range want {
		require.ErrorIs(t, err, target)
	}
	var start models4datatug.ProStart
	readErr := r.db.Get(t.Context(), record.NewRecordWithData(models4datatug.NewProStartKey(req.SpaceID, req.Ref), &start))
	require.True(t, record.IsNotFound(readErr), "refused start was stored: %+v %v", start, readErr)
	require.Equal(t, before, r.fakes.calls(), "a refused start called Stripe")
	return err
}

func requireNotErrors(t *testing.T, err error, not ...error) {
	t.Helper()
	for _, target := range not {
		require.NotErrorIs(t, err, target)
	}
}

func TestNewProProductRequiresSwitch(t *testing.T) {
	db, fake := sneatcoretesting.NewInMemoryTestDB(), newFakeProStripe(false)
	cfg := ProProductConfig{
		PlanDB: db, DispatcherDB: db, Scope: proTestScope,
		Stripe: func(bool) stripesubs.Stripe { return fake }, MoneyStripe: fake,
		Disputes: moneymodule.StripeDisputes{Stripe: fake},
	}
	_, err := NewProProduct(cfg)
	require.ErrorIs(t, err, stripesubs.ErrConfig)
	require.ErrorContains(t, err, "Switch")

	cfg.Switch = checkoutswitch.NewGate(db)
	_, err = NewProProduct(cfg)
	require.NoError(t, err)
}

func TestProLiveReadinessAndAllowlistFromEnvironment(t *testing.T) {
	t.Setenv(AccountCheckoutArmEnv, "")
	t.Setenv(AccountPlansEnv, ProMonthlyPlanID)
	t.Setenv(host4datatug.PlanSettingsEnv, validPlanSettingsJSON(t))
	r := newProRigFromEnv(t, true)

	annual := proCardRequest("annual", true)
	err := r.requireRefusedWithoutWrites(t, annual, ErrProPlanNotEnabled, ErrProStartInvalid)
	requireNotErrors(t, err, ErrProLiveNotReady, checkoutswitch.ErrCheckoutDisabled)
	require.EqualValues(t, 1, r.gate.reads.Load(), "the switch is checked before the allowlist")

	// The listed plan sells on the same product, through to its paid term.
	startAndActivatePro(t, r, "monthly", ProMonthlyPlanID, 1900)
	plan, _ := r.readPlan(t, proTestSpace)
	require.Equal(t, "pro", plan.Plan)

	// The allowlist is for LIVE starts only.
	r.useMode(t, false)
	_, err = r.pro.SaveCard(t.Context(), proCardRequest("annual_test", false))
	require.NoError(t, err)
}

// While Pro does not sell in LIVE, a LIVE start gets the switch's answer, not
// a report about a LIVE configuration that nobody has turned on.
func TestProSwitchIsCheckedBeforeLiveConfiguration(t *testing.T) {
	down := errors.New("firestore is down")
	for name, tc := range map[string]struct {
		plans, settings string
		live            error // the refusal once the switch sells in LIVE
		not             error
	}{
		"configuration unset":    {live: ErrProLiveNotReady, not: ErrProPlanNotEnabled},
		"plan off the allowlist": {plans: ProMonthlyPlanID, settings: validPlanSettingsJSON(t), live: ErrProPlanNotEnabled, not: ErrProLiveNotReady},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(AccountPlansEnv, tc.plans)
			t.Setenv(host4datatug.PlanSettingsEnv, tc.settings)
			r := newProRigFromEnv(t, true)
			req := proCardRequest("early", true)
			configuration := []error{ErrProLiveNotReady, ErrProPlanNotEnabled, ErrProStartInvalid}

			// Malformed input is refused before the switch is even read.
			r.setSwitch(t, checkoutswitch.Disabled)
			for _, invalid := range []func(*ProCheckoutRequest){
				func(q *ProCheckoutRequest) { q.PlanID = "unknown" },
				func(q *ProCheckoutRequest) { q.Price = stripeplumbing.SubscriptionPrice{} },
			} {
				malformed := req
				invalid(&malformed)
				err := r.requireRefusedWithoutWrites(t, malformed, ErrProStartInvalid)
				requireNotErrors(t, err, checkoutswitch.ErrCheckoutDisabled, ErrProLiveNotReady, ErrProPlanNotEnabled)
			}
			require.Zero(t, r.gate.reads.Load())

			err := r.requireRefusedWithoutWrites(t, req, checkoutswitch.ErrCheckoutDisabled)
			requireNotErrors(t, err, append(configuration, checkoutswitch.ErrModeChanged, checkoutswitch.ErrSettingsUnavailable)...)

			r.setSwitch(t, checkoutswitch.Test)
			err = r.requireRefusedWithoutWrites(t, req, checkoutswitch.ErrCheckoutDisabled, checkoutswitch.ErrModeChanged)
			requireNotErrors(t, err, append(configuration, checkoutswitch.ErrSettingsUnavailable)...)

			r.gate.err = down
			err = r.requireRefusedWithoutWrites(t, req, checkoutswitch.ErrCheckoutDisabled, checkoutswitch.ErrSettingsUnavailable, down)
			requireNotErrors(t, err, append(configuration, checkoutswitch.ErrModeChanged)...)

			r.gate.err = nil
			r.setSwitch(t, checkoutswitch.Live)
			err = r.requireRefusedWithoutWrites(t, req, tc.live)
			requireNotErrors(t, err, tc.not, checkoutswitch.ErrCheckoutDisabled)
		})
	}
}

// An identifier Paymentus would refuse never stores a start, even while the
// switch sells Pro in the request's mode.
func TestProSaveCardRefusesMalformedIdentifiers(t *testing.T) {
	for _, live := range []bool{true, false} {
		for field, set := range map[string]func(*ProCheckoutRequest, string){
			"SpaceID":   func(q *ProCheckoutRequest, id string) { q.SpaceID = id },
			"Ref":       func(q *ProCheckoutRequest, id string) { q.Ref = id },
			"RequestID": func(q *ProCheckoutRequest, id string) { q.RequestID = id },
		} {
			t.Run(string(checkoutswitch.ModeOf(live))+"/"+field, func(t *testing.T) {
				r := newProRig(t, live)
				req := proCardRequest("malformed", live)
				for _, id := range []string{"", "bad-id", "bad id", "bad_id\n", strings.Repeat("a", 129)} {
					malformed := req
					set(&malformed, id)
					err := r.requireRefusedWithoutWrites(t, malformed, ErrProStartInvalid)
					requireNotErrors(t, err, checkoutswitch.ErrCheckoutDisabled, ErrProLiveNotReady, ErrProPlanNotEnabled)
				}
				require.Zero(t, r.gate.reads.Load())

				// The longest identifier Paymentus accepts still starts.
				set(&req, "A9_.:"+strings.Repeat("a", 123))
				_, err := r.pro.SaveCard(t.Context(), req)
				require.NoError(t, err)
			})
		}
	}
}

func TestProSwitchRefusesBeforeAnyWrite(t *testing.T) {
	down := errors.New("firestore is down")
	for _, live := range []bool{true, false} {
		mode := checkoutswitch.ModeOf(live)
		for name, tc := range map[string]struct {
			arrange func(*testing.T, *proRig)
			want    []error // besides ErrCheckoutDisabled
			not     []error
		}{
			"disabled": {
				arrange: func(t *testing.T, r *proRig) { r.setSwitch(t, checkoutswitch.Disabled) },
				not:     []error{checkoutswitch.ErrModeChanged, checkoutswitch.ErrSettingsUnavailable},
			},
			"no settings document": {
				arrange: func(t *testing.T, r *proRig) {
					require.NoError(t, r.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
						return tx.Delete(ctx, checkoutswitch.Key())
					}))
				},
				not: []error{checkoutswitch.ErrModeChanged, checkoutswitch.ErrSettingsUnavailable},
			},
			"other mode": {
				arrange: func(t *testing.T, r *proRig) { r.setSwitch(t, otherProMode(mode)) },
				want:    []error{checkoutswitch.ErrModeChanged},
				not:     []error{checkoutswitch.ErrSettingsUnavailable},
			},
			"settings unavailable": {
				arrange: func(_ *testing.T, r *proRig) { r.gate.err = down },
				want:    []error{checkoutswitch.ErrSettingsUnavailable, down},
				not:     []error{checkoutswitch.ErrModeChanged},
			},
		} {
			t.Run(string(mode)+"/"+name, func(t *testing.T) {
				r := newProRig(t, live)
				tc.arrange(t, r)
				req := proCardRequest("refused", live)
				err := r.requireRefusedWithoutWrites(t, req, append(tc.want, checkoutswitch.ErrCheckoutDisabled)...)
				requireNotErrors(t, err, tc.not...)

				// The refusal consumed nothing: the same request starts once
				// the product sells in its mode again.
				r.gate.err = nil
				r.setSwitch(t, mode)
				_, err = r.pro.SaveCard(t.Context(), req)
				require.NoError(t, err)
			})
		}
	}
}

// The switch changes after SaveCard stored the start, before Paymentus reads
// it again.
func TestProSwitchChangeAfterStartIsStored(t *testing.T) {
	down := errors.New("firestore is down")
	for _, live := range []bool{true, false} {
		mode := checkoutswitch.ModeOf(live)
		for name, tc := range map[string]struct {
			change func(*testing.T, *proRig)
			want   []error // besides ErrCheckoutDisabled
			not    []error
		}{
			"disabled": {
				change: func(t *testing.T, r *proRig) { r.setSwitch(t, checkoutswitch.Disabled) },
				not:    []error{checkoutswitch.ErrModeChanged, checkoutswitch.ErrSettingsUnavailable},
			},
			"other mode": {
				change: func(t *testing.T, r *proRig) { r.setSwitch(t, otherProMode(mode)) },
				want:   []error{checkoutswitch.ErrModeChanged},
				not:    []error{checkoutswitch.ErrSettingsUnavailable},
			},
			"settings unavailable": {
				change: func(_ *testing.T, r *proRig) { r.gate.err = down },
				want:   []error{checkoutswitch.ErrSettingsUnavailable, down},
				not:    []error{checkoutswitch.ErrModeChanged},
			},
		} {
			t.Run(string(mode)+"/"+name, func(t *testing.T) {
				r := newProRig(t, live)
				r.gate.afterRead = func() { tc.change(t, r) }
				req := proCardRequest("interrupted", live)
				_, err := r.pro.SaveCard(t.Context(), req)
				for _, want := range append(tc.want, checkoutswitch.ErrCheckoutDisabled) {
					require.ErrorIs(t, err, want)
				}
				requireNotErrors(t, err, tc.not...)
				require.Empty(t, r.fake.customers)
				require.Empty(t, r.fake.sessions)
				stored := r.readStart(t, proTestSpace, req.Ref)
				require.Empty(t, stored.SessionID)
				require.Empty(t, stored.RefusalCode)

				// The other mode cannot take over the stored reference, even on
				// identical commercial terms.
				r.gate.err = nil
				r.useMode(t, !live)
				crossed := req
				crossed.Live = !live
				requireCrossedRefRefused := func() {
					t.Helper()
					before := r.readStart(t, proTestSpace, req.Ref)
					calls := r.fakes.calls()
					_, err := r.pro.SaveCard(t.Context(), crossed)
					require.Equal(t, calls, r.fakes.calls(), "a crossed reference called Stripe")
					require.ErrorIs(t, err, ErrProStartInvalid)
					requireNotErrors(t, err, checkoutswitch.ErrCheckoutDisabled, ErrProPlanNotEnabled, ErrProAlreadySubscribed)
					require.Equal(t, before, r.readStart(t, proTestSpace, req.Ref))
				}
				requireCrossedRefRefused()
				require.Empty(t, r.fake.customers)
				require.Empty(t, r.fake.sessions)
				require.Empty(t, r.fakes.of(live).customers)
				require.Empty(t, r.fakes.of(live).sessions)
				require.Equal(t, stored, r.readStart(t, proTestSpace, req.Ref))

				// A fresh start in the new mode subscribes.
				startAndActivatePro(t, r, "fresh", ProMonthlyPlanID, 1900)
				require.Equal(t, stored, r.readStart(t, proTestSpace, req.Ref))

				// The identical request resumes when its mode returns.
				r.useMode(t, live)
				setup, err := r.pro.SaveCard(t.Context(), req)
				require.NoError(t, err)
				require.Equal(t, stored, r.readStart(t, proTestSpace, req.Ref))
				require.NoError(t, r.completeProSetup(t, setup.ID, req.Ref))
				r.runTasks(t)
				require.Len(t, r.fake.creates, 1)
				require.Equal(t, req.Ref, r.fake.creates[0].Owner.Ref)

				// Nor can it take over the reference once the start completed.
				r.useMode(t, !live)
				requireCrossedRefRefused()
				require.Len(t, r.fake.creates, 1)
				require.Equal(t, "fresh", r.fake.creates[0].Owner.Ref)
			})
		}
	}
}

// The switch changes after both entry checks passed, so the Stripe client's
// own gate is what refuses the card page.
func TestProSwitchChangeAtStripeTransport(t *testing.T) {
	for _, live := range []bool{true, false} {
		t.Run(string(checkoutswitch.ModeOf(live)), func(t *testing.T) {
			var r *proRig
			var onCustomer func()
			var pages []string // the Stripe key of each card page created
			var lastPage url.Values
			owner := proOwnerMeta(proTestSpace, "existing")
			ownerJSON, err := json.Marshal(owner)
			require.NoError(t, err)
			transport := invoiceFixtureTransport(func(req *http.Request) (*http.Response, error) {
				if got := req.Header.Get("Stripe-Version"); got != stripeplumbing.APIVersion {
					t.Errorf("%s %s sent API version %q", req.Method, req.URL.Path, got)
				}
				var body string
				switch req.Method + " " + req.URL.Path {
				case "GET /v1/customers/search":
					body = `{"data":[]}`
				case "POST /v1/customers":
					body = `{"id":"cus_fixture"}`
					if onCustomer != nil {
						onCustomer()
					}
				case "POST /v1/checkout/sessions":
					if err := req.ParseForm(); err != nil {
						t.Errorf("card page form: %v", err)
					}
					lastPage = req.PostForm
					secretKey, _, _ := req.BasicAuth()
					pages = append(pages, secretKey)
					body = fmt.Sprintf(`{"id":"cs_%d","url":"https://checkout.stripe.com/cs_%d"}`, len(pages), len(pages))
				case "GET /v1/subscriptions/sub_existing":
					body = fmt.Sprintf(`{
						"id":"sub_existing","status":"active","livemode":%t,"customer":"cus_fixture","metadata":%s,
						"items":{"has_more":false,"data":[{"id":"si_fixture","current_period_start":1796083200,"current_period_end":1798761600}]}
					}`, live, ownerJSON)
				default:
					t.Errorf("unexpected Stripe request: %s %s", req.Method, req.URL)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			key := map[bool]string{true: "sk_live_fixture", false: "sk_test_fixture"}
			newClient := func(live bool) stripesubs.Stripe {
				return stripeplumbing.NewClient(key[live]).
					WithAPIBase("https://stripe.invalid").
					WithHTTPClient(&http.Client{Transport: transport}).
					WithCheckoutGate(lateProGate{&r})
			}
			r = newProRigWithStripe(t, live, newClient)
			r.pro.liveReady, r.pro.enabledLivePlans = true, map[string]bool{ProAnnualPlanID: true}

			onCustomer = func() { r.setSwitch(t, checkoutswitch.ModeOf(!live)) }
			req := proCardRequest("interrupted", live)
			_, err = r.pro.SaveCard(t.Context(), req)
			require.ErrorIs(t, err, checkoutswitch.ErrCheckoutDisabled)
			require.ErrorIs(t, err, checkoutswitch.ErrModeChanged)
			require.NotErrorIs(t, err, checkoutswitch.ErrSettingsUnavailable)
			require.Empty(t, pages, "Stripe opened a card page in a mode that no longer sells")
			stored := r.readStart(t, proTestSpace, req.Ref)
			require.Empty(t, stored.SessionID)
			require.Empty(t, stored.RefusalCode)

			onCustomer = nil
			_, err = r.pro.SaveCard(t.Context(), proCardRequest("fresh", !live))
			require.NoError(t, err)
			r.setSwitch(t, checkoutswitch.ModeOf(live))
			_, err = r.pro.SaveCard(t.Context(), req)
			require.NoError(t, err)
			require.Equal(t, []string{key[!live], key[live]}, pages)
			require.Equal(t, stored, r.readStart(t, proTestSpace, req.Ref))
			require.NotContains(t, lastPage, "metadata["+stripesubs.MetadataUpdateCard+"]")

			// With Pro's sales off, the same client still opens the card page
			// of an existing subscription, and refuses any other.
			r.setSwitch(t, checkoutswitch.Disabled)
			client := newClient(live)
			_, err = client.CreateSetupCheckout(t.Context(), stripeplumbing.SetupCheckoutRequest{
				Customer: "cus_fixture", Currency: "EUR", SuccessURL: "https://datatug.app/ok", IdempotencyKey: "new",
				Owner: stripemeta.Owner{Product: ProProductID, Scope: proTestScope, Space: proTestSpace, Ref: "existing"},
			})
			require.ErrorIs(t, err, checkoutswitch.ErrCheckoutDisabled)
			require.Len(t, pages, 2)
			reads := r.gate.reads.Load()
			card, err := r.pro.UpdateCard(t.Context(), stripesubs.UpdateCardRequest{
				Command:  stripesubs.Command{Space: proTestSpace, Ref: "existing", Live: live, Subscription: "sub_existing"},
				Currency: "EUR", SuccessURL: "https://datatug.app/ok", RequestID: "req_card",
			})
			require.NoError(t, err)
			require.Equal(t, stripeplumbing.SetupCheckout{ID: "cs_3", URL: "https://checkout.stripe.com/cs_3"}, card)
			require.Equal(t, []string{key[!live], key[live], key[live]}, pages)
			require.Equal(t, reads, r.gate.reads.Load(), "a card update read the checkout switch")
			require.Equal(t, "setup", lastPage.Get("mode"))
			require.Equal(t, "cus_fixture", lastPage.Get("customer"))
			require.Equal(t, "sub_existing", lastPage.Get("metadata["+stripesubs.MetadataUpdateCard+"]"))
			for k, v := range owner {
				require.Equal(t, v, lastPage.Get("metadata["+k+"]"))
			}
		})
	}
}

// lateProGate is the gate of a rig whose Stripe clients are built before it.
type lateProGate struct{ r **proRig }

func (g lateProGate) EffectiveMode(ctx context.Context, product, walletProduct string) (checkoutswitch.Mode, error) {
	return (*g.r).gate.EffectiveMode(ctx, product, walletProduct)
}

// Once a start is admitted, nothing about its subscription reads the switch.
func TestProServicingIgnoresSwitch(t *testing.T) {
	for _, live := range []bool{true, false} {
		for _, now := range []checkoutswitch.Mode{checkoutswitch.Disabled, checkoutswitch.ModeOf(!live)} {
			t.Run(fmt.Sprintf("%s while %s", checkoutswitch.ModeOf(live), now), func(t *testing.T) {
				r := newProRig(t, live)
				var admitted int64
				r.onAdmitted = func() {
					r.setSwitch(t, now)
					admitted = r.gate.reads.Load()
				}
				// Ready, subscription_create and the first invoice.paid.
				subID, first, pi := startAndActivatePro(t, r, "admitted", ProMonthlyPlanID, 1900)
				requirePlan := func(want string) {
					t.Helper()
					plan, _ := r.readPlan(t, proTestSpace)
					require.Equal(t, want, plan.Plan)
				}
				requirePlan("pro")

				cmd := stripesubs.Command{Space: proTestSpace, Ref: "admitted", Live: live, Subscription: subID}
				card, err := r.pro.UpdateCard(t.Context(), stripesubs.UpdateCardRequest{
					Command: cmd, Currency: "EUR", SuccessURL: "https://datatug.app/ok", RequestID: "req_card",
				})
				require.NoError(t, err)
				require.NoError(t, r.completeProSetup(t, card.ID, "admitted"))
				r.runTasks(t)
				require.Equal(t, r.fake.sessions[card.ID].PaymentMethod, r.fake.subs[subID].DefaultPaymentMethod)
				require.Len(t, r.fake.creates, 1, "a card update created a subscription")

				r.fake.hostedInvoices["in_open"] = stripeplumbing.HostedInvoice{
					ID: "in_open", Subscription: subID, Status: "open", Live: live,
					URL: "https://invoice.stripe.com/in_open", Owner: proOwnerMeta(proTestSpace, "admitted"),
				}
				page, err := r.pro.HostedInvoiceURL(t.Context(), cmd, "in_open")
				require.NoError(t, err)
				require.Equal(t, "https://invoice.stripe.com/in_open", page)

				dispute := func(event, status string, entries ...int64) {
					t.Helper()
					r.clock.advance(time.Minute)
					d := moneymodule.Dispute{ID: "dp_1", Status: status, Amount: 1900, Currency: "EUR"}
					for i, amount := range entries {
						d.BalanceTransactions = append(d.BalanceTransactions, moneymodule.DisputeBalanceTransaction{
							ID: fmt.Sprintf("txn_%d", i), Amount: amount, Net: amount,
						})
					}
					r.fake.setDispute(pi, d)
					res, err := r.dispatchObj(t, "", event, map[string]any{
						"id": "dp_1", "object": "dispute", "payment_intent": pi, "status": status,
					})
					require.NoError(t, err)
					require.Equal(t, exactlyonce.OutcomeProcessed, res.Outcome)
				}
				dispute("charge.dispute.closed", "lost", -1900)
				requirePlan("free")
				dispute("charge.dispute.funds_reinstated", "won", -1900, 1900)
				requirePlan("pro")

				r.clock.advance(time.Minute)
				renewal := proRenewal(r.fake.invoices[first], "in_renewal")
				r.currentCycle(renewal)
				r.sendProInvoice(t, renewal)
				plan, _ := r.readPlan(t, proTestSpace)
				require.True(t, plan.PaidUntil.Equal(renewal.PeriodEnd))

				_, err = r.pro.Cancel(t.Context(), r.runner, "cmd_datatugproswitch1", cmd, true)
				require.NoError(t, err)
				r.runTasks(t)
				require.True(t, r.fake.subs[subID].CancelAtPeriodEnd)

				r.clock.advance(time.Minute)
				r.refundRenewal(t, renewal.ID)
				requirePlan("free")

				require.Equal(t, admitted, r.gate.reads.Load(), "servicing read the checkout switch")
				other := proCardRequest("other", live)
				other.SpaceID = "space_other"
				_ = r.requireRefusedWithoutWrites(t, other, checkoutswitch.ErrCheckoutDisabled)
				require.Equal(t, newFakeProStripe(!live), r.fakes.of(!live), "servicing reached the other mode's Stripe client")
			})
		}
	}
}

// One space can hold a TEST and a LIVE subscription. Its buyer manages each
// by its stored mode, whatever the switch says now.
func TestProManagementIgnoresSwitch(t *testing.T) {
	for _, now := range []checkoutswitch.Mode{checkoutswitch.Live, checkoutswitch.Test, checkoutswitch.Disabled} {
		t.Run(string(now), func(t *testing.T) {
			r := newProRig(t, true)
			subs := map[string]string{}
			subs["live"], _, _ = startAndActivatePro(t, r, "in_live", ProMonthlyPlanID, 1900)
			r.useMode(t, false)
			subs["test"], _, _ = startAndActivatePro(t, r, "in_test", ProAnnualPlanID, 19000)
			r.setSwitch(t, now)
			reads := r.gate.reads.Load()

			fakes := map[string]*fakeProStripe{"live": r.fakes.live, "test": r.fakes.test}
			for _, f := range fakes {
				require.Len(t, f.subs, 1)
				f.subCalls = nil
			}

			h := managementForRig(r).Handler(managementAuth)
			ids := map[string]string{}
			for mode, planID := range map[string]string{"live": ProMonthlyPlanID, "test": ProAnnualPlanID} {
				items := listManagement(t, h, proTestBuyer, mode)
				require.Len(t, items, 1)
				item := items[0].(map[string]any)
				require.Equal(t, planID, item["planId"])
				require.Equal(t, "active", item["status"])
				require.Equal(t, true, item["canCancel"])
				ids[mode] = item["accountId"].(string)
				require.Equal(t, item, managementResponse(t, managementRequest(h, "GET", "/subscription?mode="+mode+"&account_id="+ids[mode], proTestBuyer, ""), 200))
				require.Empty(t, listManagement(t, h, "other-buyer", mode))
			}
			// An account ID never reaches the other mode's subscription.
			require.Equal(t, "not_found", managementResponse(t, cancelManagement(h, proTestBuyer, "live", ids["test"]), 404)["code"])
			require.Equal(t, "not_found", managementResponse(t, cancelManagement(h, proTestBuyer, "test", ids["live"]), 404)["code"])

			for _, f := range fakes {
				require.Empty(t, f.subCalls, "a management read or a refused cancellation called Stripe")
			}

			for mode, other := range map[string]string{"live": "test", "test": "live"} {
				fakes[mode].subCalls, fakes[other].subCalls = nil, nil
				before := fakes[other].subs[subs[other]]
				require.Equal(t, "cancellation_resolving", managementResponse(t, cancelManagement(h, proTestBuyer, mode, ids[mode]), 409)["code"])
				r.runTasks(t)
				require.True(t, fakes[mode].subs[subs[mode]].CancelAtPeriodEnd)
				require.Len(t, fakes[mode].updates, 1)
				require.Contains(t, fakes[mode].subCalls, "update "+subs[mode])
				for _, call := range fakes[mode].subCalls {
					require.Contains(t, []string{"read " + subs[mode], "update " + subs[mode]}, call)
				}
				require.Empty(t, fakes[other].subCalls, "a %s cancellation reached the %s Stripe client", mode, other)
				require.Equal(t, before, fakes[other].subs[subs[other]])
			}
			require.Equal(t, reads, r.gate.reads.Load(), "management read the checkout switch")
		})
	}
}

func TestFakeProStripeCustomers(t *testing.T) {
	for _, live := range []bool{true, false} {
		t.Run(proMode(live), func(t *testing.T) {
			ctx := t.Context()
			stripes := newProStripes()
			f := stripes.of(live)
			seen := map[string]string{}
			for want, ensure := range map[string]func() (string, error){
				"prod:space_ann":         func() (string, error) { return f.EnsurePayerCustomer(ctx, "prod", "space_ann") },
				"prod:datatug:space_ann": func() (string, error) { return f.EnsureProductPayerCustomer(ctx, "prod", "datatug", "space_ann") },
				"prod:datatug:space_bob": func() (string, error) { return f.EnsureProductPayerCustomer(ctx, "prod", "datatug", "space_bob") },
				"dev:datatug:space_ann":  func() (string, error) { return f.EnsureProductPayerCustomer(ctx, "dev", "datatug", "space_ann") },
			} {
				customer, err := ensure()
				require.NoError(t, err)
				require.Empty(t, seen[customer], "%s shares a customer", want)
				seen[customer] = want
				again, err := ensure()
				require.NoError(t, err)
				require.Equal(t, customer, again)
				got, err := f.CustomerPayerSpace(ctx, customer)
				require.NoError(t, err)
				require.Equal(t, want, got)

				// The other mode has no such customer.
				_, err = stripes.of(!live).CustomerPayerSpace(ctx, customer)
				var missing *stripeplumbing.APIError
				require.ErrorAs(t, err, &missing)
				require.Equal(t, http.StatusNotFound, missing.StatusCode)
			}
			got, err := f.CustomerPayerSpace(ctx, "cus_unknown")
			require.Error(t, err)
			require.Empty(t, got)
		})
	}
}

// DataTug's setup session belongs to the customer of its own payer space.
func TestProSetupUsesPayerSpaceCustomer(t *testing.T) {
	r := newProRig(t, true)
	session := r.fake.sessions[openProSetup(t, r, "payer")]
	payer, err := r.fake.CustomerPayerSpace(t.Context(), session.Customer)
	require.NoError(t, err)
	require.Equal(t, proTestScope+":"+proTestSpace, payer)
}

func TestFakeProStripeCardUpdateChecks(t *testing.T) {
	const subID = "sub_existing"
	for _, live := range []bool{true, false} {
		for name, tc := range map[string]struct {
			arrange func(*stripeplumbing.SetupCheckoutRequest, *stripeplumbing.Subscription)
			id      string
			missing bool
			ok      bool
		}{
			"bound":              {ok: true},
			"past due":           {ok: true, arrange: func(_ *stripeplumbing.SetupCheckoutRequest, s *stripeplumbing.Subscription) { s.Status = "past_due" }},
			"not a subscription": {id: "si_existing"},
			"prefix only":        {id: "sub_"},
			"unknown":            {id: "sub_unknown", missing: true},
			"no customer": {arrange: func(q *stripeplumbing.SetupCheckoutRequest, s *stripeplumbing.Subscription) {
				q.Customer, s.Customer = "", ""
			}},
			"other customer": {arrange: func(q *stripeplumbing.SetupCheckoutRequest, _ *stripeplumbing.Subscription) { q.Customer = "cus_other" }},
			"no ref": {arrange: func(q *stripeplumbing.SetupCheckoutRequest, s *stripeplumbing.Subscription) {
				q.Owner.Ref, s.Metadata[stripemeta.KeyRef] = "", ""
			}},
			"other product": {arrange: func(q *stripeplumbing.SetupCheckoutRequest, _ *stripeplumbing.Subscription) {
				q.Owner.Product = "other"
			}},
			"other scope": {arrange: func(q *stripeplumbing.SetupCheckoutRequest, _ *stripeplumbing.Subscription) { q.Owner.Scope = "dev" }},
			"other space": {arrange: func(q *stripeplumbing.SetupCheckoutRequest, _ *stripeplumbing.Subscription) {
				q.Owner.Space = "space_bob"
			}},
			"other ref":  {arrange: func(q *stripeplumbing.SetupCheckoutRequest, _ *stripeplumbing.Subscription) { q.Owner.Ref = "other" }},
			"other mode": {arrange: func(_ *stripeplumbing.SetupCheckoutRequest, s *stripeplumbing.Subscription) { s.Live = !s.Live }},
			"canceled":   {arrange: func(_ *stripeplumbing.SetupCheckoutRequest, s *stripeplumbing.Subscription) { s.Status = "canceled" }},
			"incomplete, expired": {arrange: func(_ *stripeplumbing.SetupCheckoutRequest, s *stripeplumbing.Subscription) {
				s.Status = "incomplete_expired"
			}},
		} {
			t.Run(proMode(live)+"/"+name, func(t *testing.T) {
				f := newFakeProStripe(live)
				req := stripeplumbing.SetupCheckoutRequest{
					Customer: "cus_1", Metadata: map[string]string{"note": "kept"},
					Owner: stripemeta.Owner{Product: ProProductID, Scope: proTestScope, Space: proTestSpace, Ref: "existing"},
				}
				sub := stripeplumbing.Subscription{ID: subID, Customer: "cus_1", Status: "active", Live: live, Metadata: proOwnerMeta(proTestSpace, "existing")}
				if tc.arrange != nil {
					tc.arrange(&req, &sub)
				}
				f.setSub(sub)
				id := subID
				if tc.id != "" {
					id = tc.id
				}
				setup, err := f.CreateCardUpdateCheckout(t.Context(), req, id)
				require.Equal(t, map[string]string{"note": "kept"}, req.Metadata, "the caller's metadata changed")
				if !tc.ok {
					require.Error(t, err)
					require.Equal(t, !tc.missing, errors.Is(err, stripeplumbing.ErrSubscriptionShape), "%v", err)
					require.Empty(t, f.sessions)
					return
				}
				require.NoError(t, err)
				session := f.sessions[setup.ID]
				require.Equal(t, subID, session.Metadata[stripesubs.MetadataUpdateCard])
				require.Equal(t, "kept", session.Metadata["note"])
				require.Equal(t, live, session.Live)

				// An ordinary setup may not claim to be a card update.
				req.Metadata = map[string]string{stripesubs.MetadataUpdateCard: subID}
				_, err = f.CreateSetupCheckout(t.Context(), req)
				require.ErrorIs(t, err, stripeplumbing.ErrSubscriptionShape)
				require.Len(t, f.sessions, 1)
			})
		}
	}
}
