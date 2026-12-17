// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/host4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/checkoutswitch"
	"github.com/sneat-co/paymentus/backend/exactlyonce"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/stripesubs"
)

func proCardRequest(ref string, live bool) ProCheckoutRequest {
	return ProCheckoutRequest{
		SpaceID: proTestSpace, BuyerID: proTestBuyer, Ref: ref, PlanID: ProAnnualPlanID, Live: live,
		Price:      stripeplumbing.SubscriptionPrice{Price: "price_pro_annual"},
		SuccessURL: "https://datatug.app/pricing/return", RequestID: "req_" + ref,
	}
}

func openProSetup(t *testing.T, r *proRig, ref string) string {
	t.Helper()
	setup, err := r.pro.SaveCard(t.Context(), proCardRequest(ref, r.live))
	if err != nil {
		t.Fatal(err)
	}
	return setup.ID
}

func (r *proRig) completeProSetup(t *testing.T, id, ref string) error {
	t.Helper()
	_, err := r.dispatchObj(t, "", "checkout.session.completed", map[string]any{
		"id": id, "mode": "setup", "metadata": proOwnerMeta(proTestSpace, ref),
	})
	return err
}

func TestProActiveBlocksAnotherStart(t *testing.T) {
	r := newProRig(t, true)
	startAndActivatePro(t, r, "first", ProMonthlyPlanID, 1900)
	before := len(r.fake.sessions)
	if _, err := r.pro.SaveCard(t.Context(), proCardRequest("second", true)); !errors.Is(err, ErrProAlreadySubscribed) || len(r.fake.sessions) != before {
		t.Fatalf("annual setup while monthly plan active: err=%v sessions=%d, want refusal before provider", err, len(r.fake.sessions))
	}
	// The other rail remains independent.
	r.setSwitch(t, checkoutswitch.Test)
	open := proCardRequest("preview", false)
	if _, err := r.pro.SaveCard(t.Context(), open); err != nil {
		t.Fatal(err)
	}
}

func TestProCannotStartLaterThroughRegisteredRunner(t *testing.T) {
	r := newProRig(t, true)
	// B completed at the provider, but its event has not arrived yet.
	b := openProSetup(t, r, "b")
	a := openProSetup(t, r, "a")
	if err := r.completeProSetup(t, a, "a"); err != nil {
		t.Fatal(err)
	}
	r.runTasks(t)
	_, err := r.pro.Module().Start(t.Context(), r.runner, "cmd_datatugprolater2", stripesubs.Start{
		Space: proTestSpace, Ref: "b", Live: true, Session: b,
	})
	if !errors.Is(err, exactlyonce.ErrNoHandler) {
		t.Errorf("registered later start bypassed setup admission: %v", err)
	}
	r.runTasks(t)
	if len(r.fake.creates) != 1 || r.fake.creates[0].Owner.Ref != "a" {
		t.Fatalf("provider created %d subscriptions, want only a", len(r.fake.creates))
	}
	if err := r.completeProSetup(t, b, "b"); err != nil {
		t.Fatal(err)
	}
	if st := r.readStart(t, proTestSpace, "b"); st.RefusalCode != "already_subscribed" {
		t.Fatalf("losing delivery: %+v", st)
	}
}

