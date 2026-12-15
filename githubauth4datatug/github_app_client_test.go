// Copyright 2026 https://datatug.io/

package githubauth4datatug

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestGitHubAppClientConfigurationAuthorizationAndOAuthExchange(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	validConfig := GitHubAppConfig{
		AppID: DataTugGitHubAppID, ClientID: "client-id", ClientSecret: "secret",
		CallbackURL: "https://datatug.app/github/callback",
	}
	for _, test := range []struct {
		name   string
		config GitHubAppConfig
	}{
		{name: "wrong app id", config: GitHubAppConfig{AppID: DataTugGitHubAppID + 1, ClientID: "client-id", ClientSecret: "secret", CallbackURL: validConfig.CallbackURL}},
		{name: "missing client id", config: GitHubAppConfig{AppID: DataTugGitHubAppID, ClientSecret: "secret", CallbackURL: validConfig.CallbackURL}},
		{name: "missing secret", config: GitHubAppConfig{AppID: DataTugGitHubAppID, ClientID: "client-id", CallbackURL: validConfig.CallbackURL}},
		{name: "insecure callback", config: GitHubAppConfig{AppID: DataTugGitHubAppID, ClientID: "client-id", ClientSecret: "secret", CallbackURL: "http://datatug.app/callback"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := NewGitHubAppClient(test.config, nil); !errors.Is(err, ErrGitHubAppNotConfigured) {
				t.Fatalf("NewGitHubAppClient() error = %v, want fail-closed configuration error", err)
			}
		})
	}

	var requests int
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests++
		if request.URL.String() != githubOAuthTokenURL || request.Method != http.MethodPost {
			t.Fatalf("OAuth request = %s %s", request.Method, request.URL)
		}
		if request.Header.Get("Accept") != "application/json" || request.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Fatalf("OAuth headers = %+v", request.Header)
		}
		form, err := url.ParseQuery(mustReadBody(t, request))
		if err != nil {
			t.Fatal(err)
		}
		if form.Get("client_id") != "client-id" || form.Get("client_secret") != "secret" {
			t.Fatalf("OAuth client credentials were not sent to the token endpoint")
		}
		if form.Get("code") != "one-use" || form.Get("code_verifier") != "pkce-verifier" || form.Get("redirect_uri") != validConfig.CallbackURL {
			t.Fatalf("OAuth exchange does not bind code, verifier and callback: %v", form)
		}
		return jsonResponse(`{"access_token":"access","refresh_token":"refresh","expires_in":3600,"refresh_token_expires_in":7200}`), nil
	})
	client, err := NewGitHubAppClient(validConfig, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	client.now = func() time.Time { return now }
	if _, err = client.Exchange(context.Background(), "", "pkce-verifier"); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Fatalf("Exchange empty code error = %v", err)
	}
	if _, err = client.Exchange(context.Background(), "one-use", ""); !errors.Is(err, ErrOAuthStateInvalid) {
		t.Fatalf("Exchange empty verifier error = %v", err)
	}
	tokens, err := client.Exchange(context.Background(), "one-use", "pkce-verifier")
	if err != nil || tokens.accessExpiresAt != now.Add(time.Hour) || tokens.refreshExpiresAt != now.Add(2*time.Hour) {
		t.Fatalf("Exchange() = (%v, %v), want validated expiring tokens", tokens, err)
	}
	if requests != 1 {
		t.Fatalf("OAuth requests = %d, want one valid exchange", requests)
	}
	if _, err = client.Refresh(context.Background(), ""); !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("Refresh empty token error = %v", err)
	}
	refreshTransport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		form, readErr := url.ParseQuery(mustReadBody(t, request))
		if readErr != nil || form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "prior-refresh" || form.Get("code") != "" {
			t.Fatalf("refresh request does not use the rotating refresh credential: %v, %v", form, readErr)
		}
		return jsonResponse(`{"access_token":"next-access","refresh_token":"next-refresh","expires_in":1800,"refresh_token_expires_in":3600}`), nil
	})
	refreshClient, err := NewGitHubAppClient(validConfig, &http.Client{Transport: refreshTransport})
	if err != nil {
		t.Fatal(err)
	}
	refreshClient.now = func() time.Time { return now }
	rotated, err := refreshClient.Refresh(context.Background(), "prior-refresh")
	if err != nil || rotated.accessExpiresAt != now.Add(30*time.Minute) || rotated.refreshExpiresAt != now.Add(time.Hour) {
		t.Fatalf("Refresh() = (%v, %v), want new expiring access/refresh tokens", rotated, err)
	}

	authorizationURL, err := client.AuthorizationURL("one-time-state", "challenge", 44)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(authorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	if parsed.Scheme != "https" || parsed.Host != "github.com" || parsed.Path != "/login/oauth/authorize" || query.Get("client_id") != "client-id" || query.Get("redirect_uri") != validConfig.CallbackURL || query.Get("state") != "one-time-state" || query.Get("code_challenge") != "challenge" || query.Get("code_challenge_method") != "S256" || query.Get("repository_id") != "44" {
		t.Fatalf("AuthorizationURL() = %q", authorizationURL)
	}
	if _, err = client.AuthorizationURL("", "challenge", 0); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Fatalf("AuthorizationURL invalid state error = %v", err)
	}
	if _, err = client.AuthorizationURL("state", "challenge", -1); !errors.Is(err, ErrGitHubAppNotConfigured) {
		t.Fatalf("AuthorizationURL invalid repo error = %v", err)
	}
}

