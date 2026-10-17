// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"github.com/dal-go/dalgo/dal"
	"github.com/sneat-co/paymentus/backend/subscriptions"
)

// ConfigureAccountCheckout adds the DataTug account-checkout ports to the
// shared Paymentus checkout configuration: the personal Pro plan writer and
// reconciliation, and, when armed, the Business account checkout. The legacy
// entitlement store, provisioner, mode keys and other storefronts remain the
// caller's values.
func ConfigureAccountCheckout(db dal.DB, cfg *subscriptions.Config) error {
	configureDataTugCheckout(db, cfg)
	return configureBusinessAccountCheckout(db, cfg)
}

// ConfigureSignedEvents binds the Business TEST (only on the isolated TEST
// process) and LIVE receipt and signed-event rails to the checkout
// configuration. The caller must have configured the money ports first,
// because the rails reuse them.
func ConfigureSignedEvents(db dal.DB, cfg *subscriptions.Config) error {
	if BusinessTestCheckoutEnabled() {
		if err := configureBusinessTestSignedEvents(db, cfg); err != nil {
			return err
		}
	}
	return configureBusinessLiveSignedEvents(db, cfg)
}
