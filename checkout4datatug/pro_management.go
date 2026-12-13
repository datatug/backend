// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/exactlyonce"
	"github.com/sneat-co/paymentus/backend/stripesubs"
	"github.com/sneat-co/paymentus/backend/subscriptions"
)

// ProManagement reads the payer's current personal subscription and submits
// cancellation through the host's registered Paymentus runner.
type ProManagement struct {
	Product *ProProduct
	Runner  *exactlyonce.Runner

	// PersonalSpace must resolve and verify the authenticated buyer's
	// existing personal space inside tx. No personal space is "", nil.
	PersonalSpace func(ctx context.Context, tx dal.ReadTransaction, buyerID string) (string, error)
}

var (
	proSpaceIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	// These are the reference and provider ID shapes accepted by G7 commands.
	proG7RefPattern             = regexp.MustCompile(`^[A-Za-z0-9_.:]{1,128}$`)
	errProManagementUnavailable = errors.New("DataTug Pro management unavailable")
)

// proManagedSubscription follows the shared subscription-settings wire
// contract. Zero time is the client's established unknown-date sentinel.
type proManagedSubscription struct {
	AccountID       string    `json:"accountId"`
	PlanID          string    `json:"planId"`
	Kind            string    `json:"kind"`
	SpaceID         string    `json:"spaceID"`
	Status          string    `json:"status"`
	PaidThroughUTC  time.Time `json:"paidThroughUTC"`
	ScheduledEndUTC time.Time `json:"scheduledEndUTC"`
	FirstPaidUTC    time.Time `json:"firstPaidUTC"`
	RegularMinor    int64     `json:"regularMinor"`
	RenewalMinor    int64     `json:"renewalMinor"`
	DiscountPercent int       `json:"discountPercent"`
	PriceConfirmed  bool      `json:"priceConfirmed"`
	LaunchDiscount  bool      `json:"launchDiscount"`
	BindingRevision int64     `json:"bindingRevision"`
	CanCancel       bool      `json:"canCancel"`
	CanTransfer     bool      `json:"canTransfer"`
}

type proManagementBinding struct {
	sub     models4datatug.ProSubscription
	summary proManagedSubscription
}

// current reads at most one mode-specific subscription and its exact start.
// The client ID selects the result, never a storage key.
func (m ProManagement) current(ctx context.Context, buyerID string, mode subscriptions.Mode) (binding proManagementBinding, err error) {
	if m.Product == nil || m.PersonalSpace == nil {
		return binding, errProManagementUnavailable
	}
	live := mode == subscriptions.ModeLive
	err = m.Product.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		binding = proManagementBinding{}
		spaceID, err := m.PersonalSpace(ctx, tx, buyerID)
		if err != nil || spaceID == "" {
			return err
		}
		if !proSpaceIDPattern.MatchString(spaceID) {
			return errProManagementUnavailable
		}
		sub, exists, err := readProSubscription(ctx, tx, spaceID, live)
		if err != nil || !exists {
			return err
		}
		period, isPro := proPlanPeriod(sub.PlanID)
		if sub.V != 1 || sub.SpaceID != spaceID || sub.Live != live || sub.BuyerID != buyerID ||
			!isPro || sub.Period != period || sub.Generation <= 0 || sub.StripeObservedAt.IsZero() ||
			!proG7RefPattern.MatchString(sub.Ref) || !proG7RefPattern.MatchString(sub.SubscriptionID) ||
			!strings.HasPrefix(sub.SubscriptionID, "sub_") || len(sub.SubscriptionID) == len("sub_") {
			return nil
		}
		start, err := readProStart(ctx, tx, spaceID, sub.Ref, live)
		if errors.Is(err, ErrProStartNotFound) || errors.Is(err, ErrProStartInvalid) {
			return nil
		}
		if err != nil {
			return err
		}
		if start.BuyerID != buyerID || start.PlanID != sub.PlanID || start.Period != period ||
			start.SessionID == "" || start.CustomerID == "" || start.RefusalCode != "" {
			return nil
		}
		binding = proManagementBinding{sub: sub, summary: managedProSubscription(sub, mode, m.Product.now())}
		return nil
	})
	return binding, err
}

func managedProSubscription(sub models4datatug.ProSubscription, mode subscriptions.Mode, now time.Time) proManagedSubscription {
	// Bind action/selection identity to a particular payer, rail, start and
	// subscription generation. Renewals keep this identity. A replacement
	// gets a new identity even when it occupies the same space and plan.
	id := sha256.Sum256(fmt.Appendf(nil, "%s/%s/%s/%s/%d/%s", mode, sub.SpaceID, sub.Ref, sub.SubscriptionID, sub.Generation, sub.BuyerID))
	summary := proManagedSubscription{
		AccountID: fmt.Sprintf("dtpro_%x", id), PlanID: sub.PlanID, Kind: subscriptions.AccountKindPersonal,
		SpaceID: sub.SpaceID, Status: "check_status", BindingRevision: sub.Generation,
		// The accepted start does not verify today's provider renewal price.
		// The UI displays an unconfirmed price while these fields are zero.
	}
	reversed := currentInvoiceReversed(sub)
	if !reversed && boundProPeriod(sub) {
		summary.PaidThroughUTC = sub.PaidUntil.UTC()
	}
	switch {
	case sub.StripeStatus == "canceled" || sub.StripeStatus == "incomplete_expired":
		summary.Status = "ended"
	case sub.EndsAt != nil && !sub.EndsAt.IsZero():
		summary.Status = "cancellation_scheduled"
		summary.ScheduledEndUTC = sub.EndsAt.UTC()
	case summary.PaidThroughUTC.After(now):
		// The shared UI's confirmation states the date access is paid
		// through. Keep the date-dependent affordance tied to proved access.
		summary.CanCancel = canStopProRenewal(sub.StripeStatus)
		if sub.StripeStatus == "active" && !sub.LastPaymentFailed && sub.ActionRequiredInvoiceID == "" {
			summary.Status = "active"
		}
	}
	return summary
}

func canStopProRenewal(status string) bool {
	switch status {
	case "active", "trialing", "past_due", "unpaid", "incomplete", "paused":
		return true
	default:
		return false
	}
}

func (m ProManagement) cancel(ctx context.Context, binding proManagementBinding) error {
	if m.Runner == nil || m.Runner.DatabaseID() != m.Product.db.ID() {
		return errProManagementUnavailable
	}
	sub := binding.sub
	// G7 uses this action ID to coalesce a retry into the same period-end
	// request. Its task verifies product/scope/mode/space/ref against the
	// exact subscription before a provider call; it never finds a substitute.
	_, err := m.Product.Cancel(ctx, m.Runner, "cancel_"+binding.summary.AccountID, stripesubs.Command{
		Space: sub.SpaceID, Ref: sub.Ref, Live: sub.Live, Subscription: sub.SubscriptionID,
	}, true)
	return err
}
