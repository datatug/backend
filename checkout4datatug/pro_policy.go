// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"fmt"
	"maps"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/capabilities"
	"github.com/sneat-co/paymentus/backend/moneymodule"
	"github.com/sneat-co/paymentus/backend/paymentreversal"
	"github.com/sneat-co/paymentus/backend/stripeevents"
	"github.com/sneat-co/paymentus/backend/stripemeta"
)

// proPlanRights implements DataTug Pro's G2 policy (plan generic-paymentus
// §0 batch 1 item 3 and §3 G2):
//   - Lost dispute or full refund (refundOut >= captured): plan ends, even if
//     an inquiry/warning dispute is also open.
//   - While a dispute is open (and not lost, and not already fully refunded):
//     plan stays on.
//   - Failed refund or won dispute (ratio falls below 1, not lost): plan is
//     restored.
//   - Partial refund: keeps access and writes no note.
func proPlanRights(s moneymodule.PaymentState, refundOut int64) moneymodule.Rights {
	r := moneymodule.PlanRights(s)
	fullRefund := s.Captured > 0 && refundOut >= s.Captured
	switch {
	case s.DisputeLost || fullRefund:
		r.Ended = true
	case s.DisputeOpen:
		r.Ended = false
	default:
		r.Ended = s.Full()
	}
	r.Frozen = false
	return r
}

// proMoneyStripe enriches subscription-invoice PaymentIntents with their
// subscription's owner metadata and invoice ID during Fetch (outside the
// transaction) without duplicating ReadPaymentMetadata, and records refundOut
// from ListRefunds so Policy.Load can distinguish full refunds from open
// disputes.
type proMoneyStripe struct {
	inner           moneymodule.Stripe
	parents         func(account string, live bool) stripeevents.Parents
	recordPayment   func(pi string, owner proPaymentOwner)
	recordRefundOut func(pi string, refundOut int64)
}

func (s proMoneyStripe) ReadPayment(ctx context.Context, account, pi string, live bool) (moneymodule.Payment, error) {
	p, err := s.inner.ReadPayment(ctx, account, pi, live)
	if err != nil {
		return moneymodule.Payment{}, err
	}
	var invoiceID string
	if s.parents != nil {
		if parents := s.parents(account, live); parents != nil {
			invoices, _, err := parents.ListInvoicePayments(ctx, pi, live)
			if err != nil {
				return moneymodule.Payment{}, err
			}
			if len(invoices) > 0 {
				invoiceID = invoices[0]
				if p.Metadata[stripemeta.KeySpace] == "" {
					inv, md, err := ownerFromInvoices(ctx, parents, invoices, live)
					if err != nil {
						return moneymodule.Payment{}, err
					}
					if inv != "" {
						invoiceID = inv
					}
					if len(md) > 0 {
						merged := maps.Clone(p.Metadata)
						if merged == nil {
							merged = map[string]string{}
						}
						maps.Copy(merged, md)
						p.Metadata = merged
					}
				}
			}
		}
	}
	if space := p.Metadata[stripemeta.KeySpace]; space != "" {
		s.recordPayment(pi, proPaymentOwner{
			SpaceID:   space,
			Ref:       p.Metadata[stripemeta.KeyRef],
			InvoiceID: invoiceID,
			Live:      p.Live,
		})
	}
	return p, nil
}

func ownerFromInvoices(ctx context.Context, parents stripeevents.Parents, invoices []string, live bool) (string, map[string]string, error) {
	for _, inv := range invoices {
		subID, md, err := parents.ReadInvoiceSubscription(ctx, inv, live)
		if err != nil {
			return "", nil, err
		}
		if md[stripemeta.KeySpace] != "" {
			return inv, md, nil
		}
		if subID != "" {
			subMD, err := parents.ReadSubscriptionMetadata(ctx, subID, live)
			if err != nil {
				return "", nil, err
			}
			if subMD[stripemeta.KeySpace] != "" {
				return inv, subMD, nil
			}
		}
	}
	return "", nil, nil
}

func (s proMoneyStripe) ListRefunds(ctx context.Context, account, pi string, live bool) ([]moneymodule.Refund, error) {
	refunds, err := s.inner.ListRefunds(ctx, account, pi, live)
	if err != nil {
		return nil, err
	}
	var refundOut int64
	for _, r := range refunds {
		if (r.Status == moneymodule.RefundPending || r.Status == moneymodule.RefundRequiresAction || r.Status == moneymodule.RefundSucceeded) && r.Amount > 0 {
			refundOut += r.Amount
		}
	}
	s.recordRefundOut(pi, refundOut)
	return refunds, nil
}

func (s proMoneyStripe) ReadRefund(ctx context.Context, account, re string, live bool) (moneymodule.Refund, error) {
	return s.inner.ReadRefund(ctx, account, re, live)
}

func (s proMoneyStripe) CreateRefund(ctx context.Context, account string, live bool, r moneymodule.NewRefund, key string) (moneymodule.Refund, error) {
	return s.inner.CreateRefund(ctx, account, live, r, key)
}

func (p *ProProduct) evictOwnerIfFullLocked() {
	if len(p.owners) >= p.maxOwners && len(p.ownerOrder) > 0 {
		evict := p.ownerOrder[0]
		p.ownerOrder = p.ownerOrder[1:]
		delete(p.owners, evict)
	}
}

