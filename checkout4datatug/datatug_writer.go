// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/aicloud"
)

// accountOwnerPort translates the complete private Paymentus owner proof into
// the DataTug writer's provider-neutral port on the very same transaction.
type accountOwnerPort struct {
	source subscriptions.AccountOwnerReader
}

func (p accountOwnerPort) ReadOwner(ctx context.Context, tx dal.ReadTransaction, mode, family, account string) (facade4datatug.PlanOwnerFence, error) {
	f, err := p.source.ReadAccountOwner(ctx, tx, subscriptions.Mode(mode), family, account)
	return planFence(f), err
}

func (p accountOwnerPort) ReadMoneyFence(ctx context.Context, tx dal.ReadTransaction, mode, family, account string) (facade4datatug.PlanMoneyFence, error) {
	f, err := p.source.ReadAccountMoneyFence(ctx, tx, subscriptions.Mode(mode), family, account)
	return facade4datatug.PlanMoneyFence{IngestEpoch: f.IngestEpoch, ReconciledEpoch: f.ReconciledEpoch, Unresolved: f.Unresolved}, err
}

func (p accountOwnerPort) ClassifyEffect(ctx context.Context, tx dal.ReadTransaction, f facade4datatug.PlanOwnerFence) (facade4datatug.PlanEffectAuthority, error) {
	result, err := p.source.ClassifyAccountEffect(ctx, tx, accountFence(f))
	return facade4datatug.PlanEffectAuthority(result), err
}

func (p accountOwnerPort) VerifyCurrentEffect(ctx context.Context, tx dal.ReadTransaction, e facade4datatug.AccountPlanEffect) error {
	converted, err := accountEffect(e)
	if err != nil {
		return err
	}
	return p.source.VerifyAccountEffect(ctx, tx, converted)
}

func (p accountOwnerPort) ReconcileMoney(ctx context.Context, tx dal.ReadwriteTransaction, e facade4datatug.AccountPlanEffect) error {
	converted, err := accountEffect(e)
	if err != nil {
		return err
	}
	return p.source.ReconcileAccountMoneyFence(ctx, tx, converted)
}

func planFence(f subscriptions.AccountOwnerFence) facade4datatug.PlanOwnerFence {
	return facade4datatug.PlanOwnerFence{
		Mode: string(f.Mode), Family: f.Family, AccountID: f.AccountID,
		OwnerSubscriptionID: f.OwnerSubscriptionID, OwnerGeneration: f.OwnerGeneration,
		SubscriptionRevision: f.SubscriptionRevision,
	}
}

func accountFence(f facade4datatug.PlanOwnerFence) subscriptions.AccountOwnerFence {
	return subscriptions.AccountOwnerFence{
		Mode: subscriptions.Mode(f.Mode), Family: f.Family, AccountID: f.AccountID,
		OwnerSubscriptionID: f.OwnerSubscriptionID, OwnerGeneration: f.OwnerGeneration,
		SubscriptionRevision: f.SubscriptionRevision,
	}
}

func planEffect(e subscriptions.AccountPlanEffect) facade4datatug.AccountPlanEffect {
	protectedProjects, protectedProjectUsers := planProtectedGrantPair(e.Grants.ProtectedProjects, e.Grants.ProtectedProjectUsers)
	var payments []facade4datatug.PlanPayment
	if e.Payments != nil {
		payments = make([]facade4datatug.PlanPayment, len(e.Payments))
	}
	for i, payment := range e.Payments {
		var lines []facade4datatug.PlanPaymentLine
		if payment.Lines != nil {
			lines = make([]facade4datatug.PlanPaymentLine, len(payment.Lines))
		}
		for j, line := range payment.Lines {
			lines[j] = facade4datatug.PlanPaymentLine(line)
		}
		var refunds []facade4datatug.PlanRefund
		if payment.Refunds != nil {
			refunds = make([]facade4datatug.PlanRefund, len(payment.Refunds))
		}
		for j, refund := range payment.Refunds {
			refunds[j] = facade4datatug.PlanRefund(refund)
		}
		payments[i] = facade4datatug.PlanPayment{
			Mode: payment.Mode, Provider: payment.Provider, InvoiceID: payment.InvoiceID,
			PaymentID: payment.PaymentID, SubscriptionID: payment.SubscriptionID, AccountID: payment.AccountID,
			Currency: payment.Currency, ReceivedCents: payment.ReceivedCents,
			CashConfirmed: payment.CashConfirmed, RefundsKnown: payment.RefundsKnown,
			DisputeResolved: payment.DisputeResolved, Lines: lines, Refunds: refunds,
		}
	}
	var refund *facade4datatug.ServiceRefundProof
	if e.LastServiceRefund != nil {
		copy := facade4datatug.ServiceRefundProof(*e.LastServiceRefund)
		refund = &copy
	}
	return facade4datatug.AccountPlanEffect{
		Fence: planFence(e.Fence), BuyerID: e.BuyerID, AccountKind: e.AccountKind, PlaceID: e.PlaceID,
		PlanID: e.PlanID, Tier: e.Tier, Period: e.Period, Status: e.Status,
		LastPaidEnd: e.LastPaidEnd, ScheduledEnd: e.ScheduledEnd, EffectiveEnd: e.EffectiveEnd,
		PaidService: e.PaidService, AppliedPercent: e.AppliedPercent, LaunchGrant: e.LaunchGrant,
		TerminalFullRefund: e.TerminalFullRefund,
		Grants: facade4datatug.PlanEffectGrants{
			Contributors: int64(e.Grants.Contributors), ProjectContributors: int64(e.Grants.ProjectContributors),
			ProtectedProjects: protectedProjects, ProtectedProjectUsers: protectedProjectUsers,
			AIQuestions: int64(e.Grants.AIQuestions), AIPaysFor: e.Grants.AIPaysFor,
		}, Payments: payments, CashBasisKnown: e.CashBasisKnown,
		MoneyIngestEpoch: e.MoneyIngestEpoch, ObservedAt: e.ObservedAt,
		CheckoutStartedAt: e.CheckoutStartedAt, QuoteKey: e.QuoteKey,
		PaidServiceProofID: e.PaidServiceProofID, BasisOnly: e.BasisOnly,
		SourceSubscriptionID: e.SourceSubscriptionID, SourceRevision: e.SourceRevision,
		SourcePaidService: e.SourcePaidService, SourceQuoteKey: e.SourceQuoteKey,
		SourcePaidServiceProofID: e.SourcePaidServiceProofID, LastServiceRefund: refund,
	}
}

