package models4datatug

import (
	"time"

	"github.com/dal-go/record"
)

const (
	ProStartsCollection       = "proStarts"
	ProSubscriptionCollection = "proSubscription"
)

// NewProStartKey names one DataTug Pro G7 subscription start in spaceID.
// Path: spaces/{spaceID}/ext/datatug/proStarts/{ref}
func NewProStartKey(spaceID, ref string) *record.Key {
	return record.NewKeyWithParentAndID(planCollectionKey(spaceID), ProStartsCollection, ref)
}

// NewProSubscriptionKey names the space's current DataTug Pro G7 subscription
// state for the given mode ("live" or "test").
// Path: spaces/{spaceID}/ext/datatug/proSubscription/{live|test}
func NewProSubscriptionKey(spaceID string, live bool) *record.Key {
	mode := "test"
	if live {
		mode = "live"
	}
	return record.NewKeyWithParentAndID(planCollectionKey(spaceID), ProSubscriptionCollection, mode)
}

// ProStart stores the committed commercial terms of a DataTug Pro setup-mode
// checkout start so G7 Ready, Terms, Facts and Refused hooks read consistent
// product state without trusting Stripe event payloads.
type ProStart struct {
	V             int       `firestore:"v" json:"v"`
	SpaceID       string    `firestore:"spaceId" json:"spaceId"`
	Ref           string    `firestore:"ref" json:"ref"`
	BuyerID       string    `firestore:"buyerId" json:"buyerId"`
	Live          bool      `firestore:"live" json:"live"`
	PlanID        string    `firestore:"planId" json:"planId"`
	Period        string    `firestore:"period" json:"period"`
	Currency      string    `firestore:"currency" json:"currency"`
	PriceID       string    `firestore:"priceId,omitempty" json:"priceId,omitempty"`
	ProductID     string    `firestore:"productId,omitempty" json:"productId,omitempty"`
	UnitAmount    int64     `firestore:"unitAmount,omitempty" json:"unitAmount,omitempty"`
	IntervalCount int       `firestore:"intervalCount,omitempty" json:"intervalCount,omitempty"`
	Coupon        string    `firestore:"coupon,omitempty" json:"coupon,omitempty"`
	Founding      bool      `firestore:"founding,omitempty" json:"founding,omitempty"`
	SessionID     string    `firestore:"sessionId,omitempty" json:"sessionId,omitempty"`
	CustomerID    string    `firestore:"customerId,omitempty" json:"customerId,omitempty"`
	RefusalCode   string    `firestore:"refusalCode,omitempty" json:"refusalCode,omitempty"`
	CreatedAt     time.Time `firestore:"createdAt" json:"createdAt"`
}

// ProSubscription holds the latest Stripe-fetched subscription state and G2
// reversal state for a personal space's DataTug Pro subscription in one mode.
// StripeObservedAt enforces the G7 snapshot ordering guard, and ReversedPayments
// tracks payments whose full refund or lost dispute currently ends the plan so
// that a failed refund or won appeal can restore the exact prior Pro plan.
type ProSubscription struct {
	V                       int               `firestore:"v" json:"v"`
	SpaceID                 string            `firestore:"spaceId" json:"spaceId"`
	Live                    bool              `firestore:"live" json:"live"`
	Ref                     string            `firestore:"ref" json:"ref"`
	StartCreatedAt          time.Time         `firestore:"startCreatedAt,omitempty" json:"startCreatedAt,omitempty"`
	BuyerID                 string            `firestore:"buyerId" json:"buyerId"`
	PlanID                  string            `firestore:"planId" json:"planId"`
	Period                  string            `firestore:"period" json:"period"`
	Founding                bool              `firestore:"founding,omitempty" json:"founding,omitempty"`
	SubscriptionID          string            `firestore:"subscriptionId,omitempty" json:"subscriptionId,omitempty"`
	Generation              int64             `firestore:"generation,omitempty" json:"generation,omitempty"`
	Revision                int64             `firestore:"revision,omitempty" json:"revision,omitempty"`
	StripeStatus            string            `firestore:"stripeStatus,omitempty" json:"stripeStatus,omitempty"`
	PaidUntil               *time.Time        `firestore:"paidUntil,omitempty" json:"paidUntil,omitempty"`
	EndsAt                  *time.Time        `firestore:"endsAt,omitempty" json:"endsAt,omitempty"`
	LastInvoiceID           string            `firestore:"lastInvoiceId,omitempty" json:"lastInvoiceId,omitempty"`
	LatestInvoiceID         string            `firestore:"latestInvoiceId,omitempty" json:"latestInvoiceId,omitempty"`
	LastPaymentFailed       bool              `firestore:"lastPaymentFailed,omitempty" json:"lastPaymentFailed,omitempty"`
	ActionRequiredInvoiceID string            `firestore:"actionRequiredInvoiceId,omitempty" json:"actionRequiredInvoiceId,omitempty"`
	StripeObservedAt        time.Time         `firestore:"stripeObservedAt,omitempty" json:"stripeObservedAt,omitempty"`
	ReversedPayments        map[string]string `firestore:"reversedPayments,omitempty" json:"reversedPayments,omitempty"`
	Limits                  *PlanLimits       `firestore:"limits,omitempty" json:"limits,omitempty"`
	LimitsVersion           string            `firestore:"limitsVersion,omitempty" json:"limitsVersion,omitempty"`
	UpdatedAt               time.Time         `firestore:"updatedAt,omitempty" json:"updatedAt,omitempty"`
}

// ObservedAt returns the newest Stripe snapshot observation time (zero if none).
func (s ProSubscription) ObservedAt() time.Time { return s.StripeObservedAt }
