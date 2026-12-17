// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/capabilities"
	"github.com/sneat-co/paymentus/backend/checkoutswitch"
	"github.com/sneat-co/paymentus/backend/checkoutswitch/checkoutswitchtest"
	"github.com/sneat-co/paymentus/backend/exactlyonce"
	"github.com/sneat-co/paymentus/backend/moneymodule"
	"github.com/sneat-co/paymentus/backend/stripeevents"
	"github.com/sneat-co/paymentus/backend/stripemeta"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/stripesubs"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

var (
	newProTestDB = func(*testing.T) dal.DB { return sneatcoretesting.NewInMemoryTestDB() }
	proBaseNow   = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
)

const (
	proTestScope = "prod"
	proTestSpace = "space_ann"
	proTestBuyer = "user_ann"
)

type proClock struct{ n, skew atomic.Int64 }

func (c *proClock) now() time.Time {
	return proBaseNow.Add(time.Duration(c.skew.Load()) + time.Duration(c.n.Add(1))*time.Microsecond)
}

func (c *proClock) advance(d time.Duration) { c.skew.Add(int64(d)) }

type proQueue struct {
	mu    sync.Mutex
	tasks map[string]exactlyonce.Task
	order []string
}

func (q *proQueue) Create(_ context.Context, t exactlyonce.Task) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.tasks[t.Name]; ok {
		return exactlyonce.ErrTaskExists
	}
	if q.tasks == nil {
		q.tasks = map[string]exactlyonce.Task{}
	}
	q.tasks[t.Name] = t
	q.order = append(q.order, t.Name)
	return nil
}

func (q *proQueue) Exists(_ context.Context, name string) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, ok := q.tasks[name]
	return ok, nil
}

func (q *proQueue) list() []exactlyonce.Task {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]exactlyonce.Task, 0, len(q.order))
	for _, n := range q.order {
		out = append(out, q.tasks[n])
	}
	return out
}

// fakeProStripe is the Stripe account of one mode. Its IDs name the mode and
// its mode-aware calls refuse the other one, so a call routed to the wrong
// mode's client fails instead of finding a lookalike object.
type fakeProStripe struct {
	calls          atomic.Int64 // every Stripe method called, reads included
	mu             sync.Mutex
	live           bool
	customers      map[string]string // customer by payer_space
	sessions       map[string]stripeplumbing.SetupSession
	subs           map[string]stripeplumbing.Subscription
	invoices       map[string]stripeplumbing.SubscriptionInvoice
	hostedInvoices map[string]stripeplumbing.HostedInvoice
	payments       map[string]moneymodule.Payment
	piInvoices     map[string][]string
	refunds        map[string][]moneymodule.Refund
	disputes       map[string][]moneymodule.Dispute
	creates        []stripeplumbing.NewSubscription
	updates        []stripeplumbing.SubscriptionUpdate
	subCalls       []string // "read", "update" or "cancel", and the subscription
	n              int

	onGetSub             func(id string, sub stripeplumbing.Subscription)
	createErr            error
	readPayErr           error
	listRefundsErr       error
	parentErr            error
	readInvSubErr        error
	readSubMetaErr       error
	readPaymentMetaCalls int
}

func newFakeProStripe(live bool) *fakeProStripe {
	return &fakeProStripe{
		live:           live,
		customers:      map[string]string{},
		sessions:       map[string]stripeplumbing.SetupSession{},
		subs:           map[string]stripeplumbing.Subscription{},
		invoices:       map[string]stripeplumbing.SubscriptionInvoice{},
		hostedInvoices: map[string]stripeplumbing.HostedInvoice{},
		payments:       map[string]moneymodule.Payment{},
		piInvoices:     map[string][]string{},
		refunds:        map[string][]moneymodule.Refund{},
		disputes:       map[string][]moneymodule.Dispute{},
	}
}