func TestProCompetingCompletedSetups(t *testing.T) {
	r := newProRig(t, true)
	// Opening a setup page, including one that a buyer abandons, is not a purchase.
	_ = openProSetup(t, r, "abandoned")
	setups := map[string]string{"a": openProSetup(t, r, "a"), "b": openProSetup(t, r, "b")}
	done := make(chan error, len(setups))
	for ref, id := range setups {
		go func() { done <- r.completeProSetup(t, id, ref) }()
	}
	for range setups {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		return
	}
	// Deliver both again with distinct event IDs before the runner starts.
	for ref, id := range setups {
		if err := r.completeProSetup(t, id, ref); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.pro.SaveCard(t.Context(), proCardRequest("third", true)); !errors.Is(err, ErrProAlreadySubscribed) {
		t.Fatalf("setup while the accepted one awaited the runner: %v", err)
	}
	r.runTasks(t)
	if got := r.fake.creates; len(got) != 1 {
		t.Fatalf("provider creates: %+v", got)
	}
	winner := r.fake.creates[0].Owner.Ref
	for ref, id := range setups {
		st := r.readStart(t, proTestSpace, ref)
		if (ref == winner) != (st.RefusalCode == "") || st.SessionID != id {
			t.Fatalf("winner=%s, setup %s: %+v", winner, ref, st)
		}
	}
}

func TestProDeclinedSetupAllowsFreshAttempt(t *testing.T) {
	r := newProRig(t, true)
	declined := openProSetup(t, r, "declined")
	r.fake.createErr = &stripeplumbing.APIError{Method: "POST", Path: "/v1/subscriptions", StatusCode: 402, Body: `{"error":{"type":"card_error","code":"card_declined"}}`}
	if err := r.completeProSetup(t, declined, "declined"); err != nil {
		t.Fatal(err)
	}
	r.runTasks(t)
	if got := r.readStart(t, proTestSpace, "declined"); got.RefusalCode != "card_declined" {
		t.Fatalf("refusal: %+v", got)
	}
	r.fake.createErr = nil
	if _, err := r.pro.SaveCard(t.Context(), proCardRequest("declined", true)); !errors.Is(err, ErrProStartInvalid) {
		t.Fatalf("reopened declined reference: %v", err)
	}
	startAndActivatePro(t, r, "new", ProMonthlyPlanID, 1900)
	if err := r.completeProSetup(t, declined, "declined"); err != nil {
		t.Fatal(err)
	}
	r.runTasks(t)
	if len(r.fake.creates) != 2 || len(r.fake.subs) != 1 {
		t.Fatalf("creates=%d, subscriptions=%d", len(r.fake.creates), len(r.fake.subs))
	}
}

func TestProStartOwnershipFaults(t *testing.T) {
	r := newProRig(t, true)
	id := openProSetup(t, r, "first")
	boom := errors.New("db fault")
	card := stripesubs.SavedCard{Start: stripesubs.Start{Space: proTestSpace, Ref: "first", Session: id, Live: true}}
	err := r.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		st, err := r.pro.loadReady(ctx, tx, card)
		if err != nil {
			return err
		}
		return r.pro.applyReady(ctx, &failGetTx{ReadwriteTransaction: tx, setAt: 1, err: boom}, st, nil, nil)
	})
	if !errors.Is(err, boom) {
		t.Fatalf("owner write: %v", err)
	}
	if err := r.completeProSetup(t, id, "first"); err != nil {
		t.Fatal(err)
	}
	if err := r.db.RunReadonlyTransaction(t.Context(), func(ctx context.Context, tx dal.ReadTransaction) error {
		// A task cannot substitute a different completed session.
		other := card.Start
		other.Session = "cs_other"
		terms, err := r.pro.readTerms(ctx, tx, other)
		if err != nil || terms != (stripesubs.Terms{}) {
			t.Fatalf("mismatched terms: %+v %v", terms, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// The retired purchase arm cannot stand in for a valid LIVE configuration,
// and neither can a switch that sells in LIVE.
func TestProInvalidLiveConfigKeepsLiveClosed(t *testing.T) {
	t.Setenv(AccountCheckoutArmEnv, "1")
	t.Setenv(AccountPlansEnv, ProMonthlyPlanID+","+ProAnnualPlanID)
	t.Setenv(host4datatug.PlanSettingsEnv, "")
	live := newProRigFromEnv(t, true)
	if _, err := live.pro.SaveCard(t.Context(), proCardRequest("fresh", true)); !errors.Is(err, ErrProLiveNotReady) || len(live.fake.sessions) != 0 {
		t.Fatalf("live setup admitted without a valid configuration: %v", err)
	}
	if reads := live.gate.reads.Load(); reads != 1 {
		t.Fatalf("the switch was read %d times, want once before the configuration check", reads)
	}
	// The test rail does not need the LIVE configuration.
	preview := newProRigFromEnv(t, false)
	startAndActivatePro(t, preview, "preview", ProMonthlyPlanID, 1900)
	if plan, found := preview.readPlan(t, proTestSpace); !found || plan.Plan != "pro" {
		t.Fatalf("test mode lost its paid period: %+v", plan)
	}
}

// The old Ready wrote the accepted session and queued G7's effect without a
// per-mode owner. Neither an unobserved provider result nor a queued create
// can be treated as evidence that another live subscription is safe.
func TestProInvalidLiveConfigHoldsUnownedStarts(t *testing.T) {
	r := newProRig(t, true)
	a := openProSetup(t, r, "old")
	b := openProSetup(t, r, "other")
	if err := r.completeProSetup(t, a, "old"); err != nil {
		t.Fatal(err)
	}
	if err := r.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, models4datatug.NewProSubscriptionKey(proTestSpace, true))
	}); err != nil {
		t.Fatal(err)
	}
	r.pro.liveReady = false
	before := len(r.fake.sessions)
	if _, err := r.pro.SaveCard(t.Context(), proCardRequest("fresh", true)); !errors.Is(err, ErrProLiveNotReady) || len(r.fake.sessions) != before {
		t.Errorf("live setup admitted without a valid configuration: %v", err)
	}
	if err := r.completeProSetup(t, b, "other"); !errors.Is(err, ErrProLiveNotReady) {
		t.Error("second live setup took the empty slot")
	}
	if _, found := r.readSub(t, proTestSpace); found {
		t.Error("unswept slot acquired")
	}
	tasks := r.queue.list()
	if len(tasks) != 1 || tasks[0].Ref.Effect != stripesubs.EffectCreate {
		t.Fatalf("expected just the legacy subscription create, got %+v", tasks)
	}
	if _, err := r.runner.Run(t.Context(), tasks[0].Ref); !errors.Is(err, ErrProLiveNotReady) {
		t.Errorf("unswept legacy task consumed: %v", err)
	}
	if old := r.readStart(t, proTestSpace, "old"); old.SessionID != a || old.RefusalCode != "" || len(r.fake.creates) != 0 {
		t.Fatalf("queued create charged or refused: start=%+v creates=%d", old, len(r.fake.creates))
	}
}
