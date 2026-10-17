// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"firebase.google.com/go/v4/auth"
	"github.com/sneat-co/sneat-core-modules/auth/oauth/const4oauth"
	"github.com/sneat-co/sneat-go-host/firebasehost"
)

func TestVerifiedCallerBindsDataTugProductAudienceAndScope(t *testing.T) {
	previous := firebasehost.NewFirebaseAuthToken
	t.Cleanup(func() { firebasehost.NewFirebaseAuthToken = previous })
	var token = &auth.Token{UID: "buyer", Claims: map[string]any{
		"auth_grant_id": "g1", "auth_client_id": const4oauth.ClientIDDataTugWeb,
		"auth_audience": const4oauth.ClientIDDataTugWeb, "auth_product": "datatug",
		"auth_scopes": []string{"datatug:projects:read", "datatug:projects:write"},
	}}
	firebasehost.NewFirebaseAuthToken = func(ctx context.Context, getToken firebasehost.TokenStrProvider, required bool) (*auth.Token, error) {
		if !required {
			t.Error("verified caller did not require a token")
		}
		value, err := getToken()
		if err != nil || value != "signed" {
			return nil, errors.New("bad token")
		}
		if err := firebasehost.ValidateOAuthAccess(ctx, token); err != nil {
			return nil, err
		}
		return token, nil
	}
	v := VerifiedCaller{}
	if _, err := v.VerifyPlanCaller(context.Background(), nil); err == nil {
		t.Fatal("nil plan request admitted")
	}
	request := httptest.NewRequest("GET", "/v0/datatug/plan", nil)
	request.Header.Set("Authorization", "Bearer signed")
	if got, err := v.VerifyPlanCaller(context.Background(), request); err != nil || got != "buyer" {
		t.Fatalf("plan caller: %q, %v", got, err)
	}
	if got, err := v.AuthenticateCheckout(context.Background(), "signed"); err != nil || got.UserID != "buyer" {
		t.Fatalf("checkout buyer: %#v, %v", got, err)
	}
	for _, change := range []struct {
		name  string
		field string
		value any
	}{
		{"wrong product", "auth_product", "sneat"},
		{"wrong audience", "auth_audience", const4oauth.ClientIDSneatWeb},
		{"wrong client", "auth_client_id", const4oauth.ClientIDSneatWeb},
		{"missing write scope", "auth_scopes", []string{"datatug:projects:read"}},
	} {
		t.Run(change.name, func(t *testing.T) {
			old := token.Claims[change.field]
			token.Claims[change.field] = change.value
			defer func() { token.Claims[change.field] = old }()
			if _, err := v.AuthenticateCheckout(context.Background(), "signed"); err == nil {
				t.Fatal("invalid OAuth checkout identity admitted")
			}
		})
	}
	request.Header.Set("Authorization", "Basic signed")
	if _, err := v.VerifyPlanCaller(context.Background(), request); err == nil {
		t.Fatal("non-bearer plan credential admitted")
	}
	if _, err := v.AuthenticateCheckout(context.Background(), " signed "); err == nil {
		t.Fatal("whitespace-altered checkout credential admitted")
	}
	firebasehost.NewFirebaseAuthToken = func(context.Context, firebasehost.TokenStrProvider, bool) (*auth.Token, error) {
		return nil, errors.New("fake expired token")
	}
	request.Header.Set("Authorization", "Bearer signed")
	if _, err := v.VerifyPlanCaller(context.Background(), request); err == nil {
		t.Fatal("expired plan token admitted")
	}
	if _, err := v.AuthenticateCheckout(context.Background(), "signed"); err == nil {
		t.Fatal("expired checkout token admitted")
	}
}

func TestBusinessCheckoutCallerUsesDataTugGrantWithoutProjectWriteScope(t *testing.T) {
	previousToken := firebasehost.NewFirebaseAuthToken
	previousGrant := firebasehost.ValidateOAuthGrant
	t.Cleanup(func() {
		firebasehost.NewFirebaseAuthToken = previousToken
		firebasehost.ValidateOAuthGrant = previousGrant
	})
	token := &auth.Token{UID: "business-admin", Claims: map[string]any{
		"auth_grant_id": "current-grant", "auth_client_id": const4oauth.ClientIDDataTugWeb,
		"auth_audience": const4oauth.ClientIDDataTugWeb, "auth_product": "datatug", "auth_scopes": []string{},
	}}
	firebasehost.ValidateOAuthGrant = func(_ context.Context, got *auth.Token) error {
		if got.Claims["auth_grant_id"] != "current-grant" {
			return errors.New("revoked grant")
		}
		return nil
	}
	firebasehost.NewFirebaseAuthToken = func(ctx context.Context, getToken firebasehost.TokenStrProvider, required bool) (*auth.Token, error) {
		value, err := getToken()
		if err != nil || !required || value != "signed" {
			return nil, errors.New("invalid bearer")
		}
		if err := firebasehost.ValidateOAuthGrant(ctx, token); err != nil {
			return nil, err
		}
		if err := firebasehost.ValidateOAuthAccess(ctx, token); err != nil {
			return nil, err
		}
		return token, nil
	}
	caller := BusinessCheckoutCaller{}
	if identity, err := caller.AuthenticateCheckout(context.Background(), "signed"); err != nil || identity.UserID != token.UID {
		t.Fatalf("business buyer without project-write scope: %+v %v", identity, err)
	}
	for _, change := range []struct {
		field string
		value any
	}{
		{"auth_grant_id", "revoked"},
		{"auth_product", "sneat"},
		{"auth_audience", const4oauth.ClientIDSneatWeb},
		{"auth_client_id", const4oauth.ClientIDSneatWeb},
	} {
		old := token.Claims[change.field]
		token.Claims[change.field] = change.value
		if _, err := caller.AuthenticateCheckout(context.Background(), "signed"); err == nil {
			t.Fatalf("invalid %s admitted", change.field)
		}
		token.Claims[change.field] = old
	}
	if _, err := caller.AuthenticateCheckout(context.Background(), " signed "); err == nil {
		t.Fatal("whitespace-altered bearer admitted")
	}
}