func (p *ProProduct) rememberPayment(pi string, owner proPaymentOwner) {
	p.ownersMu.Lock()
	defer p.ownersMu.Unlock()
	if _, exists := p.owners[pi]; !exists {
		p.evictOwnerIfFullLocked()
		p.ownerOrder = append(p.ownerOrder, pi)
	}
	p.owners[pi] = owner
}

func (p *ProProduct) recordRefundOut(pi string, refundOut int64) {
	p.ownersMu.Lock()
	defer p.ownersMu.Unlock()
	if owner, exists := p.owners[pi]; exists {
		owner.RefundOut = refundOut
		p.owners[pi] = owner
	}
}

func (p *ProProduct) ensureOriginOwner(pi, space, ref string, live bool) {
	p.ownersMu.Lock()
	defer p.ownersMu.Unlock()
	if cur, exists := p.owners[pi]; exists {
		if cur.SpaceID == "" {
			cur.SpaceID = space
			cur.Live = live
		}
		if cur.Ref == "" {
			cur.Ref = ref
		}
		p.owners[pi] = cur
		return
	}
	p.evictOwnerIfFullLocked()
	p.ownerOrder = append(p.ownerOrder, pi)
	p.owners[pi] = proPaymentOwner{SpaceID: space, Ref: ref, Live: live}
}

func (p *ProProduct) lookupOwner(pi string) (proPaymentOwner, bool) {
	p.ownersMu.RLock()
	defer p.ownersMu.RUnlock()
	owner, ok := p.owners[pi]
	return owner, ok
}

// originLegs returns DataTug Pro's payment-reversal header with zero wallet
// legs: DataTug Pro has no wallet balance or promo credit legs.
func (p *ProProduct) originLegs(_ context.Context, _ dal.ReadTransaction, pay moneymodule.Payment) (moneymodule.Origin, error) {
	space := pay.Metadata[stripemeta.KeySpace]
	if space == "" {
		return moneymodule.Origin{}, fmt.Errorf("%w: payment %s has no space metadata", ErrProPaymentOwnerUnknown, pay.ID)
	}
	p.ensureOriginOwner(pay.ID, space, pay.Metadata[stripemeta.KeyRef], pay.Live)
	return moneymodule.Origin{
		Header: paymentreversal.Header{Product: ProProductID, SpaceID: space, Live: pay.Live},
	}, nil
}

type proPolicyState struct {
	rights       moneymodule.Rights
	owner        proPaymentOwner
	sub          models4datatug.ProSubscription
	existingPlan models4datatug.PlanRecord
	planExists   bool
}

func (p *ProProduct) loadPolicy(ctx context.Context, tx dal.ReadTransaction, state moneymodule.PaymentState) (proPolicyState, error) {
	pi := state.PaymentID
	owner, ok := p.lookupOwner(pi)
	if !ok || owner.SpaceID == "" {
		s1, err := paymentreversal.Load(ctx, tx, pi)
		if err != nil {
			return proPolicyState{}, err
		}
		if s1.Exists() {
			rec := s1.Record()
			owner.SpaceID = rec.SpaceID
			owner.Live = rec.Live
			ok = owner.SpaceID != ""
		}
	}
	if !ok || owner.SpaceID == "" {
		return proPolicyState{}, fmt.Errorf("%w: payment %s", ErrProPaymentOwnerUnknown, pi)
	}
	sub, exists, err := readProSubscription(ctx, tx, owner.SpaceID, owner.Live)
	if err != nil {
		return proPolicyState{}, err
	}
	if !exists {
		return proPolicyState{}, fmt.Errorf("%w: space=%s live=%v", ErrProStartNotFound, owner.SpaceID, owner.Live)
	}
	existingPlan, planExists, err := readProPlanRecord(ctx, tx, owner.SpaceID, owner.Live)
	if err != nil {
		return proPolicyState{}, err
	}
	return proPolicyState{
		rights:       proPlanRights(state, owner.RefundOut),
		owner:        owner,
		sub:          sub,
		existingPlan: existingPlan,
		planExists:   planExists,
	}, nil
}

func (p *ProProduct) applyPolicy(ctx context.Context, tx dal.ReadwriteTransaction, st proPolicyState, _ *capabilities.Draft, _ capabilities.Effects) error {
	// A late refund or dispute on an older superseded subscription never ends
	// a newer replacement subscription for the same space.
	if st.owner.Ref != "" && st.sub.Ref != "" && st.owner.Ref != st.sub.Ref {
		return nil
	}
	pi := st.rights.State.PaymentID
	inv := st.owner.InvoiceID
	prevInv, wasEnded := st.sub.ReversedPayments[pi]
	if st.rights.Ended == wasEnded && (!wasEnded || prevInv == inv) {
		// Partial refund or open dispute: keep access and write no note.
		return nil
	}
	sub := st.sub
	reversed := maps.Clone(sub.ReversedPayments)
	if st.rights.Ended {
		if reversed == nil {
			reversed = map[string]string{}
		}
		reversed[pi] = inv
	} else {
		delete(reversed, pi)
		if len(reversed) == 0 {
			reversed = nil
		}
	}
	sub.ReversedPayments = reversed
	sub.Revision++
	sub.UpdatedAt = st.rights.State.ObservedAt.UTC()
	if err := tx.Set(ctx, record.NewRecordWithData(models4datatug.NewProSubscriptionKey(sub.SpaceID, sub.Live), &sub)); err != nil {
		return err
	}
	return writeProjectedPlanAndApplication(ctx, tx, sub, st.existingPlan, st.rights.State.ObservedAt)
}
