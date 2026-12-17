// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/capabilities"
	"github.com/sneat-co/paymentus/backend/checkoutswitch"
	"github.com/sneat-co/paymentus/backend/exactlyonce"
	"github.com/sneat-co/paymentus/backend/moneymodule"
	"github.com/sneat-co/paymentus/backend/paymentreversal"
	"github.com/sneat-co/paymentus/backend/stripeevents"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/stripesubs"
)

const (
	// ProProductID is the canonical Paymentus product= ID for DataTug Pro.
	ProProductID = "datatug"
	// ProMaxWrites bounds the number of DAL writes one DataTug Pro hook may
	// perform inside a single transaction (AC launch-handlers-max-writes).
	ProMaxWrites = 8

	maxProOwnerCache = 512
)

var (
	// ErrProLiveNotReady means this host's LIVE Pro configuration is missing
	// or invalid (DataTugProCheckoutReadiness). SaveCard returns it only when
	// the checkout switch sells Pro in LIVE. A LIVE setup completion, queued
	// create or paid invoice returns it whatever the switch says, so that the
	// delivery is retried.
	ErrProLiveNotReady = errors.New("checkout4datatug: live Pro configuration is not ready")

	// ErrDatabaseMismatch is returned at startup when DataTug's plan database
	// and Paymentus's dispatcher/runner database are not the same dal.DB.
	ErrDatabaseMismatch = errors.New("checkout4datatug: DataTug plan store and Paymentus dispatcher must share one dal.DB")
	// ErrProStartNotFound is returned when a Stripe event references a start
	// or subscription record not yet committed in DataTug's store (5xx retry).
	ErrProStartNotFound = errors.New("checkout4datatug: Pro subscription record not found")
	// ErrProStartInvalid is returned for malformed or conflicting Pro starts.
	ErrProStartInvalid = errors.New("checkout4datatug: invalid Pro subscription start")
	// ErrProPlanNotEnabled is an ErrProStartInvalid: a LIVE start of a plan
	// that is not on this host's allowlist (AccountPlansEnv).
	ErrProPlanNotEnabled = fmt.Errorf("%w: plan is not enabled for live checkout", ErrProStartInvalid)
	// ErrProAlreadySubscribed means an accepted setup or a nonterminal subscription owns this space and mode.
	ErrProAlreadySubscribed = errors.New("checkout4datatug: Pro subscription already pending or current")
	// ErrProPaymentOwnerUnknown is returned when a refund or dispute payment
	// has no resolvable DataTug Pro space owner (5xx retry).
	ErrProPaymentOwnerUnknown = errors.New("checkout4datatug: unknown owner for DataTug Pro payment")
)

// AssertSameDB verifies at startup that DataTug's plan database and Paymentus's
// dispatcher/runner database are the exact same non-nil dal.DB instance and ID.
func AssertSameDB(planDB, dispatcherDB dal.DB) error {
	if isNilDB(planDB) || isNilDB(dispatcherDB) {
		return fmt.Errorf("%w: nil database", ErrDatabaseMismatch)
	}
	if !sameDBInstance(planDB, dispatcherDB) || planDB.ID() != dispatcherDB.ID() {
		return fmt.Errorf("%w: plan=%q dispatcher=%q", ErrDatabaseMismatch, planDB.ID(), dispatcherDB.ID())
	}
	return nil
}

func isNilDB(db dal.DB) bool {
	if db == nil {
		return true
	}
	rv := reflect.ValueOf(db)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}

func sameDBInstance(a, b dal.DB) bool {
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if ta != tb || !ta.Comparable() {
		return false
	}
	return a == b
}

// ProProductConfig configures the DataTug Pro capability product (G7 + G2).
type ProProductConfig struct {
	// PlanDB is the database holding DataTug's plan and Pro subscription records.
	PlanDB dal.DB
	// DispatcherDB is the database of Paymentus's dispatcher and task runner.
	// Must be the same dal.DB as PlanDB (startup same-DB assertion).
	DispatcherDB dal.DB
	// Scope is this deployment's scope= (exactlyonce.Config.Scope).
	Scope string
	// Stripe returns the G7 Stripe client for the mode (test or live).
	Stripe func(live bool) stripesubs.Stripe
	// Switch is the Paymentus checkout switch (checkoutswitch.NewGate over
	// the host's database). It decides whether, and in which mode, a new Pro
	// subscription may start. It never gates an existing one. Required.
	Switch checkoutswitch.Gate
	// MoneyStripe reads payments and refunds for G2. If nil and Stripe returns
	// *stripeplumbing.Client, StripeClients is built automatically.
	MoneyStripe moneymodule.Stripe
	// Disputes reads Stripe disputes for G2. If nil and Stripe returns
	// *stripeplumbing.Client, StripeDisputes is built automatically.
	Disputes moneymodule.Disputes
	// Parents optionally resolves invoice-to-subscription owner metadata for
	// subscription PaymentIntents that carry no metadata directly on the PI.
	Parents func(account string, live bool) stripeevents.Parents
	// ResolveLimits resolves the reviewed Pro plan limits and version for a
	// plan ID. Defaults to host4datatug.ReadPlanSettings when nil.
	ResolveLimits func(planID string) (models4datatug.PlanLimits, string, error)
	// Now is Paymentus's clock (defaults to time.Now).
	Now func() time.Time
}

