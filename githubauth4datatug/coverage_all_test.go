// Copyright 2026 https://datatug.io/

package githubauth4datatug

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestTokensAndCredentialStore_ValidationBranches(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

	// newOAuthAppTokens validation branches
	if _, err := newOAuthAppTokens("", "", time.Time{}, time.Time{}); err == nil {
		t.Error("expected error for empty access token")
	}
	if _, err := newOAuthAppTokens("tok", "", time.Time{}, now); err == nil {
		t.Error("expected error for refresh token mismatch with refresh expiry")
	}
	if _, err := newOAuthAppTokens("tok", "ref", time.Time{}, now); err == nil {
		t.Error("expected error for refresh token with zero access expiry")
	}
	if _, err := newOAuthAppTokens("tok", "ref", now.Add(time.Hour), now); err == nil {
		t.Error("expected error for refresh expiry before access expiry")
	}
	if _, err := newOAuthAppTokens("tok", "", now, time.Time{}); err == nil {
		t.Error("expected error for access expiry without refresh token")
	}
	validNonExpiring, err := newOAuthAppTokens("tok", "", time.Time{}, time.Time{})
	if err != nil {
		t.Fatalf("unexpected error for valid non-expiring OAuth app tokens: %v", err)
	}
	if validNonExpiring.String() != "GitHub OAuth tokens [redacted]" {
		t.Errorf("unexpected String(): %s", validNonExpiring.String())
	}
	if validNonExpiring.GoString() != "GitHub OAuth tokens [redacted]" {
		t.Errorf("unexpected GoString(): %s", validNonExpiring.GoString())
	}
	rawJSON, err := validNonExpiring.MarshalJSON()
	if err != nil || string(rawJSON) != `{"redacted":true}` {
		t.Errorf("unexpected MarshalJSON(): %s, %v", string(rawJSON), err)
	}

	// newCredentialCipher validation
	if _, err := newCredentialCipher(make([]byte, 31), "purpose"); err == nil {
		t.Error("expected error for platform crypto root len != 32")
	}

	cipher, err := newCredentialCipher(bytesOf(0x42, 32), "test")
	if err != nil {
		t.Fatal(err)
	}
	// sealBound validation
	if _, err := cipher.sealBound("", "bind", []byte("data")); err == nil {
		t.Error("expected error for empty userID in sealBound")
	}
	if _, err := cipher.sealBound("u1", "bind", nil); err == nil {
		t.Error("expected error for empty plaintext in sealBound")
	}
	// openBound validation
	if _, err := cipher.openBound("", "bind", sealedValue{Nonce: make([]byte, cipher.aead.NonceSize()), Ciphertext: []byte("c")}); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired for empty userID in openBound, got %v", err)
	}
	if _, err := cipher.openBound("u1", "bind", sealedValue{Nonce: make([]byte, 5), Ciphertext: []byte("c")}); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired for bad nonce, got %v", err)
	}
	if _, err := cipher.openBound("u1", "bind", sealedValue{Nonce: make([]byte, cipher.aead.NonceSize()), Ciphertext: nil}); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired for empty ciphertext, got %v", err)
	}

	// NewCredentialStore validation
	if _, err := NewCredentialStore(nil, bytesOf(0x42, 32), nil, 0); err == nil {
		t.Error("expected error for nil db")
	}
	if _, err := NewCredentialStore(sneatcoretesting.NewMemoryDB(), make([]byte, 16), nil, 0); err == nil {
		t.Error("expected error for bad crypto root")
	}
	store, err := NewCredentialStore(sneatcoretesting.NewMemoryDB(), bytesOf(0x42, 32), nil, -1)
	if err != nil {
		t.Fatal(err)
	}
	if store.refreshLease != 30*time.Second {
		t.Errorf("expected default refresh lease 30s, got %v", store.refreshLease)
	}

	ctx := context.Background()
	// saveOAuthStateMode validation
	if err := store.saveOAuthStateMode(ctx, "", "state", "ver", RepositoryRef{}, now.Add(time.Hour), providerModeGitHubApp, "", nil, ""); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid for empty userID, got %v", err)
	}
	if err := store.saveOAuthStateMode(ctx, "u1", "", "ver", RepositoryRef{}, now.Add(time.Hour), providerModeGitHubApp, "", nil, ""); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid for empty state, got %v", err)
	}
	if err := store.saveOAuthStateMode(ctx, "u1", "s", "", RepositoryRef{}, now.Add(time.Hour), providerModeGitHubApp, "", nil, ""); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid for empty verifier, got %v", err)
	}
	if err := store.saveOAuthStateMode(ctx, "u1", "s", "v", RepositoryRef{}, now.Add(-time.Hour), providerModeGitHubApp, "", nil, ""); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid for expired state, got %v", err)
	}
	if err := store.saveOAuthStateMode(ctx, "u1", "s", "v", RepositoryRef{}, now.Add(time.Hour), "unknown-mode", "", nil, ""); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid for invalid mode, got %v", err)
	}

	// consumeOAuthStateMode validation
	if _, _, _, _, err := store.consumeOAuthStateMode(ctx, "", "s", providerModeGitHubApp, ""); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid, got %v", err)
	}
	if _, _, _, _, err := store.consumeOAuthStateMode(ctx, "u1", "", providerModeGitHubApp, ""); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid, got %v", err)
	}

	// saveOAuthTokensMode validation
	validTokens := testTokens(now.Add(time.Hour), now.Add(24*time.Hour))
	if err := store.saveOAuthTokensMode(ctx, "", GitHubActor{ID: 1, Login: "a"}, validTokens, providerModeGitHubApp, ""); !errors.Is(err, ErrGitHubActorMismatch) {
		t.Errorf("expected ErrGitHubActorMismatch for empty userID, got %v", err)
	}
	if err := store.saveOAuthTokensMode(ctx, "u1", GitHubActor{ID: 0, Login: "a"}, validTokens, providerModeGitHubApp, ""); !errors.Is(err, ErrGitHubActorMismatch) {
		t.Errorf("expected ErrGitHubActorMismatch for ID <= 0, got %v", err)
	}
	if err := store.saveOAuthTokensMode(ctx, "u1", GitHubActor{ID: 1, Login: ""}, validTokens, providerModeGitHubApp, ""); !errors.Is(err, ErrGitHubActorMismatch) {
		t.Errorf("expected ErrGitHubActorMismatch for empty login, got %v", err)
	}
	if err := store.saveOAuthTokensMode(ctx, "u1", GitHubActor{ID: 1, Login: "a"}, OAuthTokens{}, providerModeOAuthApp, ""); err == nil {
		t.Error("expected error for invalid OAuthApp tokens")
	}
	if err := store.saveOAuthTokensMode(ctx, "u1", GitHubActor{ID: 1, Login: "a"}, OAuthTokens{}, providerModeGitHubApp, ""); err == nil {
		t.Error("expected error for invalid GitHubApp tokens")
	}

	// loadCredentialsMode validation
	if _, err := store.loadCredentialsMode(ctx, "", providerModeGitHubApp, ""); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing for empty userID, got %v", err)
	}
	if _, err := store.loadCredentialsMode(ctx, "nonexistent", providerModeGitHubApp, ""); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing for missing record, got %v", err)
	}

	// beginRefreshMode validation
	if _, err := store.beginRefreshMode(ctx, "", 1, "att", providerModeGitHubApp); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing for empty userID, got %v", err)
	}
	if _, err := store.beginRefreshMode(ctx, "u1", 1, "", providerModeGitHubApp); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing for empty attemptID, got %v", err)
	}
	if _, err := store.beginRefreshMode(ctx, "nonexistent", 1, "att", providerModeGitHubApp); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing for missing record, got %v", err)
	}

	// completeRefreshMode validation
	if err := store.completeRefreshMode(ctx, "u1", "att", 1, OAuthTokens{}, providerModeOAuthApp, ""); err == nil {
		t.Error("expected error for invalid OAuthApp tokens in completeRefreshMode")
	}
	if err := store.completeRefreshMode(ctx, "u1", "att", 1, OAuthTokens{}, providerModeGitHubApp, ""); err == nil {
		t.Error("expected error for invalid GitHubApp tokens in completeRefreshMode")
	}
	if err := store.completeRefreshMode(ctx, "nonexistent", "att", 1, validTokens, providerModeGitHubApp, ""); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired for missing record in completeRefreshMode, got %v", err)
	}

	// validateUserID
	if err := validateUserID(""); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing for empty userID, got %v", err)
	}
	if err := validateUserID("   "); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing for whitespace userID, got %v", err)
	}
}

func TestInstallationAuthorizer_EdgeCases(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	privateKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey)})

	// default client and now in newGitHubAppInstallationAuthorizer
	authorizer, err := newGitHubAppInstallationAuthorizer(DataTugGitHubAppID, privateKeyPEM, nil, "https://api.github.test", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if authorizer.client == nil || authorizer.now == nil {
		t.Error("expected non-nil default client and now")
	}

	// invalid authorizer inputs
	if _, err := newGitHubAppInstallationAuthorizer(999, privateKeyPEM, nil, "https://api.github.test", nil); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured, got %v", err)
	}
	if _, err := newGitHubAppInstallationAuthorizer(DataTugGitHubAppID, nil, nil, "https://api.github.test", nil); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured, got %v", err)
	}
	if _, err := newGitHubAppInstallationAuthorizer(DataTugGitHubAppID, privateKeyPEM, nil, "http://insecure.test", nil); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured for insecure url, got %v", err)
	}

	// AuthorizeDataTugAppRepository edge cases
	var nilAuthorizer *GitHubAppInstallationAuthorizer
	if _, err := nilAuthorizer.AuthorizeDataTugAppRepository(context.Background(), RepositoryRef{ID: 1, Owner: "o", Name: "r"}); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for nil authorizer, got %v", err)
	}
	if _, err := authorizer.AuthorizeDataTugAppRepository(context.Background(), RepositoryRef{}); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for invalid repo, got %v", err)
	}

	// appRequest url errors
	badAuthorizer := &GitHubAppInstallationAuthorizer{
		appID: DataTugGitHubAppID, privateKeyPEM: privateKeyPEM,
		client: &http.Client{}, apiBaseURL: "https://api.github.com", now: time.Now,
	}
	// Path with control characters making URL invalid
	if err := badAuthorizer.appRequest(context.Background(), "://invalid-path", "jwt", &struct{}{}); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for invalid url path, got %v", err)
	}
}

