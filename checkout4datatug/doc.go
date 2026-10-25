// Copyright 2026 Sneat.co

// Package checkout4datatug is the DataTug side of the shared Sneat checkout:
// the Paymentus ports that turn paid subscriptions into DataTug plans, the
// account-reconciliation sweep, the readiness check, the Business space-service
// checkout, usage-invoice composition and the isolated TEST checkout profile.
// Hosts wire it; they keep only environment reading, the Paymentus mount and
// the database. A host that takes payments calls ConfigureAccountCheckout and
// ConfigureSignedEvents on its subscriptions.Config and mounts
// BusinessLiveCheckoutHandler or BusinessTestCheckoutHandler; a host that only
// reads entitlements calls NewBusinessCurrentSubscriptionReader.
//
// # Environment of the read-only Business reader
//
// BusinessReaderConfigFromEnv reads exactly these variables and needs no
// Stripe publishable key and no webhook secret:
//
//	LIVE: DATATUG_BUSINESS_LIVE_CHECKOUT_ENABLED=1, STRIPE_SECRET_KEY_LIVE,
//	      DATATUG_BUSINESS_STRIPE_LIVE_ACCOUNT_ID, DATATUG_BUSINESS_STRIPE_LIVE_COUPON_ID
//	TEST: DATATUG_STRIPE_TEST_PREVIEW=1, DATATUG_BUSINESS_TEST_CHECKOUT_ENABLED=1,
//	      STRIPE_SECRET_KEY_TEST, DATATUG_BUSINESS_STRIPE_TEST_ACCOUNT_ID,
//	      DATATUG_BUSINESS_STRIPE_TEST_COUPON_ID
//
// The checkout host's own environment (publishable keys, webhook secrets,
// DATATUG_PRO_CHECKOUT_ENABLED, DATATUG_PRO_CHECKOUT_PLANS,
// DATATUG_PERSONAL_PLAN_SETTINGS_JSON, DATATUG_BUSINESS_USAGE_ENABLED,
// DATATUG_BUSINESS_STRIPE_LIVE_PRODUCT_ID and the TEST profile variables) is
// unchanged by the move into this package.
package checkout4datatug