func (f *fakeProStripe) id(prefix string) string {
	f.n++
	return fmt.Sprintf("%s_%s_%d", prefix, proMode(f.live), f.n)
}

// requireMode refuses a call for the other mode's objects.
func (f *fakeProStripe) requireMode(live bool) error {
	if live != f.live {
		return fmt.Errorf("a %s call reached the %s Stripe client", proMode(live), proMode(f.live))
	}
	return nil
}

func (f *fakeProStripe) EnsurePayerCustomer(_ context.Context, scope, space string) (string, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	k := scope + ":" + space
	if c, ok := f.customers[k]; ok {
		return c, nil
	}
	f.customers[k] = f.id("cus")
	return f.customers[k], nil
}

func (f *fakeProStripe) EnsureProductPayerCustomer(ctx context.Context, scope, product, space string) (string, error) {
	return f.EnsurePayerCustomer(ctx, scope+":"+product, space)
}

func (f *fakeProStripe) GetCustomerTaxStatus(context.Context, string) (string, error) {
	f.calls.Add(1)
	return "supported", nil
}

func (f *fakeProStripe) RemoveInvoiceCredit(context.Context, string, string) error {
	f.calls.Add(1)
	return nil
}

// CreateSetupCheckout refuses the reserved card-update metadata, as
// *stripeplumbing.Client does.
func (f *fakeProStripe) CreateSetupCheckout(_ context.Context, req stripeplumbing.SetupCheckoutRequest) (stripeplumbing.SetupCheckout, error) {
	f.calls.Add(1)
	if _, reserved := req.Metadata[stripesubs.MetadataUpdateCard]; reserved {
		return stripeplumbing.SetupCheckout{}, fmt.Errorf("%w: metadata[%s] is reserved", stripeplumbing.ErrSubscriptionShape, stripesubs.MetadataUpdateCard)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.createSetupCheckout(req)
}

// createSetupCheckout stores a completed setup session. The caller holds f.mu.
func (f *fakeProStripe) createSetupCheckout(req stripeplumbing.SetupCheckoutRequest) (stripeplumbing.SetupCheckout, error) {
	id := f.id("cs")
	md := map[string]string{
		stripemeta.KeyProduct: req.Owner.Product,
		stripemeta.KeyScope:   req.Owner.Scope,
		stripemeta.KeySpace:   req.Owner.Space,
		stripemeta.KeyRef:     req.Owner.Ref,
	}
	maps.Copy(md, req.Metadata)
	f.sessions[id] = stripeplumbing.SetupSession{
		ID: id, Mode: "setup", Status: "complete", Live: f.live,
		Customer: req.Customer, PaymentMethod: f.id("pm"), Metadata: md,
	}
	return stripeplumbing.SetupCheckout{ID: id, URL: "https://checkout.stripe.com/" + id}, nil
}

// CreateCardUpdateCheckout verifies the subscription as *stripeplumbing.Client
// does, then stamps it on the session, which is what tells its completion
// apart from the setup of a new start.
func (f *fakeProStripe) CreateCardUpdateCheckout(_ context.Context, req stripeplumbing.SetupCheckoutRequest, subscription string) (stripeplumbing.SetupCheckout, error) {
	f.calls.Add(1)
	if len(subscription) <= len("sub_") || !strings.HasPrefix(subscription, "sub_") || req.Customer == "" {
		return stripeplumbing.SetupCheckout{}, fmt.Errorf("%w: a card update needs a subscription and its customer", stripeplumbing.ErrSubscriptionShape)
	}
	if req.Owner.Product == "" || req.Owner.Scope == "" || req.Owner.Space == "" || req.Owner.Ref == "" {
		return stripeplumbing.SetupCheckout{}, fmt.Errorf("%w: a card update needs the subscription's owner", stripeplumbing.ErrSubscriptionShape)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	sub, ok := f.subs[subscription]
	if !ok {
		return stripeplumbing.SetupCheckout{}, fmt.Errorf("missing subscription %s", subscription)
	}
	if md := sub.Metadata; sub.Customer != req.Customer || sub.Live != f.live ||
		md[stripemeta.KeyProduct] != req.Owner.Product || md[stripemeta.KeyScope] != req.Owner.Scope ||
		md[stripemeta.KeySpace] != req.Owner.Space || md[stripemeta.KeyRef] != req.Owner.Ref ||
		sub.Status == "canceled" || sub.Status == "incomplete_expired" {
		return stripeplumbing.SetupCheckout{}, fmt.Errorf("%w: subscription %s is not a live one of the customer and owner", stripeplumbing.ErrSubscriptionShape, subscription)
	}
	metadata := maps.Clone(req.Metadata)
	if metadata == nil {
		metadata = map[string]string{}
	}
	metadata[stripesubs.MetadataUpdateCard] = subscription
	req.Metadata = metadata
	return f.createSetupCheckout(req)
}

// CustomerPayerSpace is the customer's payer_space: "{scope}:{space}", or
// "{scope}:{product}:{space}" for a product-scoped payer. Stripe answers 404
// for a customer this mode does not have.
func (f *fakeProStripe) CustomerPayerSpace(_ context.Context, customer string) (string, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	for payerSpace, id := range f.customers {
		if id == customer {
			return payerSpace, nil
		}
	}
	return "", &stripeplumbing.APIError{Method: "GET", Path: "/v1/customers/" + customer, StatusCode: 404, Status: "404 Not Found"}
}

func (f *fakeProStripe) GetSetupSession(_ context.Context, id string) (stripeplumbing.SetupSession, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if !ok {
		return stripeplumbing.SetupSession{}, fmt.Errorf("missing session %s", id)
	}
	return s, nil
}

func (f *fakeProStripe) FindSubscription(_ context.Context, customer, product, scope, ref string) (stripeplumbing.Subscription, bool, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.subs {
		if s.Customer == customer && s.Metadata[stripemeta.KeyProduct] == product &&
			s.Metadata[stripemeta.KeyScope] == scope && s.Metadata[stripemeta.KeyRef] == ref {
			return s, true, nil
		}
	}
	return stripeplumbing.Subscription{}, false, nil
}

func (f *fakeProStripe) CreateSubscription(_ context.Context, req stripeplumbing.NewSubscription, _ string) (stripeplumbing.Subscription, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates = append(f.creates, req)
	if f.createErr != nil {
		return stripeplumbing.Subscription{}, f.createErr
	}
	id := f.id("sub")
	sub := stripeplumbing.Subscription{
		ID: id, Customer: req.Customer, Status: "incomplete", Live: f.live,
		DefaultPaymentMethod: req.PaymentMethod,
		TrialEnd:             req.TrialEnd,
		Item:                 stripeplumbing.SubscriptionItem{ID: f.id("si"), Price: req.Price},
		Metadata: map[string]string{
			stripemeta.KeyProduct: req.Owner.Product,
			stripemeta.KeyScope:   req.Owner.Scope,
			stripemeta.KeySpace:   req.Owner.Space,
			stripemeta.KeyRef:     req.Owner.Ref,
		},
	}
	f.subs[id] = sub
	return sub, nil
}

func (f *fakeProStripe) GetSubscription(_ context.Context, id string) (stripeplumbing.Subscription, error) {
	f.calls.Add(1)
	f.mu.Lock()
	f.subCalls = append(f.subCalls, "read "+id)
	sub, ok := f.subs[id]
	hook := f.onGetSub
	f.mu.Unlock()
	if !ok {
		return stripeplumbing.Subscription{}, fmt.Errorf("missing subscription %s", id)
	}
	if hook != nil {
		hook(id, sub)
	}
	return sub, nil
}

func (f *fakeProStripe) GetInvoice(_ context.Context, id string) (stripeplumbing.SubscriptionInvoice, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	inv, ok := f.invoices[id]
	if !ok {
		return stripeplumbing.SubscriptionInvoice{}, fmt.Errorf("missing invoice %s", id)
	}
	return inv, nil
}

func (f *fakeProStripe) InvoiceWalletCredits(context.Context, string) ([]stripeplumbing.InvoiceWalletCredit, error) {
	f.calls.Add(1)
	return nil, nil
}

func (f *fakeProStripe) AddInvoiceCredit(context.Context, stripeplumbing.NewInvoiceCredit, string) (stripeplumbing.InvoiceCreditResult, error) {
	f.calls.Add(1)
	return stripeplumbing.InvoiceCreditResult{}, nil
}

func (f *fakeProStripe) UpdateSubscription(_ context.Context, id string, u stripeplumbing.SubscriptionUpdate, _ string) (stripeplumbing.Subscription, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subCalls = append(f.subCalls, "update "+id)
	sub, ok := f.subs[id]
	if !ok {
		return stripeplumbing.Subscription{}, fmt.Errorf("missing subscription %s", id)
	}
	f.updates = append(f.updates, u)
	if u.CancelAtPeriodEnd {
		sub.CancelAtPeriodEnd = true
	}
	if u.PaymentMethod != "" {
		sub.DefaultPaymentMethod = u.PaymentMethod
	}
	if sub.Metadata == nil {
		sub.Metadata = map[string]string{}
	}
	maps.Copy(sub.Metadata, u.Metadata)
	f.subs[id] = sub
	return sub, nil
}

func (f *fakeProStripe) CancelSubscriptionNow(_ context.Context, id string) (stripeplumbing.Subscription, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subCalls = append(f.subCalls, "cancel "+id)
	sub, ok := f.subs[id]
	if !ok {
		return stripeplumbing.Subscription{}, fmt.Errorf("missing subscription %s", id)
	}
	sub.Status = "canceled"
	f.subs[id] = sub
	return sub, nil
}

func (f *fakeProStripe) ListSubscriptionInvoices(context.Context, string) ([]stripeplumbing.InvoiceRef, error) {
	f.calls.Add(1)
	return nil, nil
}
func (f *fakeProStripe) DeleteDraftInvoice(context.Context, string) error {
	f.calls.Add(1)
	return nil
}
func (f *fakeProStripe) InvoiceHasWalletCredit(context.Context, string) (bool, error) {
	f.calls.Add(1)
	return false, nil
}
func (f *fakeProStripe) VoidInvoice(context.Context, string, string) error {
	f.calls.Add(1)
	return nil
}
func (f *fakeProStripe) PayInvoice(context.Context, string, string) error {
	f.calls.Add(1)
	return nil
}
func (f *fakeProStripe) GetHostedInvoice(_ context.Context, id string) (stripeplumbing.HostedInvoice, error) {
	f.calls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.hostedInvoices[id]
	if !ok {
		return stripeplumbing.HostedInvoice{}, fmt.Errorf("missing hosted invoice %s", id)
	}
	return h, nil
}
func (f *fakeProStripe) GetPriceDetails(context.Context, string) (stripeplumbing.PriceDetails, error) {
	f.calls.Add(1)
	return stripeplumbing.PriceDetails{}, nil
}

// moneymodule.Stripe implementation
func (f *fakeProStripe) ReadPayment(_ context.Context, _, pi string, live bool) (moneymodule.Payment, error) {
	f.calls.Add(1)
	if err := f.requireMode(live); err != nil {
		return moneymodule.Payment{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readPayErr != nil {
		return moneymodule.Payment{}, f.readPayErr
	}
	p, ok := f.payments[pi]
	if !ok {
		return moneymodule.Payment{}, fmt.Errorf("missing payment %s", pi)
	}
	p.Metadata = maps.Clone(p.Metadata)
	// Model the expanded latest_charge returned by the real provider. An
	// explicit total remains independent so tests can model lagging evidence.
	if p.ChargeRefunded == nil {
		var refunded int64
		for _, refund := range f.refunds[pi] {
			switch refund.Status {
			case moneymodule.RefundSucceeded, moneymodule.RefundPending, moneymodule.RefundRequiresAction:
				refunded += max(refund.Amount, 0)
			}
		}
		p.ChargeRefunded = &refunded
	}
	p.ChargeDisputed = p.ChargeDisputed || len(f.disputes[pi]) != 0
	return p, nil
}

func (f *fakeProStripe) ListRefunds(_ context.Context, _, pi string, live bool) ([]moneymodule.Refund, error) {
	f.calls.Add(1)
	if err := f.requireMode(live); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listRefundsErr != nil {
		return nil, f.listRefundsErr
	}
	return slices.Clone(f.refunds[pi]), nil
}

func (f *fakeProStripe) ReadRefund(_ context.Context, _, re string, live bool) (moneymodule.Refund, error) {
	f.calls.Add(1)
	if err := f.requireMode(live); err != nil {
		return moneymodule.Refund{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, list := range f.refunds {
		for _, r := range list {
			if r.ID == re {
				return r, nil
			}
		}
	}
	return moneymodule.Refund{}, fmt.Errorf("missing refund %s", re)
}

func (f *fakeProStripe) CreateRefund(_ context.Context, _ string, live bool, r moneymodule.NewRefund, _ string) (moneymodule.Refund, error) {
	f.calls.Add(1)
	if err := f.requireMode(live); err != nil {
		return moneymodule.Refund{}, err
	}
	return moneymodule.Refund{ID: f.id("re"), Status: moneymodule.RefundSucceeded, Amount: r.Amount}, nil
}

// moneymodule.DisputeLister implementation
func (f *fakeProStripe) ListDisputes(_ context.Context, _, pi string, live bool) ([]moneymodule.Dispute, error) {
	f.calls.Add(1)
	if err := f.requireMode(live); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.disputes[pi]), nil
}

// stripeevents.Parents implementation
func (f *fakeProStripe) ReadPaymentMetadata(_ context.Context, id string, live bool) (map[string]string, error) {
	f.calls.Add(1)
	if err := f.requireMode(live); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readPaymentMetaCalls++
	if f.parentErr != nil {
		return nil, f.parentErr
	}
	return maps.Clone(f.payments[id].Metadata), nil
}

func (f *fakeProStripe) ReadSubscriptionMetadata(_ context.Context, id string, live bool) (map[string]string, error) {
	f.calls.Add(1)
	if err := f.requireMode(live); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readSubMetaErr != nil {
		return nil, f.readSubMetaErr
	}
	return maps.Clone(f.subs[id].Metadata), nil
}

func (f *fakeProStripe) ListInvoicePayments(_ context.Context, pi string, live bool) ([]string, bool, error) {
	f.calls.Add(1)
	if err := f.requireMode(live); err != nil {
		return nil, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.parentErr != nil {
		return nil, false, f.parentErr
	}
	return slices.Clone(f.piInvoices[pi]), false, nil
}

func (f *fakeProStripe) ReadInvoiceSubscription(_ context.Context, inv string, live bool) (string, map[string]string, error) {
	f.calls.Add(1)
	if err := f.requireMode(live); err != nil {
		return "", nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readInvSubErr != nil {
		return "", nil, f.readInvSubErr
	}
	in := f.invoices[inv]
	return in.Subscription, maps.Clone(in.OwnerMetadata), nil
}

// proStripes is the TEST and LIVE accounts behind one host. Each call goes to
// the account of the mode it names, as moneymodule.StripeClients routes it.
type proStripes struct{ test, live *fakeProStripe }

func newProStripes() proStripes {
	return proStripes{test: newFakeProStripe(false), live: newFakeProStripe(true)}
}

func (s proStripes) of(live bool) *fakeProStripe {
	if live {
		return s.live
	}
	return s.test
}

// calls is how many Stripe calls each account has received.
func (s proStripes) calls() map[string]int64 {
	return map[string]int64{"test": s.test.calls.Load(), "live": s.live.calls.Load()}
}

func (s proStripes) ReadPayment(ctx context.Context, account, pi string, live bool) (moneymodule.Payment, error) {
	return s.of(live).ReadPayment(ctx, account, pi, live)
}

func (s proStripes) ListRefunds(ctx context.Context, account, pi string, live bool) ([]moneymodule.Refund, error) {
	return s.of(live).ListRefunds(ctx, account, pi, live)
}

func (s proStripes) ReadRefund(ctx context.Context, account, re string, live bool) (moneymodule.Refund, error) {
	return s.of(live).ReadRefund(ctx, account, re, live)
}

func (s proStripes) CreateRefund(ctx context.Context, account string, live bool, r moneymodule.NewRefund, key string) (moneymodule.Refund, error) {
	return s.of(live).CreateRefund(ctx, account, live, r, key)
}

func (s proStripes) ListDisputes(ctx context.Context, account, pi string, live bool) ([]moneymodule.Dispute, error) {
	return s.of(live).ListDisputes(ctx, account, pi, live)
}

func (s proStripes) ReadPaymentMetadata(ctx context.Context, id string, live bool) (map[string]string, error) {
	return s.of(live).ReadPaymentMetadata(ctx, id, live)
}

func (s proStripes) ReadSubscriptionMetadata(ctx context.Context, id string, live bool) (map[string]string, error) {
	return s.of(live).ReadSubscriptionMetadata(ctx, id, live)
}

func (s proStripes) ListInvoicePayments(ctx context.Context, pi string, live bool) ([]string, bool, error) {
	return s.of(live).ListInvoicePayments(ctx, pi, live)
}

func (s proStripes) ReadInvoiceSubscription(ctx context.Context, inv string, live bool) (string, map[string]string, error) {
	return s.of(live).ReadInvoiceSubscription(ctx, inv, live)
}

func (f *fakeProStripe) setSub(sub stripeplumbing.Subscription) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs[sub.ID] = sub
}

func (f *fakeProStripe) setRefund(pi string, r moneymodule.Refund) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := f.refunds[pi]
	for i, existing := range list {
		if existing.ID == r.ID {
			list[i] = r
			f.refunds[pi] = list
			return
		}
	}
	f.refunds[pi] = append(list, r)
}

func (f *fakeProStripe) setDispute(pi string, d moneymodule.Dispute) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// Provider balance transactions include the settlement currency. Keep
	// explicit currencies intact for foreign-currency rejection scenarios.
	for i := range d.BalanceTransactions {
		if d.BalanceTransactions[i].Currency == "" {
			d.BalanceTransactions[i].Currency = d.Currency
		}
	}
	list := f.disputes[pi]
	for i, existing := range list {
		if existing.ID == d.ID {
			list[i] = d
			f.disputes[pi] = list
			return
		}
	}
	f.disputes[pi] = append(list, d)
}

// proGate is the production switch over the rig's database. A test can fail
// its reads, or act right after one to change the switch mid-purchase.
type proGate struct {
	checkoutswitch.Gate
	reads     atomic.Int64
	err       error
	afterRead func()
}

func (g *proGate) EffectiveMode(ctx context.Context, product, walletProduct string) (checkoutswitch.Mode, error) {
	g.reads.Add(1)
	if g.err != nil {
		return checkoutswitch.NewGate(failingProGetter{err: g.err}).EffectiveMode(ctx, product, walletProduct)
	}
	mode, err := g.Gate.EffectiveMode(ctx, product, walletProduct)
	if f := g.afterRead; f != nil {
		g.afterRead = nil
		f()
	}
	return mode, err
}

type failingProGetter struct {
	dal.Getter
	err error
}

func (g failingProGetter) Get(context.Context, record.Record) error { return g.err }

// otherProMode is never the mode of the switch's datatug override, so a read
// for any other product answers the wrong mode.
func otherProMode(mode checkoutswitch.Mode) checkoutswitch.Mode {
	return checkoutswitch.ModeOf(!mode.IsLive())
}

type proRig struct {
	gate   *proGate
	db     dal.DB
	clock  *proClock
	queue  *proQueue
	fakes  proStripes
	fake   *fakeProStripe // the account of the rig's mode (live)
	pro    *ProProduct
	disp   *stripeevents.Dispatcher
	runner *exactlyonce.Runner
	live   bool
	evSeq  atomic.Int64

	// onAdmitted runs in startAndActivatePro between the last SaveCard and
	// the completed setup.
	onAdmitted func()
}

// setSwitch stores the DataTug Pro mode in ext/paymentus.
func (r *proRig) setSwitch(t *testing.T, mode checkoutswitch.Mode) {
	t.Helper()
	if err := checkoutswitchtest.Seed(context.Background(), r.db, checkoutswitch.Settings{
		CheckoutMode:          otherProMode(mode),
		CheckoutModeOverrides: map[string]checkoutswitch.Mode{ProProductID: mode},
	}); err != nil {
		t.Fatalf("set the checkout switch: %v", err)
	}
}

// useMode points the rig's events, r.fake and the switch at one mode. The
// other mode's account keeps its objects.
func (r *proRig) useMode(t *testing.T, live bool) {
	t.Helper()
	r.live, r.fake = live, r.fakes.of(live)
	r.setSwitch(t, checkoutswitch.ModeOf(live))
}

func testProLimits() models4datatug.PlanLimits {
	five := int64(5)
	return models4datatug.PlanLimits{
		Contributors:          1,
		ProjectGuests:         5,
		ProjectContributors:   &five,
		ProtectedProjects:     &five,
		ProtectedProjectUsers: &five,
		AIQuestions:           500,
		AIModelClasses:        []string{"fast", "reasoning"},
		AIPaysFor:             "owner",
	}
}

// newProRig sells both plans in either mode, whatever the environment holds.
func newProRig(t *testing.T, live bool) *proRig {
	t.Helper()
	r := newProRigFromEnv(t, live)
	r.pro.liveReady = true
	r.pro.enabledLivePlans = map[string]bool{ProMonthlyPlanID: true, ProAnnualPlanID: true}
	return r
}

// newProRigFromEnv keeps the LIVE readiness and allowlist that NewProProduct
// takes from the environment.
func newProRigFromEnv(t *testing.T, live bool) *proRig {
	t.Helper()
	return newProRigWithStripe(t, live, nil)
}

func newProRigWithStripe(t *testing.T, live bool, stripe func(live bool) stripesubs.Stripe) *proRig {
	t.Helper()
	db := newProTestDB(t)
	clk := &proClock{}
	q := &proQueue{}
	fakes := newProStripes()
	if stripe == nil {
		stripe = func(live bool) stripesubs.Stripe { return fakes.of(live) }
	}
	gate := &proGate{Gate: checkoutswitch.NewGate(db)}
	pro, err := NewProProduct(ProProductConfig{
		PlanDB:       db,
		DispatcherDB: db,
		Scope:        proTestScope,
		Stripe:       stripe,
		Switch:       gate,
		MoneyStripe:  fakes,
		Disputes:     moneymodule.StripeDisputes{Stripe: fakes},
		Parents:      func(_ string, live bool) stripeevents.Parents { return fakes.of(live) },
		ResolveLimits: func(planID string) (models4datatug.PlanLimits, string, error) {
			if _, ok := proPlanPeriod(planID); !ok {
				return models4datatug.PlanLimits{}, "", errors.New("unknown plan")
			}
			return testProLimits(), "v2026-12-06", nil
		},
		Now: clk.now,
	})
	if err != nil {
		t.Fatalf("NewProProduct: %v", err)
	}
	reg := stripeevents.NewRegistry()
	runner, err := exactlyonce.NewRunner(exactlyonce.RunnerConfig{DB: db, Tasks: q, Now: clk.now})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if err := pro.Register(capabilities.Routes{Events: reg, Runner: runner}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	disp, err := stripeevents.New(stripeevents.Config{
		DB:       db,
		Registry: reg,
		Scope:    proTestScope,
		Tasks:    q,
		Now:      clk.now,
		Parents:  func(string) stripeevents.Parents { return fakes },
	})
	if err != nil {
		t.Fatalf("stripeevents.New: %v", err)
	}
	r := &proRig{gate: gate, db: db, clock: clk, queue: q, fakes: fakes, fake: fakes.of(live), pro: pro, disp: disp, runner: runner, live: live}
	r.setSwitch(t, checkoutswitch.ModeOf(live))
	return r
}

func (r *proRig) dispatchObj(t *testing.T, id, typ string, obj map[string]any) (stripeevents.Result, error) {
	t.Helper()
	if id == "" {
		id = fmt.Sprintf("evt_%d", r.evSeq.Add(1))
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	return r.disp.Dispatch(context.Background(), stripeevents.Event{
		ID:      id,
		Type:    typ,
		Live:    r.live,
		Created: r.clock.now().Unix(),
		Object:  raw,
	})
}

func (r *proRig) runTasks(t *testing.T) {
	t.Helper()
	for _, task := range r.queue.list() {
		if _, err := r.runner.Run(context.Background(), task.Ref); err != nil {
			t.Fatalf("task %s (%s): %v", task.Name, task.Ref.Effect, err)
		}
	}
}

func (r *proRig) readPlan(t *testing.T, space string) (models4datatug.PlanRecord, bool) {
	t.Helper()
	var plan models4datatug.PlanRecord
	rec := record.NewRecordWithData(planKeyForMode(space, r.live), &plan)
	err := r.db.Get(context.Background(), rec)
	if record.IsNotFound(err) {
		return models4datatug.PlanRecord{}, false
	}
	if err != nil {
		t.Fatalf("read plan: %v", err)
	}
	return plan, true
}

func (r *proRig) readSub(t *testing.T, space string) (models4datatug.ProSubscription, bool) {
	t.Helper()
	var sub models4datatug.ProSubscription
	rec := record.NewRecordWithData(models4datatug.NewProSubscriptionKey(space, r.live), &sub)
	err := r.db.Get(context.Background(), rec)
	if record.IsNotFound(err) {
		return models4datatug.ProSubscription{}, false
	}
	if err != nil {
		t.Fatalf("read sub: %v", err)
	}
	return sub, true
}

func (r *proRig) readStart(t *testing.T, space, ref string) models4datatug.ProStart {
	t.Helper()
	var start models4datatug.ProStart
	rec := record.NewRecordWithData(models4datatug.NewProStartKey(space, ref), &start)
	if err := r.db.Get(context.Background(), rec); err != nil {
		t.Fatalf("read start: %v", err)
	}
	return start
}

func (r *proRig) readPlanApp(t *testing.T, space string) (models4datatug.PlanApplication, bool) {
	t.Helper()
	var app models4datatug.PlanApplication
	rec := record.NewRecordWithData(models4datatug.NewPlanApplicationKey(proMode(r.live), ProProductID, space), &app)
	err := r.db.Get(context.Background(), rec)
	if record.IsNotFound(err) {
		return models4datatug.PlanApplication{}, false
	}
	if err != nil {
		t.Fatalf("read plan application: %v", err)
	}
	return app, true
}

func proOwnerMeta(space, ref string) map[string]string {
	return map[string]string{
		stripemeta.KeyProduct: ProProductID,
		stripemeta.KeyScope:   proTestScope,
		stripemeta.KeySpace:   space,
		stripemeta.KeyRef:     ref,
	}
}
