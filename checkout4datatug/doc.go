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
// Live starts, queued creates and paid invoice grants remain on hold.
// Paymentus backend v0.119.0 proves the service period from one matching
// non-prorated recurring line in a complete invoice. DataTug registers G7
// management commands while excluding its named deferred-start action.
// During the LIVE hold, payer settings report cancellation state and omit
// paid-through and access-end dates. An older writer could project the same
// unpaid period on both records with a consistent older invoice receipt.
//
// Before opening admission, drain old writers and reconcile accepted starts,
// pending creates and provider subscriptions in each mode. A missing owner
// does not prove that Stripe never charged. Reconcile already-written plan
// dates, service proofs and reversals as well. A status update cannot repair
// mixed legacy rows, even when both invoice IDs match. Preserve ambiguous
// adjustment reversals for reconciliation against verified paid invoices.
// CheckProPaidServiceEvidence compares a claimed Pro term with keyed
// snapshots from both systems. ReadProInvoiceSubscriptionEvidence checks
// the invoice ID and mode through Paymentus and reads its parent ownership.
// An invoice without complete captured ownership metadata requires manual
// corroboration. A match proves the invoice period only.
// Reconcile current entitlement, inventory and
// reversals separately before admission.
//
// Do not adopt this release in a host with billing subscriptions that need
// grants or restorations. During the hold G2 and G7 can end live service,
// but neither can grant or extend it. Cancellation remains available.
package checkout4datatug