func TestGitHubAppClient_CoverageEdges(t *testing.T) {
	client, err := NewGitHubAppClient(GitHubAppConfig{
		AppID: DataTugGitHubAppID, ClientID: "cid", ClientSecret: "sec", CallbackURL: "https://example.com/cb",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// AuthorizationURL validation
	if _, err := client.AuthorizationURL("", "chal", 0); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured for empty state, got %v", err)
	}
	if _, err := client.AuthorizationURL("state", "", 0); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured for empty challenge, got %v", err)
	}
	if _, err := client.AuthorizationURL("state", "chal", -1); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured for repoID < 0, got %v", err)
	}
	urlWithRepo, err := client.AuthorizationURL("state", "chal", 123)
	if err != nil || !strings.Contains(urlWithRepo, "repository_id=123") {
		t.Fatalf("expected repository_id query, got %s, %v", urlWithRepo, err)
	}

	// Exchange and Refresh validation
	ctx := context.Background()
	if _, err := client.Exchange(ctx, "", "v"); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid, got %v", err)
	}
	if _, err := client.Exchange(ctx, "c", ""); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid, got %v", err)
	}
	if _, err := client.Refresh(ctx, ""); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired, got %v", err)
	}

	// NewGitHubOAuthAppClient validation
	if _, err := NewGitHubOAuthAppClient(GitHubOAuthAppConfig{}, nil); !errors.Is(err, ErrGitHubOAuthAppNotConfigured) {
		t.Errorf("expected ErrGitHubOAuthAppNotConfigured, got %v", err)
	}
	oauthClient, err := NewGitHubOAuthAppClient(GitHubOAuthAppConfig{
		ClientID: "cid", ClientSecret: "sec", CallbackURL: "https://example.com/cb",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oauthClient.AuthorizationURLWithScopes("state", "chal", 1, []string{"repo"}); !errors.Is(err, ErrGitHubOAuthAppNotConfigured) {
		t.Errorf("expected ErrGitHubOAuthAppNotConfigured for repoID != 0, got %v", err)
	}
	if _, err := oauthClient.AuthorizationURLWithScopes("state", "chal", 0, []string{"invalid_scope"}); !errors.Is(err, ErrGitHubScopesDenied) {
		t.Errorf("expected ErrGitHubScopesDenied for bad scope, got %v", err)
	}
	if _, err := oauthClient.AuthorizationURLWithScopes("", "chal", 0, []string{"repo"}); err == nil {
		t.Error("expected error for empty state in inner.AuthorizationURL")
	}

	// ScopedHTTPClient with Transport == nil
	clientNoTransport := &GitHubAppClient{httpClient: &http.Client{}}
	scopedHTTP := clientNoTransport.ScopedHTTPClient(testTokens(time.Now().Add(time.Hour), time.Now().Add(24*time.Hour)), RepositoryRef{ID: 1, Owner: "o", Name: "r"}, "n1", RepositoryRead)
	if scopedHTTP == nil {
		t.Fatal("expected non-nil ScopedHTTPClient")
	}

	// bearerRoundTripper empty token
	brt := bearerRoundTripper{base: http.DefaultTransport, token: ""}
	req, _ := http.NewRequest(http.MethodGet, "https://api.github.com/user", nil)
	if _, err := brt.RoundTrip(req); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired for empty token, got %v", err)
	}

	// repoBoundRoundTripper allowed
	rt := repoBoundRoundTripper{
		base:       http.DefaultTransport,
		repository: RepositoryRef{ID: 1, Owner: "acme", Name: "repo"},
		operation:  RepositoryRead,
	}
	// wrong scheme
	rInsecure, _ := http.NewRequest(http.MethodGet, "http://api.github.com/repos/acme/repo/branches", nil)
	if rt.allowed(rInsecure) {
		t.Error("expected false for http scheme")
	}
	// wrong host
	rWrongHost, _ := http.NewRequest(http.MethodGet, "https://other.com/repos/acme/repo/branches", nil)
	if rt.allowed(rWrongHost) {
		t.Error("expected false for other host")
	}
	// wrong prefix
	rWrongPrefix, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/other/repo/branches", nil)
	if rt.allowed(rWrongPrefix) {
		t.Error("expected false for wrong repository prefix")
	}
	// non-GET/HEAD for read
	rPost, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/acme/repo/branches", nil)
	if rt.allowed(rPost) {
		t.Error("expected false for POST on read-only repo")
	}

	// allowedGraphQL branches
	gqlGet, _ := http.NewRequest(http.MethodGet, "https://api.github.com/graphql", nil)
	if rt.allowedGraphQL(gqlGet) {
		t.Error("expected false for GET graphql")
	}
	gqlBadBody, _ := http.NewRequest(http.MethodPost, "https://api.github.com/graphql", bytes.NewReader([]byte("not json")))
	if rt.allowedGraphQL(gqlBadBody) {
		t.Error("expected false for bad body graphql")
	}
	// mutation on read-only repo
	gqlMut, _ := http.NewRequest(http.MethodPost, "https://api.github.com/graphql", bytes.NewReader([]byte(`{"query":"mutation { doSomething }"}`)))
	if rt.allowedGraphQL(gqlMut) {
		t.Error("expected false for mutation on read repo")
	}

	// graphQLOperationName
	if name := graphQLOperationName("mutation { abc }"); name != "" {
		t.Errorf("expected empty name, got %s", name)
	}
	if name := graphQLOperationName("some other text"); name != "" {
		t.Errorf("expected empty name, got %s", name)
	}
	if name := graphQLOperationName("query GetUser($id: ID!) { user(id: $id) { name } }"); name != "GetUser" {
		t.Errorf("expected GetUser, got %s", name)
	}

	// hasRepositoryNodeID
	if hasRepositoryNodeID(map[string]any{}, "") {
		t.Error("expected false for empty nodeID")
	}
	sliceWithNodeID := []any{
		map[string]any{"repositoryId": "node-123"},
	}
	if !hasRepositoryNodeID(sliceWithNodeID, "node-123") {
		t.Error("expected true for slice containing nodeID")
	}
	if hasRepositoryNodeID(sliceWithNodeID, "node-456") {
		t.Error("expected false for slice not containing nodeID")
	}

	// validRefUpdates
	if validRefUpdates("not-a-map") {
		t.Error("expected false for non-map")
	}
	if validRefUpdates(map[string]any{}) {
		t.Error("expected false for missing input")
	}
	if validRefUpdates(map[string]any{"input": map[string]any{"refUpdates": []any{}}}) {
		t.Error("expected false for empty refUpdates")
	}
	if validRefUpdates(map[string]any{"input": map[string]any{"refUpdates": []any{
		map[string]any{"name": "refs/heads/main", "beforeOid": "111", "afterOid": "222", "force": true},
	}}}) {
		t.Error("expected false for force == true")
	}
	if validRefUpdates(map[string]any{"input": map[string]any{"refUpdates": []any{
		map[string]any{"name": "", "beforeOid": "111", "afterOid": "222"},
	}}}) {
		t.Error("expected false for empty name")
	}

	// containsNonEmptyField
	sliceWithField := []any{
		map[string]any{"expectedHeadOid": "abc"},
	}
	if !containsNonEmptyField(sliceWithField, "expectedHeadOid") {
		t.Error("expected true for slice containing expectedHeadOid")
	}
	if containsNonEmptyField(sliceWithField, "otherField") {
		t.Error("expected false for slice not containing otherField")
	}
}

func TestGitHubUserClient_CoverageEdges(t *testing.T) {
	ctx := context.Background()

	// CurrentUserScopes non-200 and bad body
	clientErr := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp := jsonResponse(`{"message":"denied"}`)
			resp.StatusCode = http.StatusUnauthorized
			return resp, nil
		})},
		accessToken: "tok",
	}
	if _, _, err := clientErr.CurrentUserScopes(ctx); !errors.Is(err, ErrGitHubActorMismatch) {
		t.Errorf("expected ErrGitHubActorMismatch, got %v", err)
	}

	clientBadBody := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(`{"id": 0, "login": ""}`), nil
		})},
		accessToken: "tok",
	}
	if _, _, err := clientBadBody.CurrentUserScopes(ctx); !errors.Is(err, ErrGitHubActorMismatch) {
		t.Errorf("expected ErrGitHubActorMismatch for empty login, got %v", err)
	}

	// Repository validation and fallback
	if _, err := clientBadBody.Repository(ctx, RepositoryRef{}); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for invalid ref, got %v", err)
	}

	// Repository with empty Owner.Login fallback to FullName
	clientFullNameFallback := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(`{"id": 42, "node_id": "n1", "name": "repo", "full_name": "acme/repo", "owner": {"login": ""}}`), nil
		})},
		accessToken: "tok",
	}
	repo, err := clientFullNameFallback.Repository(ctx, RepositoryRef{ID: 42, Owner: "acme", Name: "repo"})
	if err != nil || repo.Owner != "acme" {
		t.Fatalf("expected repo with owner acme, got %+v, %v", repo, err)
	}

	// RepositoryByName validation
	if _, err := clientBadBody.RepositoryByName(ctx, "", "repo"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for empty owner, got %v", err)
	}
	if _, err := clientBadBody.RepositoryByName(ctx, "owner", ""); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for empty name, got %v", err)
	}

	// DataTugRepositories: contents != read and != write
	clientBadContents := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/user/installations") {
				return jsonResponse(`{"total_count": 1, "installations": [{"id": 1, "app_id": ` + fmt.Sprint(DataTugGitHubAppID) + `, "suspended_at": null, "permissions": {"contents": "admin"}}]}`), nil
			}
			return jsonResponse(`{"total_count": 0, "repositories": []}`), nil
		})},
		accessToken: "tok",
	}
	if _, err := clientBadContents.DataTugRepositories(ctx); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for invalid contents permission, got %v", err)
	}

	// c.get with status != 200 and trailing json
	clientGetNon200 := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp := jsonResponse(`{"error":"not found"}`)
			resp.StatusCode = http.StatusNotFound
			return resp, nil
		})},
		accessToken: "tok",
	}
	var dummy struct{}
	if err := clientGetNon200.get(ctx, "/test", &dummy); err == nil {
		t.Error("expected error for non-200 status in get")
	}

	clientTrailingJSON := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(`{"id":1} {"extra":2}`), nil
		})},
		accessToken: "tok",
	}
	if err := clientTrailingJSON.get(ctx, "/test", &dummy); err == nil {
		t.Error("expected error for trailing json in get")
	}
}

