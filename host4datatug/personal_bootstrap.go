// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"net/http"

	"github.com/sneat-co/sneat-core-modules/auth/facade4auth"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/strongo/strongoapp/appuser"
	"github.com/strongo/strongoapp/strongoauth"
)

type remoteClientKey struct{}

// WithRemoteClient carries the actual request client through authenticated
// project and checkout requests for Core's first-sign-in Space bootstrap.
func WithRemoteClient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		client := apicore.GetRemoteClientInfo(r)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), remoteClientKey{}, client)))
	})
}

// ErrSignInUnclear refuses a person whose verified sign-ins do not name one
// account. Trying again does not help; signing in again with a linked provider
// can.
var ErrSignInUnclear = errors.New("verified auth account is ambiguous")

// VerifiedPersonalBootstrap admits only one Firebase Admin verified provider
// account and the actual request-derived client information. Of several linked
// providers it is the one the actor is signed in with now, as the verified
// token in ctx (sneatauth.NewContextWithAuthToken) says. It never guesses:
// without that token, or when it does not name exactly one linked account, the
// answer is ErrSignInUnclear.
func VerifiedPersonalBootstrap(ctx context.Context, actor string) (facade4auth.VerifiedPersonalBootstrap, error) {
	client, ok := ctx.Value(remoteClientKey{}).(dbmodels.RemoteClientInfo)
	if !ok {
		return facade4auth.VerifiedPersonalBootstrap{}, errors.New("verified request client is unavailable")
	}
	user, err := sneatauth.GetUserInfo(ctx, actor)
	if err != nil || user == nil || user.AuthProviderUserInfo == nil || user.UID != actor || user.Disabled {
		return facade4auth.VerifiedPersonalBootstrap{}, errors.New("verified auth account is unavailable")
	}
	var candidates []appuser.AccountKey
	collect := func(provider *sneatauth.AuthProviderUserInfo) {
		if provider == nil || strongoauth.ValidateAuthProviderID(provider.ProviderID) != nil {
			return
		}
		id := provider.UID
		if id == "" {
			id = provider.Email
		}
		if id == "" {
			id = provider.PhoneNumber
		}
		if id != "" {
			candidates = append(candidates, appuser.AccountKey{Provider: provider.ProviderID, ID: id})
		}
	}
	collect(user.AuthProviderUserInfo)
	for _, provider := range user.ProviderUserInfo {
		if provider == nil {
			return facade4auth.VerifiedPersonalBootstrap{}, errors.New("verified auth account is incomplete")
		}
		collect(provider)
	}
	if len(candidates) > 1 {
		candidates = signedInWith(sneatauth.AuthTokenFromContext(ctx), actor, candidates)
	}
	if len(candidates) != 1 {
		return facade4auth.VerifiedPersonalBootstrap{}, ErrSignInUnclear
	}
	return facade4auth.VerifiedPersonalBootstrap{AuthAccount: candidates[0], RemoteClient: client}, nil
}

// signedInWith keeps the linked accounts of the provider that actor's own
// verified token was issued for.
func signedInWith(token *sneatauth.Token, actor string, linked []appuser.AccountKey) (current []appuser.AccountKey) {
	if token == nil || token.UID != actor {
		return nil
	}
	for _, account := range linked {
		if account.Provider == token.SignInProvider {
			current = append(current, account)
		}
	}
	return current
}