func TestGitHubOAuthAppClientRequestsExactScopesAndAcceptsNonExpiringToken(t *testing.T) {
	var tokenRequests, userRequests int
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		switch request.URL.String() {
		case githubOAuthTokenURL:
			tokenRequests++
			return jsonResponse(`{"access_token":"oauth-access","scope":"repo","token_type":"bearer"}`), nil
		case githubAPIURL + "/user":
			userRequests++
			response := jsonResponse(`{"id":91,"login":"datatug-user"}`)
			response.Header.Set("X-OAuth-Scopes", "repo, workflow")
			return response, nil
		default:
			t.Fatalf("unexpected GitHub URL %s", request.URL)
			return nil, errors.New("unexpected request")
		}
	})
	client, err := NewGitHubOAuthAppClient(GitHubOAuthAppConfig{ClientID: "oauth-client", ClientSecret: "oauth-secret", CallbackURL: "https://datatug.app/github/callback"}, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		scopes []string
		want   string
	}{{[]string{"repo"}, "repo"}, {[]string{"repo", "workflow"}, "repo workflow"}} {
		raw, err := client.AuthorizationURLWithScopes("state", "challenge", 0, test.scopes)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(raw)
		if err != nil || u.Query().Get("scope") != test.want || u.Query().Get("code_challenge_method") != "S256" {
			t.Fatalf("authorization URL %q, err=%v", raw, err)
		}
	}
	defaultURL, err := client.AuthorizationURL("default-state", "challenge", 0)
	if err != nil {
		t.Fatalf("OAuth App default AuthorizationURL: %v", err)
	}
	defaultParsed, err := url.Parse(defaultURL)
	if err != nil || defaultParsed.Query().Get("scope") != "repo workflow" {
		t.Fatalf("OAuth App default authorization scopes=%q err=%v", defaultParsed.Query().Get("scope"), err)
	}
	tokens, err := client.Exchange(context.Background(), "code", "verifier")
	if err != nil || tokens.accessToken != "oauth-access" || !tokens.accessExpiresAt.IsZero() || !tokens.refreshExpiresAt.IsZero() {
		t.Fatalf("non-expiring OAuth token = %v, %v", tokens, err)
	}
	actor, scopes, err := client.UserClient(tokens).(scopedRepositoryUserClient).CurrentUserScopes(context.Background())
	if err != nil || actor.ID != 91 || actor.Login != "datatug-user" || !hasRequiredOAuthScopes(scopes, []string{"repo", "workflow"}) {
		t.Fatalf("current actor/scopes = %+v %v %v", actor, scopes, err)
	}
	if tokenRequests != 1 || userRequests != 1 {
		t.Fatalf("requests token=%d user=%d", tokenRequests, userRequests)
	}
}

func TestGitHubOAuthAppRefreshAndScopedClientStayRepositoryBound(t *testing.T) {
	var refreshed, apiRequests int
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.String() == githubOAuthTokenURL {
			refreshed++
			form, err := url.ParseQuery(mustReadBody(t, request))
			if err != nil || form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "refresh-me" {
				t.Fatalf("OAuth refresh request=%v err=%v", form, err)
			}
			return jsonResponse(`{"access_token":"next-access","refresh_token":"next-refresh","expires_in":3600,"refresh_token_expires_in":7200}`), nil
		}
		apiRequests++
		if request.URL.String() != githubAPIURL+"/repos/owner/repo/contents/datatug" || request.Header.Get("Authorization") != "Bearer next-access" {
			t.Fatalf("scoped OAuth request URL/auth=%q / %q", request.URL, request.Header.Get("Authorization"))
		}
		return jsonResponse(`[]`), nil
	})
	client, err := NewGitHubOAuthAppClient(GitHubOAuthAppConfig{ClientID: "oauth-client", ClientSecret: "oauth-secret", CallbackURL: "https://datatug.app/github/callback"}, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := client.Refresh(context.Background(), "refresh-me")
	if err != nil || rotated.accessToken != "next-access" || rotated.refreshToken != "next-refresh" {
		t.Fatalf("OAuth App refresh=%+v err=%v", rotated, err)
	}
	scoped := client.ScopedHTTPClient(rotated, RepositoryRef{ID: 91, Owner: "owner", Name: "repo"}, "R_abc", RepositoryRead)
	response, err := scoped.Get(githubAPIURL + "/repos/owner/repo/contents/datatug")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if refreshed != 1 || apiRequests != 1 {
		t.Fatalf("unexpected calls refresh=%d API=%d", refreshed, apiRequests)
	}
	response, err = scoped.Get(githubAPIURL + "/repos/other/repo/contents/datatug")
	if err == nil {
		_ = response.Body.Close()
		t.Fatal("OAuth scoped client accepted a request for another repository")
	}
	if apiRequests != 1 {
		t.Fatalf("cross-repository request reached GitHub transport: calls=%d", apiRequests)
	}
}

