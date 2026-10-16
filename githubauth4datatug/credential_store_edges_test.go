// Copyright 2026 https://datatug.io/

package githubauth4datatug

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestCredentialStoreRejectsInvalidInputsAndExpiredState(t *testing.T) {
	ctx := context.Background()
	if _, err := NewCredentialStore(nil, bytesOf(1, 32), nil, time.Second); err == nil {
		t.Fatal("NewCredentialStore() accepted nil database")
	}
	if _, err := NewCredentialStore(sneatcoretesting.NewMemoryDB(), bytesOf(1, 31), nil, time.Second); err == nil {
		t.Fatal("NewCredentialStore() accepted malformed crypto root")
	}
	if _, err := newCredentialCipher(bytesOf(1, 31), credentialCipherPurpose); err == nil {
		t.Fatal("newCredentialCipher() accepted malformed crypto root")
	}
	validExpiry := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	if _, err := newOAuthTokens("access", "refresh", validExpiry, validExpiry); err == nil {
		t.Fatal("newOAuthTokens() accepted refresh credentials expiring before the access credential")
	}
	now := validExpiry
	db := sneatcoretesting.NewMemoryDB()
	store, err := NewCredentialStore(db, bytesOf(0x71, 32), func() time.Time { return now }, 0)
	if err != nil || store.refreshLease <= 0 {
		t.Fatalf("NewCredentialStore() default lease = %v, %v", store, err)
	}
	if _, err = store.tokenCipher.seal("", []byte("token")); err == nil {
		t.Fatal("seal() accepted empty actor")
	}
	if _, err = store.tokenCipher.seal("actor", nil); err == nil {
		t.Fatal("seal() accepted empty plaintext")
	}
	if _, err = store.tokenCipher.open("actor", sealedValue{Nonce: []byte{1}, Ciphertext: []byte{1}}); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("open() malformed ciphertext error = %v", err)
	}
	if err = store.saveOAuthState(ctx, "actor", "", "verifier", RepositoryRef{}, now.Add(time.Minute)); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Fatalf("saveOAuthState() empty state error = %v", err)
	}
	if err = store.saveOAuthState(ctx, "actor", "expired-state", "verifier", RepositoryRef{}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if _, _, err = store.consumeOAuthState(ctx, "actor", "expired-state"); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Fatalf("consumeOAuthState() expired state error = %v", err)
	}
	if _, _, err = store.consumeOAuthState(ctx, "actor", "missing-state"); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Fatalf("consumeOAuthState() missing state error = %v", err)
	}
}

