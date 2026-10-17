// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"firebase.google.com/go/v4/auth"
	"github.com/datatug/backend/api4datatug"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/auth/oauth/const4oauth"
	"github.com/sneat-co/sneat-go-host/firebasehost"
)

// VerifiedCaller uses the host's Firebase signature and active OAuth-grant
// verification. The route-specific policy is bound before each verification;
// a caller-supplied site, body product or account never broadens it.
type VerifiedCaller struct{}

// BusinessCheckoutCaller verifies the same DataTug product, audience and
// current OAuth grant as the Pro caller, without requiring a project-write
// scope for a Space purchase.
type BusinessCheckoutCaller struct{}

var _ api4datatug.VerifiedPlanCaller = VerifiedCaller{}
var _ subscriptions.CheckoutAuthenticator = VerifiedCaller{}
var _ subscriptions.CheckoutAuthenticator = BusinessCheckoutCaller{}

func (VerifiedCaller) VerifyPlanCaller(ctx context.Context, r *http.Request) (string, error) {
	if r == nil {
		return "", errors.New("missing request")
	}
	bearer, ok := BearerValue(r.Header.Get("Authorization"))
	if !ok {
		return "", errors.New("missing bearer")
	}
	token, err := verifyDataTugBearer(ctx, bearer, "datatug:projects:read")
	if err != nil {
		return "", err
	}
	return token.UID, nil
}

func (VerifiedCaller) AuthenticateCheckout(ctx context.Context, bearer string) (subscriptions.BuyerIdentity, error) {
	token, err := verifyDataTugBearer(ctx, bearer, "datatug:projects:write")
	if err != nil {
		return subscriptions.BuyerIdentity{}, err
	}
	return subscriptions.BuyerIdentity{UserID: token.UID}, nil
}

func (BusinessCheckoutCaller) AuthenticateCheckout(ctx context.Context, bearer string) (subscriptions.BuyerIdentity, error) {
	token, err := verifyDataTugBearer(ctx, bearer, "")
	if err != nil {
		return subscriptions.BuyerIdentity{}, err
	}
	return subscriptions.BuyerIdentity{UserID: token.UID}, nil
}

func verifyDataTugBearer(ctx context.Context, bearer, scope string) (*auth.Token, error) {
	if strings.TrimSpace(bearer) == "" || strings.TrimSpace(bearer) != bearer {
		return nil, errors.New("invalid bearer")
	}
	var requiredScopes []string
	if scope != "" {
		requiredScopes = []string{scope}
	}
	ctx = firebasehost.NewContextWithOAuthAccessPolicy(ctx, firebasehost.OAuthAccessPolicy{
		Products:       []string{"datatug"},
		Audiences:      []string{const4oauth.ClientIDDataTugCLI, const4oauth.ClientIDDataTugWeb},
		RequiredScopes: requiredScopes,
	})
	return firebasehost.NewFirebaseAuthToken(ctx, func() (string, error) { return bearer, nil }, true)
}

// BearerValue extracts the token of a well-formed "Bearer <token>" header value.
func BearerValue(value string) (string, bool) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(value), " ")
	return token, ok && strings.EqualFold(scheme, "Bearer") && token != "" && strings.TrimSpace(token) == token
}
