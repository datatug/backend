package githubauth4datatug

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type oauthModeFakeApp struct {
	*fakeOAuthApp
	scopes []string
}

func (f *oauthModeFakeApp) AuthorizationURLWithScopes(state, challenge string, _ int64, scopes []string) (string, error) {
	q := url.Values{"state": {state}, "code_challenge": {challenge}, "scope": {strings.Join(scopes, " ")}}
	return "https://github.com/login/oauth/authorize?" + q.Encode(), nil
}
func (f *oauthModeFakeApp) UserClient(OAuthTokens) repositoryUserClient {
	return oauthModeUserClient{fakeUserClient{app: f.fakeOAuthApp}, f.scopes}
}

type oauthModeUserClient struct {
	fakeUserClient
	scopes []string
}

func (f oauthModeUserClient) CurrentUserScopes(context.Context) (GitHubActor, []string, error) {
	return f.app.actor, append([]string(nil), f.scopes...), nil
}
func (f oauthModeUserClient) OAuthRepositories(context.Context) ([]GitHubRepository, error) {
	return append([]GitHubRepository(nil), f.app.repositories...), nil
}

func TestOAuthAppModeUsesSubmitScopesAndNoInstallation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 16, 7, 0, 0, 0, time.UTC)
	db := sneatcoretesting.NewMemoryDB()
	if provider, err := NewOAuthAppProvider(db, GitHubOAuthAppConfig{ClientID: "oauth-client", ClientSecret: "secret", CallbackURL: "https://datatug.app/github/callback"}, bytesOf(0x62, 32), ProviderOptions{}); err != nil || provider == nil || provider.installation != nil {
		t.Fatalf("OAuth-only provider construction=%v, err=%v", provider, err)
	}
	store, err := NewCredentialStore(db, bytesOf(0x63, 32), func() time.Time { return now }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ref := RepositoryRef{ID: 91, Owner: "owner", Name: "repo"}
	app := &oauthModeFakeApp{fakeOAuthApp: &fakeOAuthApp{actor: GitHubActor{ID: 5, Login: "alice"}, repositories: []GitHubRepository{{ID: ref.ID, Owner: ref.Owner, Name: ref.Name, NodeID: "R_abc", Permissions: GitHubRepositoryPermissions{Pull: true, Push: true}, EffectivePermission: RepositoryWrite}}}, scopes: []string{"repo", "workflow"}}
	provider := newProvider(store, app, nil, ProviderOptions{Now: func() time.Time { return now }})
	provider.mode, provider.clientID = providerModeOAuthApp, "oauth-client"
	if _, err := provider.BeginAuthorizationWithScopes(ctx, "firebase-user", []string{"repo"}); err != nil {
		t.Fatalf("BeginAuthorizationWithScopes failed: %v", err)
	}
	if _, err := provider.BeginProjectAuthorization(ctx, "firebase-user", "operation-1", []string{"admin"}); err != ErrGitHubScopesDenied {
		t.Fatalf("unsupported scope request=%v", err)
	}
	authURL, err := provider.BeginProjectAuthorization(ctx, "firebase-user", "operation-1", []string{"repo", "workflow"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(authURL)
	if err != nil || parsed.Query().Get("scope") != "repo workflow" {
		t.Fatalf("authorization URL=%q err=%v", authURL, err)
	}
	state := parsed.Query().Get("state")
	provider.clientID = "different-client"
	if err := provider.CompleteProjectAuthorization(ctx, "firebase-user", state, "code", "operation-1"); err != ErrOAuthStateInvalid {
		t.Fatalf("cross-client state was accepted: %v", err)
	}
	provider.clientID = "oauth-client"
	if err := provider.CompleteProjectAuthorization(ctx, "firebase-user", state, "code", "wrong-operation"); err != ErrOAuthStateInvalid {
		t.Fatalf("wrong operation completion=%v", err)
	}
	authURL, err = provider.BeginProjectAuthorization(ctx, "firebase-user", "operation-1", []string{"repo", "workflow"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ = url.Parse(authURL)
	if err := provider.CompleteProjectAuthorization(ctx, "firebase-user", parsed.Query().Get("state"), "code", "operation-1"); err != nil {
		t.Fatalf("OAuth App completion without installation: %v", err)
	}

	// A fresh connection that declines a requested workflow scope must not save
	// the GitHub identity or silently continue with repository writes.
	app.scopes = []string{"repo"}
	deniedURL, err := provider.BeginProjectAuthorization(ctx, "firebase-user", "operation-2", []string{"repo", "workflow"})
	if err != nil {
		t.Fatal(err)
	}
	deniedState, _ := url.Parse(deniedURL)
	if err := provider.CompleteProjectAuthorization(ctx, "firebase-user", deniedState.Query().Get("state"), "code", "operation-2"); err != ErrGitHubScopesDenied {
		t.Fatalf("authorization missing submitted workflow scope=%v", err)
	}
	app.scopes = []string{"repo", "workflow"}
	if _, err := provider.AuthorizeRepositoryWithScopes(ctx, "firebase-user", ref, RepositoryWrite, []string{"repo", "workflow"}); err != nil {
		t.Fatalf("freshly scoped repo write without installation: %v", err)
	}
	app.scopes = []string{"repo"}
	if _, err := provider.AuthorizeRepositoryWithScopes(ctx, "firebase-user", ref, RepositoryWrite, []string{"workflow"}); err != ErrGitHubScopesDenied {
		t.Fatalf("missing workflow scope=%v", err)
	}
	app.scopes = []string{"repo", "workflow"}
	actor, scopes, err := provider.CurrentActorScopes(ctx, "firebase-user")
	if err != nil || actor.ID != 5 || len(scopes) != 2 {
		t.Fatalf("fresh scope check actor=%+v scopes=%v err=%v", actor, scopes, err)
	}
	app.scopes = []string{"repo"}
	repositories, err := provider.ListRepositories(ctx, "firebase-user")
	if err != nil || len(repositories) != 1 || repositories[0].EffectivePermission != RepositoryWrite {
		t.Fatalf("repo-scoped picker result=%+v err=%v", repositories, err)
	}
	app.scopes = []string{"workflow"}
	if repositories, err = provider.ListRepositories(ctx, "firebase-user"); err != ErrGitHubScopesDenied || repositories != nil {
		t.Fatalf("repo picker without repo scope returned=%+v err=%v", repositories, err)
	}
	app.scopes = []string{"repo", "workflow"}
	app.actor = GitHubActor{ID: 6, Login: "mallory"}
	if _, _, err = provider.CurrentActorScopes(ctx, "firebase-user"); err != ErrGitHubActorMismatch {
		t.Fatalf("fresh actor change was not rejected: %v", err)
	}
}