// ProCheckoutRequest starts a DataTug Pro subscription via G7 setup-mode Checkout.
type ProCheckoutRequest struct {
	SpaceID    string
	BuyerID    string
	Ref        string
	PlanID     string
	Live       bool
	Currency   string
	Price      stripeplumbing.SubscriptionPrice
	Coupon     string
	Founding   bool
	SuccessURL string
	CancelURL  string
	RequestID  string
}

type proPaymentOwner struct {
	SpaceID   string
	Ref       string
	InvoiceID string
	Live      bool
	RefundOut int64
}

// ProProduct owns DataTug Pro's G7 subscription module, G2 refund/dispute
// money module, and validated capabilities.Product registration.
type ProProduct struct {
	// liveReady and enabledLivePlans are fixed at startup from the host's
	// validated LIVE configuration (liveProPlans).
	liveReady        bool
	enabledLivePlans map[string]bool
	switchGate       checkoutswitch.Gate

	db            dal.DB
	scope         string
	now           func() time.Time
	resolveLimits func(planID string) (models4datatug.PlanLimits, string, error)
	subs          *stripesubs.Module
	money         *moneymodule.Module[proPolicyState]
	product       *capabilities.Product

	ownersMu   sync.RWMutex
	owners     map[string]proPaymentOwner
	ownerOrder []string
	maxOwners  int
}

var newCapabilityProduct = capabilities.NewProduct