func TestProvider_CoverageEdges(t *testing.T) {
	ctx := context.Background()

	// ForUser with empty uid
	set := ProviderSet{}
	if _, err := set.ForUser(ctx, ""); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing, got %v", err)
	}
	// ForUser with bad OAuthApp mode
	badOAuthApp := &Provider{mode: "wrong"}
	if _, err := (ProviderSet{OAuthApp: badOAuthApp}).ForUser(ctx, "u1"); !errors.Is(err, ErrGitHubOAuthAppNotConfigured) {
		t.Errorf("expected ErrGitHubOAuthAppNotConfigured, got %v", err)
	}
	// ForUser with nil GitHubApp
	if _, err := (ProviderSet{}).ForUser(ctx, "u1"); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing, got %v", err)
	}

	// NewOAuthAppProvider validation
	if _, err := NewOAuthAppProvider(sneatcoretesting.NewMemoryDB(), GitHubOAuthAppConfig{}, bytesOf(0x42, 32), ProviderOptions{}); !errors.Is(err, ErrGitHubOAuthAppNotConfigured) {
		t.Errorf("expected ErrGitHubOAuthAppNotConfigured, got %v", err)
	}
	if _, err := NewOAuthAppProvider(sneatcoretesting.NewMemoryDB(), GitHubOAuthAppConfig{ClientID: "c", ClientSecret: "s", CallbackURL: "https://example.com/cb"}, make([]byte, 10), ProviderOptions{}); !errors.Is(err, ErrGitHubOAuthAppNotConfigured) {
		t.Errorf("expected ErrGitHubOAuthAppNotConfigured for bad crypto root, got %v", err)
	}

	// BeginProjectAuthorization validation
	prov := &Provider{}
	if _, err := prov.BeginProjectAuthorization(ctx, "u1", "", nil); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid for empty operationID, got %v", err)
	}
	if _, err := prov.BeginProjectAuthorization(ctx, "u1", strings.Repeat("x", 129), nil); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid for too long operationID, got %v", err)
	}

	// CompleteProjectAuthorization validation
	if err := prov.CompleteProjectAuthorization(ctx, "u1", "st", "code", ""); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid for empty operationID, got %v", err)
	}
	if err := prov.CompleteProjectAuthorization(ctx, "u1", "st", "code", strings.Repeat("x", 129)); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid for too long operationID, got %v", err)
	}

	// Provider.String()
	var nilProv *Provider
	if nilProv.String() != "DataTug GitHub actor provider [unconfigured]" {
		t.Errorf("unexpected String(): %s", nilProv.String())
	}
	if (&Provider{}).String() != fmt.Sprintf("DataTug GitHub actor provider [%s]", DataTugGitHubAppSlug) {
		t.Errorf("unexpected String(): %s", (&Provider{}).String())
	}

	// validOAuthScopes
	if validOAuthScopes(nil) {
		t.Error("expected false for nil scopes")
	}
	if validOAuthScopes([]string{"repo", "workflow", "extra"}) {
		t.Error("expected false for > 2 scopes")
	}
	if validOAuthScopes([]string{"invalid"}) {
		t.Error("expected false for invalid scope")
	}
	if validOAuthScopes([]string{"repo", "repo"}) {
		t.Error("expected false for duplicate scopes")
	}
	if !validOAuthScopes([]string{"repo", "workflow"}) {
		t.Error("expected true for repo, workflow")
	}

	// validGitHubName
	if validGitHubName("") {
		t.Error("expected false for empty")
	}
	if validGitHubName(".") || validGitHubName("..") {
		t.Error("expected false for . and ..")
	}
	if validGitHubName("bad name!") {
		t.Error("expected false for special chars")
	}
	if !validGitHubName("valid-name.123_abc") {
		t.Error("expected true for valid name")
	}

	// waitForRefresh deadline passed
	p := &Provider{options: ProviderOptions{Now: time.Now}}
	if err := p.waitForRefresh(ctx, time.Now().Add(-time.Second)); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired for passed deadline, got %v", err)
	}
}

func TestSetupPullRequestAPI_CoverageEdges(t *testing.T) {
	ctx := context.Background()

	// FindPullRequest validation
	var nilRepo *AuthorizedGitHubRepository
	if _, err := nilRepo.FindPullRequest(ctx, "feat", "main", "marker"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for nil repo, got %v", err)
	}
	r := &AuthorizedGitHubRepository{repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"}}
	if _, err := r.FindPullRequest(ctx, "", "main", "marker"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for empty head, got %v", err)
	}
	if _, err := r.FindPullRequest(ctx, "feat", "", "marker"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for empty base, got %v", err)
	}
	if _, err := r.FindPullRequest(ctx, "feat", "main", ""); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for empty marker, got %v", err)
	}

	// GetPullRequest validation
	if _, err := nilRepo.GetPullRequest(ctx, 1, "feat", "main"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for nil repo, got %v", err)
	}
	if _, err := r.GetPullRequest(ctx, 0, "feat", "main"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for number <= 0, got %v", err)
	}
	if _, err := r.GetPullRequest(ctx, 1, "", "main"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for empty head, got %v", err)
	}
	if _, err := r.GetPullRequest(ctx, 1, "feat", ""); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for empty base, got %v", err)
	}

	// DeleteBranchIfHead validation
	if err := nilRepo.DeleteBranchIfHead(ctx, "feat", strings.Repeat("a", 40)); !errors.Is(err, ErrGitHubPermissionDenied) {
		t.Errorf("expected ErrGitHubPermissionDenied for nil repo, got %v", err)
	}
	if err := r.DeleteBranchIfHead(ctx, "feat", strings.Repeat("a", 40)); !errors.Is(err, ErrGitHubPermissionDenied) {
		t.Errorf("expected ErrGitHubPermissionDenied for read permission, got %v", err)
	}
	rWrite := &AuthorizedGitHubRepository{repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"}, permission: RepositoryWrite}
	if err := rWrite.DeleteBranchIfHead(ctx, "", strings.Repeat("a", 40)); !errors.Is(err, ErrGitHubPermissionDenied) {
		t.Errorf("expected ErrGitHubPermissionDenied for empty branch, got %v", err)
	}
	if err := rWrite.DeleteBranchIfHead(ctx, "feat", "short-oid"); !errors.Is(err, ErrGitHubPermissionDenied) {
		t.Errorf("expected ErrGitHubPermissionDenied for invalid expected oid, got %v", err)
	}

	// githubJSON unmarshalable input
	if err := rWrite.githubJSON(ctx, http.MethodPost, "/pulls", make(chan int), nil, http.StatusOK); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for unmarshalable input, got %v", err)
	}

	// FindPullRequest with body not containing marker and no found PR
	rMock := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return jsonResponse(`[{"number": 1, "body": "other text"}]`), nil
		})},
	}
	found, err := rMock.FindPullRequest(ctx, "feat", "main", "marker")
	if err != nil || found.Number != 0 {
		t.Fatalf("expected empty PR when marker not found, got %+v, %v", found, err)
	}

	// FindPullRequest with multiple matching PRs
	rMulti := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			prJSON := `{"number": 1, "html_url": "https://github.com/o/r/pull/1", "state": "open", "body": "marker text", "head": {"ref": "feat", "sha": "111", "repo": {"id": 1}}, "base": {"ref": "main", "repo": {"id": 1}}}`
			pr2JSON := `{"number": 2, "html_url": "https://github.com/o/r/pull/2", "state": "open", "body": "marker text", "head": {"ref": "feat", "sha": "222", "repo": {"id": 1}}, "base": {"ref": "main", "repo": {"id": 1}}}`
			return jsonResponse("[" + prJSON + "," + pr2JSON + "]"), nil
		})},
	}
	if _, err := rMulti.FindPullRequest(ctx, "feat", "main", "marker"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for multiple matching PRs, got %v", err)
	}

	// GetPullRequest with mismatched number
	rMismatch := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return jsonResponse(`{"number": 999}`), nil
		})},
	}
	if _, err := rMismatch.GetPullRequest(ctx, 1, "feat", "main"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for number mismatch, got %v", err)
	}
}

func TestScopedRepository_CoverageEdges(t *testing.T) {
	ctx := context.Background()

	// validOID branches
	if validOID("short") {
		t.Error("expected false for short oid")
	}
	if validOID(strings.Repeat("g", 40)) {
		t.Error("expected false for non-hex character in oid")
	}
	if !validOID(strings.Repeat("a", 40)) || !validOID(strings.Repeat("f", 64)) {
		t.Error("expected true for 40 and 64 hex oid")
	}

	// validGitHubFilePath branches
	if validGitHubFilePath("") {
		t.Error("expected false for empty path")
	}
	if validGitHubFilePath("/absolute") {
		t.Error("expected false for absolute path")
	}
	if validGitHubFilePath("path\\backslash") {
		t.Error("expected false for backslash")
	}
	if validGitHubFilePath("path//doubleslash") {
		t.Error("expected false for double slash")
	}
	if validGitHubFilePath("path/./dot") || validGitHubFilePath("path/../dotdot") {
		t.Error("expected false for . and ..")
	}
	if !validGitHubFilePath("path/to/valid/file.txt") {
		t.Error("expected true for valid file path")
	}

	// validBranchName branches
	if validBranchName("") || validBranchName("-leading-hyphen") || validBranchName("trailing-dot.") ||
		validBranchName("double..dot") || validBranchName("double//slash") || validBranchName("at@{brace") {
		t.Error("expected false for invalid branch name prefixes/suffixes")
	}
	if validBranchName("branch with space") || validBranchName("branch~tilde") || validBranchName("branch:colon") {
		t.Error("expected false for forbidden branch characters")
	}
	if !validBranchName("valid-branch_name.1") {
		t.Error("expected true for valid branch name")
	}

	// getJSON and graphQL on nil repo / client
	var nilRepo *AuthorizedGitHubRepository
	var dummy struct{}
	if err := nilRepo.getJSON(ctx, "/path", &dummy); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for nil repo in getJSON, got %v", err)
	}
	if err := nilRepo.graphQL(ctx, "op", "query", nil, &dummy); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for nil repo in graphQL, got %v", err)
	}

	// getJSON non-200 and bad json
	rMock := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp := jsonResponse("not-json")
			resp.StatusCode = http.StatusInternalServerError
			return resp, nil
		})},
	}
	if err := rMock.getJSON(ctx, "/path", &dummy); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for 500 status in getJSON, got %v", err)
	}
	if err := rMock.graphQL(ctx, "op", "query", nil, &dummy); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for 500 status in graphQL, got %v", err)
	}

	// listBranches requireRead error
	rNoRead := &AuthorizedGitHubRepository{repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"}}
	if _, err := rNoRead.listBranches(ctx); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for unauthenticated listBranches, got %v", err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("simulated rand error") }

type readErrBody struct{}

func (readErrBody) Read([]byte) (int, error) { return 0, errors.New("read error") }
func (readErrBody) Close() error             { return nil }

func TestRandReaderAndURLFailures(t *testing.T) {
	origRand := randReader
	defer func() { randReader = origRand }()

	// Error in randomURLToken
	randReader = errReader{}
	if _, err := randomURLToken(16); err == nil {
		t.Error("expected error from randomURLToken when randReader fails")
	}

	// Error in sealBound when randReader fails
	cipher, err := newCredentialCipher(bytesOf(0x55, 32), "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cipher.sealBound("u1", "bind", []byte("data")); err == nil {
		t.Error("expected error from sealBound when randReader fails")
	}

	// Error in beginAuthorization when randReader fails
	randReader = origRand
	store, err := NewCredentialStore(sneatcoretesting.NewMemoryDB(), bytesOf(0x55, 32), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	app, _ := NewGitHubAppClient(GitHubAppConfig{AppID: DataTugGitHubAppID, ClientID: "cid", ClientSecret: "sec", CallbackURL: "https://example.com/cb"}, nil)
	prov := newProvider(store, app, nil, ProviderOptions{})
	prov.mode, prov.clientID = providerModeGitHubApp, "cid"

	randReader = errReader{}
	if _, err := prov.beginAuthorization(context.Background(), "u1", RepositoryRef{}, nil, ""); err == nil {
		t.Error("expected error in beginAuthorization when randReader fails")
	}
	randReader = origRand

	// Mutable URLs
	origAuthURL := githubOAuthAuthorizeURL
	defer func() { githubOAuthAuthorizeURL = origAuthURL }()
	githubOAuthAuthorizeURL = "://invalid-url"
	if _, err := app.AuthorizationURL("s", "c", 0); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured for bad authorize URL, got %v", err)
	}
	githubOAuthAuthorizeURL = origAuthURL

	origTokenURL := githubOAuthTokenURL
	defer func() { githubOAuthTokenURL = origTokenURL }()
	githubOAuthTokenURL = "://invalid-url"
	if _, err := app.Exchange(context.Background(), "code", "verifier"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired for bad token URL, got %v", err)
	}
	githubOAuthTokenURL = origTokenURL

	origAPIURL := githubAPIURL
	defer func() { githubAPIURL = origAPIURL }()
	githubAPIURL = "://invalid-url"
	userClient := &githubUserClient{client: &http.Client{}, accessToken: "tok"}
	var target struct{}
	if err := userClient.get(context.Background(), "/path", &target); err == nil {
		t.Error("expected error in userClient.get for bad api URL")
	}
	if _, err := userClient.OAuthRepositories(context.Background()); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied in OAuthRepositories for bad api URL, got %v", err)
	}
	scopedRepo := &AuthorizedGitHubRepository{repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"}, client: &http.Client{}}
	if err := scopedRepo.getJSON(context.Background(), "/path", &target); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied in getJSON for bad api URL, got %v", err)
	}
	if err := scopedRepo.graphQL(context.Background(), "op", "query", nil, &target); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied in graphQL for bad api URL, got %v", err)
	}
	githubAPIURL = origAPIURL
}

