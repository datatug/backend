// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"errors"
	"os"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/host4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/paymentus/backend/stripeplumbing"
	"github.com/sneat-co/paymentus/backend/subscriptions"
)

const (
	// BusinessUsageEnabledEnv arms the Business usage runtime: empty or "0"
	// leaves it closed, "1" arms it.
	BusinessUsageEnabledEnv = "DATATUG_BUSINESS_USAGE_ENABLED"
	// BusinessUsageLiveProductEnv holds the LIVE Stripe product ID of Business usage.
	BusinessUsageLiveProductEnv = "DATATUG_BUSINESS_STRIPE_LIVE_PRODUCT_ID"
)

var (
	newBusinessUsageRuntimeFunc         = facade4datatug.NewBusinessUsageRuntime
	newDalgoUsageInvoiceMoneyRouterFunc = subscriptions.NewDalgoUsageInvoiceMoneyRouter
)

// BusinessUsageRuntime composes the owning modules only after explicit server
// activation. Checkout alone never arms activity intake or invoice collection.
func BusinessUsageRuntime(db dal.DB) (*facade4datatug.BusinessUsageRuntime, error) {
	switch os.Getenv(BusinessUsageEnabledEnv) {
	case "", "0":
		return nil, nil
	case "1":
	default:
		return nil, errors.New("business usage activation must be empty, '0', or '1'")
	}
	cfg := subscriptions.ConfigFromEnv()
	var client *stripeplumbing.ServiceCheckoutClient
	var current *subscriptions.CurrentSpaceServiceAuthority
	var err error
	productID := os.Getenv(BusinessUsageLiveProductEnv)

	if BusinessTestCheckoutEnabled() {
		client, current, _, err = newBusinessTestCurrentAuthorityFunc(db, cfg.Test)
		productID = businessUsageTestProductID
	} else {
		enabled, configErr := BusinessLiveCheckoutEnabled()
		if configErr != nil || !enabled {
			return nil, errors.New("business usage requires one explicitly armed checkout mode")
		}
		client, current, _, err = newBusinessLiveCurrentAuthority(db, cfg.Live)
	}
	if err != nil {
		return nil, err
	}
	mode := contract4paymentus.Mode(current.Mode())
	provider, policies, err := newBusinessUsageInvoiceProvider(client, mode, productID)
	if err != nil {
		return nil, err
	}
	// The provider and native historical resolver receive the identical
	// immutable policy set. Retain old entries here when adding a revision.
	registrations := make([]facade4datatug.BusinessUsageTaxPolicyRegistration, len(policies))
	for i, policy := range policies {
		registrations[i] = facade4datatug.BusinessUsageTaxPolicyRegistration{Policy: policy, Current: i == len(policies)-1}
	}
	return newBusinessUsageRuntimeFunc(facade4datatug.BusinessUsageRuntimeOptions{
		DB: db, Query: db, Mode: mode, CurrentService: current, InitialStarts: current,
		Contacts: host4datatug.ProjectContacts(), Actors: host4datatug.BusinessUsageActors(),
		AccessPolicy: facade4datatug.BusinessProjectAccessPolicy{GrantVersion: "business-project-v1", Mode: mode},
		TaxPolicies:  registrations, InvoiceProvider: provider,
		Pricing: contract4paymentus.DataTugBusinessUsagePricing, Now: time.Now,
		RootLifecycle: host4datatug.RootSpaceLifecycle(),
	})
}

// businessUsageInvoiceMoneyRouter binds signed Stripe events to the same
// fixed-mode native invoice service used by the DataTug usage runtime. The
// disabled usage arm deliberately leaves the existing signed-event behavior
// unchanged; an invalid enabled configuration fails startup.
func businessUsageInvoiceMoneyRouter(db dal.DB, mode subscriptions.Mode) (subscriptions.UsageInvoiceMoneyRouter, error) {
	runtime, err := BusinessUsageRuntime(db)
	if err != nil {
		return nil, err
	}
	if runtime == nil {
		return nil, nil
	}
	if runtime.Invoices == nil || runtime.Access == nil || subscriptions.Mode(runtime.Access.Mode()) != mode {
		return nil, errors.New("business usage invoice router mode is unavailable")
	}
	router, err := newDalgoUsageInvoiceMoneyRouterFunc(runtime.Invoices, mode)
	if err != nil {
		return nil, err
	}
	return router, nil
}
