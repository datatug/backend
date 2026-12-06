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
//   - While a dispute is open (and not lost): plan stays on.
//   - Lost dispute or full refund (ratio == 1): plan ends.
//   - Failed refund or won dispute (ratio falls below 1, not lost): plan is restored.
//   - Partial refund: keeps access and writes no note.
func proPlanRights(s moneymodule.PaymentState) moneymodule.Rights {
	r := moneymodule.PlanRights(s)
	switch {
	case s.DisputeLost:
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
// subscription's owner metadata during Fetch (outside the transaction) and
// remembers the immutable pi -> (space, ref, live) mapping for Policy.Load.
type proMoneyStripe struct {
	inner   moneymodule.Stripe
	parents func(account string, live bool) stripeevents.Parents
	record  func(pi string, owner proPaymentOwner)
}

func (s proMoneyStripe) ReadPayment(ctx context.Context, account, pi string, live bool) (moneymodule.Payment, error) {
	p, err := s.inner.ReadPayment(ctx, account, pi, live)
	if err != nil {
		return moneymodule.Payment{}, err
	}
	if p.Metadata[stripemeta.KeySpace] == "" && s.parents != nil {
		md, err := (stripeevents.PaymentIntentChain{
			Parents: func(acct string) stripeevents.Parents { return s.parents(acct, live) },
		}).PaymentOwner(ctx, pi, live, account)
		if err != nil {
			return moneymodule.Payment{}, err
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
	if space := p.Metadata[stripemeta.KeySpace]; space != "" {
		s.record(pi, proPaymentOwner{SpaceID: space, Ref: p.Metadata[stripemeta.KeyRef], Live: p.Live})
	}
	return p, nil
}

func (s proMoneyStripe) ListRefunds(ctx context.Context, account, pi string, live bool) ([]moneymodule.Refund, error) {
	return s.inner.ListRefunds(ctx, account, pi, live)
}

func (s proMoneyStripe) ReadRefund(ctx context.Context, account, re string, live bool) (moneymodule.Refund, error) {
	return s.inner.ReadRefund(ctx, account, re, live)
}

func (s proMoneyStripe) CreateRefund(ctx context.Context, account string, live bool, r moneymodule.NewRefund, key string) (moneymodule.Refund, error) {
	return s.inner.CreateRefund(ctx, account, live, r, key)
}

func (p *ProProduct) rememberOwner(pi string, owner proPaymentOwner) {
	p.ownersMu.Lock()
	defer p.ownersMu.Unlock()
	p.owners[pi] = owner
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
	p.rememberOwner(pay.ID, proPaymentOwner{SpaceID: space, Ref: pay.Metadata[stripemeta.KeyRef], Live: pay.Live})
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

func (p *ProProduct) loadPolicy(ctx context.Context, tx dal.ReadTransaction, rights moneymodule.Rights) (proPolicyState, error) {
	pi := rights.State.PaymentID
	owner, ok := p.lookupOwner(pi)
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
		rights:       rights,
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
	wasEnded := st.sub.ReversedPayments[pi]
	if st.rights.Ended == wasEnded {
		// Partial refund or open dispute: keep access and write no note.
		return nil
	}
	sub := st.sub
	reversed := maps.Clone(sub.ReversedPayments)
	if st.rights.Ended {
		if reversed == nil {
			reversed = map[string]bool{}
		}
		reversed[pi] = true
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
	return writeProjectedPlan(ctx, tx, sub, st.existingPlan, st.planExists, st.rights.State.ObservedAt)
}