func TestExchangeAndClientEdgeBranches(t *testing.T) {
	ctx := context.Background()

	// OAuthApp exchange edge branches
	// 1. RefreshToken == "" with ExpiresIn != 0
	clientOAuthBadExpiry, _ := NewGitHubOAuthAppClient(GitHubOAuthAppConfig{ClientID: "cid", ClientSecret: "sec", CallbackURL: "https://example.com/cb"}, &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(`{"access_token":"a","expires_in":3600}`), nil
		}),
	})
	if _, err := clientOAuthBadExpiry.Exchange(ctx, "code", "ver"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired, got %v", err)
	}

	// 2. RefreshToken != "" with ExpiresIn <= 0
	clientOAuthBadExp2, _ := NewGitHubOAuthAppClient(GitHubOAuthAppConfig{ClientID: "cid", ClientSecret: "sec", CallbackURL: "https://example.com/cb"}, &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(`{"access_token":"a","refresh_token":"r","expires_in":0}`), nil
		}),
	})
	if _, err := clientOAuthBadExp2.Exchange(ctx, "code", "ver"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired, got %v", err)
	}

	// GitHubApp exchange: ExpiresIn <= 0
	clientAppBadExp, _ := NewGitHubAppClient(GitHubAppConfig{AppID: DataTugGitHubAppID, ClientID: "cid", ClientSecret: "sec", CallbackURL: "https://example.com/cb"}, &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(`{"access_token":"a","refresh_token":"r","expires_in":0,"refresh_token_expires_in":3600}`), nil
		}),
	})
	if _, err := clientAppBadExp.Exchange(ctx, "code", "ver"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired, got %v", err)
	}

	// GitHubApp exchange: newOAuthTokens validation error (refresh token expires before access)
	clientAppBadTokens, _ := NewGitHubAppClient(GitHubAppConfig{AppID: DataTugGitHubAppID, ClientID: "cid", ClientSecret: "sec", CallbackURL: "https://example.com/cb"}, &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(`{"access_token":"a","refresh_token":"r","expires_in":7200,"refresh_token_expires_in":3600}`), nil
		}),
	})
	if _, err := clientAppBadTokens.Exchange(ctx, "code", "ver"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired, got %v", err)
	}

	// Exchange with body read error
	clientReadErr, _ := NewGitHubAppClient(GitHubAppConfig{AppID: DataTugGitHubAppID, ClientID: "cid", ClientSecret: "sec", CallbackURL: "https://example.com/cb"}, &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: readErrBody{}}, nil
		}),
	})
	if _, err := clientReadErr.Exchange(ctx, "code", "ver"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired for read error, got %v", err)
	}

	// doWithoutRedirects CheckRedirect
	redirectClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp := &http.Response{
				StatusCode: http.StatusFound,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("")),
			}
			resp.Header.Set("Location", "https://example.com/redirect")
			return resp, nil
		}),
	}
	req, _ := http.NewRequest(http.MethodGet, "https://example.com/initial", nil)
	resp, err := doWithoutRedirects(redirectClient, req)
	if err != nil || resp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 without following redirect, got %v, status: %v", err, resp)
	}

	// repoBoundRoundTripper operation == RepositoryRead with non-GET/HEAD method
	rt := repoBoundRoundTripper{
		base:       http.DefaultTransport,
		repository: RepositoryRef{ID: 1, Owner: "o", Name: "r"},
		operation:  RepositoryRead,
	}
	rDel, _ := http.NewRequest(http.MethodDelete, "https://api.github.com/repos/o/r/branches/b", nil)
	if rt.allowed(rDel) {
		t.Error("expected false for DELETE on RepositoryRead")
	}

	// allowedGraphQL body read error
	rGQLReadErr, _ := http.NewRequest(http.MethodPost, "https://api.github.com/graphql", readErrBody{})
	if rt.allowedGraphQL(rGQLReadErr) {
		t.Error("expected false for GraphQL body read error")
	}
}

func TestDataTugAndOAuthRepositories_EdgeBranches(t *testing.T) {
	ctx := context.Background()

	// DataTugRepositories: duplicate installation ID
	clientDupInstall := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/user/installations") {
				return jsonResponse(`{"total_count": 2, "installations": [
					{"id": 10, "app_id": ` + fmt.Sprint(DataTugGitHubAppID) + `, "suspended_at": null, "permissions": {"contents": "read"}},
					{"id": 10, "app_id": ` + fmt.Sprint(DataTugGitHubAppID) + `, "suspended_at": null, "permissions": {"contents": "read"}}
				]}`), nil
			}
			return jsonResponse(`{"total_count": 0, "repositories": []}`), nil
		})},
		accessToken: "tok",
	}
	if _, err := clientDupInstall.DataTugRepositories(ctx); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for duplicate installation ID, got %v", err)
	}

	// DataTugRepositories: invalid suspended_at date
	clientBadSuspended := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(`{"total_count": 1, "installations": [
				{"id": 10, "app_id": ` + fmt.Sprint(DataTugGitHubAppID) + `, "suspended_at": "not-a-date", "permissions": {"contents": "read"}}
			]}`), nil
		})},
		accessToken: "tok",
	}
	if _, err := clientBadSuspended.DataTugRepositories(ctx); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for bad suspended_at date, got %v", err)
	}

	// DataTugRepositories: userPermissions.Pull == false
	clientNoPull := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/user/installations/10/repositories") {
				return jsonResponse(`{"total_count": 1, "repositories": [
					{"id": 1, "node_id": "n1", "name": "r1", "full_name": "o1/r1", "default_branch": "main", "owner": {"login": "o1"}, "permissions": {"pull": false, "push": false, "admin": false}}
				]}`), nil
			}
			return jsonResponse(`{"total_count": 1, "installations": [
				{"id": 10, "app_id": ` + fmt.Sprint(DataTugGitHubAppID) + `, "suspended_at": null, "permissions": {"contents": "read"}}
			]}`), nil
		})},
		accessToken: "tok",
	}
	repos, err := clientNoPull.DataTugRepositories(ctx)
	if err != nil || len(repos) != 0 {
		t.Fatalf("expected 0 repos when pull is false, got %d, %v", len(repos), err)
	}

	// DataTugRepositories: duplicate repo ID
	clientDupRepoID := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/user/installations/10/repositories") {
				return jsonResponse(`{"total_count": 2, "repositories": [
					{"id": 1, "node_id": "n1", "name": "r1", "full_name": "o1/r1", "default_branch": "main", "owner": {"login": "o1"}, "permissions": {"pull": true, "push": false, "admin": false}},
					{"id": 1, "node_id": "n2", "name": "r2", "full_name": "o1/r2", "default_branch": "main", "owner": {"login": "o1"}, "permissions": {"pull": true, "push": false, "admin": false}}
				]}`), nil
			}
			return jsonResponse(`{"total_count": 1, "installations": [
				{"id": 10, "app_id": ` + fmt.Sprint(DataTugGitHubAppID) + `, "suspended_at": null, "permissions": {"contents": "read"}}
			]}`), nil
		})},
		accessToken: "tok",
	}
	if _, err := clientDupRepoID.DataTugRepositories(ctx); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for duplicate repo ID, got %v", err)
	}

	// DataTugRepositories: duplicate repo name
	clientDupRepoName := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "/user/installations/10/repositories") {
				return jsonResponse(`{"total_count": 2, "repositories": [
					{"id": 1, "node_id": "n1", "name": "r1", "full_name": "o1/r1", "default_branch": "main", "owner": {"login": "o1"}, "permissions": {"pull": true, "push": false, "admin": false}},
					{"id": 2, "node_id": "n2", "name": "r1", "full_name": "o1/r1", "default_branch": "main", "owner": {"login": "o1"}, "permissions": {"pull": true, "push": false, "admin": false}}
				]}`), nil
			}
			return jsonResponse(`{"total_count": 1, "installations": [
				{"id": 10, "app_id": ` + fmt.Sprint(DataTugGitHubAppID) + `, "suspended_at": null, "permissions": {"contents": "read"}}
			]}`), nil
		})},
		accessToken: "tok",
	}
	if _, err := clientDupRepoName.DataTugRepositories(ctx); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for duplicate repo name, got %v", err)
	}

	// listGitHubPages: totalCount changes between pages
	clientTotalCountChange := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.RawQuery, "page=1") {
				items := make([]map[string]any, 100)
				for i := range items {
					items[i] = map[string]any{"id": i + 1, "app_id": DataTugGitHubAppID, "suspended_at": nil, "permissions": map[string]string{"contents": "read"}}
				}
				raw, _ := json.Marshal(items)
				return jsonResponse(fmt.Sprintf(`{"total_count": 150, "installations": %s}`, string(raw))), nil
			}
			return jsonResponse(`{"total_count": 200, "installations": []}`), nil
		})},
		accessToken: "tok",
	}
	if _, err := clientTotalCountChange.DataTugRepositories(ctx); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied when totalCount changes, got %v", err)
	}

	// OAuthRepositories: pull permission false
	clientOAuthNoPull := &githubUserClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(`[{"id": 1, "node_id": "n1", "name": "r1", "full_name": "o1/r1", "default_branch": "main", "owner": {"login": "o1"}, "permissions": {"pull": false, "push": false, "admin": false}}]`), nil
		})},
		accessToken: "tok",
	}
	oauthRepos, err := clientOAuthNoPull.OAuthRepositories(ctx)
	if err != nil || len(oauthRepos) != 0 {
		t.Fatalf("expected 0 repos when pull is false, got %d, %v", len(oauthRepos), err)
	}
}

