package googlecloudlogs4datatug

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/personalcloudlogs4datatug"
	"google.golang.org/api/idtoken"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

type oauthFixture struct {
	key       *rsa.PrivateKey
	claims    map[string]any
	token     tokenResponse
	status    int
	errorBody string
	requests  []url.Values
	badBody   bool
}

func newOAuthFixture(t *testing.T) (*OAuth, *oauthFixture) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &oauthFixture{key: key, claims: map[string]any{"iss": "https://accounts.google.com", "aud": "cloud-logs-client", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "sub": "google-sub", "nonce": strings.Repeat("n", 43), "email": "person@example.test"}, token: tokenResponse{AccessToken: "access-secret", RefreshToken: "refresh-secret", Scope: requiredScopes, TokenType: "Bearer", ExpiresIn: 3600}}
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Context().Err() != nil {
			return nil, r.Context().Err()
		}
		if strings.HasSuffix(r.URL.Path, "/certs") {
			n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
			e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
			return response(200, fmt.Sprintf(`{"keys":[{"kty":"RSA","alg":"RS256","use":"sig","kid":"test-key","n":%q,"e":%q}]}`, n, e)), nil
		}
		if r.URL.Host != "oauth2.googleapis.com" {
			t.Errorf("unexpected host %s", r.URL.Host)
			return response(500, ""), nil
		}
		body, _ := io.ReadAll(r.Body)
		values, _ := url.ParseQuery(string(body))
		f.requests = append(f.requests, values)
		if f.status != 0 {
			body := f.errorBody
			if body == "" {
				body = `{"error":"secret-error-body"}`
			}
			return response(f.status, body), nil
		}
		if f.badBody {
			return response(200, "not-json-secret"), nil
		}
		if r.URL.Path == "/revoke" {
			return response(200, ""), nil
		}
		token := f.token
		token.IDToken = signedIDToken(t, key, f.claims)
		payload, _ := json.Marshal(token)
		return response(200, string(payload)), nil
	})}
	o, err := NewOAuth(OAuthConfig{ClientID: "cloud-logs-client", ClientSecret: "client-secret", RedirectURI: "https://api.example.test/callback", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	return o, f
}

func signedIDToken(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "test-key", "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	part := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(part))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return part + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func validExchange() personalcloudlogs4datatug.Exchange {
	return personalcloudlogs4datatug.Exchange{Code: "code-secret", Verifier: strings.Repeat("v", 43), Nonce: strings.Repeat("n", 43), RedirectURI: "https://api.example.test/callback"}
}

func TestOAuthAuthorizationAndExchange(t *testing.T) {
	o, f := newOAuthFixture(t)
	u, err := o.AuthorizationURL(personalcloudlogs4datatug.Authorization{State: strings.Repeat("s", 43), Nonce: strings.Repeat("n", 43), Challenge: strings.Repeat("c", 43), RedirectURI: "https://api.example.test/callback"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := url.Parse(u)
	q := parsed.Query()
	if q.Get("response_mode") != "form_post" || q.Get("response_type") != "code" || parsed.Scheme != "https" || q.Get("scope") != requiredScopes || q.Get("code_challenge_method") != "S256" || q.Get("access_type") != "offline" || q.Get("prompt") != "consent" || q.Get("state") != strings.Repeat("s", 43) || q.Get("nonce") != strings.Repeat("n", 43) || q.Get("client_secret") != "" {
		t.Fatalf("bad authorization URL: %s", u)
	}
	id, err := o.Exchange(context.Background(), validExchange())
	if err != nil || id.Subject != "google-sub" || id.Email != "person@example.test" || id.RefreshToken != "refresh-secret" {
		t.Fatalf("exchange: %#v %v", id, err)
	}
	if len(f.requests) != 1 || f.requests[0].Get("code_verifier") != strings.Repeat("v", 43) || f.requests[0].Get("redirect_uri") != "https://api.example.test/callback" || f.requests[0].Get("client_secret") != "client-secret" {
		t.Fatal("code exchange parameters")
	}
	access, expires, err := o.Refresh(context.Background(), "refresh-secret")
	if err != nil || access != "access-secret" || !expires.After(time.Now()) {
		t.Fatalf("refresh: %q %v", access, err)
	}
	if err := o.Revoke(context.Background(), "refresh-secret"); err != nil {
		t.Fatal(err)
	}
	if f.requests[2].Get("token") != "refresh-secret" || f.requests[2].Get("client_secret") != "" {
		t.Fatal("revocation request")
	}
}

func TestOAuthAcceptsReturnedEmailAlias(t *testing.T) {
	o, f := newOAuthFixture(t)
	f.token.Scope = "openid " + googleEmailScope + " " + loggingReadScope
	identity, err := o.Exchange(context.Background(), validExchange())
	if err != nil || identity.Subject != "google-sub" {
		t.Fatalf("alias exchange: %#v %v", identity, err)
	}
	access, _, err := o.Refresh(context.Background(), "refresh-secret")
	if err != nil || access != "access-secret" {
		t.Fatalf("alias refresh: %q %v", access, err)
	}
}

func TestOAuthRejectsInvalidClaimsScopesAndTokens(t *testing.T) {
	cases := []struct {
		name   string
		change func(*oauthFixture)
	}{
		{"issuer", func(f *oauthFixture) { f.claims["iss"] = "https://evil.example" }},
		{"audience", func(f *oauthFixture) { f.claims["aud"] = "other-client" }},
		{"expiry", func(f *oauthFixture) { f.claims["exp"] = time.Now().Add(-time.Minute).Unix() }},
		{"nonce", func(f *oauthFixture) { f.claims["nonce"] = "wrong" }},
		{"subject", func(f *oauthFixture) { f.claims["sub"] = "" }},
		{"scope", func(f *oauthFixture) { f.token.Scope = "openid email" }},
		{"missing-openid", func(f *oauthFixture) { f.token.Scope = googleEmailScope + " " + loggingReadScope }},
		{"missing-email", func(f *oauthFixture) { f.token.Scope = "openid " + loggingReadScope }},
		{"refresh", func(f *oauthFixture) { f.token.RefreshToken = "" }},
		{"access", func(f *oauthFixture) { f.token.AccessToken = "" }},
		{"type", func(f *oauthFixture) { f.token.TokenType = "MAC" }},
		{"provider", func(f *oauthFixture) { f.status = 400 }},
		{"malformed", func(f *oauthFixture) { f.badBody = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o, f := newOAuthFixture(t)
			tc.change(f)
			id, err := o.Exchange(context.Background(), validExchange())
			if err == nil || id.Subject != "" || strings.Contains(err.Error(), "secret") {
				t.Fatalf("accepted or leaked: %#v %v", id, err)
			}
		})
	}
}

func TestOAuthValidationAndCancellation(t *testing.T) {
	if _, err := newOAuth(OAuthConfig{ClientID: "id", ClientSecret: "secret", RedirectURI: "https://example.test/callback"}, func(context.Context, ...idtoken.ClientOption) (*idtoken.Validator, error) {
		return nil, errors.New("secret-validator-error")
	}); !errors.Is(err, personalcloudlogs4datatug.ErrUnavailable) || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
	if _, err := NewOAuth(OAuthConfig{ClientID: "id", ClientSecret: "secret", RedirectURI: "https://example.test/callback"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []OAuthConfig{{}, {ClientID: "id", ClientSecret: "secret", RedirectURI: "http://example.test"}, {ClientID: "id", ClientSecret: "secret", RedirectURI: "https://example.test/?x=1"}} {
		if _, err := NewOAuth(c); !errors.Is(err, personalcloudlogs4datatug.ErrInvalid) {
			t.Fatalf("accepted config: %#v", c)
		}
	}
	o, f := newOAuthFixture(t)
	for _, a := range []personalcloudlogs4datatug.Authorization{{}, {State: strings.Repeat("s", 43), Nonce: strings.Repeat("n", 43), Challenge: strings.Repeat("c", 43), RedirectURI: "https://wrong.test"}, {State: strings.Repeat("!", 43), Nonce: strings.Repeat("n", 43), Challenge: strings.Repeat("c", 43), RedirectURI: "https://api.example.test/callback"}} {
		if _, err := o.AuthorizationURL(a); !errors.Is(err, personalcloudlogs4datatug.ErrInvalid) {
			t.Fatal("accepted authorization")
		}
	}
	bad := validExchange()
	bad.RedirectURI = "https://wrong.test"
	if _, err := o.Exchange(context.Background(), bad); !errors.Is(err, personalcloudlogs4datatug.ErrInvalid) {
		t.Fatal("accepted redirect")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := o.Exchange(ctx, validExchange()); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("cancellation: %v", err)
	}
	if _, _, err := o.Refresh(ctx, "refresh-secret"); err == nil {
		t.Fatal("refresh ignored cancellation")
	}
	if err := o.Revoke(ctx, "refresh-secret"); err == nil {
		t.Fatal("revoke ignored cancellation")
	}
	if len(f.requests) != 0 {
		t.Fatal("cancelled HTTP should not be sent")
	}
	if _, _, err := o.Refresh(context.Background(), ""); !errors.Is(err, personalcloudlogs4datatug.ErrExpired) {
		t.Fatal(err)
	}
	if err := o.Revoke(context.Background(), ""); !errors.Is(err, personalcloudlogs4datatug.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestOAuthRefreshAndRevokeFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*oauthFixture)
	}{
		{"scope", func(f *oauthFixture) { f.token.Scope = "openid email" }},
		{"expiry", func(f *oauthFixture) { f.token.ExpiresIn = 0 }},
		{"status", func(f *oauthFixture) { f.status = 401 }},
		{"malformed", func(f *oauthFixture) { f.badBody = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, f := newOAuthFixture(t)
			tc.change(f)
			if _, _, err := o.Refresh(context.Background(), "refresh-secret"); err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatal(err)
			}
		})
	}
	o, f := newOAuthFixture(t)
	f.status = 400
	if err := o.Revoke(context.Background(), "refresh-secret"); !errors.Is(err, personalcloudlogs4datatug.ErrUnavailable) {
		t.Fatal(err)
	}
	f.errorBody = `{"error":"invalid_grant","error_description":"refresh-secret"}`
	if err := o.Revoke(context.Background(), "refresh-secret"); !errors.Is(err, personalcloudlogs4datatug.ErrUnavailable) || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
	redirects := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		redirects++
		resp := response(307, "")
		resp.Header.Set("Location", "https://other.example/collect")
		return resp, nil
	})}
	strict, err := NewOAuth(OAuthConfig{ClientID: "id", ClientSecret: "client-secret", RedirectURI: "https://api.example.test/callback", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := strict.Refresh(context.Background(), "refresh-secret"); err == nil || redirects != 1 {
		t.Fatalf("followed credential redirect: %d %v", redirects, err)
	}
}

func TestOAuthHTTPErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"invalid-grant", 400, `{"error":"invalid_grant","error_description":"refresh-secret"}`, personalcloudlogs4datatug.ErrExpired},
		{"invalid-client", 400, `{"error":"invalid_client","error_description":"client-secret"}`, personalcloudlogs4datatug.ErrUnavailable},
		{"bad-json", 400, `{"error":`, personalcloudlogs4datatug.ErrUnavailable},
		{"oversize", 400, strings.Repeat("x", maxOAuthResponse+1), personalcloudlogs4datatug.ErrUnavailable},
		{"throttled", 429, `{"error":"secret"}`, personalcloudlogs4datatug.ErrThrottled},
		{"server-500", 500, `{"error":"secret"}`, personalcloudlogs4datatug.ErrUnavailable},
		{"server-503", 503, `{"error":"secret"}`, personalcloudlogs4datatug.ErrUnavailable},
		{"redirect", 307, `{"error":"secret"}`, personalcloudlogs4datatug.ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, f := newOAuthFixture(t)
			f.status = tc.status
			f.errorBody = tc.body
			_, _, err := o.Refresh(context.Background(), "refresh-secret")
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("refresh classification: %v", err)
			}
			_, err = o.Exchange(context.Background(), validExchange())
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("exchange classification: %v", err)
			}
		})
	}
}
