// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"os"

	"github.com/sneat-co/paymentus/backend/subscriptions"
)

// The isolated DataTug TEST checkout profile is a process-level deployment
// choice. These environment names, origins and plan lists are shared by the
// checkout composition in this package and by the host that validates and
// mounts the TEST profile.
const (
	// TestPreviewEnv opts a process into the isolated TEST checkout profile.
	TestPreviewEnv = "DATATUG_STRIPE_TEST_PREVIEW"
	// TestBuyerEnv names the one Firebase UID allowed to buy in the profile.
	TestBuyerEnv = "DATATUG_TEST_CHECKOUT_BUYER_UID"
	// TestOrigin is the local DataTug site origin of the TEST profile.
	TestOrigin = "http://datatug.localhost:4328"
	// TestPublicOrigin is the public DataTug site origin.
	TestPublicOrigin = "https://datatug.io"
	// TestAppOrigin is the DataTug app origin.
	TestAppOrigin = "https://datatug.app"
)

// TestPreviewEnabled is a process-level deployment choice, never a request
// parameter. The shared production service leaves it unset.
func TestPreviewEnabled() bool { return os.Getenv(TestPreviewEnv) == "1" }

// TestPreviewBuyerUID returns the startup-validated Firebase UID for the
// isolated test service. It is never derived from a request or email alias.
func TestPreviewBuyerUID() string { return os.Getenv(TestBuyerEnv) }

// TestPreviewProPlanIDs lists the personal Pro plans sold by the TEST profile.
func TestPreviewProPlanIDs() []string {
	return []string{ProMonthlyPlanID, ProAnnualPlanID}
}

// TestBuyerAuthenticator adds one deployment-owned UID restriction after the
// normal Firebase token verification. An email alias never selects the buyer.
type TestBuyerAuthenticator struct {
	Delegate subscriptions.CheckoutAuthenticator
	UID      string
}

// AuthenticateCheckout implements subscriptions.CheckoutAuthenticator.
func (a TestBuyerAuthenticator) AuthenticateCheckout(ctx context.Context, token string) (subscriptions.BuyerIdentity, error) {
	if a.Delegate == nil || a.UID == "" {
		return subscriptions.BuyerIdentity{}, errors.New("test checkout buyer unavailable")
	}
	buyer, err := a.Delegate.AuthenticateCheckout(ctx, token)
	if err != nil || buyer.UserID != a.UID {
		return subscriptions.BuyerIdentity{}, errors.New("test checkout buyer unavailable")
	}
	return buyer, nil
}