func TestScopedRepositoryAndProvider_AdditionalBranches(t *testing.T) {
	ctx := context.Background()

	// createCommitOnBranch: seen[change.Path] duplicate
	r := &AuthorizedGitHubRepository{repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"}}
	dupChanges := []GitHubFileChange{
		{Path: "file.txt", Content: []byte("c1")},
		{Path: "file.txt", Content: []byte("c2")},
	}
	if _, err := r.createCommitOnBranch(ctx, "main", strings.Repeat("a", 40), "msg", dupChanges); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for duplicate change path, got %v", err)
	}

	// createCommitOnBranch: delete change with non-empty content
	badDeleteChange := []GitHubFileChange{
		{Path: "file.txt", Delete: true, Content: []byte("cannot have content")},
	}
	if _, err := r.createCommitOnBranch(ctx, "main", strings.Repeat("a", 40), "msg", badDeleteChange); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for delete with content, got %v", err)
	}

	// createCommitOnBranch: valid delete change and graphQL response errors
	rGQLMock := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return jsonResponse(`{"errors": [{"message": "failed to commit"}]}`), nil
		})},
	}
	validDeleteChange := []GitHubFileChange{
		{Path: "file.txt", Delete: true},
	}
	if _, err := rGQLMock.createCommitOnBranch(ctx, "main", strings.Repeat("a", 40), "msg", validDeleteChange); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied when GraphQL returns errors, got %v", err)
	}

	// graphQL with unmarshalable variables
	if err := r.graphQL(ctx, "op", "query", map[string]any{"bad": make(chan int)}, &struct{}{}); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for unmarshalable variables, got %v", err)
	}

	// BeginProjectAuthorization on OAuthApp with empty scopes sets default
	store, _ := NewCredentialStore(sneatcoretesting.NewMemoryDB(), bytesOf(0x66, 32), nil, 0)
	ref := RepositoryRef{ID: 10, Owner: "o", Name: "r"}
	fakeApp := &oauthModeFakeApp{
		fakeOAuthApp: &fakeOAuthApp{
			actor: GitHubActor{ID: 1, Login: "alice"},
			repositories: []GitHubRepository{
				{ID: ref.ID, Owner: ref.Owner, Name: ref.Name, NodeID: "n1", Permissions: GitHubRepositoryPermissions{Pull: true, Push: true}},
			},
		},
		scopes: []string{"repo", "workflow"},
	}
	pOAuth := newProvider(store, fakeApp, nil, ProviderOptions{})
	pOAuth.mode, pOAuth.clientID = providerModeOAuthApp, "cid"

	authURL, err := pOAuth.BeginProjectAuthorization(ctx, "u1", "op-1", nil)
	if err != nil || !strings.Contains(authURL, "scope=repo+workflow") {
		t.Fatalf("expected default scopes in authURL, got %s, %v", authURL, err)
	}

	// CurrentActorScopes on GitHubApp mode
	pApp := newProvider(store, fakeApp, &fakeInstallation{}, ProviderOptions{})
	pApp.mode, pApp.clientID = providerModeGitHubApp, "cid"
	// Save valid token for u1 in GitHubApp mode
	_ = store.saveOAuthTokensMode(ctx, "u1", GitHubActor{ID: 1, Login: "alice"}, testTokens(time.Now().Add(time.Hour), time.Now().Add(24*time.Hour)), providerModeGitHubApp, "cid")
	actor, scopes, err := pApp.CurrentActorScopes(ctx, "u1")
	if err != nil || actor.ID != 1 || scopes != nil {
		t.Fatalf("expected actor without scopes on GitHubApp mode, got %+v, %v, %v", actor, scopes, err)
	}

	// AuthorizeRepositoryWithScopes unready error
	var nilP *Provider
	if _, err := nilP.AuthorizeRepositoryWithScopes(ctx, "u1", RepositoryRef{}, RepositoryRead, []string{"repo"}); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured for nil provider, got %v", err)
	}

	// AuthorizeRepositoryWithScopes on OAuthApp mode with valid scopes
	_ = store.saveOAuthTokensMode(ctx, "u1", GitHubActor{ID: 1, Login: "alice"}, testTokens(time.Now().Add(time.Hour), time.Now().Add(24*time.Hour)), providerModeOAuthApp, "cid")
	authRepo, err := pOAuth.AuthorizeRepositoryWithScopes(ctx, "u1", ref, RepositoryRead, []string{"repo"})
	if err != nil || authRepo == nil {
		t.Fatalf("unexpected error on AuthorizeRepositoryWithScopes: %v", err)
	}

	// setup_pr_api: githubJSON invalid method
	rWrite := &AuthorizedGitHubRepository{repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"}, permission: RepositoryWrite, client: &http.Client{}}
	if err := rWrite.githubJSON(ctx, "INVALID\x00METHOD", "/path", nil, nil, 200); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for invalid method, got %v", err)
	}

	// setup_pr_api: githubJSON target == nil with success
	rNilTarget := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		permission: RepositoryWrite,
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return jsonResponse("{}"), nil
		})},
	}
	if err := rNilTarget.githubJSON(ctx, http.MethodPost, "/path", map[string]string{"k": "v"}, nil, http.StatusOK); err != nil {
		t.Fatalf("expected nil error for target == nil: %v", err)
	}

	// setup_pr_api: githubJSON with decoder decode error
	rBadDecode := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		permission: RepositoryWrite,
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return jsonResponse("not valid json"), nil
		})},
	}
	var res map[string]any
	if err := rBadDecode.githubJSON(ctx, http.MethodGet, "/path", nil, &res, http.StatusOK); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for invalid JSON decode, got %v", err)
	}

	// setup_pr_api: CreatePullRequest error from githubJSON
	if _, err := rBadDecode.CreatePullRequest(ctx, "title", "body", "feat", "main"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied from CreatePullRequest on bad response, got %v", err)
	}

	// setup_pr_api: FindPullRequest error from validatePullRequest
	rBadPR := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			// PR with invalid state
			return jsonResponse(`[{"number": 1, "body": "marker text", "html_url": "https://github.com/o/r/pull/1", "state": "invalid-state", "head": {"ref": "feat", "sha": "111", "repo": {"id": 1}}, "base": {"ref": "main", "repo": {"id": 1}}}]`), nil
		})},
	}
	if _, err := rBadPR.FindPullRequest(ctx, "feat", "main", "marker"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied when validatePullRequest fails in FindPullRequest, got %v", err)
	}

	// setup_pr_api: DeleteBranchIfHead error from getRef
	rGetRefErr := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		permission: RepositoryWrite,
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp := jsonResponse("not found")
			resp.StatusCode = http.StatusNotFound
			return resp, nil
		})},
	}
	if err := rGetRefErr.DeleteBranchIfHead(ctx, "main", strings.Repeat("a", 40)); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied when getRef fails, got %v", err)
	}
}

type failingDB struct {
	dal.DB
	getErr    error
	setErr    error
	delErr    error
	insertErr error
	onTxGet   func(r record.Record)
}

func (f *failingDB) Get(ctx context.Context, r record.Record) error {
	if f.getErr != nil {
		return f.getErr
	}
	return f.DB.Get(ctx, r)
}

func (f *failingDB) RunReadwriteTransaction(ctx context.Context, fTx func(ctx context.Context, tx dal.ReadwriteTransaction) error, options ...dal.TransactionOption) error {
	return f.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return fTx(ctx, &failingTx{ReadwriteTransaction: tx, db: f})
	}, options...)
}

type failingTx struct {
	dal.ReadwriteTransaction
	db *failingDB
}

func (t *failingTx) Get(ctx context.Context, r record.Record) error {
	if t.db.getErr != nil {
		return t.db.getErr
	}
	err := t.ReadwriteTransaction.Get(ctx, r)
	if err == nil && t.db.onTxGet != nil {
		t.db.onTxGet(r)
	}
	return err
}

func (t *failingTx) Set(ctx context.Context, r record.Record) error {
	if t.db.setErr != nil {
		return t.db.setErr
	}
	return t.ReadwriteTransaction.Set(ctx, r)
}

func (t *failingTx) Delete(ctx context.Context, key *record.Key) error {
	if t.db.delErr != nil {
		return t.db.delErr
	}
	return t.ReadwriteTransaction.Delete(ctx, key)
}

func (t *failingTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	if t.db.insertErr != nil {
		return t.db.insertErr
	}
	return t.ReadwriteTransaction.Insert(ctx, r, options...)
}

func TestFailingDBAndStoreEdges(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	memDB := sneatcoretesting.NewMemoryDB()
	fDB := &failingDB{DB: memDB}

	store, err := NewCredentialStore(fDB, bytesOf(0x77, 32), func() time.Time { return now }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	// sealTokensModeBound with invalid tokens
	if _, err := store.sealTokensModeBound("u1", OAuthTokens{}, providerModeOAuthApp, "cid"); err == nil {
		t.Error("expected error for invalid tokens in sealTokensModeBound (oauth)")
	}
	if _, err := store.sealTokensModeBound("u1", OAuthTokens{}, providerModeGitHubApp, "cid"); err == nil {
		t.Error("expected error for invalid tokens in sealTokensModeBound (app)")
	}

	// consumeOAuthStateMode with delete error
	_ = store.saveOAuthStateMode(ctx, "u1", "st1", "ver1", RepositoryRef{}, now.Add(time.Hour), providerModeGitHubApp, "", nil, "")
	fDB.delErr = errors.New("delete failed")
	if _, _, _, _, err := store.consumeOAuthStateMode(ctx, "u1", "st1", providerModeGitHubApp, ""); err == nil {
		t.Error("expected error when tx.Delete fails in consumeOAuthStateMode")
	}
	fDB.delErr = nil

	// saveOAuthTokensMode with tx.Get error
	fDB.getErr = errors.New("tx get failed")
	tokens := testTokens(now.Add(time.Hour), now.Add(24*time.Hour))
	if err := store.saveOAuthTokensMode(ctx, "u1", GitHubActor{ID: 1, Login: "a"}, tokens, providerModeGitHubApp, "cid"); err == nil {
		t.Error("expected error when tx.Get fails in saveOAuthTokensMode")
	}
	fDB.getErr = nil

	// completeRefreshMode with tx.Get error
	fDB.getErr = errors.New("tx get failed")
	if err := store.completeRefreshMode(ctx, "u1", "att", 1, tokens, providerModeGitHubApp, "cid"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired when tx.Get fails in completeRefreshMode, got %v", err)
	}
	fDB.getErr = nil

	// requireReconnectMode with tx.Get error
	fDB.getErr = errors.New("tx get failed")
	store.requireReconnectMode(ctx, "u1", "att", 1, providerModeGitHubApp)
	fDB.getErr = nil

	// beginRefreshMode with tx.Set error
	_ = store.saveOAuthTokensMode(ctx, "u1", GitHubActor{ID: 1, Login: "a"}, tokens, providerModeGitHubApp, "cid")
	fDB.setErr = errors.New("tx set failed")
	if _, err := store.beginRefreshMode(ctx, "u1", 1, "att", providerModeGitHubApp); err == nil {
		t.Error("expected error when tx.Set fails in beginRefreshMode")
	}
	fDB.setErr = nil

	// loadCredentialsMode with s.db.Get error
	fDB.getErr = errors.New("db get failed")
	if _, err := store.loadCredentialsMode(ctx, "u1", providerModeGitHubApp, "cid"); err == nil {
		t.Error("expected error when db.Get fails in loadCredentialsMode")
	}
	fDB.getErr = nil

	// loadCredentialsMode with ProviderMode == "" and mode == providerModeOAuthApp
	_ = memDB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(credentialKeyFor("u-empty-mode", providerModeOAuthApp), &credentialRecord{
			ProviderMode: "",
		}))
	})
	if _, err := store.loadCredentialsMode(ctx, "u-empty-mode", providerModeOAuthApp, "cid"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired for empty ProviderMode in OAuthApp mode, got %v", err)
	}

	// loadCredentialsMode with envelope ClientID mismatch
	sealed, _ := store.tokenCipher.sealBound("u-bad-client", providerModeGitHubApp+"\x00cid", []byte(`{"access_token":"a","refresh_token":"r","access_expires_at":"`+now.Add(time.Hour).Format(time.RFC3339Nano)+`","refresh_expires_at":"`+now.Add(24*time.Hour).Format(time.RFC3339Nano)+`","provider_mode":"`+providerModeGitHubApp+`","client_id":"other-client"}`))
	_ = memDB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(credentialKeyFor("u-bad-client", providerModeGitHubApp), &credentialRecord{
			ProviderMode: providerModeGitHubApp,
			ClientID:     "cid",
			Token:        sealed,
		}))
	})
	if _, err := store.loadCredentialsMode(ctx, "u-bad-client", providerModeGitHubApp, "cid"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired for envelope ClientID mismatch, got %v", err)
	}

	// AuthorizeDataTugAppRepository with invalid PEM
	authorizer := &GitHubAppInstallationAuthorizer{
		appID:         DataTugGitHubAppID,
		privateKeyPEM: []byte("not-a-pem"),
		now:           time.Now,
	}
	if _, err := authorizer.AuthorizeDataTugAppRepository(ctx, RepositoryRef{ID: 1, Owner: "o", Name: "r"}); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for bad PEM in AuthorizeDataTugAppRepository, got %v", err)
	}
}

