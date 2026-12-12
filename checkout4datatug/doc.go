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
// Pro activation requires a Paymentus backend newer than v0.111.0 whose
// GetInvoice proves a single matching, non-prorated subscription line from
// the complete line set. Comparing dates cannot identify an unrelated first
// line with identical dates. For legacy equal-end conflicts, reconcile both
// invoice periods and reversals through Paymentus before redelivery. A
// subscription update alone cannot establish which invoice paid the term.
package checkout4datatug