// NewProProduct validates cfg (including the startup same-DB assertion) and
// builds DataTug Pro on generic Paymentus capabilities (stripesubs + moneymodule).
func NewProProduct(cfg ProProductConfig) (*ProProduct, error) {
	if err := AssertSameDB(cfg.PlanDB, cfg.DispatcherDB); err != nil {
		return nil, err
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	resolveLimits := cfg.ResolveLimits
	if resolveLimits == nil {
		resolveLimits = defaultResolveProLimits
	}
	enabledLivePlans, readiness := liveProPlans()
	p := &ProProduct{
		liveReady:        readiness == ProCheckoutReadinessReady,
		enabledLivePlans: enabledLivePlans,
		switchGate:       cfg.Switch,
		db:               cfg.PlanDB,
		scope:            cfg.Scope,
		now:              now,
		resolveLimits:    resolveLimits,
		owners:           map[string]proPaymentOwner{},
		maxOwners:        maxProOwnerCache,
	}
	subs, err := stripesubs.New(stripesubs.Config[proReadyState, proFactState]{
		Product:       ProProductID,
		Scope:         cfg.Scope,
		Stripe:        cfg.Stripe,
		Switch:        cfg.Switch,
		Now:           now,
		WalletFunding: false, // DataTug Pro has no trial; charged at once.
		Ready:         capabilities.HookFuncs(p.loadReady, p.applyReady),
		Terms:         p.readTerms,
		Facts:         capabilities.HookFuncs(p.loadFact, p.applyFact),
		Refused:       capabilities.HookFuncs(p.loadRefused, p.applyRefused),
	})
	if err != nil {
		return nil, err
	}
	moneyStripe, disputes, parents := resolveMoneyAdapters(cfg)
	var wrappedMoneyStripe moneymodule.Stripe
	if moneyStripe != nil {
		wrappedMoneyStripe = proMoneyStripe{
			Stripe:          moneyStripe,
			parents:         parents,
			recordPayment:   p.rememberPayment,
			recordRefundOut: p.recordRefundOut,
		}
	}
	money, err := moneymodule.New(moneymodule.Config[proPolicyState]{
		Product:  ProProductID,
		Scope:    cfg.Scope,
		Stripe:   wrappedMoneyStripe,
		Disputes: disputes,
		Legs:     moneymodule.LegSourceFunc(p.originLegs),
		Policy:   capabilities.HookFuncs(p.loadPolicy, p.applyPolicy),
		Now:      now,
	})
	if err != nil {
		return nil, err
	}
	events := append(append([]capabilities.Route(nil), subs.Events...), money.Route())
	tasks := append(append([]capabilities.Task(nil), subs.Tasks...), money.Tasks()...)
	// DataTug starts exclusively through Ready, which enforces setup admission.
	subs.Actions = slices.DeleteFunc(subs.Actions, func(route capabilities.ActionRoute) bool {
		return route.Type() == stripesubs.ActionStart
	})
	prod, err := newCapabilityProduct(capabilities.Spec{
		ID:        ProProductID,
		MaxWrites: ProMaxWrites,
		Events:    events,
		Tasks:     tasks,
		Actions:   subs.Actions,
	})
	if err != nil {
		return nil, err
	}
	p.subs = subs
	p.money = money
	p.product = prod
	return p, nil
}

func resolveMoneyAdapters(cfg ProProductConfig) (moneymodule.Stripe, moneymodule.Disputes, func(string, bool) stripeevents.Parents) {
	moneyStripe, disputes, parents := cfg.MoneyStripe, cfg.Disputes, cfg.Parents
	testClient, _ := cfg.Stripe(false).(*stripeplumbing.Client)
	liveClient, _ := cfg.Stripe(true).(*stripeplumbing.Client)
	if moneyStripe == nil && (testClient != nil || liveClient != nil) {
		moneyStripe = moneymodule.StripeClients{Test: testClient, Live: liveClient}
	}
	if disputes == nil && (testClient != nil || liveClient != nil) {
		disputes = moneymodule.StripeDisputes{Stripe: moneymodule.StripeDisputeClients{Test: testClient, Live: liveClient}}
	}
	if parents == nil && (testClient != nil || liveClient != nil) {
		parents = func(account string, live bool) stripeevents.Parents {
			c := testClient
			if live {
				c = liveClient
			}
			if c == nil {
				return nil
			}
			return c.ForAccount(account)
		}
	}
	return moneyStripe, disputes, parents
}

// Product returns the validated capabilities.Product for dispatcher registration.
func (p *ProProduct) Product() *capabilities.Product { return p.product }

// Register registers DataTug Pro's event routes, tasks and actions.
func (p *ProProduct) Register(routes capabilities.Routes) error {
	return capabilities.Register(routes, p.product)
}

// Module returns the underlying G7 stripesubs module.
func (p *ProProduct) Module() *stripesubs.Module { return p.subs }

// Money returns the underlying G2 moneymodule.
func (p *ProProduct) Money() *moneymodule.Module[proPolicyState] { return p.money }

// held reports whether LIVE grants are withheld because this host's LIVE
// configuration is not valid. It is not the checkout switch: turning Pro's
// sales off never holds an existing subscription.
func (p *ProProduct) held(live bool) bool { return live && !p.liveReady }

// SaveCard persists the Pro start's commercial terms in DataTug's database and
// opens a G7 setup-mode Checkout session to save the buyer's card.
//
// Malformed input, including an identifier Paymentus would not accept, is
// ErrProStartInvalid before the switch is read.
//
// A start the checkout switch refuses is checkoutswitch.ErrCheckoutDisabled,
// joined with ErrModeChanged or ErrSettingsUnavailable when that is the
// cause. The switch is checked next, so a LIVE start is ErrProLiveNotReady or
// ErrProPlanNotEnabled only while Pro sells in LIVE. Every one of these
// refusals comes before anything is written. Paymentus reads the switch
// again before Stripe opens the page, so a change in between can refuse a
// start that is already stored. That record stays. It holds no subscription
// slot, so a start with a fresh Ref is admitted in the new mode, and the
// same request succeeds once the switch is back in its mode. Its Ref stays
// bound to the mode it was stored in: the other mode gets ErrProStartInvalid.
func (p *ProProduct) SaveCard(ctx context.Context, req ProCheckoutRequest) (stripeplumbing.SetupCheckout, error) {
	period, ok := proPlanPeriod(req.PlanID)
	if !ok || req.BuyerID == "" || req.SuccessURL == "" ||
		!proG7RefPattern.MatchString(req.SpaceID) || !proG7RefPattern.MatchString(req.Ref) || !proG7RefPattern.MatchString(req.RequestID) {
		return stripeplumbing.SetupCheckout{}, ErrProStartInvalid
	}
	currency, intervalCount, ok := resolveProPrice(req.Currency, period, req.Price)
	if !ok {
		return stripeplumbing.SetupCheckout{}, ErrProStartInvalid
	}
	if err := checkoutswitch.RequireMode(ctx, p.switchGate, ProProductID, "", checkoutswitch.ModeOf(req.Live)); err != nil {
		return stripeplumbing.SetupCheckout{}, err
	}
	if p.held(req.Live) {
		return stripeplumbing.SetupCheckout{}, ErrProLiveNotReady
	}
	if req.Live && !p.enabledLivePlans[req.PlanID] {
		return stripeplumbing.SetupCheckout{}, ErrProPlanNotEnabled
	}
	start := models4datatug.ProStart{
		V:             1,
		SpaceID:       req.SpaceID,
		Ref:           req.Ref,
		BuyerID:       req.BuyerID,
		Live:          req.Live,
		PlanID:        req.PlanID,
		Period:        period,
		Currency:      currency,
		PriceID:       req.Price.Price,
		ProductID:     req.Price.ProductID,
		UnitAmount:    req.Price.UnitAmount,
		IntervalCount: intervalCount,
		Coupon:        req.Coupon,
		Founding:      req.Founding,
		CreatedAt:     p.now().UTC().Truncate(time.Microsecond),
	}
	if err := p.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		var existing models4datatug.ProStart
		rec := record.NewRecordWithData(models4datatug.NewProStartKey(req.SpaceID, req.Ref), &existing)
		err := tx.Get(txCtx, rec)
		if err != nil && !record.IsNotFound(err) {
			return err
		}
		found := err == nil && rec.Exists()
		if found && !sameProStartTerms(existing, start) {
			return fmt.Errorf("%w: start ref %q already exists with different terms", ErrProStartInvalid, req.Ref)
		}
		if _, busy, err := proStartOwner(txCtx, tx, start); err != nil {
			return err
		} else if busy {
			return ErrProAlreadySubscribed
		}
		if found {
			if existing.SessionID != "" || existing.RefusalCode != "" {
				return ErrProStartInvalid // a finished attempt needs a fresh reference
			}
			return nil
		}
		return tx.Insert(txCtx, record.NewRecordWithData(models4datatug.NewProStartKey(req.SpaceID, req.Ref), &start))
	}); err != nil {
		return stripeplumbing.SetupCheckout{}, err
	}
	return p.subs.SaveCard(ctx, stripesubs.SaveCardRequest{
		Space:      req.SpaceID,
		Ref:        req.Ref,
		Live:       req.Live,
		Currency:   currency,
		SuccessURL: req.SuccessURL,
		CancelURL:  req.CancelURL,
		RequestID:  req.RequestID,
	})
}