type nonScopedUserClient struct {
	actor        GitHubActor
	repositories []GitHubRepository
}

func (n nonScopedUserClient) CurrentUser(context.Context) (GitHubActor, error) {
	return n.actor, nil
}
func (n nonScopedUserClient) Repository(context.Context, RepositoryRef) (GitHubRepository, error) {
	if len(n.repositories) > 0 {
		return n.repositories[0], nil
	}
	return GitHubRepository{}, ErrGitHubRepositoryDenied
}
func (n nonScopedUserClient) RepositoryByName(context.Context, string, string) (GitHubRepository, error) {
	return GitHubRepository{}, nil
}
func (n nonScopedUserClient) DataTugRepositories(context.Context) ([]GitHubRepository, error) {
	return nil, errors.New("datatug repos failed")
}
func (n nonScopedUserClient) OAuthRepositories(context.Context) ([]GitHubRepository, error) {
	return nil, errors.New("oauth repos failed")
}

type customMockApp struct {
	fakeOAuthApp
	client repositoryUserClient
}

func (a *customMockApp) UserClient(OAuthTokens) repositoryUserClient {
	return a.client
}

func TestProviderEdgesAndAccessTokens(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	memDB := sneatcoretesting.NewMemoryDB()
	store, _ := NewCredentialStore(memDB, bytesOf(0x88, 32), func() time.Time { return now }, time.Minute)

	ref := RepositoryRef{ID: 10, Owner: "o", Name: "r"}
	repo := GitHubRepository{ID: ref.ID, Owner: ref.Owner, Name: ref.Name, NodeID: "n1", Permissions: GitHubRepositoryPermissions{Pull: true, Push: true}}
	fakeApp := &oauthModeFakeApp{
		fakeOAuthApp: &fakeOAuthApp{
			actor:        GitHubActor{ID: 1, Login: "alice"},
			repositories: []GitHubRepository{repo},
		},
		scopes: []string{"repo", "workflow"},
	}

	pOAuth := newProvider(store, fakeApp, nil, ProviderOptions{Now: func() time.Time { return now }})
	pOAuth.mode, pOAuth.clientID = providerModeOAuthApp, "cid"

	// beginAuthorization validation
	if _, err := pOAuth.beginAuthorization(ctx, "", ref, nil, ""); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing for empty firebaseUID, got %v", err)
	}
	if _, err := pOAuth.beginAuthorization(ctx, "u1", RepositoryRef{ID: 1, Owner: "invalid/owner", Name: "r"}, nil, ""); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for invalid repo, got %v", err)
	}

	// completeAuthorization validation
	var nilP *Provider
	if err := nilP.CompleteAuthorization(ctx, "u1", "st", "code"); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured for nil provider, got %v", err)
	}

	// Save OAuth state with operationID
	_ = store.saveOAuthStateMode(ctx, "u1", "state-123", "ver-123", ref, now.Add(time.Hour), providerModeOAuthApp, "cid", []string{"repo"}, "op-expected")
	// completeAuthorization with operationID mismatch
	if err := pOAuth.CompleteProjectAuthorization(ctx, "u1", "state-123", "code", "op-wrong"); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Errorf("expected ErrOAuthStateInvalid for operationID mismatch, got %v", err)
	}

	// completeAuthorization when userClient does NOT implement scopedRepositoryUserClient
	_ = store.saveOAuthStateMode(ctx, "u1", "state-456", "ver-456", ref, now.Add(time.Hour), providerModeOAuthApp, "cid", []string{"repo"}, "")
	appNonScoped := &customMockApp{
		client: nonScopedUserClient{actor: GitHubActor{ID: 1, Login: "alice"}, repositories: []GitHubRepository{repo}},
	}
	pNonScoped := newProvider(store, appNonScoped, nil, ProviderOptions{Now: func() time.Time { return now }})
	pNonScoped.mode, pNonScoped.clientID = providerModeOAuthApp, "cid"
	if err := pNonScoped.CompleteAuthorization(ctx, "u1", "state-456", "code"); !errors.Is(err, ErrGitHubScopesDenied) {
		t.Errorf("expected ErrGitHubScopesDenied when userClient is not scopedRepositoryUserClient, got %v", err)
	}

	// CurrentActorScopes: empty uid
	if _, _, err := pOAuth.CurrentActorScopes(ctx, ""); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing for empty uid, got %v", err)
	}
	// CurrentActorScopes: nil provider
	if _, _, err := nilP.CurrentActorScopes(ctx, "u1"); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured for nil provider, got %v", err)
	}
	// CurrentActorScopes: missing credential
	if _, _, err := pOAuth.CurrentActorScopes(ctx, "u-none"); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing, got %v", err)
	}
	// CurrentActorScopes: userClient not scopedRepositoryUserClient
	_ = store.saveOAuthTokensMode(ctx, "u-non-scoped", GitHubActor{ID: 1, Login: "alice"}, testTokens(now.Add(time.Hour), now.Add(24*time.Hour)), providerModeOAuthApp, "cid")
	if _, _, err := pNonScoped.CurrentActorScopes(ctx, "u-non-scoped"); !errors.Is(err, ErrGitHubScopesDenied) {
		t.Errorf("expected ErrGitHubScopesDenied when userClient is not scoped, got %v", err)
	}
	// CurrentActorScopes: freshActor.ID != actor.ID
	appMismatchedActor := &oauthModeFakeApp{
		fakeOAuthApp: &fakeOAuthApp{actor: GitHubActor{ID: 999, Login: "alice"}},
		scopes:       []string{"repo"},
	}
	pMismatched := newProvider(store, appMismatchedActor, nil, ProviderOptions{Now: func() time.Time { return now }})
	pMismatched.mode, pMismatched.clientID = providerModeOAuthApp, "cid"
	if _, _, err := pMismatched.CurrentActorScopes(ctx, "u-non-scoped"); !errors.Is(err, ErrGitHubActorMismatch) {
		t.Errorf("expected ErrGitHubActorMismatch for actor ID mismatch, got %v", err)
	}

	// ListRepositories: empty uid
	if _, err := pOAuth.ListRepositories(ctx, ""); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing, got %v", err)
	}
	// ListRepositories: nil provider
	if _, err := nilP.ListRepositories(ctx, "u1"); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured, got %v", err)
	}
	// ListRepositories: OAuthRepositories error
	if _, err := pNonScoped.ListRepositories(ctx, "u-non-scoped"); err == nil {
		t.Error("expected error when OAuthRepositories fails in ListRepositories")
	}

	// ListRepositories on GitHubApp mode where DataTugRepositories fails
	pAppFail := newProvider(store, appNonScoped, &fakeInstallation{}, ProviderOptions{Now: func() time.Time { return now }})
	pAppFail.mode, pAppFail.clientID = providerModeGitHubApp, "cid"
	_ = store.saveOAuthTokensMode(ctx, "u-app-fail", GitHubActor{ID: 1, Login: "alice"}, testTokens(now.Add(time.Hour), now.Add(24*time.Hour)), providerModeGitHubApp, "cid")
	if _, err := pAppFail.ListRepositories(ctx, "u-app-fail"); err == nil {
		t.Error("expected error when DataTugRepositories fails in ListRepositories")
	}

	// ResolveRepositoryByName: empty uid
	if _, err := pOAuth.ResolveRepositoryByName(ctx, "", "o", "r"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied, got %v", err)
	}
	// ResolveRepositoryByName: nil provider
	if _, err := nilP.ResolveRepositoryByName(ctx, "u1", "o", "r"); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured, got %v", err)
	}

	// AuthorizeRepositoryWithScopes: accessTokens fails
	if _, err := pOAuth.AuthorizeRepositoryWithScopes(ctx, "u-missing", ref, RepositoryRead, []string{"repo"}); !errors.Is(err, ErrCredentialMissing) {
		t.Errorf("expected ErrCredentialMissing, got %v", err)
	}
	// AuthorizeRepositoryWithScopes: userClient not scopedRepositoryUserClient
	if _, err := pNonScoped.AuthorizeRepositoryWithScopes(ctx, "u-non-scoped", ref, RepositoryRead, []string{"repo"}); !errors.Is(err, ErrGitHubScopesDenied) {
		t.Errorf("expected ErrGitHubScopesDenied, got %v", err)
	}

	// accessTokens with non-expiring OAuthApp token
	nonExpTokens, _ := newOAuthAppTokens("non-exp-tok", "", time.Time{}, time.Time{})
	_ = store.saveOAuthTokensMode(ctx, "u-non-exp", GitHubActor{ID: 1, Login: "alice"}, nonExpTokens, providerModeOAuthApp, "cid")
	snap, tok, err := pOAuth.accessTokens(ctx, "u-non-exp")
	if err != nil || tok.accessToken != "non-exp-tok" || !snap.Tokens.accessExpiresAt.IsZero() {
		t.Fatalf("expected non-expiring token returned, got %+v, %v", tok, err)
	}

	// accessTokens when completeRefreshMode fails -> requireReconnect
	// Store expiring token that needs refresh
	_ = store.saveOAuthTokensMode(ctx, "u-refresh-fail", GitHubActor{ID: 1, Login: "alice"}, testTokens(now.Add(time.Minute), now.Add(24*time.Hour)), providerModeOAuthApp, "cid")
	// Make refresh return tokens that fail validateOAuthApp (e.g. empty access token)
	appBadRefresh := &fakeOAuthApp{
		actor: GitHubActor{ID: 1, Login: "alice"},
	}
	pBadRefresh := newProvider(store, appBadRefresh, nil, ProviderOptions{Now: func() time.Time { return now }, RefreshSkew: 2 * time.Minute})
	pBadRefresh.mode, pBadRefresh.clientID = providerModeOAuthApp, "cid"
	if _, _, err := pBadRefresh.accessTokens(ctx, "u-refresh-fail"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired when refresh returns invalid tokens, got %v", err)
	}

	// listBranches: getJSON failure
	rFailBranches := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		permission: RepositoryRead,
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp := jsonResponse("error")
			resp.StatusCode = http.StatusInternalServerError
			return resp, nil
		})},
	}
	if _, err := rFailBranches.listBranches(ctx); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied when getJSON fails in listBranches, got %v", err)
	}

	// FindPullRequest: githubJSON failure
	if _, err := rFailBranches.FindPullRequest(ctx, "feat", "main", "marker"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied when githubJSON fails in FindPullRequest, got %v", err)
	}

	// githubJSON: doWithoutRedirects transport failure
	rTransportFail := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		permission: RepositoryWrite,
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return nil, errors.New("network failure")
		})},
	}
	if err := rTransportFail.githubJSON(ctx, http.MethodPost, "/git/refs", map[string]string{"ref": "r"}, nil, http.StatusCreated); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied when transport fails in githubJSON, got %v", err)
	}

	// githubJSON: io.Copy error when target == nil
	rCopyFail := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		permission: RepositoryWrite,
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: readErrBody{}}, nil
		})},
	}
	if err := rCopyFail.githubJSON(ctx, http.MethodPost, "/git/refs", map[string]string{"ref": "r"}, nil, http.StatusOK); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied when io.Copy fails in githubJSON, got %v", err)
	}
}