func TestOAuthRepositoriesPaginatesAndRejectsUnsafeInventory(t *testing.T) {
	var paths []string
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet || request.Header.Get("Authorization") != "Bearer private-token" {
			t.Fatalf("repository request method/auth = %s / %q", request.Method, request.Header.Get("Authorization"))
		}
		paths = append(paths, request.URL.RequestURI())
		var items []string
		start := 0
		if strings.Contains(request.URL.RawQuery, "page=2") {
			start = 100
		}
		end := start + 100
		if end > 101 {
			end = 101
		}
		for i := start; i < end; i++ {
			items = append(items, fmt.Sprintf(`{"id":%d,"node_id":"N%d","name":"repo-%d","full_name":"owner/repo-%d","default_branch":"main","owner":{"login":"owner"},"permissions":{"pull":true,"push":%t,"admin":false}}`, i+1, i+1, i+1, i+1, i == 0))
		}
		body := "[" + strings.Join(items, ",") + "]"
		return jsonResponse(body), nil
	})
	client := &githubUserClient{accessToken: "private-token", client: &http.Client{Transport: transport}}
	repositories, err := client.OAuthRepositories(context.Background())
	if err != nil || len(repositories) != 101 {
		t.Fatalf("OAuthRepositories() count/error = %d / %v", len(repositories), err)
	}
	if repositories[0].EffectivePermission != RepositoryWrite || repositories[1].EffectivePermission != RepositoryRead || len(paths) != 2 || !strings.Contains(paths[0], "per_page=100&page=1&affiliation=owner,collaborator,organization_member") || !strings.Contains(paths[1], "page=2") {
		t.Fatalf("pagination/permissions = %d requests, first=%+v, paths=%v", len(paths), repositories[0], paths)
	}

	for name, body := range map[string]string{
		"malformed":      `[{"id":1}]`,
		"oversized":      strings.Repeat("x", maxGitHubResponseBytes+1),
		"duplicate name": `[{"id":1,"node_id":"N1","name":"r","full_name":"owner/r","default_branch":"main","owner":{"login":"owner"},"permissions":{"pull":true,"push":true,"admin":false}},{"id":2,"node_id":"N2","name":"R","full_name":"OWNER/R","default_branch":"main","owner":{"login":"OWNER"},"permissions":{"pull":true,"push":true,"admin":false}}]`,
	} {
		t.Run(name, func(t *testing.T) {
			badClient := &githubUserClient{accessToken: "private-token", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return jsonResponse(body), nil })}}
			if got, err := badClient.OAuthRepositories(context.Background()); !errors.Is(err, ErrGitHubRepositoryDenied) || got != nil {
				t.Fatalf("OAuthRepositories() = (%d, %v), want no partial inventory and denial", len(got), err)
			}
		})
	}
}