// Cancel cancels an active DataTug Pro subscription through G7 commands.
func (p *ProProduct) Cancel(ctx context.Context, runner *exactlyonce.Runner, id string, cmd stripesubs.Command, atPeriodEnd bool) (exactlyonce.Result, error) {
	return p.subs.Cancel(ctx, runner, id, cmd, atPeriodEnd)
}

// UpdateCard opens a setup-mode Checkout to replace a subscription's card.
func (p *ProProduct) UpdateCard(ctx context.Context, req stripesubs.UpdateCardRequest) (stripeplumbing.SetupCheckout, error) {
	return p.subs.UpdateCard(ctx, req)
}

// HostedInvoiceURL returns the hosted invoice payment URL for SCA recovery.
func (p *ProProduct) HostedInvoiceURL(ctx context.Context, cmd stripesubs.Command, invoice string) (string, error) {
	return p.subs.HostedInvoiceURL(ctx, cmd, invoice)
}

func resolveProPrice(reqCurrency, period string, pr stripeplumbing.SubscriptionPrice) (currency string, intervalCount int, ok bool) {
	currency = strings.ToUpper(strings.TrimSpace(reqCurrency))
	priceCurrency := strings.ToUpper(strings.TrimSpace(pr.Currency))
	if pr.Price != "" {
		if currency == "" {
			currency = "EUR"
		}
		return currency, 0, true
	}
	if priceCurrency == "" || pr.ProductID == "" || pr.UnitAmount <= 0 || pr.Interval != period || pr.IntervalCount < 0 {
		return "", 0, false
	}
	if currency == "" {
		currency = priceCurrency
	} else if currency != priceCurrency {
		return "", 0, false
	}
	intervalCount = pr.IntervalCount
	if intervalCount == 0 {
		intervalCount = 1
	}
	return currency, intervalCount, true
}

func sameProStartTerms(a, b models4datatug.ProStart) bool {
	return a.V == b.V && a.SpaceID == b.SpaceID && a.Ref == b.Ref && a.BuyerID == b.BuyerID &&
		a.Live == b.Live && a.PlanID == b.PlanID && a.Period == b.Period && a.Currency == b.Currency &&
		a.PriceID == b.PriceID && a.ProductID == b.ProductID && a.UnitAmount == b.UnitAmount &&
		a.IntervalCount == b.IntervalCount && a.Coupon == b.Coupon && a.Founding == b.Founding
}

// proStartOwner checks the existing per-mode subscription, not the public
// plan. A refund or past-due period can remove access while billing continues.
// An accepted card owns the slot until a subscription arrives or G7 records a
// definitive refusal. Never time out an ambiguous provider result.
func proStartOwner(ctx context.Context, tx dal.ReadTransaction, start models4datatug.ProStart) (generation int64, busy bool, err error) {
	sub, exists, err := readProSubscription(ctx, tx, start.SpaceID, start.Live)
	if err != nil || !exists {
		return 0, false, err
	}
	if sub.SubscriptionID != "" {
		return sub.Generation, sub.StripeStatus != "canceled" && sub.StripeStatus != "incomplete_expired", nil
	}
	pending, err := readProStart(ctx, tx, start.SpaceID, sub.Ref, start.Live)
	return sub.Generation, pending.RefusalCode == "", err
}

type proReadyState struct {
	start      models4datatug.ProStart
	card       stripesubs.SavedCard
	generation int64
	busy       bool
}

func (st proReadyState) Now() bool {
	return !st.busy && st.start.SessionID == "" && st.start.RefusalCode == ""
}

func (p *ProProduct) loadReady(ctx context.Context, tx dal.ReadTransaction, card stripesubs.SavedCard) (proReadyState, error) {
	if p.held(card.Live) {
		return proReadyState{}, ErrProLiveNotReady
	}
	start, err := readProStart(ctx, tx, card.Space, card.Ref, card.Live)
	if err != nil {
		return proReadyState{}, err
	}
	generation, busy, err := proStartOwner(ctx, tx, start)
	return proReadyState{start: start, card: card, generation: generation, busy: busy}, err
}

// A replacement inherits the generation counter, never its predecessor's
// invoice, reversal, or entitlement state.
func subscriptionForStart(start models4datatug.ProStart, generation int64) models4datatug.ProSubscription {
	return models4datatug.ProSubscription{
		V: 1, SpaceID: start.SpaceID, Live: start.Live, Ref: start.Ref,
		StartCreatedAt: start.CreatedAt.UTC().Truncate(time.Microsecond), BuyerID: start.BuyerID,
		PlanID: start.PlanID, Period: start.Period, Founding: start.Founding, Generation: generation,
	}
}

func (p *ProProduct) applyReady(ctx context.Context, tx dal.ReadwriteTransaction, st proReadyState, _ *capabilities.Draft, _ capabilities.Effects) error {
	if st.start.SessionID != "" || st.start.RefusalCode != "" {
		return nil // another delivery cannot change the accepted card or queue another create
	}
	st.start.SessionID = st.card.Session
	st.start.CustomerID = st.card.Customer
	if st.busy {
		st.start.RefusalCode = "already_subscribed"
	} else {
		// Commit the owner in the same transaction that queues G7's create.
		// Merely opening (or abandoning) a setup page never claims this slot.
		pending := subscriptionForStart(st.start, st.generation)
		if err := tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProSubscriptionKey(pending.SpaceID, pending.Live), &pending)); err != nil {
			return err
		}
	}
	return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProStartKey(st.start.SpaceID, st.start.Ref), &st.start))
}

