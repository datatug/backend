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
	app := &oauthModeFakeApp{fakeOAuthApp: &fakeOAuthApp{actor: GitHubActor{ID: 5, Login: "alice"}, repositories: []GitHubRepository{{ID: ref.ID, Owner: ref.Owner, Name: ref.Name, NodeID: "R_abc", Permissions: GitHubRepositoryPermissions{Pull: true, Push: true}}}}, scopes: []string{"repo", "workflow"}}
	provider := newProvider(store, app, nil, ProviderOptions{Now: func() time.Time { return now }})
	provider.mode, provider.clientID = providerModeOAuthApp, "oauth-client"
	authURL, err := provider.BeginProjectAuthorization(ctx, "firebase-user", "operation-1", []string{"repo", "workflow"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(authURL)
	if err != nil || parsed.Query().Get("scope") != "repo workflow" {
		t.Fatalf("authorization URL=%q err=%v", authURL, err)
	}
	state := parsed.Query().Get("state")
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
}