func accountEffect(e facade4datatug.AccountPlanEffect) (subscriptions.AccountPlanEffect, error) {
	protectedProjects, protectedProjectUsers, err := accountProtectedGrantPair(e.Grants.ProtectedProjects, e.Grants.ProtectedProjectUsers)
	if err != nil {
		return subscriptions.AccountPlanEffect{}, err
	}
	var payments []subscriptions.ConfirmedPayment
	if e.Payments != nil {
		payments = make([]subscriptions.ConfirmedPayment, len(e.Payments))
	}
	for i, payment := range e.Payments {
		var lines []subscriptions.ConfirmedServiceLine
		if payment.Lines != nil {
			lines = make([]subscriptions.ConfirmedServiceLine, len(payment.Lines))
		}
		for j, line := range payment.Lines {
			lines[j] = subscriptions.ConfirmedServiceLine(line)
		}
		var refunds []subscriptions.ConfirmedRefund
		if payment.Refunds != nil {
			refunds = make([]subscriptions.ConfirmedRefund, len(payment.Refunds))
		}
		for j, refund := range payment.Refunds {
			refunds[j] = subscriptions.ConfirmedRefund(refund)
		}
		payments[i] = subscriptions.ConfirmedPayment{
			Mode: payment.Mode, Provider: payment.Provider, InvoiceID: payment.InvoiceID,
			PaymentID: payment.PaymentID, SubscriptionID: payment.SubscriptionID, AccountID: payment.AccountID,
			Currency: payment.Currency, ReceivedCents: payment.ReceivedCents,
			CashConfirmed: payment.CashConfirmed, RefundsKnown: payment.RefundsKnown,
			DisputeResolved: payment.DisputeResolved, Lines: lines, Refunds: refunds,
		}
	}
	var refund *subscriptions.ServiceRefundProof
	if e.LastServiceRefund != nil {
		copy := subscriptions.ServiceRefundProof(*e.LastServiceRefund)
		refund = &copy
	}
	return subscriptions.AccountPlanEffect{
		Fence: accountFence(e.Fence), BuyerID: e.BuyerID, AccountKind: e.AccountKind, PlaceID: e.PlaceID,
		PlanID: e.PlanID, Tier: e.Tier, Period: e.Period, Status: e.Status,
		LastPaidEnd: e.LastPaidEnd, ScheduledEnd: e.ScheduledEnd, EffectiveEnd: e.EffectiveEnd,
		PaidService: e.PaidService, AppliedPercent: e.AppliedPercent, LaunchGrant: e.LaunchGrant,
		TerminalFullRefund: e.TerminalFullRefund,
		Grants: subscriptions.Grants{
			Contributors: int(e.Grants.Contributors), ProjectContributors: int(e.Grants.ProjectContributors),
			ProtectedProjects: protectedProjects, ProtectedProjectUsers: protectedProjectUsers,
			AIQuestions: int(e.Grants.AIQuestions), AIPaysFor: e.Grants.AIPaysFor,
		}, Payments: payments, CashBasisKnown: e.CashBasisKnown,
		MoneyIngestEpoch: e.MoneyIngestEpoch, ObservedAt: e.ObservedAt,
		CheckoutStartedAt: e.CheckoutStartedAt, QuoteKey: e.QuoteKey,
		PaidServiceProofID: e.PaidServiceProofID, BasisOnly: e.BasisOnly,
		SourceSubscriptionID: e.SourceSubscriptionID, SourceRevision: e.SourceRevision,
		SourcePaidService: e.SourcePaidService, SourceQuoteKey: e.SourceQuoteKey,
		SourcePaidServiceProofID: e.SourcePaidServiceProofID, LastServiceRefund: refund,
	}, nil
}