func TestCredentialStoreRefreshLeaseAndCredentialCorruptionFailClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	db := sneatcoretesting.NewMemoryDB()
	store, err := NewCredentialStore(db, bytesOf(0x72, 32), func() time.Time { return now }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.saveOAuthTokens(ctx, "actor-A", GitHubActor{}, testTokens(now.Add(time.Hour), now.Add(2*time.Hour))); !errors.Is(err, ErrGitHubActorMismatch) {
		t.Fatalf("saveOAuthTokens() invalid actor error = %v", err)
	}
	if err = store.saveOAuthTokens(ctx, "actor-A", GitHubActor{ID: 1, Login: "alice"}, OAuthTokens{}); err == nil {
		t.Fatal("saveOAuthTokens() accepted non-expiring credentials")
	}
	if err = store.saveOAuthTokens(ctx, "actor-A", GitHubActor{ID: 1, Login: "alice"}, testTokens(now.Add(time.Hour), now.Add(2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if _, err = store.loadCredentials(ctx, "actor-A"); err != nil {
		t.Fatal(err)
	}
	if acquired, err := store.beginRefresh(ctx, "actor-A", 99, "changed"); acquired || !errors.Is(err, ErrCredentialChanged) {
		t.Fatalf("beginRefresh() changed revision = (%t, %v)", acquired, err)
	}
	if acquired, err := store.beginRefresh(ctx, "actor-A", 1, "attempt-A"); !acquired || err != nil {
		t.Fatalf("beginRefresh() = (%t, %v)", acquired, err)
	}
	if acquired, err := store.beginRefresh(ctx, "actor-A", 1, "attempt-B"); acquired || !errors.Is(err, ErrRefreshInProgress) {
		t.Fatalf("second beginRefresh() = (%t, %v)", acquired, err)
	}
	if err = store.completeRefresh(ctx, "actor-A", "wrong-attempt", 1, testTokens(now.Add(time.Hour), now.Add(2*time.Hour))); !errors.Is(err, ErrCredentialChanged) {
		t.Fatalf("completeRefresh() wrong attempt error = %v", err)
	}
	if err = store.completeRefresh(ctx, "actor-A", "attempt-A", 1, OAuthTokens{}); err == nil {
		t.Fatal("completeRefresh() accepted invalid rotated credentials")
	}
	store.requireReconnect(ctx, "actor-A", "attempt-A", 1)
	if _, err = store.loadCredentials(ctx, "actor-A"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("loadCredentials() reconnect state error = %v", err)
	}
	if acquired, err := store.beginRefresh(ctx, "actor-A", 1, "attempt-C"); acquired || !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("beginRefresh() after reconnect = (%t, %v)", acquired, err)
	}

	// A fresh record with damaged authenticated ciphertext cannot be recovered.
	if err = store.saveOAuthTokens(ctx, "actor-B", GitHubActor{ID: 2, Login: "bob"}, testTokens(now.Add(time.Hour), now.Add(2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	key := models4datatug.NewGithubAppCredentialKey("actor-B")
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		value := new(credentialRecord)
		if err := tx.Get(ctx, record.NewRecordWithData(key, value)); err != nil {
			return err
		}
		value.Token.Ciphertext[0] ^= 0xff
		return tx.Set(ctx, record.NewRecordWithData(key, value))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.loadCredentials(ctx, "actor-B"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("loadCredentials() tampered ciphertext error = %v", err)
	}
}

func TestFailedCredentialRefreshRequiresReauthorization(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	for _, scenario := range []struct {
		name       string
		refreshErr error
		rotated    OAuthTokens
	}{
		{name: "provider rejects rotation", refreshErr: errors.New("provider rejected refresh token")},
		{name: "provider returns invalid credentials", rotated: OAuthTokens{}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			db := sneatcoretesting.NewMemoryDB()
			store, err := NewCredentialStore(db, bytesOf(0x73, 32), func() time.Time { return now }, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if err = store.saveOAuthTokens(ctx, "actor", GitHubActor{ID: 73, Login: "alice"}, testTokens(now.Add(-time.Minute), now.Add(time.Hour))); err != nil {
				t.Fatal(err)
			}
			app := &fakeOAuthApp{refreshErr: scenario.refreshErr, rotated: scenario.rotated}
			provider := newProvider(store, app, &fakeInstallation{}, ProviderOptions{Now: func() time.Time { return now }})
			if _, _, err = provider.accessTokens(ctx, "actor"); !errors.Is(err, ErrReauthorizationRequired) {
				t.Fatalf("accessTokens() error = %v, want reauthorization required", err)
			}
			if app.refreshCalls != 1 {
				t.Fatalf("refresh calls = %d, want one", app.refreshCalls)
			}
			if _, err = store.loadCredentials(ctx, "actor"); !errors.Is(err, ErrReauthorizationRequired) {
				t.Fatalf("loadCredentials() after failed refresh = %v, want reauthorization required", err)
			}
		})
	}
}

func TestExpiredRefreshCredentialNeverCallsProvider(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	db := sneatcoretesting.NewMemoryDB()
	store, err := NewCredentialStore(db, bytesOf(0x74, 32), func() time.Time { return now }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.saveOAuthTokens(ctx, "actor", GitHubActor{ID: 74, Login: "alice"}, testTokens(now.Add(-time.Hour), now.Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	app := &fakeOAuthApp{}
	provider := newProvider(store, app, &fakeInstallation{}, ProviderOptions{Now: func() time.Time { return now }})
	if _, _, err = provider.accessTokens(ctx, "actor"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("accessTokens() with expired refresh token = %v, want reauthorization required", err)
	}
	if app.refreshCalls != 0 {
		t.Fatalf("refresh calls = %d, want no call with expired refresh credential", app.refreshCalls)
	}
}

func TestCredentialStoreRejectsMalformedAuthenticatedCredentialAndOAuthState(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	db := sneatcoretesting.NewMemoryDB()
	store, err := NewCredentialStore(db, bytesOf(0x78, 32), func() time.Time { return now }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.saveOAuthTokens(ctx, "actor", GitHubActor{ID: 78, Login: "alice"}, testTokens(now.Add(time.Hour), now.Add(2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	key := models4datatug.NewGithubAppCredentialKey("actor")
	for _, plaintext := range [][]byte{[]byte("not-json"), []byte(`{"access_token":"present"}`)} {
		sealed, sealErr := store.tokenCipher.seal("actor", plaintext)
		if sealErr != nil {
			t.Fatal(sealErr)
		}
		if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			value := new(credentialRecord)
			if err := tx.Get(ctx, record.NewRecordWithData(key, value)); err != nil {
				return err
			}
			value.Token = sealed
			return tx.Set(ctx, record.NewRecordWithData(key, value))
		}); err != nil {
			t.Fatal(err)
		}
		if _, err = store.loadCredentials(ctx, "actor"); !errors.Is(err, ErrReauthorizationRequired) {
			t.Fatalf("loadCredentials() with authenticated but malformed token envelope = %v", err)
		}
	}
	if err = store.saveOAuthState(ctx, "actor", "tampered-state", "verifier", RepositoryRef{}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	stateKey := models4datatug.NewGithubOAuthStateKey("actor", stateDigest("tampered-state"))
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		value := new(oauthStateRecord)
		if err := tx.Get(ctx, record.NewRecordWithData(stateKey, value)); err != nil {
			return err
		}
		value.Verifier.Ciphertext[0] ^= 0xff
		return tx.Set(ctx, record.NewRecordWithData(stateKey, value))
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = store.consumeOAuthState(ctx, "actor", "tampered-state"); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Fatalf("consumeOAuthState() tampered authenticated verifier = %v", err)
	}
}

func TestCredentialStoreStaleRefreshCannotCompleteOrForceReconnect(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	db := sneatcoretesting.NewMemoryDB()
	store, err := NewCredentialStore(db, bytesOf(0x79, 32), func() time.Time { return now }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	old := testTokens(now.Add(time.Hour), now.Add(2*time.Hour))
	if err = store.saveOAuthTokens(ctx, "actor", GitHubActor{ID: 79, Login: "alice"}, old); err != nil {
		t.Fatal(err)
	}
	if acquired, beginErr := store.beginRefresh(ctx, "actor", 1, "old-attempt"); beginErr != nil || !acquired {
		t.Fatalf("beginRefresh() = (%t, %v)", acquired, beginErr)
	}
	newTokens := testTokens(now.Add(3*time.Hour), now.Add(4*time.Hour))
	if err = store.saveOAuthTokens(ctx, "actor", GitHubActor{ID: 79, Login: "alice"}, newTokens); err != nil {
		t.Fatal(err)
	}
	if err = store.completeRefresh(ctx, "actor", "old-attempt", 1, old); !errors.Is(err, ErrCredentialChanged) {
		t.Fatalf("completeRefresh() stale revision = %v, want changed credential", err)
	}
	store.requireReconnect(ctx, "actor", "old-attempt", 1)
	snapshot, err := store.loadCredentials(ctx, "actor")
	if err != nil || snapshot.Revision != 2 || snapshot.RefreshState != refreshStateIdle || snapshot.Tokens.accessToken != newTokens.accessToken {
		t.Fatalf("stale refresh altered reauthorized credentials: snapshot=%+v error=%v", snapshot, err)
	}
}

func TestCredentialStoreExpiredRefreshLeaseRequiresReauthorization(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	db := sneatcoretesting.NewMemoryDB()
	store, err := NewCredentialStore(db, bytesOf(0x7a, 32), func() time.Time { return now }, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.saveOAuthTokens(ctx, "actor", GitHubActor{ID: 80, Login: "alice"}, testTokens(now.Add(time.Hour), now.Add(2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if acquired, beginErr := store.beginRefresh(ctx, "actor", 1, "crashed-attempt"); beginErr != nil || !acquired {
		t.Fatalf("beginRefresh() = (%t, %v)", acquired, beginErr)
	}
	now = now.Add(2 * time.Second)
	if acquired, beginErr := store.beginRefresh(ctx, "actor", 1, "replacement-attempt"); acquired || !errors.Is(beginErr, ErrReauthorizationRequired) {
		t.Fatalf("beginRefresh() after expired lease = (%t, %v), want reconnect refusal", acquired, beginErr)
	}
	if _, err = store.loadCredentials(ctx, "actor"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("loadCredentials() after abandoned rotating refresh = %v", err)
	}
}

func TestPendingRefreshWaitHonorsCanceledRequest(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	store, err := NewCredentialStore(sneatcoretesting.NewMemoryDB(), bytesOf(0x7b, 32), func() time.Time { return now }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	app := &fakeOAuthApp{}
	provider := newProvider(store, app, &fakeInstallation{}, ProviderOptions{Now: func() time.Time { return now }, RefreshPollInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err = provider.waitForRefresh(ctx, time.Now().Add(time.Minute)); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("waitForRefresh() canceled request = %v, want reauthorization-required fail-closed result", err)
	}
	if _, _, err = provider.accessTokens(context.Background(), "missing-actor"); !errors.Is(err, ErrCredentialMissing) {
		t.Fatalf("accessTokens() for missing actor credential = %v", err)
	}
	if err = store.saveOAuthTokens(context.Background(), "pending-actor", GitHubActor{ID: 81, Login: "alice"}, testTokens(now.Add(time.Hour), now.Add(2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if acquired, beginErr := store.beginRefresh(context.Background(), "pending-actor", 1, "pending-attempt"); beginErr != nil || !acquired {
		t.Fatalf("beginRefresh() = (%t, %v)", acquired, beginErr)
	}
	pendingCtx, cancelPending := context.WithCancel(context.Background())
	cancelPending()
	if _, _, err = provider.accessTokens(pendingCtx, "pending-actor"); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("accessTokens() canceled while waiting on pending refresh = %v", err)
	}
}

func TestRepositoryReauthorizationRechecksActorAndAppInstallation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	selected := RepositoryRef{ID: 91, Owner: "acme", Name: "private"}
	for _, scenario := range []struct {
		name         string
		repositories []GitHubRepository
		installation GitHubAppRepositoryAccess
		wantErr      error
	}{
		{
			name:         "authorized repository",
			repositories: []GitHubRepository{{ID: 91, NodeID: "R_kgDOABC", Owner: "acme", Name: "private", Permissions: GitHubRepositoryPermissions{Pull: true}}},
			installation: GitHubAppRepositoryAccess{InstallationID: 9, RepositoryID: 91, ContentsRead: true},
		},
		{name: "repository outside actor account", installation: GitHubAppRepositoryAccess{InstallationID: 9, RepositoryID: 91, ContentsRead: true}, wantErr: ErrGitHubRepositoryDenied},
		{
			name:         "actor access revoked",
			repositories: []GitHubRepository{{ID: 91, NodeID: "R_kgDOABC", Owner: "acme", Name: "private"}},
			installation: GitHubAppRepositoryAccess{InstallationID: 9, RepositoryID: 91, ContentsRead: true},
			wantErr:      ErrGitHubRepositoryDenied,
		},
		{
			name:         "installation proves a different repository",
			repositories: []GitHubRepository{{ID: 91, NodeID: "R_kgDOABC", Owner: "acme", Name: "private", Permissions: GitHubRepositoryPermissions{Pull: true}}},
			installation: GitHubAppRepositoryAccess{InstallationID: 9, RepositoryID: 92, ContentsRead: true},
			wantErr:      ErrGitHubRepositoryDenied,
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			db := sneatcoretesting.NewMemoryDB()
			store, err := NewCredentialStore(db, bytesOf(0x75, 32), func() time.Time { return now }, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			app := &fakeOAuthApp{actor: GitHubActor{ID: 75, Login: "alice"}, repositories: scenario.repositories}
			installation := &fakeInstallation{access: scenario.installation}
			provider := newProvider(store, app, installation, ProviderOptions{Now: func() time.Time { return now }})
			authorizationURL, err := provider.BeginRepositoryAuthorization(ctx, "actor", selected)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := url.Parse(authorizationURL)
			if err != nil {
				t.Fatal(err)
			}
			if parsed.Query().Get("repository_id") != "selected" || parsed.Query().Get("state") == "" {
				t.Fatalf("repository authorization URL = %q, missing selected repository or state", authorizationURL)
			}
			err = provider.CompleteAuthorization(ctx, "actor", parsed.Query().Get("state"), "single-use-code")
			if !errors.Is(err, scenario.wantErr) {
				t.Fatalf("CompleteAuthorization() error = %v, want %v", err, scenario.wantErr)
			}
			if scenario.wantErr == nil {
				if _, err = store.loadCredentials(ctx, "actor"); err != nil {
					t.Fatalf("authorized repository credentials were not saved: %v", err)
				}
			} else if _, err = store.loadCredentials(ctx, "actor"); !errors.Is(err, ErrCredentialMissing) {
				t.Fatalf("denied repository credentials must not be saved: %v", err)
			}
		})
	}
}

func TestAuthorizationCallbackNeverStoresTokensAfterProviderIdentityFailures(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	for _, scenario := range []struct {
		name           string
		exchangeErr    error
		currentUserErr error
		actor          GitHubActor
	}{
		{name: "token exchange fails", exchangeErr: errors.New("provider rejected authorization"), actor: GitHubActor{ID: 82, Login: "alice"}},
		{name: "actor lookup fails", currentUserErr: errors.New("provider lookup failed"), actor: GitHubActor{ID: 82, Login: "alice"}},
		{name: "provider returned empty actor", actor: GitHubActor{}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			db := sneatcoretesting.NewMemoryDB()
			store, err := NewCredentialStore(db, bytesOf(0x7c, 32), func() time.Time { return now }, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			app := &fakeOAuthApp{actor: scenario.actor, exchangeErr: scenario.exchangeErr, currentUserErr: scenario.currentUserErr}
			provider := newProvider(store, app, &fakeInstallation{}, ProviderOptions{Now: func() time.Time { return now }})
			loginURL, err := provider.BeginAuthorization(ctx, "actor")
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := url.Parse(loginURL)
			if err != nil {
				t.Fatal(err)
			}
			if err = provider.CompleteAuthorization(ctx, "actor", parsed.Query().Get("state"), "one-time-code"); !errors.Is(err, ErrReauthorizationRequired) {
				t.Fatalf("CompleteAuthorization() error = %v, want fail-closed reauthorization", err)
			}
			if _, err = store.loadCredentials(ctx, "actor"); !errors.Is(err, ErrCredentialMissing) {
				t.Fatalf("failed provider identity check stored credentials: %v", err)
			}
		})
	}
}

func TestRepositoryDiscoveryRejectsUntrustedActorAndRepositoryData(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	for _, scenario := range []struct {
		name            string
		actor           GitHubActor
		currentUserErr  error
		repositories    []GitHubRepository
		repositoriesErr error
		wantErr         error
		wantCount       int
	}{
		{name: "actor lookup fails", actor: GitHubActor{ID: 75, Login: "alice"}, currentUserErr: errors.New("network error"), wantErr: ErrGitHubActorMismatch},
		{name: "actor changed", actor: GitHubActor{ID: 76, Login: "bob"}, wantErr: ErrGitHubActorMismatch},
		{name: "listing fails", actor: GitHubActor{ID: 75, Login: "alice"}, repositoriesErr: errors.New("network error"), wantErr: ErrGitHubRepositoryDenied},
		{name: "repository lacks immutable identity", actor: GitHubActor{ID: 75, Login: "alice"}, repositories: []GitHubRepository{{Owner: "acme", Name: "private", Permissions: GitHubRepositoryPermissions{Pull: true}}}, wantErr: ErrGitHubRepositoryDenied},
		{name: "repository owner is malformed", actor: GitHubActor{ID: 75, Login: "alice"}, repositories: []GitHubRepository{{ID: 1, NodeID: "R_1", Owner: "../acme", Name: "private", Permissions: GitHubRepositoryPermissions{Pull: true}}}, wantErr: ErrGitHubRepositoryDenied},
		{name: "write-only repository omitted", actor: GitHubActor{ID: 75, Login: "alice"}, repositories: []GitHubRepository{{ID: 1, NodeID: "R_1", Owner: "acme", Name: "private"}}, wantCount: 0},
		{name: "readable repository returned", actor: GitHubActor{ID: 75, Login: "alice"}, repositories: []GitHubRepository{{ID: 1, NodeID: "R_1", Owner: "acme", Name: "private", Permissions: GitHubRepositoryPermissions{Pull: true}}}, wantCount: 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			db := sneatcoretesting.NewMemoryDB()
			store, err := NewCredentialStore(db, bytesOf(0x76, 32), func() time.Time { return now }, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if err = store.saveOAuthTokens(ctx, "actor", GitHubActor{ID: 75, Login: "alice"}, testTokens(now.Add(time.Hour), now.Add(2*time.Hour))); err != nil {
				t.Fatal(err)
			}
			app := &fakeOAuthApp{actor: scenario.actor, currentUserErr: scenario.currentUserErr,
				repositories: scenario.repositories, repositoriesErr: scenario.repositoriesErr}
			provider := newProvider(store, app, &fakeInstallation{}, ProviderOptions{Now: func() time.Time { return now }})
			got, err := provider.ListRepositories(ctx, "actor")
			if !errors.Is(err, scenario.wantErr) {
				t.Fatalf("ListRepositories() error = %v, want %v", err, scenario.wantErr)
			}
			if err == nil && len(got) != scenario.wantCount {
				t.Fatalf("ListRepositories() returned %d repositories, want %d", len(got), scenario.wantCount)
			}
		})
	}
}

func TestResolveRepositoryByNameValidatesActorAndImmutableResult(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	for _, scenario := range []struct {
		name         string
		actor        GitHubActor
		repositories []GitHubRepository
		owner        string
		wantErr      error
	}{
		{name: "actor mismatch", actor: GitHubActor{ID: 76, Login: "bob"}, owner: "acme", wantErr: ErrGitHubActorMismatch},
		{name: "invalid selector", actor: GitHubActor{ID: 75, Login: "alice"}, owner: "../acme", wantErr: ErrGitHubRepositoryDenied},
		{name: "repository missing", actor: GitHubActor{ID: 75, Login: "alice"}, owner: "acme", wantErr: ErrGitHubRepositoryDenied},
		{name: "immutable repository resolved", actor: GitHubActor{ID: 75, Login: "alice"}, repositories: []GitHubRepository{{ID: 91, NodeID: "R_kgDOABC", Owner: "acme", Name: "private"}}, owner: "acme"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			db := sneatcoretesting.NewMemoryDB()
			store, err := NewCredentialStore(db, bytesOf(0x77, 32), func() time.Time { return now }, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if err = store.saveOAuthTokens(ctx, "actor", GitHubActor{ID: 75, Login: "alice"}, testTokens(now.Add(time.Hour), now.Add(2*time.Hour))); err != nil {
				t.Fatal(err)
			}
			provider := newProvider(store, &fakeOAuthApp{actor: scenario.actor, repositories: scenario.repositories}, &fakeInstallation{}, ProviderOptions{Now: func() time.Time { return now }})
			got, err := provider.ResolveRepositoryByName(ctx, "actor", scenario.owner, "private")
			if !errors.Is(err, scenario.wantErr) {
				t.Fatalf("ResolveRepositoryByName() error = %v, want %v", err, scenario.wantErr)
			}
			if err == nil && (got.ID != 91 || got.NodeID == "") {
				t.Fatalf("ResolveRepositoryByName() returned non-immutable repository identity: %+v", got)
			}
		})
	}
}
