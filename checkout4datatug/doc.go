// Copyright 2026 Sneat.co

// Package checkout4datatug is the DataTug side of the shared Sneat Paymentus
// checkout:
//
//   - DataTug Pro subscriptions on generic Paymentus capabilities:
//     G7 (stripesubs: setup-mode SaveCard -> Ready -> subscription_create with
//     no trial -> facts with stripeObservedAt ordering guard), G2 (moneymodule:
//     ratio == 1 full refund or lost dispute ends plan, restored when ratio
//     falls; partial refund keeps access and writes no note), and the startup
//     same-DB assertion between DataTug's plan store and Paymentus's dispatcher.
//   - DataTug Pro startup readiness checks (DataTugProCheckoutReadiness).
//   - DataTug Business checkout returning "coming soon" until Phase R (R-DB).
//
// Paymentus proves the service period from one matching non-prorated
// recurring line in a complete invoice. DataTug registers G7 management
// commands while excluding its named deferred-start action.
//
// The Paymentus checkout switch (ext/paymentus, read through
// ProProductConfig.Switch) decides whether a new Pro subscription may start
// and in which mode. SaveCard reads it before it stores a start, and
// Paymentus reads it again before it opens the card page. An admitted start
// and an existing subscription keep the mode they were created in: their
// creation, card updates, cancellation, invoices, refunds and disputes never
// read the switch.
//
// The host's LIVE configuration is separate (DataTugProCheckoutReadiness): a
// plan allowlist (DATATUG_PRO_CHECKOUT_PLANS) and reviewed, versioned plan
// settings (DATATUG_PERSONAL_PLAN_SETTINGS_JSON) that match the Paymentus
// catalogue, both validated once at startup. SaveCard checks it after the
// switch, and still before it stores a start: a LIVE start of a plan off the
// allowlist is ErrProPlanNotEnabled, and any LIVE start is
// ErrProLiveNotReady while the configuration is missing or invalid. LIVE
// setup completions, queued creates and paid invoice grants are then held
// for retry. G2 and G7 can still end live service, cancellation remains
// available, and payer settings omit paid-through and access-end dates.
//
// DataTugProCheckoutReadiness reports that LIVE configuration only, and never
// "disabled". A shared host's deploy check (/cicd/validate) must consult the
// Paymentus checkout switch as well. Unless Pro sells in LIVE, it must treat
// a readiness gap as a warning, not as an error that fails the deploy. The
// warning still matters to a host with LIVE subscriptions: their paid grants
// are held until the gap is fixed.
//
// The switch is not a hold on existing LIVE subscriptions. Earlier versions of
// this module held every LIVE start, setup completion, queued create and paid
// grant, whatever the configuration (proLiveCutover). Adopting this version of github.com/datatug/backend lifts that hold, with no
// environment change, on any host whose DATATUG_PRO_CHECKOUT_PLANS and
// DATATUG_PERSONAL_PLAN_SETTINGS_JSON are already valid. Such a host completes
// LIVE setups, runs queued creates, and grants and extends paid service from
// its first deployment, whatever the switch says.
//
// So before deploying a host that adopts this version, drain old writers and
// reconcile every legacy LIVE start (proStarts), pending create and provider
// subscription. The same applies before a later change makes an invalid LIVE
// configuration valid. A missing owner does not prove that Stripe never charged.
// Reconcile already-written plan dates, service proofs and reversals as
// well. A status update cannot repair mixed legacy rows, even when both
// invoice IDs match. Preserve ambiguous adjustment reversals for
// reconciliation against verified paid invoices.
//
// CheckProPaidServiceEvidence compares a claimed Pro term with keyed
// snapshots from both systems. ReadProInvoiceSubscriptionEvidence checks
// the invoice ID and mode through Paymentus and reads its parent ownership.
// An invoice without complete captured ownership metadata requires manual
// corroboration. A match proves the invoice period only. Reconcile current
// entitlement, inventory and reversals separately.
package checkout4datatug
