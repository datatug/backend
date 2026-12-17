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
	"github.com/dal-go/record"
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
	// This is the shape G7 accepts for space IDs, start references, request
	// IDs and provider IDs.
	proG7RefPattern             = regexp.MustCompile(`^[A-Za-z0-9_.:]{1,128}$`)
	errProManagementUnavailable = errors.New("DataTug Pro management unavailable")
)

// proManagedSubscription follows the shared subscription-settings wire
// contract. Zero time is the client's established unknown-date sentinel.
type proManagedSubscription struct {
	AccountID        string    `json:"accountId"`
	PlanID           string    `json:"planId"`
	Kind             string    `json:"kind"`
	SpaceID          string    `json:"spaceID"`
	Status           string    `json:"status"`
	PaidThroughUTC   time.Time `json:"paidThroughUTC"`
	ScheduledEndUTC  time.Time `json:"scheduledEndUTC"`
	FirstPaidUTC     time.Time `json:"firstPaidUTC"`
	RegularMinor     int64     `json:"regularMinor"`
	RenewalMinor     int64     `json:"renewalMinor"`
	DiscountPercent  int       `json:"discountPercent"`
	PriceConfirmed   bool      `json:"priceConfirmed"`
	LaunchDiscount   bool      `json:"launchDiscount"`
	BindingRevision  int64     `json:"bindingRevision"`
	CanCancel        bool      `json:"canCancel"`
	CanTransfer      bool      `json:"canTransfer"`
	CancellationCode string    `json:"cancellationCode,omitempty"`
}

type proManagementBinding struct {
	sub        models4datatug.ProSubscription
	summary    proManagedSubscription
	cancelTask exactlyonce.TaskState
}

// current reads one mode-specific subscription and its exact start, plus the
// plan and application when available to corroborate a paid-through date.
// A selected, cancellable subscription also reads its G7 task. The client
// account ID only selects the authorized binding. The mode selects the stored
// record and its Stripe client. The checkout switch is never read here, so a
// buyer can manage a subscription after its mode stops selling.
func (m ProManagement) current(ctx context.Context, buyerID string, mode subscriptions.Mode, accountID string) (binding proManagementBinding, err error) {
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
		now := m.Product.now()
		var paidThrough time.Time
		// While the LIVE configuration is held, all three stored records
		// can agree on a legacy unpaid period end that nothing verified.
		if !m.Product.held(live) {
			paidThrough, err = managementPaidThrough(ctx, tx, sub, mode, now)
			if err != nil {
				return err
			}
		}
		binding = proManagementBinding{sub: sub, summary: managedProSubscription(sub, mode, paidThrough, now)}
		if binding.summary.CanCancel && binding.summary.AccountID == accountID {
			actionID, command := binding.cancelCommand()
			binding.cancelTask, err = m.Product.subs.ReadCancelTask(ctx, tx, actionID, command, true)
			return err
		}
		return nil
	})
	return binding, err
}

func managementPaidThrough(ctx context.Context, tx dal.ReadTransaction, sub models4datatug.ProSubscription, mode subscriptions.Mode, now time.Time) (time.Time, error) {
	if sub.Revision <= 0 || currentInvoiceReversed(sub) || !boundProPeriod(sub) || sub.PaidUntil.IsZero() {
		return time.Time{}, nil
	}
	plan, exists, err := readProPlanRecord(ctx, tx, sub.SpaceID, sub.Live)
	if err != nil || !exists {
		return time.Time{}, err
	}
	if !matchesProStoredPlanPeriod(sub, plan) || !needsProLimits(plan.Status) ||
		(plan.EndsAt != nil && !plan.EndsAt.After(now)) {
		return time.Time{}, nil
	}

	var app models4datatug.PlanApplication
	rec := record.NewRecordWithData(models4datatug.NewPlanApplicationKey(string(mode), ProProductID, sub.SpaceID), &app)
	if err := tx.Get(ctx, rec); err != nil {
		if record.IsNotFound(err) {
			return time.Time{}, nil
		}
		return time.Time{}, err
	}
	if !matchesProStoredApplication(sub, app, string(mode)) {
		return time.Time{}, nil
	}
	return plan.PaidUntil.UTC(), nil
}

func managedProSubscription(sub models4datatug.ProSubscription, mode subscriptions.Mode, paidThrough, now time.Time) proManagedSubscription {
	// Bind action/selection identity to a particular payer, rail, start and
	// subscription generation. Renewals keep this identity. A replacement
	// gets a new identity even when it occupies the same space and plan.
	id := sha256.Sum256(fmt.Appendf(nil, "%s/%s/%s/%s/%d/%s", mode, sub.SpaceID, sub.Ref, sub.SubscriptionID, sub.Generation, sub.BuyerID))
	summary := proManagedSubscription{
		AccountID: fmt.Sprintf("dtpro_%x", id), PlanID: sub.PlanID, Kind: subscriptions.AccountKindPersonal,
		SpaceID: sub.SpaceID, Status: "check_status", BindingRevision: sub.Generation, PaidThroughUTC: paidThrough,
		// The accepted start does not verify today's provider renewal price.
		// The UI displays an unconfirmed price while these fields are zero.
	}
	switch {
	case sub.StripeStatus == "canceled" || sub.StripeStatus == "incomplete_expired":
		summary.Status = "ended"
	case sub.EndsAt != nil && !sub.EndsAt.IsZero():
		summary.Status = "cancellation_scheduled"
		// The current settings client labels this date as the access end.
		// A billing schedule alone does not establish remaining paid access.
		if paidThrough.After(now) && !sub.EndsAt.After(paidThrough) {
			summary.ScheduledEndUTC = sub.EndsAt.UTC()
		}
	default:
		summary.CanCancel = canStopProRenewal(sub.StripeStatus)
		if paidThrough.After(now) && sub.StripeStatus == "active" && !sub.LastPaymentFailed && sub.ActionRequiredInvoiceID == "" {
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

const proCancellationResolving = "cancellation_resolving"

func (m ProManagement) cancel(ctx context.Context, binding *proManagementBinding) (string, error) {
	if m.Runner == nil || m.Runner.DatabaseID() != m.Product.db.ID() {
		return "", errProManagementUnavailable
	}
	if binding.cancelTask.Done() {
		return proCancellationTaskCode(binding.cancelTask.Outcome()), nil
	}
	actionID, command := binding.cancelCommand()
	_, err := m.Product.Cancel(ctx, m.Runner, actionID, command, true)
	return proCancellationResolving, err
}

func (b *proManagementBinding) cancelCommand() (string, stripesubs.Command) {
	// G7 uses this action ID to coalesce a retry into the same period-end
	// request. Its task verifies product/scope/mode/space/ref against the
	// exact subscription before a provider call.
	sub := b.sub
	return "cancel_" + b.summary.AccountID, stripesubs.Command{
		Space: sub.SpaceID, Ref: sub.Ref, Live: sub.Live, Subscription: sub.SubscriptionID,
	}
}

func proCancellationTaskCode(outcome string) string {
	switch outcome {
	case stripesubs.OutcomeUpdated, stripesubs.OutcomeBound, exactlyonce.OutcomeDoneByOperator:
		// A completed provider call or operator closure leaves the schedule
		// to be verified against the stored subscription. Reconcile before
		// issuing another cancellation for the same subscription.
		return "cancellation_reconciliation_required"
	case stripesubs.OutcomeOutdated:
		return "cancellation_outdated"
	default:
		// Refusals and other terminal closures do not prove cancellation.
		return "cancellation_failed"
	}
}