func (p *ProProduct) readTerms(ctx context.Context, tx dal.ReadTransaction, s stripesubs.Start) (stripesubs.Terms, error) {
	// An earlier delivery of this create may have reached Stripe already.
	// Return a retryable error, never a definitive bad_terms refusal.
	if p.held(s.Live) {
		return stripesubs.Terms{}, ErrProLiveNotReady
	}
	start, err := readProStart(ctx, tx, s.Space, s.Ref, s.Live)
	if err != nil {
		return stripesubs.Terms{}, err
	}
	// G7 reads terms once on setup completion and again before provider
	// creation. A queued task cannot act for a displaced or refused start.
	if start.SessionID != "" {
		owner, exists, err := readProSubscription(ctx, tx, s.Space, s.Live)
		if err != nil || !exists || owner.Ref != s.Ref || start.SessionID != s.Session || start.RefusalCode != "" {
			return stripesubs.Terms{}, err // empty terms are a definitive G7 refusal
		}
	}
	price := stripeplumbing.SubscriptionPrice{Price: start.PriceID}
	if price.Price == "" {
		intervalCount := start.IntervalCount
		if intervalCount <= 0 {
			intervalCount = 1
		}
		price = stripeplumbing.SubscriptionPrice{
			Currency:      start.Currency,
			ProductID:     start.ProductID,
			UnitAmount:    start.UnitAmount,
			Interval:      start.Period,
			IntervalCount: intervalCount,
		}
	}
	// ChargeAt is zero: no trial, charged at once on subscription_create.
	return stripesubs.Terms{Price: price, Coupon: start.Coupon}, nil
}

func (p *ProProduct) loadRefused(ctx context.Context, tx dal.ReadTransaction, r stripesubs.Refusal) (any, error) {
	start, err := readProStart(ctx, tx, r.Space, r.Ref, r.Live)
	if err != nil {
		return nil, err
	}
	start.RefusalCode = r.Code
	return start, nil
}

func (p *ProProduct) applyRefused(ctx context.Context, tx dal.ReadwriteTransaction, st any, _ *capabilities.Draft, _ capabilities.Effects) error {
	start := st.(models4datatug.ProStart)
	return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProStartKey(start.SpaceID, start.Ref), &start))
}

type proFactState struct {
	fact          stripesubs.Fact
	start         models4datatug.ProStart
	sub           models4datatug.ProSubscription
	advancePaid   bool
	existingPlan  models4datatug.PlanRecord
	planExists    bool
	limits        *models4datatug.PlanLimits
	limitsVersion string
}

// ObservedAt returns the stored stripeObservedAt for G7's ordering guard.
func (s proFactState) ObservedAt() time.Time { return s.sub.ObservedAt() }

func (p *ProProduct) loadFact(ctx context.Context, tx dal.ReadTransaction, f stripesubs.Fact) (proFactState, error) {
	if f.Kind == stripesubs.KindPaid && p.held(f.Start.Live) {
		return proFactState{}, ErrProLiveNotReady
	}
	start, err := readProStart(ctx, tx, f.Start.Space, f.Start.Ref, f.Start.Live)
	if err != nil {
		return proFactState{}, err
	}
	sub, _, err := readProSubscription(ctx, tx, f.Start.Space, f.Start.Live)
	if err != nil {
		return proFactState{}, err
	}
	advance, err := advancesPaidService(sub, f)
	if err != nil {
		return proFactState{}, err
	}
	// A later subscription update may commit while a paid invoice is being
	// fetched. G7 normally acknowledges a stale event, but that newer status
	// does not contain the paid proof. Retry the fetch without applying the
	// stale snapshot or relaxing the shared ordering guard.
	if advance && paymentreversal.Guard(sub.ObservedAt(), f.ObservedAt) == paymentreversal.Stale {
		return proFactState{}, fmt.Errorf("%w: checkout4datatug: refresh concurrent paid invoice %q", exactlyonce.ErrRefetch, f.Invoice.ID)
	}
	existingPlan, planExists, err := readProPlanRecord(ctx, tx, f.Start.Space, f.Start.Live)
	if err != nil {
		return proFactState{}, err
	}
	var limits *models4datatug.PlanLimits
	var limitsVersion string
	if needsProLimits(f.Subscription.Status) && !p.held(f.Start.Live) {
		resolved, version, err := p.resolveLimits(start.PlanID)
		if err != nil || version == "" {
			if err != nil {
				return proFactState{}, err
			}
			return proFactState{}, facade4datatug.ErrPlanEffectUnproved
		}
		limits = &resolved
		limitsVersion = version
	}
	return proFactState{
		fact:          f,
		start:         start,
		sub:           sub,
		advancePaid:   advance,
		existingPlan:  existingPlan,
		planExists:    planExists,
		limits:        limits,
		limitsVersion: limitsVersion,
	}, nil
}

func needsProLimits(status string) bool {
	return status == "active" || status == "trialing" || status == "past_due"
}