func jsonValResponse(v any) *http.Response {
	b, _ := json.Marshal(v)
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(b))}
}

type countFailReader struct {
	count  int
	failAt int
	err    error
}

func (c *countFailReader) Read(p []byte) (int, error) {
	c.count++
	if c.count == c.failAt {
		return 0, c.err
	}
	return rand.Reader.Read(p)
}

type mismatchActorClient struct {
	actor      GitHubActor
	scopeActor GitHubActor
	scopeErr   error
	scopes     []string
}

func (m mismatchActorClient) CurrentUser(context.Context) (GitHubActor, error) {
	return m.actor, nil
}
func (m mismatchActorClient) CurrentUserScopes(context.Context) (GitHubActor, []string, error) {
	if m.scopeErr != nil {
		return GitHubActor{}, nil, m.scopeErr
	}
	return m.scopeActor, m.scopes, nil
}
func (m mismatchActorClient) Repository(context.Context, RepositoryRef) (GitHubRepository, error) {
	return GitHubRepository{}, nil
}
func (m mismatchActorClient) RepositoryByName(context.Context, string, string) (GitHubRepository, error) {
	return GitHubRepository{}, nil
}
func (m mismatchActorClient) DataTugRepositories(context.Context) ([]GitHubRepository, error) {
	return nil, nil
}

type customAppWithClient struct {
	fakeOAuthApp
	client repositoryUserClient
}

func (a *customAppWithClient) UserClient(OAuthTokens) repositoryUserClient {
	return a.client
}