// A zero pair is the legacy omitted grant. Preserve every other pair,
// including nonpositive members, for the owning writer to classify and check.
func planProtectedGrantPair(projects, users int64) (*int64, *int64) {
	if projects == 0 && users == 0 {
		return nil, nil
	}
	return &projects, &users
}

func accountProtectedGrantPair(projects, users *int64) (int64, int64, error) {
	if (projects == nil) != (users == nil) {
		return 0, 0, facade4datatug.ErrPlanEffectUnproved
	}
	if projects == nil {
		return 0, 0, nil
	}
	return *projects, *users, nil
}

type paidAllocator struct{}

func (paidAllocator) AllocatePaidMonths(payment facade4datatug.PlanPayment, family string) (map[string]int64, error) {
	var lines []aicloud.PaidServiceLine
	if payment.Lines != nil {
		lines = make([]aicloud.PaidServiceLine, len(payment.Lines))
	}
	for i, line := range payment.Lines {
		lines[i] = aicloud.PaidServiceLine(line)
	}
	var refunds []aicloud.ConfirmedRefund
	if payment.Refunds != nil {
		refunds = make([]aicloud.ConfirmedRefund, len(payment.Refunds))
	}
	for i, refund := range payment.Refunds {
		refunds[i] = aicloud.ConfirmedRefund(refund)
	}
	return aicloud.AllocatePaidMonths(aicloud.ConfirmedPayment{
		Mode: payment.Mode, Provider: payment.Provider, InvoiceID: payment.InvoiceID,
		PaymentID: payment.PaymentID, SubscriptionID: payment.SubscriptionID, AccountID: payment.AccountID,
		Currency: payment.Currency, ReceivedCents: payment.ReceivedCents,
		CashConfirmed: payment.CashConfirmed, RefundsKnown: payment.RefundsKnown,
		DisputeResolved: payment.DisputeResolved, Lines: lines, Refunds: refunds,
	}, family)
}

type accountPlanSink struct {
	writer facade4datatug.AccountPlanWriter
}

func (s accountPlanSink) ApplyAccountPlan(ctx context.Context, effect subscriptions.AccountPlanEffect) error {
	_, err := s.writer.Apply(ctx, planEffect(effect))
	return err
}

type accountReadiness struct {
	readiness facade4datatug.PurchaseReadiness
}

func (r accountReadiness) ReadyForPurchase(ctx context.Context, req subscriptions.AccountPurchaseReadinessRequest) (bool, error) {
	return r.readiness.ReadyForPurchase(ctx, facade4datatug.PurchaseReadinessRequest{
		BuyerID: req.BuyerID, Mode: string(req.Mode), SiteID: req.SiteID, Family: req.Family,
		AccountID: req.AccountID, SubscriptionID: req.SubscriptionID, QuoteKey: req.QuoteKey,
		SessionID: req.SessionID, PlanID: req.PlanID,
	})
}

// reviewedProLimits is consulted only for a new Pro plan write. Historical
// basis-only and terminal Free effects continue to reconcile when the runtime
// selling configuration is temporarily unavailable.
type reviewedProLimits struct{}

func (reviewedProLimits) ResolveProLimits(planID string, grants facade4datatug.PlanEffectGrants) (facade4datatug.ProLimitsSnapshot, error) {
	settings, err := host4datatug.ReadPlanSettings()
	if err != nil || facade4datatug.ValidatePlanConfig(settings.Config) != nil {
		return facade4datatug.ProLimitsSnapshot{}, facade4datatug.ErrPlanEffectUnproved
	}
	snapshot := facade4datatug.ProLimitsSnapshot{Version: settings.Version, ProjectGuestsKnown: settings.ProjectGuestsKnown, Limits: settings.Config.ProLimits}
	return (facade4datatug.ConfiguredProLimits{ByPlanID: map[string]facade4datatug.ProLimitsSnapshot{
		"datatug-pro-monthly": snapshot, "datatug-pro-annual": snapshot,
	}}).ResolveProLimits(planID, grants)
}

func newPlanWriter(db dal.DB, owner subscriptions.AccountOwnerReader) facade4datatug.AccountPlanWriter {
	return facade4datatug.AccountPlanWriter{
		DB: db, Owner: accountOwnerPort{owner}, Personal: host4datatug.PersonalOwner(),
		Allocator: paidAllocator{}, Limits: reviewedProLimits{}, Clock: hostClock{},
	}
}

type hostClock struct{}

func (hostClock) Now() time.Time { return time.Now().UTC() }