func (p *ProProduct) applyFact(ctx context.Context, tx dal.ReadwriteTransaction, st proFactState, d *capabilities.Draft, _ capabilities.Effects) error {
	f := st.fact
	sub := st.sub
	observed := f.ObservedAt.UTC().Truncate(time.Microsecond)

	// Only the setup that won the transaction may advance its generation.
	// An older subscription can still send facts while its replacement is
	// waiting for the first provider event, even at the same timestamp.
	if supersededProFact(sub, f) {
		d.Outcome = "superseded"
		return nil
	}

	if sub.SubscriptionID != f.Subscription.ID {
		sub = subscriptionForStart(st.start, sub.Generation+1)
		sub.SubscriptionID = f.Subscription.ID
	}
	sub.StripeStatus = f.Subscription.Status
	sub.StripeObservedAt = observed
	// G2 uses this ID to match reversals to the paid term. Keep it until
	// a verified invoice advances service, even if Stripe already reports
	// the next term. This also preserves legacy equal-end conflicts.
	if sub.PaidUntil == nil && f.Subscription.LatestInvoice != "" {
		sub.LatestInvoiceID = f.Subscription.LatestInvoice
	}

	if st.limits != nil {
		cloned := clonePlanLimits(*st.limits)
		sub.Limits = &cloned
		sub.LimitsVersion = st.limitsVersion
	}

	switch f.Kind {
	case stripesubs.KindPaid:
		if st.advancePaid {
			paidUntil := f.Invoice.PeriodEnd.UTC()
			sub.LastInvoiceID, sub.LatestInvoiceID = f.Invoice.ID, f.Invoice.ID
			sub.PaidUntil = &paidUntil
			sub.LastPaymentFailed = false
			sub.ActionRequiredInvoiceID = ""
		}
	case stripesubs.KindPaymentFailed, stripesubs.KindActionRequired:
		if currentProInvoice(f) && f.Invoice.Status == "open" {
			if f.Kind == stripesubs.KindPaymentFailed {
				sub.LastPaymentFailed = true
			} else {
				sub.ActionRequiredInvoiceID = f.Invoice.ID
			}
		}
	default:
		if f.Subscription.Status == "active" {
			sub.LastPaymentFailed = false
			sub.ActionRequiredInvoiceID = ""
		}
	}

	// A period-end stop can reuse only a cutoff corroborated by
	// the same paid invoice and plan. An earlier explicit stop no longer
	// applies after Stripe changes to an undated period-end stop.
	var verifiedPeriodEnd *time.Time
	if sub.EndsAt != nil && !p.held(sub.Live) &&
		boundProPeriod(sub) && f.Subscription.LatestInvoice == sub.LastInvoiceID &&
		sub.EndsAt.Equal(*sub.PaidUntil) && st.existingPlan.PaidUntil != nil &&
		sub.EndsAt.Equal(*st.existingPlan.PaidUntil) {
		verifiedPeriodEnd = sub.EndsAt
	}
	endsAt, err := factEndsAt(f.Subscription, verifiedPeriodEnd)
	if err != nil {
		return err
	}
	sub.EndsAt = endsAt
	if err := p.writeSubscriptionAndPlan(ctx, tx, sub, st.existingPlan, observed); err != nil {
		return err
	}
	d.Outcome = "applied"
	return nil
}

func supersededProFact(sub models4datatug.ProSubscription, f stripesubs.Fact) bool {
	return (sub.Ref != "" && sub.Ref != f.Start.Ref) ||
		(sub.SubscriptionID != "" && sub.SubscriptionID != f.Subscription.ID)
}

func currentProInvoice(f stripesubs.Fact) bool {
	inv := f.Invoice
	return inv != nil && inv.ID != "" && inv.ID == f.Subscription.LatestInvoice &&
		inv.Subscription == f.Subscription.ID
}

// A delayed invoice can arrive with a fresh G7 subscription snapshot.
// For the current invoice, missing or contradictory evidence must abort
// before G7 records a receipt so a corrected delivery can still apply.
func advancesPaidService(sub models4datatug.ProSubscription, f stripesubs.Fact) (bool, error) {
	if f.Kind != stripesubs.KindPaid || supersededProFact(sub, f) {
		return false, nil
	}
	inv := f.Invoice
	if inv == nil || inv.ID == "" || inv.Subscription != f.Subscription.ID || inv.Deleted || inv.Status != "paid" || inv.BillingReason == "" {
		return false, fmt.Errorf("%w: checkout4datatug: unproved payment for subscription %q", exactlyonce.ErrRefetch, f.Subscription.ID)
	}
	if !proSubscriptionBillingReason(inv.BillingReason) {
		return false, nil // a separate adjustment may be Stripe's latest invoice
	}
	// A later adjustment does not make the current renewal historical.
	validPeriod := !inv.PeriodStart.IsZero() && inv.PeriodEnd.After(inv.PeriodStart)
	if validPeriod && inv.ID != f.Subscription.LatestInvoice && !inv.PeriodEnd.After(f.Subscription.CurrentPeriodStart) {
		return false, nil
	}
	if !validPeriod || !proInvoiceMatchesCurrentPeriod(*inv, f.Subscription) {
		return false, fmt.Errorf("%w: checkout4datatug: unproved service period for subscription %q", exactlyonce.ErrRefetch, f.Subscription.ID)
	}
	if sub.LastInvoiceID == inv.ID {
		// A verified replay repairs a legacy adjustment pointer or a date
		// copied from another term. A complete matching proof is unchanged.
		return !boundProPeriod(sub) || !sub.PaidUntil.Equal(inv.PeriodEnd), nil
	}
	// A verified renewal already named on a conflicting legacy row can
	// bind at the same end. Its own reversal then ends that term. Never
	// replace a reversed prior proof on equal dates.
	if sub.PaidUntil != nil && inv.PeriodEnd.Equal(*sub.PaidUntil) && sub.LastInvoiceID != "" {
		if sub.LatestInvoiceID == inv.ID && !currentInvoiceReversed(sub) {
			return true, nil
		}
		if inv.ID != f.Subscription.LatestInvoice && sub.LatestInvoiceID == sub.LastInvoiceID {
			return false, nil // another invoice cannot replace a proved term
		}
		return false, fmt.Errorf("%w: checkout4datatug: reconcile invoice periods %q and %q", exactlyonce.ErrRefetch, sub.LastInvoiceID, inv.ID)
	}
	return sub.PaidUntil == nil || !inv.PeriodEnd.Before(*sub.PaidUntil), nil
}