func TestOAuthRepositoriesRejectsPartialAndMalformedProviderResponses(t *testing.T) {
	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf(`{"id":%d,"node_id":"N%d","name":"repo-%d","full_name":"owner/repo-%d","default_branch":"main","owner":{"login":"owner"},"permissions":{"pull":true,"push":false,"admin":false}}`, i+1, i+1, i+1, i+1)
	}
	duplicateID := `[{"id":1,"node_id":"N1","name":"first","full_name":"owner/first","default_branch":"main","owner":{"login":"owner"},"permissions":{"pull":true,"push":false,"admin":false}},{"id":1,"node_id":"N2","name":"second","full_name":"owner/second","default_branch":"main","owner":{"login":"owner"},"permissions":{"pull":true,"push":false,"admin":false}}]`
	for _, tc := range []struct {
		name       string
		statusCode int
		body       string
		transport  error
	}{
		{name: "transport failure", transport: errors.New("network failure")},
		{name: "server response", statusCode: http.StatusServiceUnavailable, body: `{"message":"unavailable"}`},
		{name: "redirect response", statusCode: http.StatusFound, body: `[]`},
		{name: "malformed JSON", statusCode: http.StatusOK, body: `[`},
		{name: "null inventory", statusCode: http.StatusOK, body: `null`},
		{name: "oversized page", statusCode: http.StatusOK, body: `[` + strings.Join(tooMany, ",") + `]`},
		{name: "duplicate repository ID", statusCode: http.StatusOK, body: duplicateID},
		{name: "missing permissions", statusCode: http.StatusOK, body: `[{"id":1,"node_id":"N1","name":"repo","full_name":"owner/repo","default_branch":"main","owner":{"login":"owner"},"permissions":{"pull":true,"push":false}}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &githubUserClient{accessToken: "private-token", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				if tc.transport != nil {
					return nil, tc.transport
				}
				response := jsonResponse(tc.body)
				response.StatusCode = tc.statusCode
				return response, nil
			})}}
			if repositories, err := client.OAuthRepositories(context.Background()); !errors.Is(err, ErrGitHubRepositoryDenied) || repositories != nil {
				t.Fatalf("OAuthRepositories() = (%d, %v), want denied without partial results", len(repositories), err)
			}
		})
	}

	client := &githubUserClient{accessToken: "private-token", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return jsonResponse(`[{"id":1,"node_id":"N1","name":"repo","full_name":"owner/repo","default_branch":"main","owner":{"login":"owner"},"permissions":{"pull":false,"push":true,"admin":false}}]`), nil
	})}}
	if repositories, err := client.OAuthRepositories(context.Background()); err != nil || repositories == nil || len(repositories) != 0 {
		t.Fatalf("repository without pull access was returned: repos=%+v err=%v", repositories, err)
	}
}

func TestGitHubOAuthAppClientFailsClosedOnConfigurationAndScopeBinding(t *testing.T) {
	for _, config := range []GitHubOAuthAppConfig{
		{},
		{ClientID: "client", ClientSecret: "secret", CallbackURL: "http://datatug.app/github/callback"},
		{ClientID: "client", CallbackURL: "https://datatug.app/github/callback"},
	} {
		if client, err := NewGitHubOAuthAppClient(config, nil); client != nil || !errors.Is(err, ErrGitHubOAuthAppNotConfigured) {
			t.Fatalf("invalid OAuth config accepted: client=%v err=%v", client, err)
		}
	}
	client, err := NewGitHubOAuthAppClient(GitHubOAuthAppConfig{ClientID: "client", ClientSecret: "secret", CallbackURL: "https://datatug.app/github/callback"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name         string
		repositoryID int64
		scopes       []string
		want         error
	}{{"repository picker cannot bind authorization", 91, []string{"repo"}, ErrGitHubOAuthAppNotConfigured}, {"unsupported scope", 0, []string{"admin"}, ErrGitHubScopesDenied}, {"duplicate scope", 0, []string{"repo", "repo"}, ErrGitHubScopesDenied}} {
		if _, err := client.AuthorizationURLWithScopes("state", "challenge", test.repositoryID, test.scopes); !errors.Is(err, test.want) {
			t.Errorf("%s error=%v want=%v", test.name, err, test.want)
		}
	}
}

func TestOAuthRepositoryByNameUsesActorTokenAndRejectsMismatchedIdentity(t *testing.T) {
	const valid = `{"id":41,"node_id":"R_abc","name":"demo","full_name":"acme/demo","default_branch":"main","owner":{"login":"acme"},"permissions":{"pull":true,"push":true,"admin":false}}`
	var requests int
	client := &githubUserClient{accessToken: "actor-token", client: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests++
		if request.Method != http.MethodGet || request.URL.Path != "/repos/acme/demo" || request.Header.Get("Authorization") != "Bearer actor-token" {
			t.Fatalf("repository resolution request=%s %s auth=%q", request.Method, request.URL, request.Header.Get("Authorization"))
		}
		return jsonResponse(valid), nil
	})}}
	repository, err := client.RepositoryByName(context.Background(), "acme", "demo")
	if err != nil || repository.ID != 41 || repository.DefaultBranch != "main" || repository.Permissions.Push != true || requests != 1 {
		t.Fatalf("RepositoryByName() = (%+v, %v), requests=%d", repository, err, requests)
	}
	for _, test := range []struct {
		name string
		body string
	}{
		{"different owner", strings.Replace(valid, `"login":"acme"`, `"login":"other"`, 1)},
		{"different full name", strings.Replace(valid, "acme/demo", "acme/other", 1)},
		{"missing default branch", strings.Replace(valid, `"default_branch":"main"`, `"default_branch":null`, 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			bad := &githubUserClient{accessToken: "actor-token", client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return jsonResponse(test.body), nil })}}
			if _, err := bad.RepositoryByName(context.Background(), "acme", "demo"); !errors.Is(err, ErrGitHubRepositoryDenied) {
				t.Fatalf("RepositoryByName() error=%v", err)
			}
		})
	}
	if _, err := client.RepositoryByName(context.Background(), "../acme", "demo"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Fatalf("unsafe owner accepted: %v", err)
	}
}

func TestGitHubAppClientRejectsInvalidOAuthResponsesAndRedirects(t *testing.T) {
	for _, test := range []struct {
		name      string
		status    int
		body      string
		transport error
	}{
		{name: "server error", status: http.StatusUnauthorized, body: `{"error":"bad_verification_code"}`},
		{name: "malformed json", status: http.StatusOK, body: `{`},
		{name: "provider error", status: http.StatusOK, body: `{"error":"bad_verification_code","expires_in":3600,"refresh_token_expires_in":7200}`},
		{name: "missing tokens", status: http.StatusOK, body: `{"expires_in":3600,"refresh_token_expires_in":7200}`},
		{name: "non-expiring token", status: http.StatusOK, body: `{"access_token":"access","refresh_token":"refresh","expires_in":0,"refresh_token_expires_in":7200}`},
		{name: "redirect", status: http.StatusFound, body: `{"access_token":"access","refresh_token":"refresh","expires_in":3600,"refresh_token_expires_in":7200}`},
		{name: "network failure", transport: errors.New("private transport failure")},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
				if test.transport != nil {
					return nil, test.transport
				}
				response := jsonResponse(test.body)
				response.StatusCode = test.status
				return response, nil
			})
			client, err := NewGitHubAppClient(GitHubAppConfig{AppID: DataTugGitHubAppID, ClientID: "id", ClientSecret: "secret", CallbackURL: "https://datatug.app/github/callback"}, &http.Client{Transport: transport})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = client.Exchange(context.Background(), "code", "verifier"); !errors.Is(err, ErrReauthorizationRequired) {
				t.Fatalf("Exchange() error = %v, want reauthorization required", err)
			}
		})
	}
}

func TestGitHubUserClientListsOnlyDataTugInstallationRepositoriesAndIntersectsPermissions(t *testing.T) {
	var requests []string
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests = append(requests, request.URL.Path+"?"+request.URL.RawQuery)
		if request.Header.Get("Authorization") != "Bearer access-secret" {
			t.Fatalf("request authorization = %q", request.Header.Get("Authorization"))
		}
		switch request.URL.Path {
		case "/user":
			return jsonResponse(`{"id":101,"login":"alice"}`), nil
		case "/repos/acme/private":
			return jsonResponse(`{"id":44,"node_id":"R_kgDOABC","name":"private","full_name":"acme/private","default_branch":"main","owner":{"login":"acme"},"permissions":{"pull":true,"push":true}}`), nil
		case "/user/installations":
			return jsonResponse(`{"total_count":4,"installations":[{"id":501,"app_id":5223634,"suspended_at":null,"permissions":{"contents":"write"}},{"id":502,"app_id":123,"suspended_at":null,"permissions":{"contents":"write"}},{"id":503,"app_id":5223634,"suspended_at":null,"permissions":{"contents":"read"}},{"id":504,"app_id":5223634,"suspended_at":"2026-10-01T00:00:00Z","permissions":{"contents":"write"}}]}`), nil
		case "/user/installations/501/repositories":
			return jsonResponse(`{"total_count":2,"repositories":[{"id":44,"node_id":"R_kgDOABC","name":"private","full_name":"acme/private","default_branch":"main","owner":{"login":"acme"},"permissions":{"pull":true,"push":true,"admin":false}},{"id":46,"node_id":"R_kgDOABF","name":"user-read-only","full_name":"acme/user-read-only","default_branch":"main","owner":{"login":"acme"},"permissions":{"pull":true,"push":false,"admin":false}}]}`), nil
		case "/user/installations/503/repositories":
			return jsonResponse(`{"total_count":1,"repositories":[{"id":45,"node_id":"R_kgDOABD","name":"read-only","full_name":"acme/read-only","default_branch":"main","owner":{"login":"acme"},"permissions":{"pull":true,"push":true,"admin":false}}]}`), nil
		default:
			t.Fatalf("unexpected GitHub API path %q", request.URL.Path)
			return nil, errors.New("unexpected path")
		}
	})
	appClient, err := NewGitHubAppClient(GitHubAppConfig{AppID: DataTugGitHubAppID, ClientID: "id", ClientSecret: "secret", CallbackURL: "https://datatug.app/github/callback"}, &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	tokens := testTokens(time.Now().Add(time.Hour), time.Now().Add(2*time.Hour))
	user := appClient.UserClient(tokens)
	actor, err := user.CurrentUser(context.Background())
	if err != nil || actor != (GitHubActor{ID: 101, Login: "alice"}) {
		t.Fatalf("CurrentUser() = (%+v, %v)", actor, err)
	}
	ref := RepositoryRef{ID: 44, Owner: "acme", Name: "private"}
	repository, err := user.Repository(context.Background(), ref)
	if err != nil || repository.DefaultBranch != "main" || !repository.Permissions.Push {
		t.Fatalf("Repository() = (%+v, %v)", repository, err)
	}
	if _, err = user.Repository(context.Background(), RepositoryRef{ID: 45, Owner: "acme", Name: "private"}); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Fatalf("Repository immutable ID mismatch error = %v", err)
	}
	repositories, err := user.DataTugRepositories(context.Background())
	if err != nil || len(repositories) != 3 || repositories[0].ID != ref.ID || repositories[0].EffectivePermission != RepositoryWrite || repositories[1].EffectivePermission != RepositoryRead || repositories[2].EffectivePermission != RepositoryRead {
		t.Fatalf("DataTugRepositories() returned %+v, err=%v", repositories, err)
	}
	if len(requests) != 6 || requests[3] != "/user/installations?per_page=100&page=1" || requests[4] != "/user/installations/501/repositories?per_page=100&page=1" || requests[5] != "/user/installations/503/repositories?per_page=100&page=1" {
		t.Fatalf("GitHub API requests = %v", requests)
	}
}

func TestGitHubUserClientRejectsMalformedRepositoryListings(t *testing.T) {
	for _, test := range []struct {
		name      string
		path      string
		status    int
		body      string
		transport error
	}{
		{name: "API denial", path: "/user/installations", status: http.StatusForbidden, body: `{}`},
		{name: "invalid JSON", path: "/user/installations", status: http.StatusOK, body: `[`},
		{name: "missing suspension state", path: "/user/installations", status: http.StatusOK, body: `{"total_count":1,"installations":[{"id":501,"app_id":5223634,"permissions":{"contents":"write"}}]}`},
		{name: "trailing JSON", path: "/user/installations", status: http.StatusOK, body: `{"total_count":0,"installations":[]} {}`},
		{name: "oversized response", path: "/user/installations", status: http.StatusOK, body: `{"total_count":0,"installations":[]}` + strings.Repeat(" ", maxGitHubResponseBytes+1)},
		{name: "incomplete installation page", path: "/user/installations", status: http.StatusOK, body: `{"total_count":1,"installations":[]}`},
		{name: "missing immutable node ID", path: "/user/installations/501/repositories", status: http.StatusOK, body: `{"total_count":1,"repositories":[{"id":44,"name":"private","full_name":"acme/private","default_branch":"main","owner":{"login":"acme"},"permissions":{"pull":true,"push":true,"admin":false}}]}`},
		{name: "invalid repository name", path: "/user/installations/501/repositories", status: http.StatusOK, body: `{"total_count":1,"repositories":[{"id":44,"node_id":"R_kgDOABC","name":"bad/name","full_name":"acme/bad/name","default_branch":"main","owner":{"login":"acme"},"permissions":{"pull":true,"push":true,"admin":false}}]}`},
		{name: "missing default branch metadata", path: "/user/installations/501/repositories", status: http.StatusOK, body: `{"total_count":1,"repositories":[{"id":44,"node_id":"R_kgDOABC","name":"private","full_name":"acme/private","owner":{"login":"acme"},"permissions":{"pull":true,"push":true,"admin":false}}]}`},
		{name: "invalid default branch", path: "/user/installations/501/repositories", status: http.StatusOK, body: `{"total_count":1,"repositories":[{"id":44,"node_id":"R_kgDOABC","name":"private","full_name":"acme/private","default_branch":"bad branch","owner":{"login":"acme"},"permissions":{"pull":true,"push":true,"admin":false}}]}`},
		{name: "missing user permissions", path: "/user/installations/501/repositories", status: http.StatusOK, body: `{"total_count":1,"repositories":[{"id":44,"node_id":"R_kgDOABC","name":"private","full_name":"acme/private","default_branch":"main","owner":{"login":"acme"},"permissions":{"pull":true,"push":true}}]}`},
		{name: "network failure", path: "/user/installations", transport: errors.New("private transport failure")},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, err := NewGitHubAppClient(GitHubAppConfig{
				AppID: DataTugGitHubAppID, ClientID: "client-id", ClientSecret: "client-secret",
				CallbackURL: "https://datatug.app/github/callback",
			}, &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				if request.URL.Path != "/user/installations" && request.URL.Path != "/user/installations/501/repositories" {
					t.Fatalf("repository listing requested unexpected path %q", request.URL.Path)
				}
				if test.transport != nil {
					return nil, test.transport
				}
				body := test.body
				if request.URL.Path != test.path {
					body = `{"total_count":1,"installations":[{"id":501,"app_id":5223634,"suspended_at":null,"permissions":{"contents":"write"}}]}`
				}
				response := jsonResponse(body)
				response.StatusCode = test.status
				return response, nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			repositories, err := client.UserClient(testTokens(time.Now().Add(time.Hour), time.Now().Add(2*time.Hour))).DataTugRepositories(context.Background())
			if !errors.Is(err, ErrGitHubRepositoryDenied) || repositories != nil {
				t.Fatalf("DataTugRepositories() = (%+v, %v), want no partial authorization", repositories, err)
			}
		})
	}
}

func TestRepoBoundTransportAllowsOnlySelectedRepositoryOperations(t *testing.T) {
	ref := RepositoryRef{ID: 44, Owner: "acme", Name: "private"}
	readQuery := `{"operationName":"GetRepo","query":"query GetRepo { repository(owner: \"acme\", name: \"private\") { id } }","variables":{"input":{"owner":"acme","name":"private"}}}`
	writeCommit := `{"operationName":"CreateCommitOnBranch","query":"mutation CreateCommitOnBranch { createCommitOnBranch(input: $input) { commit { oid } } }","variables":{"input":{"branch":{"repositoryNameWithOwner":"acme/private"},"expectedHeadOid":"` + strings.Repeat("a", 40) + `"}}}`
	updateRefs := `{"operationName":"UpdateRefs","query":"mutation UpdateRefs { updateRefs(input: $input) { clientMutationId } }","variables":{"input":{"repositoryId":"R_kgDOABC","refUpdates":[{"name":"refs/heads/main","beforeOid":"a","afterOid":"b","force":false}]}}}`
	createRef := `{"operationName":"CreateRef","query":"mutation CreateRef { createRef(input: $input) { ref { id } } }","variables":{"input":{"repositoryId":"R_kgDOABC","name":"refs/heads/main","oid":"a"}}}`
	tests := []struct {
		name      string
		method    string
		url       string
		operation RepositoryOperation
		body      string
		allowed   bool
	}{
		{name: "selected repository read", method: http.MethodGet, url: "https://api.github.com/repos/acme/private/git/trees/main", operation: RepositoryRead, allowed: true},
		{name: "different repository", method: http.MethodGet, url: "https://api.github.com/repos/acme/other/git/trees/main", operation: RepositoryRead},
		{name: "non GitHub host", method: http.MethodGet, url: "https://api.github.test/repos/acme/private/git/trees/main", operation: RepositoryRead},
		{name: "read cannot post", method: http.MethodPost, url: "https://api.github.com/repos/acme/private/git/refs", operation: RepositoryRead},
		{name: "write selected repository mutation", method: http.MethodPost, url: "https://api.github.com/repos/acme/private/git/refs", operation: RepositoryWrite, allowed: true},
		{name: "read client cannot post GraphQL", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryRead, body: readQuery},
		{name: "write-scoped client can issue selected repository query", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: readQuery, allowed: true},
		{name: "write actor cannot mutate through read client", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryRead, body: writeCommit},
		{name: "selected repository create commit", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: writeCommit, allowed: true},
		{name: "nested commit target in variables array is scoped", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: `{"operationName":"CreateCommitOnBranch","query":"mutation CreateCommitOnBranch { createCommitOnBranch(input: $input) { commit { oid } } }","variables":{"input":{"changes":[{"target":{"repositoryNameWithOwner":"acme/private"}}],"expectedHeadOid":"` + strings.Repeat("a", 40) + `"}}}`, allowed: true},
		{name: "nested commit target for another repository is denied", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: `{"operationName":"CreateCommitOnBranch","query":"mutation CreateCommitOnBranch { createCommitOnBranch(input: $input) { commit { oid } } }","variables":{"input":{"changes":[{"target":{"repositoryNameWithOwner":"acme/other"}}],"expectedHeadOid":"` + strings.Repeat("a", 40) + `"}}}`},
		{name: "nested selected repository query in variables array is scoped", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: `{"operationName":"GetRepo","query":"query GetRepo { repository { id } }","variables":{"filters":[{"target":{"owner":"acme","name":"private"}}]}}`, allowed: true},
		{name: "nested query for another repository is denied", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: `{"operationName":"GetRepo","query":"query GetRepo { repository { id } }","variables":{"filters":[{"target":{"owner":"acme","name":"other"}}]}}`},
		{name: "create commit without operation name is parsed from query", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: strings.Replace(writeCommit, `"operationName":"CreateCommitOnBranch"`, `"operationName":""`, 1), allowed: true},
		{name: "create commit cannot target another repository", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: strings.Replace(writeCommit, "acme/private", "acme/other", 1)},
		{name: "create commit requires expected head", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: strings.Replace(writeCommit, `,"expectedHeadOid":"`+strings.Repeat("a", 40)+`"`, "", 1)},
		{name: "selected repository multi ref CAS", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: updateRefs, allowed: true},
		{name: "query cannot smuggle force ref update", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: strings.Replace(updateRefs, `"force":false`, `"force":true`, 1)},
		{name: "multi ref CAS requires pinned repository ID", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: strings.Replace(updateRefs, "R_kgDOABC", "R_kgDOOTHER", 1)},
		{name: "multi ref CAS requires at least one ref", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: strings.Replace(updateRefs, `"refUpdates":[{"name":"refs/heads/main","beforeOid":"a","afterOid":"b","force":false}]`, `"refUpdates":[]`, 1)},
		{name: "multi ref CAS rejects malformed ref update", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: strings.Replace(updateRefs, `"refUpdates":[{"name":"refs/heads/main","beforeOid":"a","afterOid":"b","force":false}]`, `"refUpdates":[null]`, 1)},
		{name: "selected repository create ref", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: createRef, allowed: true},
		{name: "create ref rejects another repository", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: strings.Replace(createRef, "R_kgDOABC", "R_kgDOOTHER", 1)},
		{name: "unrecognized GraphQL mutation is denied", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: `{"operationName":"DeleteRepository","query":"mutation DeleteRepository { deleteRepository(input: $input) { clientMutationId } }","variables":{"input":{"owner":"acme","name":"private"}}}`},
		{name: "malformed GraphQL JSON is denied", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite, body: `not-json`},
		{name: "GraphQL GET is denied", method: http.MethodGet, url: "https://api.github.com/graphql", operation: RepositoryRead, body: readQuery},
		{name: "empty GraphQL body", method: http.MethodPost, url: "https://api.github.com/graphql", operation: RepositoryWrite},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var roundTrips int
			transport := repoBoundRoundTripper{
				base: roundTripFunc(func(*http.Request) (*http.Response, error) {
					roundTrips++
					return jsonResponse(`{}`), nil
				}),
				repository: ref, repositoryNodeID: "R_kgDOABC", operation: test.operation,
			}
			request, err := http.NewRequest(test.method, test.url, strings.NewReader(test.body))
			if err != nil {
				t.Fatal(err)
			}
			_, err = transport.RoundTrip(request)
			if (err == nil) != test.allowed || (roundTrips == 1) != test.allowed {
				t.Fatalf("RoundTrip() error=%v base calls=%d allowed=%t", err, roundTrips, test.allowed)
			}
		})
	}
	if got := graphQLOperationName("mutation UpdateRefs($input: Input!) { updateRefs(input: $input) }"); got != "UpdateRefs" {
		t.Fatalf("graphQLOperationName() = %q", got)
	}
	if got := graphQLOperationName("query { viewer { login } }"); got != "" {
		t.Fatalf("anonymous graphQLOperationName() = %q", got)
	}
}

func TestGitHubTokenValueFormattingNeverExposesCredentials(t *testing.T) {
	tokens := testTokens(time.Now().Add(time.Hour), time.Now().Add(2*time.Hour))
	for label, got := range map[string]string{
		"String": tokens.String(), "GoString": tokens.GoString(),
		"fmt Stringer": fmt.Sprint(tokens), "fmt GoStringer": fmt.Sprintf("%#v", tokens),
	} {
		if strings.Contains(got, "access-secret") || strings.Contains(got, "refresh-secret") {
			t.Errorf("%s() leaked OAuth token: %q", label, got)
		}
	}
	encoded, err := json.Marshal(tokens)
	if err != nil || string(encoded) != `{"redacted":true}` {
		t.Fatalf("MarshalJSON() = %s, %v", encoded, err)
	}
}

func TestScopedHTTPClientBindsActorTokenAndStopsRedirects(t *testing.T) {
	var requests int
	var authorization string
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		requests++
		authorization = request.Header.Get("Authorization")
		response := jsonResponse(`{}`)
		response.StatusCode = http.StatusFound
		response.Header.Set("Location", "https://attacker.example/private")
		return response, nil
	})
	app, err := NewGitHubAppClient(GitHubAppConfig{AppID: DataTugGitHubAppID, ClientID: "id", ClientSecret: "secret", CallbackURL: "https://datatug.app/github/callback"}, &http.Client{Transport: transport, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	repository := RepositoryRef{ID: 44, Owner: "acme", Name: "private"}
	client := app.ScopedHTTPClient(testTokens(time.Now().Add(time.Hour), time.Now().Add(2*time.Hour)), repository, "R_kgDOABC", RepositoryRead)
	response, err := client.Get("https://api.github.com/repos/acme/private/git/refs/heads/main")
	if err != nil {
		t.Fatalf("scoped GET with non-followed response error = %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusFound || requests != 1 || authorization != "Bearer access-secret" {
		t.Fatalf("scoped response status=%d requests=%d authorization=%q", response.StatusCode, requests, authorization)
	}
	if _, err = client.Get("https://api.github.com/repos/acme/other/git/refs/heads/main"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Fatalf("scoped client access to another repository error = %v", err)
	}
	if strings.Contains(app.String(), "secret") {
		t.Fatalf("GitHub App client String() exposed config: %q", app.String())
	}
}

func mustReadBody(t *testing.T, request *http.Request) string {
	t.Helper()
	body, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
