// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"errors"

	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
)

// Verified against both TEST Business lookup prices on 2026-10-10. This is
// server configuration; a LIVE product must be approved independently.
const businessUsageTestProductID = "prod_VPQtvrnEqJ6cX6"
const businessUsageApprovedTaxCode = "txcd_10103001"

var newStripeUsageInvoiceProviderFunc = contract4paymentus.NewStripeUsageInvoiceProvider

// Return the same canonical policy entries supplied to the provider, for the
// owning DataTug runtime's historical policy registry. No provider calls occur
// during construction, and no request selects these financial terms.
func newBusinessUsageInvoiceProvider(client *stripeplumbing.ServiceCheckoutClient, mode contract4paymentus.Mode, providerProductID string) (contract4paymentus.UsageInvoiceProvider, []contract4paymentus.UsageInvoiceStripeTaxPolicy, error) {
	if client == nil || (mode != contract4paymentus.ModeTest && mode != contract4paymentus.ModeLive) ||
		client.Mode() != stripeplumbing.ServiceMode(mode) ||
		(mode == contract4paymentus.ModeLive && providerProductID == businessUsageTestProductID) {
		return nil, nil, errors.New("business usage provider mode or product binding is invalid")
	}
	policy := contract4paymentus.UsageInvoiceStripeTaxPolicy{
		ProductID: "datatug-business-usage", Mode: mode, Currency: "EUR",
		TaxCode: businessUsageApprovedTaxCode, TaxBehavior: "inclusive",
		Binding: contract4paymentus.UsageInvoiceTaxBinding{
			ID: "datatug-business-usage-tax-" + string(mode), Revision: "2026-10-10", ProviderProductID: providerProductID,
		},
	}
	binding, err := policy.CanonicalBinding()
	if err != nil {
		return nil, nil, err
	}
	policy.Binding = binding
	policies := []contract4paymentus.UsageInvoiceStripeTaxPolicy{policy}
	provider, err := newStripeUsageInvoiceProviderFunc(client, policies)
	if err != nil {
		return nil, nil, err
	}
	return provider, policies, nil
}
