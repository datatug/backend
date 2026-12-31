// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/strongo/strongoapp/appuser"
)

// A person with several linked sign-ins is known by the one they are signed in
// with now. Nothing is guessed: what the verified token does not settle is refused.
func TestVerifiedPersonalBootstrapLinkedSignIns(t *testing.T) {
	const actor = "actor1"
	google := &sneatauth.AuthProviderUserInfo{ProviderID: "google.com", UID: "g1", Email: "a@example.com"}
	github := &sneatauth.AuthProviderUserInfo{ProviderID: "github.com", UID: "gh1", Email: "b@example.com"}
	password := &sneatauth.AuthProviderUserInfo{ProviderID: "password", UID: "a@example.com", Email: "a@example.com"}
	unknown := &sneatauth.AuthProviderUserInfo{ProviderID: "oidc.other", UID: "o1"}
	noID := &sneatauth.AuthProviderUserInfo{ProviderID: "github.com"}
	signedIn := func(provider string) *sneatauth.Token {
		return &sneatauth.Token{UID: actor, SignInProvider: provider}
	}

	for _, tc := range []struct {
		name   string
		linked []*sneatauth.AuthProviderUserInfo
		token  *sneatauth.Token
		want   appuser.AccountKey // empty: refused with ErrSignInUnclear
	}{
		{name: "google of two", linked: []*sneatauth.AuthProviderUserInfo{google, github}, token: signedIn("google.com"), want: appuser.AccountKey{Provider: "google.com", ID: "g1"}},
		{name: "github of two", linked: []*sneatauth.AuthProviderUserInfo{google, github}, token: signedIn("github.com"), want: appuser.AccountKey{Provider: "github.com", ID: "gh1"}},
		{name: "password of three", linked: []*sneatauth.AuthProviderUserInfo{google, password, github}, token: signedIn("password"), want: appuser.AccountKey{Provider: "password", ID: "a@example.com"}},
		{name: "one, as before without a token", linked: []*sneatauth.AuthProviderUserInfo{google}, want: appuser.AccountKey{Provider: "google.com", ID: "g1"}},
		{name: "one, as before with another sign-in", linked: []*sneatauth.AuthProviderUserInfo{google}, token: signedIn("password"), want: appuser.AccountKey{Provider: "google.com", ID: "g1"}},

		{name: "two, no token", linked: []*sneatauth.AuthProviderUserInfo{google, github}},
		{name: "two, token names no sign-in", linked: []*sneatauth.AuthProviderUserInfo{google, github}, token: signedIn("")},
		{name: "two, signed in with one that is not linked", linked: []*sneatauth.AuthProviderUserInfo{google, github}, token: signedIn("password")},
		{name: "two, signed in with a custom token", linked: []*sneatauth.AuthProviderUserInfo{google, github}, token: signedIn("custom")},
		{name: "two, signed in with an unknown provider", linked: []*sneatauth.AuthProviderUserInfo{google, github, unknown}, token: signedIn("oidc.other")},
		{name: "two, the signed-in one has no ID", linked: []*sneatauth.AuthProviderUserInfo{google, password, noID}, token: signedIn("github.com")},
		{name: "two, another person's token", linked: []*sneatauth.AuthProviderUserInfo{google, github}, token: &sneatauth.Token{UID: "actor2", SignInProvider: "google.com"}},
		{name: "two accounts of the signed-in provider", linked: []*sneatauth.AuthProviderUserInfo{google, {ProviderID: "google.com", UID: "g2"}}, token: signedIn("google.com")},
		{name: "none that is known", linked: []*sneatauth.AuthProviderUserInfo{unknown}, token: signedIn("oidc.other")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			was := sneatauth.GetUserInfo
			t.Cleanup(func() { sneatauth.GetUserInfo = was })
			sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
				return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: actor, Email: "a@example.com"}, ProviderUserInfo: tc.linked}, nil
			}
			req := httptest.NewRequest(http.MethodPost, "https://api.example.com", nil)
			req = req.WithContext(sneatauth.NewContextWithAuthToken(req.Context(), tc.token))
			var ctx context.Context
			WithRemoteClient(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() })).ServeHTTP(httptest.NewRecorder(), req)

			got, err := VerifiedPersonalBootstrap(ctx, actor)
			if tc.want.IsEmpty() {
				if !errors.Is(err, ErrSignInUnclear) || !got.AuthAccount.IsEmpty() {
					t.Fatalf("got %+v, %v; want ErrSignInUnclear", got.AuthAccount, err)
				}
				return
			}
			if err != nil || got.AuthAccount != tc.want {
				t.Fatalf("got %+v, %v; want %+v", got.AuthAccount, err, tc.want)
			}
		})
	}
}

// A failure that can pass is not a sign-in the buyer must change.
func TestVerifiedPersonalBootstrapOtherRefusalsAreNotUnclear(t *testing.T) {
	was := sneatauth.GetUserInfo
	t.Cleanup(func() { sneatauth.GetUserInfo = was })
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return nil, errors.New("firebase is away")
	}
	var ctx context.Context
	WithRemoteClient(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() })).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "https://api.example.com", nil))
	if _, err := VerifiedPersonalBootstrap(ctx, "actor1"); err == nil || errors.Is(err, ErrSignInUnclear) {
		t.Fatalf("got %v", err)
	}
}