func proSubscriptionBillingReason(reason string) bool {
	return reason == "subscription_create" || reason == "subscription_cycle"
}

func proInvoiceMatchesCurrentPeriod(inv stripeplumbing.SubscriptionInvoice, sub stripeplumbing.Subscription) bool {
	return inv.PeriodStart.Equal(sub.CurrentPeriodStart) && inv.PeriodEnd.Equal(sub.CurrentPeriodEnd)
}

func factEndsAt(sub stripeplumbing.Subscription, verifiedPeriodEnd *time.Time) (*time.Time, error) {
	if !sub.CancelAt.IsZero() {
		t := sub.CancelAt.UTC()
		return &t, nil
	}
	if !sub.CancelAtPeriodEnd {
		return nil, nil
	}

	// The billing period end comes from Stripe independently of any
	// paid access. A corroborated prior period end can fill an omission.
	end := sub.CurrentPeriodEnd
	if end.IsZero() {
		if verifiedPeriodEnd == nil {
			return nil, nil
		}
		end = *verifiedPeriodEnd
	}
	if !sub.CurrentPeriodStart.IsZero() && !end.After(sub.CurrentPeriodStart) {
		// Refetch before projecting paid access with a contradictory stop.
		// Other statuses still use their normal plan mapping.
		if needsProLimits(sub.Status) {
			return nil, fmt.Errorf("%w: checkout4datatug: contradictory cancellation period for subscription %q", exactlyonce.ErrRefetch, sub.ID)
		}
		return nil, nil
	}
	end = end.UTC()
	return &end, nil
}

func currentInvoiceReversed(sub models4datatug.ProSubscription) bool {
	// Legacy LatestInvoiceID may be an adjustment. Keep its G2 reversal
	// recorded, but apply it only if G7 confirms it paid for service.
	invoice := sub.LastInvoiceID
	if invoice == "" {
		invoice = sub.LatestInvoiceID
	}
	for _, inv := range sub.ReversedPayments {
		if inv == "" || invoice == "" || inv == invoice {
			return true
		}
	}
	return false
}

// A legacy status update could write B's dates with A as the last paid
// invoice. A mixed pair must never become a paid plan or purchase proof.
func boundProPeriod(sub models4datatug.ProSubscription) bool {
	return sub.PaidUntil != nil && sub.LastInvoiceID != "" && sub.LastInvoiceID == sub.LatestInvoiceID
}

func projectProPlanRecord(sub models4datatug.ProSubscription, existing models4datatug.PlanRecord, now time.Time) (facade4datatug.PlanStateResult, error) {
	reversed := currentInvoiceReversed(sub)
	if !reversed && needsProLimits(sub.StripeStatus) && !boundProPeriod(sub) {
		// Provider status can arrive before invoice.paid. It is not proof of purchase.
		return facade4datatug.PlanStateResult{Outcome: "leave"}, nil
	}
	var grants *models4datatug.PlanLimits
	if sub.Limits != nil {
		cloned := clonePlanLimits(*sub.Limits)
		grants = &cloned
	}
	facts := facade4datatug.PlanFacts{
		AccountKind:               "personal",
		Tier:                      "pro",
		Period:                    sub.Period,
		ProviderStatus:            sub.StripeStatus,
		PaidUntil:                 sub.PaidUntil,
		EndsAt:                    sub.EndsAt,
		LastInvoiceRefundedInFull: reversed,
		TerminalFullRefund:        reversed,
		Founding:                  sub.Founding,
		Grants:                    grants,
	}
	res := facade4datatug.PlanStateFor(facts)
	if res.Outcome == "refuse" {
		return facade4datatug.PlanStateResult{}, fmt.Errorf("%w: unsupported subscription state %q (%s)", ErrProStartInvalid, sub.StripeStatus, res.Reason)
	}
	if res.Outcome == "write" {
		if existing.AIExtraQuestions > 0 {
			res.Record.AIExtraQuestions = existing.AIExtraQuestions
		}
		at := now.UTC()
		res.Record.UpdatedAt = &at
		if !sub.StripeObservedAt.IsZero() {
			obs := sub.StripeObservedAt.UTC()
			res.Record.StripeObservedAt = &obs
		}
	}
	return res, nil
}

func proMode(live bool) string {
	if live {
		return "live"
	}
	return "test"
}