func TestCoverageRemainingEdges_All(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	memDB := sneatcoretesting.NewMemoryDB()
	store, err := NewCredentialStore(memDB, bytesOf(0x99, 32), func() time.Time { return now }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	validTokens, err := newOAuthTokens("access-tok", "refresh-tok", now.Add(time.Hour), now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	// 1. scoped_repository: listBranches page loop ends & graphQL marshal failure
	origMaxPages := maxGitHubPages
	maxGitHubPages = 1
	defer func() { maxGitHubPages = origMaxPages }()

	branches100 := make([]map[string]any, 100)
	for i := 0; i < 100; i++ {
		branches100[i] = map[string]any{
			"name":   fmt.Sprintf("br-%d", i),
			"commit": map[string]string{"sha": strings.Repeat("a", 40)},
		}
	}
	rBranches100 := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		permission: RepositoryRead,
		client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return jsonValResponse(branches100), nil
		})},
	}
	if _, err := rBranches100.listBranches(ctx); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied when maxGitHubPages reached in listBranches, got %v", err)
	}

	rGraphQL := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 1, Owner: "o", Name: "r"},
		permission: RepositoryRead,
		client:     &http.Client{},
	}
	var target any
	if err := rGraphQL.graphQL(ctx, "op", "query", map[string]any{"bad": make(chan int)}, &target); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied on json.Marshal failure in graphQL, got %v", err)
	}

	// 2. installation_authorizer: AuthorizeDataTugAppRepository nil context
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)})
	authInst, err := newGitHubAppInstallationAuthorizer(DataTugGitHubAppID, rsaPEM, nil, "https://api.github.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	var nilCtx context.Context
	if _, err := authInst.AuthorizeDataTugAppRepository(nilCtx, RepositoryRef{ID: 1, Owner: "o", Name: "r"}); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for nil context, got %v", err)
	}

	// 3. github_app_client: CurrentUserScopes, Repository, RepositoryByName, duplicate install, inventory overflow, oauth all pages, listGitHubPages
	uClient := &githubUserClient{accessToken: "tok", client: http.DefaultClient}
	if _, _, err := uClient.CurrentUserScopes(nilCtx); !errors.Is(err, ErrGitHubActorMismatch) {
		t.Errorf("expected ErrGitHubActorMismatch for nil context in CurrentUserScopes, got %v", err)
	}

	uClientErr := &githubUserClient{accessToken: "tok", client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("network error")
	})}}
	if _, _, err := uClientErr.CurrentUserScopes(ctx); !errors.Is(err, ErrGitHubActorMismatch) {
		t.Errorf("expected ErrGitHubActorMismatch for transport error in CurrentUserScopes, got %v", err)
	}
	if _, err := uClientErr.Repository(ctx, RepositoryRef{ID: 1, Owner: "o", Name: "r"}); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied on get error in Repository, got %v", err)
	}
	if _, err := uClientErr.RepositoryByName(ctx, "o", "r"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied on get error in RepositoryByName, got %v", err)
	}

	uClientDupInstall := &githubUserClient{accessToken: "tok", client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonValResponse(map[string]any{
			"total_count": 2,
			"installations": []map[string]any{
				{"id": 123, "app_id": int64(999), "suspended_at": nil},
				{"id": 123, "app_id": int64(999), "suspended_at": nil},
			},
		}), nil
	})}}
	if _, err := uClientDupInstall.DataTugRepositories(ctx); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for duplicate installation ID, got %v", err)
	}

	origInvPages := maxGitHubInventoryPages
	origInvItems := maxGitHubInventoryItems
	maxGitHubInventoryPages = 1
	maxGitHubInventoryItems = 100
	defer func() {
		maxGitHubInventoryPages = origInvPages
		maxGitHubInventoryItems = origInvItems
	}()

	repos60 := make([]map[string]any, 60)
	for i := 0; i < 60; i++ {
		pull, push, admin := true, false, false
		branch := "main"
		repos60[i] = map[string]any{
			"id": int64(1000 + i), "node_id": fmt.Sprintf("node-%d", i),
			"name": fmt.Sprintf("repo-%d", i), "full_name": fmt.Sprintf("owner/repo-%d", i),
			"default_branch": &branch,
			"owner":          map[string]any{"login": "owner"},
			"permissions":    map[string]any{"pull": &pull, "push": &push, "admin": &admin},
		}
	}
	uClientOverflow := &githubUserClient{accessToken: "tok", client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/user/installations" {
			return jsonValResponse(map[string]any{
				"total_count": 2,
				"installations": []map[string]any{
					{"id": 101, "app_id": DataTugGitHubAppID, "suspended_at": nil, "permissions": map[string]string{"contents": "read"}},
					{"id": 102, "app_id": DataTugGitHubAppID, "suspended_at": nil, "permissions": map[string]string{"contents": "read"}},
				},
			}), nil
		}
		return jsonValResponse(map[string]any{
			"total_count":  60,
			"repositories": repos60,
		}), nil
	})}}
	if _, err := uClientOverflow.DataTugRepositories(ctx); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for inventory overflow, got %v", err)
	}

	repos100 := make([]map[string]any, 100)
	for i := 0; i < 100; i++ {
		pull, push, admin := true, false, false
		branch := "main"
		repos100[i] = map[string]any{
			"id": int64(2000 + i), "node_id": fmt.Sprintf("node-oauth-%d", i),
			"name": fmt.Sprintf("repo-%d", i), "full_name": fmt.Sprintf("owner/repo-%d", i),
			"default_branch": &branch,
			"owner":          map[string]any{"login": "owner"},
			"permissions":    map[string]any{"pull": &pull, "push": &push, "admin": &admin},
		}
	}
	uClientOAuth100 := &githubUserClient{accessToken: "tok", client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonValResponse(repos100), nil
	})}}
	if _, err := uClientOAuth100.OAuthRepositories(ctx); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied when OAuthRepositories finishes all pages, got %v", err)
	}

	maxGitHubInventoryPages = 2
	maxGitHubInventoryItems = 200
	pageCallCount := 0
	uClientMismatchedTotal := &githubUserClient{accessToken: "tok", client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		pageCallCount++
		tc := 200
		if pageCallCount > 1 {
			tc = 199
		}
		return jsonValResponse(map[string]any{
			"total_count":  tc,
			"repositories": repos100,
		}), nil
	})}}
	if _, err := listGitHubPages[map[string]any](ctx, uClientMismatchedTotal, "/dummy", "repositories"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied for mismatched totalCount, got %v", err)
	}

	maxGitHubInventoryPages = 1
	maxGitHubInventoryItems = 200
	uClientMaxPages := &githubUserClient{accessToken: "tok", client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonValResponse(map[string]any{
			"total_count":  200,
			"repositories": repos100,
		}), nil
	})}}
	if _, err := listGitHubPages[map[string]any](ctx, uClientMaxPages, "/dummy", "repositories"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied when listGitHubPages hits max pages, got %v", err)
	}

	// 4. credential_store: seal errors via randReader & lease expired tx.Set error
	origRand := randReader
	defer func() { randReader = origRand }()

	randReader = errReader{}
	if err := store.saveOAuthStateMode(ctx, "u1", "state", "ver", RepositoryRef{}, now.Add(time.Hour), providerModeGitHubApp, "", nil, ""); err == nil {
		t.Error("expected error from saveOAuthStateMode when randReader fails")
	}
	if err := store.saveOAuthTokensMode(ctx, "u1", GitHubActor{ID: 1, Login: "l"}, validTokens, providerModeGitHubApp, ""); err == nil {
		t.Error("expected error from saveOAuthTokensMode when randReader fails")
	}
	if err := store.completeRefreshMode(ctx, "u1", "att", 1, validTokens, providerModeGitHubApp, ""); err == nil {
		t.Error("expected error from completeRefreshMode when randReader fails")
	}
	randReader = origRand

	fdb := &failingDB{DB: sneatcoretesting.NewMemoryDB()}
	storeFailing, err := NewCredentialStore(fdb, bytesOf(0x55, 32), func() time.Time { return now }, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if err := storeFailing.saveOAuthTokensMode(ctx, "u-lease", GitHubActor{ID: 1, Login: "l"}, validTokens, providerModeGitHubApp, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := storeFailing.beginRefreshMode(ctx, "u-lease", 1, "att1", providerModeGitHubApp); err != nil {
		t.Fatal(err)
	}
	// Advance clock beyond refreshLease
	storeFailing.now = func() time.Time { return now.Add(time.Second) }
	fdb.setErr = errors.New("db set failed")
	if _, err := storeFailing.beginRefreshMode(ctx, "u-lease", 1, "att2", providerModeGitHubApp); err == nil {
		t.Error("expected error from beginRefreshMode when tx.Set fails during reconnect transition")
	}
	fdb.setErr = nil

	// 5. provider: randomURLToken fail in beginAuthorization, saveOAuthStateMode fail, completeAuthorization fail,
	//    actor mismatch in CurrentActorScopes, accessTokens errors, non-oauthRepositoryLister
	appClient, _ := NewGitHubAppClient(GitHubAppConfig{AppID: DataTugGitHubAppID, ClientID: "cid", ClientSecret: "sec", CallbackURL: "https://example.com/cb"}, nil)
	prov := newProvider(store, appClient, nil, ProviderOptions{Now: func() time.Time { return now }})
	prov.mode, prov.clientID = providerModeGitHubApp, "cid"
	prov.installation = authInst

	// Fail on 1st read in beginAuthorization
	randReader = &countFailReader{failAt: 1, err: errors.New("rand 1")}
	if _, err := prov.beginAuthorization(ctx, "u-rand", RepositoryRef{}, nil, ""); err == nil {
		t.Error("expected error when 1st randomURLToken fails")
	}
	// Fail on 2nd read in beginAuthorization
	randReader = &countFailReader{failAt: 2, err: errors.New("rand 2")}
	if _, err := prov.beginAuthorization(ctx, "u-rand", RepositoryRef{}, nil, ""); err == nil {
		t.Error("expected error when 2nd randomURLToken fails")
	}
	randReader = origRand

	fdbInsert := &failingDB{DB: sneatcoretesting.NewMemoryDB(), insertErr: errors.New("insert failed")}
	storeInsertFail, _ := NewCredentialStore(fdbInsert, bytesOf(0x55, 32), func() time.Time { return now }, 0)
	provInsertFail := newProvider(storeInsertFail, appClient, nil, ProviderOptions{Now: func() time.Time { return now }})
	provInsertFail.mode, provInsertFail.clientID = providerModeGitHubApp, "cid"
	provInsertFail.installation = authInst
	if _, err := provInsertFail.beginAuthorization(ctx, "u-insert", RepositoryRef{}, nil, ""); err == nil {
		t.Error("expected error in beginAuthorization when saveOAuthStateMode fails")
	}

	fakeAppSuccess := &fakeOAuthApp{
		actor:   GitHubActor{ID: 1, Login: "l"},
		rotated: validTokens,
	}

	// completeAuthorization when saveOAuthTokensMode fails
	verifier := "verifier-test-123456789012345678901234"
	state := "state-test"
	if err := store.saveOAuthStateMode(ctx, "u-auth-fail", state, verifier, RepositoryRef{}, now.Add(time.Hour), providerModeGitHubApp, "cid", nil, ""); err != nil {
		t.Fatal(err)
	}
	provAuthFail := newProvider(store, fakeAppSuccess, nil, ProviderOptions{Now: func() time.Time { return now }})
	provAuthFail.mode, provAuthFail.clientID = providerModeGitHubApp, "cid"
	provAuthFail.installation = authInst
	randReader = errReader{}
	if err := provAuthFail.completeAuthorization(ctx, "u-auth-fail", state, "code", ""); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired when saveOAuthTokensMode fails in completeAuthorization, got %v", err)
	}
	randReader = origRand

	// CurrentActorScopes: actor ID mismatch and scopeErr != nil
	mismatchClient := &mismatchActorClient{
		actor:      GitHubActor{ID: 1, Login: "user1"},
		scopeActor: GitHubActor{ID: 2, Login: "user2"},
		scopes:     []string{"repo"},
	}
	provOAuth := newProvider(store, &customAppWithClient{client: mismatchClient}, nil, ProviderOptions{Now: func() time.Time { return now }})
	provOAuth.mode, provOAuth.clientID = providerModeOAuthApp, "oauth-cid"
	if err := store.saveOAuthTokensMode(ctx, "u-actor-mismatch", GitHubActor{ID: 1, Login: "user1"}, validTokens, providerModeOAuthApp, "oauth-cid"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := provOAuth.CurrentActorScopes(ctx, "u-actor-mismatch"); !errors.Is(err, ErrGitHubActorMismatch) {
		t.Errorf("expected ErrGitHubActorMismatch for actor mismatch in CurrentActorScopes, got %v", err)
	}
	mismatchClient.scopeActor = GitHubActor{ID: 1, Login: "user1"}
	mismatchClient.scopeErr = errors.New("scopes error")
	if _, _, err := provOAuth.CurrentActorScopes(ctx, "u-actor-mismatch"); !errors.Is(err, ErrGitHubActorMismatch) {
		t.Errorf("expected ErrGitHubActorMismatch on scopeErr in CurrentActorScopes, got %v", err)
	}

	// ListRepositories & ResolveRepositoryByName: nonexistent user accessTokens error
	if _, err := prov.ListRepositories(ctx, "u-nonexistent"); err == nil {
		t.Error("expected error in ListRepositories for nonexistent user")
	}
	if _, err := prov.ResolveRepositoryByName(ctx, "u-nonexistent", "owner", "name"); err == nil {
		t.Error("expected error in ResolveRepositoryByName for nonexistent user")
	}

	// ListRepositories: client not implementing oauthRepositoryLister
	mismatchClient.scopeErr = nil
	if _, err := provOAuth.ListRepositories(ctx, "u-actor-mismatch"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Errorf("expected ErrGitHubRepositoryDenied when client does not implement oauthRepositoryLister, got %v", err)
	}

	// 6. accessTokens branches: randomURLToken error, ErrCredentialChanged, ErrRefreshInProgress, beginErr, completeRefreshMode error
	expiringTokens, err := newOAuthTokens("access-exp", "refresh-valid", now.Add(time.Minute), now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	fdbCoord := &failingDB{DB: sneatcoretesting.NewMemoryDB()}
	storeCoord, err := NewCredentialStore(fdbCoord, bytesOf(0x77, 32), func() time.Time { return now }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	fakeRotatingApp := &hookRefreshApp{
		fakeOAuthApp: fakeOAuthApp{
			actor:   GitHubActor{ID: 1, Login: "l"},
			rotated: validTokens,
		},
	}
	pCoord := newProvider(storeCoord, fakeRotatingApp, nil, ProviderOptions{
		Now:                 func() time.Time { return now },
		RefreshSkew:         2 * time.Minute,
		RefreshPollInterval: time.Millisecond,
		RefreshWaitLimit:    50 * time.Millisecond,
	})
	pCoord.mode, pCoord.clientID = providerModeGitHubApp, ""
	pCoord.installation = authInst

	// 6a: randomURLToken failure in accessTokens (line 702)
	_ = storeCoord.saveOAuthTokensMode(ctx, "u-refresh-rand", GitHubActor{ID: 1, Login: "l"}, expiringTokens, providerModeGitHubApp, "")
	randReader = errReader{}
	if _, _, err := pCoord.accessTokens(ctx, "u-refresh-rand"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired when randomURLToken fails in accessTokens, got %v", err)
	}
	randReader = origRand

	// 6b: ErrCredentialChanged retry (line 706)
	_ = storeCoord.saveOAuthTokensMode(ctx, "u-refresh-changed", GitHubActor{ID: 1, Login: "l"}, expiringTokens, providerModeGitHubApp, "")
	callCount := 0
	fdbCoord.onTxGet = func(r record.Record) {
		callCount++
		if callCount == 1 {
			if rec, ok := r.Data().(*credentialRecord); ok {
				rec.Revision = 999
			}
		}
	}
	if _, _, err := pCoord.accessTokens(ctx, "u-refresh-changed"); err != nil {
		t.Errorf("expected accessTokens to succeed after revision retry, got %v", err)
	}
	fdbCoord.onTxGet = nil

	// 6c: ErrRefreshInProgress wait with canceled context (lines 709-710)
	_ = storeCoord.saveOAuthTokensMode(ctx, "u-refresh-busy-canceled", GitHubActor{ID: 1, Login: "l"}, expiringTokens, providerModeGitHubApp, "")
	fdbCoord.onTxGet = func(r record.Record) {
		if rec, ok := r.Data().(*credentialRecord); ok {
			rec.RefreshState = refreshStatePending
			rec.RefreshStartedAt = now
		}
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := pCoord.accessTokens(canceledCtx, "u-refresh-busy-canceled"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired, got %v", err)
	}
	fdbCoord.onTxGet = nil

	// 6d: ErrRefreshInProgress wait and continue (line 712)
	_ = storeCoord.saveOAuthTokensMode(ctx, "u-refresh-busy-wait", GitHubActor{ID: 1, Login: "l"}, expiringTokens, providerModeGitHubApp, "")
	busyCalls := 0
	fdbCoord.onTxGet = func(r record.Record) {
		busyCalls++
		if busyCalls == 1 {
			if rec, ok := r.Data().(*credentialRecord); ok {
				rec.RefreshState = refreshStatePending
				rec.RefreshStartedAt = now
			}
		}
	}
	if _, _, err := pCoord.accessTokens(ctx, "u-refresh-busy-wait"); err != nil {
		t.Errorf("expected accessTokens to succeed after busy wait, got %v", err)
	}
	fdbCoord.onTxGet = nil

	// 6e: beginErr != nil (line 715)
	_ = storeCoord.saveOAuthTokensMode(ctx, "u-refresh-begin-err", GitHubActor{ID: 1, Login: "l"}, expiringTokens, providerModeGitHubApp, "")
	fdbCoord.setErr = errors.New("begin fail")
	if _, _, err := pCoord.accessTokens(ctx, "u-refresh-begin-err"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired on beginErr, got %v", err)
	}
	fdbCoord.setErr = nil

	// 6f: completeRefreshMode failure in accessTokens (lines 723-725)
	_ = storeCoord.saveOAuthTokensMode(ctx, "u-refresh-complete-err", GitHubActor{ID: 1, Login: "l"}, expiringTokens, providerModeGitHubApp, "")
	fakeRotatingApp.onRefresh = func() {
		fdbCoord.setErr = errors.New("complete fail")
	}
	if _, _, err := pCoord.accessTokens(ctx, "u-refresh-complete-err"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Errorf("expected ErrReauthorizationRequired when completeRefreshMode fails, got %v", err)
	}
	fdbCoord.setErr = nil
	fakeRotatingApp.onRefresh = nil
}

type hookRefreshApp struct {
	fakeOAuthApp
	onRefresh func()
}

func (h *hookRefreshApp) Refresh(ctx context.Context, token string) (OAuthTokens, error) {
	if h.onRefresh != nil {
		h.onRefresh()
	}
	return h.fakeOAuthApp.Refresh(ctx, token)
}

func TestRemainingCoverage_FourLines(t *testing.T) {
	ctx := context.Background()

	// 1. CurrentUserScopes ReadAll error (line 263)
	brokenClient := &githubUserClient{
		client: &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(iotest.ErrReader(errors.New("broken read"))),
				}, nil
			}),
		},
		accessToken: "test-token",
	}
	if _, _, err := brokenClient.CurrentUserScopes(ctx); err == nil {
		t.Fatal("expected error from CurrentUserScopes")
	}

	ref := GitHubRepository{Owner: "owner", Name: "repo"}

	// 2. getCommit getJSON error (line 83)
	serverErrClient := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"message":"server error"}`)),
			}, nil
		}),
	}
	repoRead := &AuthorizedGitHubRepository{
		repository: ref,
		permission: RepositoryRead,
		client:     serverErrClient,
	}
	if _, err := repoRead.getCommit(ctx, "0123456789abcdef0123456789abcdef01234567"); err == nil {
		t.Fatal("expected error from getCommit")
	}

	// 3. getTree getJSON error (line 114)
	if _, err := repoRead.getTree(ctx, "0123456789abcdef0123456789abcdef01234567"); err == nil {
		t.Fatal("expected error from getTree")
	}

	// 4. createCommitOnBranch graphQL error (line 194)
	repoWrite := &AuthorizedGitHubRepository{
		repository: ref,
		permission: RepositoryWrite,
		client:     serverErrClient,
	}
	changes := []GitHubFileChange{
		{Path: "file.txt", Content: []byte("hello")},
	}
	if _, err := repoWrite.createCommitOnBranch(ctx, "main", "0123456789abcdef0123456789abcdef01234567", "commit message", changes); err == nil {
		t.Fatal("expected error from createCommitOnBranch")
	}
}
