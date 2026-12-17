// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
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
// a transaction or calls Stripe.
func (r *proRig) requireRefusedWithoutWrites(t *testing.T, req ProCheckoutRequest, want ...error) {
	t.Helper()
	db, customers, sessions := r.pro.db, len(r.fake.customers), len(r.fake.sessions)
	r.pro.db = noWriteProDB{DB: db, t: t}
	_, err := r.pro.SaveCard(t.Context(), req)
	r.pro.db = db
	for _, target := range want {
		require.ErrorIs(t, err, target)
	}
	var start models4datatug.ProStart
	readErr := r.db.Get(t.Context(), record.NewRecordWithData(models4datatug.NewProStartKey(req.SpaceID, req.Ref), &start))
	require.True(t, record.IsNotFound(readErr), "refused start was stored: %+v %v", start, readErr)
	require.Len(t, r.fake.customers, customers)
	require.Len(t, r.fake.sessions, sessions)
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
	r.requireRefusedWithoutWrites(t, annual, ErrProPlanNotEnabled, ErrProStartInvalid)
	require.Zero(t, r.gate.reads.Load(), "the allowlist is checked before the switch")

	// The listed plan sells on the same product, through to its paid term.
	startAndActivatePro(t, r, "monthly", ProMonthlyPlanID, 1900)
	plan, _ := r.readPlan(t, proTestSpace)
	require.Equal(t, "pro", plan.Plan)

	// The allowlist is for LIVE starts only.
	r.useMode(t, false)
	_, err := r.pro.SaveCard(t.Context(), proCardRequest("annual_test", false))
	require.NoError(t, err)
}

func TestProSwitchRefusesBeforeAnyWrite(t *testing.T) {
	for _, live := range []bool{true, false} {
		mode := checkoutswitch.ModeOf(live)
		for name, tc := range map[string]struct {
			arrange func(*testing.T, *proRig)
			want    error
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
				want:    checkoutswitch.ErrModeChanged,
				not:     []error{checkoutswitch.ErrSettingsUnavailable},
			},
			"settings unavailable": {
				arrange: func(_ *testing.T, r *proRig) { r.gate.err = errors.New("firestore is down") },
				want:    checkoutswitch.ErrSettingsUnavailable,
				not:     []error{checkoutswitch.ErrModeChanged},
			},
		} {
			t.Run(string(mode)+"/"+name, func(t *testing.T) {
				r := newProRig(t, live)
				tc.arrange(t, r)
				want := []error{checkoutswitch.ErrCheckoutDisabled}
				if tc.want != nil {
					want = append(want, tc.want)
				}
				req := proCardRequest("refused", live)
				r.requireRefusedWithoutWrites(t, req, want...)
				_, err := r.pro.SaveCard(t.Context(), req)
				for _, not := range tc.not {
					require.NotErrorIs(t, err, not)
				}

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
	for _, live := range []bool{true, false} {
		mode := checkoutswitch.ModeOf(live)
		for name, tc := range map[string]struct {
			change func(*testing.T, *proRig)
			want   error
		}{
			"disabled": {
				change: func(t *testing.T, r *proRig) { r.setSwitch(t, checkoutswitch.Disabled) },
				want:   checkoutswitch.ErrCheckoutDisabled,
			},
			"other mode": {
				change: func(t *testing.T, r *proRig) { r.setSwitch(t, otherProMode(mode)) },
				want:   checkoutswitch.ErrModeChanged,
			},
			"settings unavailable": {
				change: func(_ *testing.T, r *proRig) { r.gate.err = errors.New("firestore is down") },
				want:   checkoutswitch.ErrSettingsUnavailable,
			},
		} {
			t.Run(string(mode)+"/"+name, func(t *testing.T) {
				r := newProRig(t, live)
				r.gate.afterRead = func() { tc.change(t, r) }
				req := proCardRequest("interrupted", live)
				_, err := r.pro.SaveCard(t.Context(), req)
				require.ErrorIs(t, err, checkoutswitch.ErrCheckoutDisabled)
				require.ErrorIs(t, err, tc.want)
				require.Empty(t, r.fake.customers)
				require.Empty(t, r.fake.sessions)
				stored := r.readStart(t, proTestSpace, req.Ref)
				require.Empty(t, stored.SessionID)
				require.Empty(t, stored.RefusalCode)

				// A fresh start in the new mode subscribes.
				r.gate.err = nil
				r.useMode(t, !live)
				startAndActivatePro(t, r, "fresh", ProMonthlyPlanID, 1900)
				require.Equal(t, stored, r.readStart(t, proTestSpace, req.Ref))

				// The identical request resumes when its mode returns.
				r.useMode(t, live)
				setup, err := r.pro.SaveCard(t.Context(), req)
				require.NoError(t, err)
				require.Equal(t, stored, r.readStart(t, proTestSpace, req.Ref))
				require.NoError(t, r.completeProSetup(t, setup.ID, req.Ref))
				r.runTasks(t)
				require.Len(t, r.fake.creates, 2)
				require.Equal(t, req.Ref, r.fake.creates[1].Owner.Ref)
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
			transport := invoiceFixtureTransport(func(req *http.Request) (*http.Response, error) {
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
					secretKey, _, _ := req.BasicAuth()
					pages = append(pages, secretKey)
					body = fmt.Sprintf(`{"id":"cs_%d","url":"https://checkout.stripe.com/cs_%d"}`, len(pages), len(pages))
				default:
					t.Errorf("unexpected Stripe request: %s %s", req.Method, req.URL)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			key := map[bool]string{true: "sk_live_fixture", false: "sk_test_fixture"}
			r = newProRigWithStripe(t, live, func(live bool) stripesubs.Stripe {
				return stripeplumbing.NewClient(key[live]).
					WithAPIBase("https://stripe.invalid").
					WithHTTPClient(&http.Client{Transport: transport}).
					WithCheckoutGate(lateProGate{&r})
			})
			r.pro.liveReady, r.pro.enabledLivePlans = true, map[string]bool{ProAnnualPlanID: true}

			onCustomer = func() { r.setSwitch(t, checkoutswitch.ModeOf(!live)) }
			req := proCardRequest("interrupted", live)
			_, err := r.pro.SaveCard(t.Context(), req)
			require.ErrorIs(t, err, checkoutswitch.ErrModeChanged)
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
				r.requireRefusedWithoutWrites(t, other, checkoutswitch.ErrCheckoutDisabled)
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

			for mode, other := range map[string]string{"live": "test", "test": "live"} {
				before := r.fake.subs[subs[other]]
				require.Equal(t, "cancellation_resolving", managementResponse(t, cancelManagement(h, proTestBuyer, mode, ids[mode]), 409)["code"])
				r.runTasks(t)
				require.True(t, r.fake.subs[subs[mode]].CancelAtPeriodEnd)
				require.Equal(t, before, r.fake.subs[subs[other]])
			}
			require.Equal(t, reads, r.gate.reads.Load(), "management read the checkout switch")
		})
	}
}