func buildProPlanApplication(sub models4datatug.ProSubscription, res facade4datatug.PlanStateResult) models4datatug.PlanApplication {
	app := models4datatug.PlanApplication{
		V:                    1,
		Mode:                 proMode(sub.Live),
		Family:               ProProductID,
		AccountID:            sub.SpaceID,
		OwnerSubscriptionID:  sub.SubscriptionID,
		OwnerGeneration:      sub.Generation,
		SubscriptionRevision: sub.Revision,
		EffectDigest:         fmt.Sprintf("g7:%s:%d:%d", sub.SubscriptionID, sub.Generation, sub.Revision),
		LimitsVersion:        sub.LimitsVersion,
	}
	if boundProPeriod(sub) && res.Outcome == "write" && res.Record != nil && res.Record.Plan == "pro" &&
		res.Record.Limits != nil &&
		res.Record.Limits.ProtectedProjects != nil && *res.Record.Limits.ProtectedProjects > 0 &&
		res.Record.Limits.ProtectedProjectUsers != nil && *res.Record.Limits.ProtectedProjectUsers > 0 {
		app.LastFullEffectSubscriptionID = sub.SubscriptionID
		app.LastFullEffectOwnerGeneration = sub.Generation
		app.LastFullEffectRevision = sub.Revision
		app.LastFullEffectQuoteKey = sub.Ref
		app.LastProSubscriptionID = sub.SubscriptionID
		app.LastProOwnerGeneration = sub.Generation
		app.LastProQuoteKey = sub.Ref
		app.LastProPlanID = sub.PlanID
		app.LastProPaidServiceProofID = sub.LastInvoiceID
		app.LastProProtectedProjects = *res.Record.Limits.ProtectedProjects
		app.LastProProtectedProjectUsers = *res.Record.Limits.ProtectedProjectUsers
	}
	return app
}

func (p *ProProduct) writeSubscriptionAndPlan(ctx context.Context, tx dal.ReadwriteTransaction, sub models4datatug.ProSubscription, existing models4datatug.PlanRecord, now time.Time) error {
	res, err := projectProPlanRecord(sub, existing, now)
	if err != nil {
		return err
	}
	// Old writers could pair both IDs from A with the end of B. Only
	// endings may change live service while the LIVE configuration is held. The revision is
	// shared with PlanApplication, so observations and reversal metadata
	// alone must not advance it and invalidate the existing paid grant.
	held := p.held(sub.Live)
	writeApplication := !held || (res.Outcome == "write" && res.Record.Plan == "free")
	if writeApplication {
		sub.Revision++
	}
	sub.UpdatedAt = now.UTC()
	if err := tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProSubscriptionKey(sub.SpaceID, sub.Live), &sub)); err != nil {
		return err
	}
	if !writeApplication {
		return nil
	}
	if held {
		res.Record.PaidUntil = existing.PaidUntil
	}
	if res.Outcome == "write" {
		if err := tx.Set(ctx, record.NewRecordWithData(planKeyForMode(sub.SpaceID, sub.Live), res.Record)); err != nil {
			return err
		}
	}
	app := buildProPlanApplication(sub, res)
	return tx.Set(ctx, record.NewRecordWithData(models4datatug.NewPlanApplicationKey(app.Mode, app.Family, app.AccountID), &app))
}

func planKeyForMode(spaceID string, live bool) *record.Key {
	if live {
		return models4datatug.NewCurrentPlanKey(spaceID)
	}
	return models4datatug.NewTestPlanKey(spaceID)
}

func readProStart(ctx context.Context, tx dal.ReadTransaction, spaceID, ref string, live bool) (models4datatug.ProStart, error) {
	var start models4datatug.ProStart
	rec := record.NewRecordWithData(models4datatug.NewProStartKey(spaceID, ref), &start)
	err := tx.Get(ctx, rec)
	if record.IsNotFound(err) {
		return models4datatug.ProStart{}, fmt.Errorf("%w: space=%s ref=%s", ErrProStartNotFound, spaceID, ref)
	}
	if err != nil {
		return models4datatug.ProStart{}, err
	}
	if start.V != 1 || start.SpaceID != spaceID || start.Ref != ref || start.Live != live {
		return models4datatug.ProStart{}, fmt.Errorf("%w: start %s/%s mismatch", ErrProStartInvalid, spaceID, ref)
	}
	return start, nil
}

func readProSubscription(ctx context.Context, tx dal.ReadTransaction, spaceID string, live bool) (models4datatug.ProSubscription, bool, error) {
	var sub models4datatug.ProSubscription
	rec := record.NewRecordWithData(models4datatug.NewProSubscriptionKey(spaceID, live), &sub)
	err := tx.Get(ctx, rec)
	if record.IsNotFound(err) {
		return models4datatug.ProSubscription{}, false, nil
	}
	if err != nil {
		return models4datatug.ProSubscription{}, false, err
	}
	return sub, true, nil
}

func readProPlanRecord(ctx context.Context, tx dal.ReadTransaction, spaceID string, live bool) (models4datatug.PlanRecord, bool, error) {
	var plan models4datatug.PlanRecord
	rec := record.NewRecordWithData(planKeyForMode(spaceID, live), &plan)
	err := tx.Get(ctx, rec)
	if record.IsNotFound(err) {
		return models4datatug.PlanRecord{}, false, nil
	}
	if err != nil {
		return models4datatug.PlanRecord{}, false, err
	}
	return plan, true, nil
}
