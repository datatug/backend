package githubauth4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	githubOAuthAuthorizeURL = "https://github.com/login/oauth/authorize"
	githubOAuthTokenURL     = "https://github.com/login/oauth/access_token" // #nosec G101 -- public OAuth endpoint URL, not a credential.
	githubAPIURL            = "https://api.github.com"
	githubAPIVersion        = "2022-11-28"
	maxGitHubResponseBytes  = 2 << 20
	githubInventoryPageSize = 100
	maxGitHubInventoryPages = 100
	maxGitHubInventoryItems = githubInventoryPageSize * maxGitHubInventoryPages
)

type GitHubAppClient struct {
	config       GitHubAppConfig
	httpClient   *http.Client
	now          func() time.Time
	oauthAppMode bool
}

func NewGitHubAppClient(config GitHubAppConfig, client *http.Client) (*GitHubAppClient, error) {
	if config.AppID != DataTugGitHubAppID || strings.TrimSpace(config.ClientID) == "" || strings.TrimSpace(config.ClientSecret) == "" || !validCallbackURL(config.CallbackURL) {
		return nil, ErrGitHubAppNotConfigured
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &GitHubAppClient{config: config, httpClient: client, now: time.Now}, nil
}

func (c *GitHubAppClient) AuthorizationURL(state, codeChallenge string, repositoryID int64) (string, error) {
	if state == "" || codeChallenge == "" || repositoryID < 0 {
		return "", ErrGitHubAppNotConfigured
	}
	u, err := url.Parse(githubOAuthAuthorizeURL)
	if err != nil {
		return "", ErrGitHubAppNotConfigured
	}
	q := u.Query()
	q.Set("client_id", c.config.ClientID)
	q.Set("redirect_uri", c.config.CallbackURL)
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	if repositoryID > 0 {
		q.Set("repository_id", strconv.FormatInt(repositoryID, 10))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (c *GitHubAppClient) Exchange(ctx context.Context, code, verifier string) (OAuthTokens, error) {
	if code == "" || verifier == "" {
		return OAuthTokens{}, ErrOAuthStateInvalid
	}
	return c.exchange(ctx, url.Values{
		"client_id":     {c.config.ClientID},
		"client_secret": {c.config.ClientSecret},
		"code":          {code},
		"redirect_uri":  {c.config.CallbackURL},
		"code_verifier": {verifier},
	})
}

func (c *GitHubAppClient) Refresh(ctx context.Context, refreshToken string) (OAuthTokens, error) {
	if refreshToken == "" {
		return OAuthTokens{}, ErrReauthorizationRequired
	}
	return c.exchange(ctx, url.Values{
		"client_id":     {c.config.ClientID},
		"client_secret": {c.config.ClientSecret},
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
}

func (c *GitHubAppClient) exchange(ctx context.Context, form url.Values) (OAuthTokens, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, githubOAuthTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return OAuthTokens{}, ErrReauthorizationRequired
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := doWithoutRedirects(c.httpClient, req)
	if err != nil {
		return OAuthTokens{}, ErrReauthorizationRequired
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return OAuthTokens{}, ErrReauthorizationRequired
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGitHubResponseBytes))
	if err != nil {
		return OAuthTokens{}, ErrReauthorizationRequired
	}
	var wire struct {
		AccessToken           string `json:"access_token"`
		RefreshToken          string `json:"refresh_token"`
		ExpiresIn             int64  `json:"expires_in"`
		RefreshTokenExpiresIn int64  `json:"refresh_token_expires_in"`
		Error                 string `json:"error"`
	}
	maxSeconds := int64((1<<63 - 1) / int64(time.Second))
	if json.Unmarshal(body, &wire) != nil || wire.Error != "" || wire.AccessToken == "" || (wire.ExpiresIn > maxSeconds) || (wire.RefreshTokenExpiresIn > maxSeconds) {
		return OAuthTokens{}, ErrReauthorizationRequired
	}
	now := c.now()
	if c.oauthAppMode {
		if wire.RefreshToken == "" {
			if wire.ExpiresIn != 0 || wire.RefreshTokenExpiresIn != 0 {
				return OAuthTokens{}, ErrReauthorizationRequired
			}
			return newOAuthAppTokens(wire.AccessToken, "", time.Time{}, time.Time{})
		}
		if wire.ExpiresIn <= 0 || wire.RefreshTokenExpiresIn <= 0 {
			return OAuthTokens{}, ErrReauthorizationRequired
		}
		return newOAuthAppTokens(wire.AccessToken, wire.RefreshToken, now.Add(time.Duration(wire.ExpiresIn)*time.Second), now.Add(time.Duration(wire.RefreshTokenExpiresIn)*time.Second))
	}
	if wire.ExpiresIn <= 0 || wire.RefreshTokenExpiresIn <= 0 {
		return OAuthTokens{}, ErrReauthorizationRequired
	}
	tokens, err := newOAuthTokens(
		wire.AccessToken,
		wire.RefreshToken,
		now.Add(time.Duration(wire.ExpiresIn)*time.Second),
		now.Add(time.Duration(wire.RefreshTokenExpiresIn)*time.Second),
	)
	if err != nil {
		return OAuthTokens{}, ErrReauthorizationRequired
	}
	return tokens, nil
}

// GitHubOAuthAppClient uses the existing DataTug OAuth App identity. It does
// not depend on a GitHub App installation and requests classic repo+workflow
// scopes together at the create-submit consent step.
type GitHubOAuthAppClient struct {
	config GitHubOAuthAppConfig
	inner  *GitHubAppClient
}

func NewGitHubOAuthAppClient(config GitHubOAuthAppConfig, client *http.Client) (*GitHubOAuthAppClient, error) {
	if strings.TrimSpace(config.ClientID) == "" || strings.TrimSpace(config.ClientSecret) == "" || !validCallbackURL(config.CallbackURL) {
		return nil, ErrGitHubOAuthAppNotConfigured
	}
	inner, err := NewGitHubAppClient(GitHubAppConfig{AppID: DataTugGitHubAppID, ClientID: config.ClientID, ClientSecret: config.ClientSecret, CallbackURL: config.CallbackURL}, client)
	if err != nil {
		return nil, err
	}
	inner.oauthAppMode = true
	return &GitHubOAuthAppClient{config: config, inner: inner}, nil
}

func (c *GitHubOAuthAppClient) AuthorizationURL(state, challenge string, repositoryID int64) (string, error) {
	return c.AuthorizationURLWithScopes(state, challenge, repositoryID, []string{"repo", "workflow"})
}
func (c *GitHubOAuthAppClient) AuthorizationURLWithScopes(state, challenge string, repositoryID int64, scopes []string) (string, error) {
	if repositoryID != 0 {
		return "", ErrGitHubOAuthAppNotConfigured
	}
	if !validOAuthScopes(scopes) {
		return "", ErrGitHubScopesDenied
	}
	raw, err := c.inner.AuthorizationURL(state, challenge, 0)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", ErrGitHubOAuthAppNotConfigured
	}
	q := u.Query()
	q.Set("scope", strings.Join(scopes, " "))
	u.RawQuery = q.Encode()
	return u.String(), nil
}
func (c *GitHubOAuthAppClient) Exchange(ctx context.Context, code, verifier string) (OAuthTokens, error) {
	return c.inner.Exchange(ctx, code, verifier)
}
func (c *GitHubOAuthAppClient) Refresh(ctx context.Context, token string) (OAuthTokens, error) {
	return c.inner.Refresh(ctx, token)
}
func (c *GitHubOAuthAppClient) UserClient(tokens OAuthTokens) repositoryUserClient {
	return c.inner.UserClient(tokens)
}
func (c *GitHubOAuthAppClient) ScopedHTTPClient(tokens OAuthTokens, repo RepositoryRef, nodeID string, operation RepositoryOperation) *http.Client {
	return c.inner.ScopedHTTPClient(tokens, repo, nodeID, operation)
}

func (c *GitHubAppClient) UserClient(tokens OAuthTokens) repositoryUserClient {
	return &githubUserClient{client: c.httpClient, accessToken: tokens.accessToken}
}

func (c *GitHubAppClient) ScopedHTTPClient(tokens OAuthTokens, repo RepositoryRef, nodeID string, operation RepositoryOperation) *http.Client {
	base := c.httpClient.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	return &http.Client{
		Transport: repoBoundRoundTripper{
			base:             bearerRoundTripper{base: base, token: tokens.accessToken},
			repository:       repo,
			repositoryNodeID: nodeID,
			operation:        operation,
		},
		Timeout: c.httpClient.Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type githubUserClient struct {
	client      *http.Client
	accessToken string
}

func (c *githubUserClient) CurrentUser(ctx context.Context) (GitHubActor, error) {
	actor, _, err := c.CurrentUserScopes(ctx)
	return actor, err
}

// CurrentUserScopes returns actor identity and authoritative granted classic
// scopes from the same fresh api.github.com/user response.
func (c *githubUserClient) CurrentUserScopes(ctx context.Context) (GitHubActor, []string, error) {
	var wire struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	}
	u, _ := url.Parse(githubAPIURL + "/user")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return GitHubActor{}, nil, requestFailure("github_transport", ErrGitHubActorMismatch, err, 0)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("Authorization", "Bearer "+c.accessToken)
	resp, err := doWithoutRedirects(c.client, req)
	if err != nil {
		return GitHubActor{}, nil, requestFailure("github_transport", ErrGitHubActorMismatch, err, 0)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return GitHubActor{}, nil, requestFailure("github_status", ErrGitHubActorMismatch, nil, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGitHubResponseBytes))
	if err != nil {
		return GitHubActor{}, nil, requestFailure("github_decode", ErrGitHubActorMismatch, err, 0)
	}
	if err = json.Unmarshal(body, &wire); err != nil {
		return GitHubActor{}, nil, requestFailure("github_decode", ErrGitHubActorMismatch, err, 0)
	}
	if wire.ID <= 0 || strings.TrimSpace(wire.Login) == "" {
		return GitHubActor{}, nil, ErrGitHubActorMismatch
	}
	scopes := make([]string, 0)
	for _, scope := range strings.Split(resp.Header.Get("X-OAuth-Scopes"), ",") {
		if scope = strings.TrimSpace(scope); scope != "" {
			scopes = append(scopes, scope)
		}
	}
	return GitHubActor{ID: wire.ID, Login: wire.Login}, scopes, nil
}

func (c *githubUserClient) Repository(ctx context.Context, ref RepositoryRef) (GitHubRepository, error) {
	if err := ref.Validate(); err != nil {
		return GitHubRepository{}, ErrGitHubRepositoryDenied
	}
	path := "/repos/" + url.PathEscape(ref.Owner) + "/" + url.PathEscape(ref.Name)
	var wire struct {
		ID            int64  `json:"id"`
		NodeID        string `json:"node_id"`
		Name          string `json:"name"`
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
		Owner         struct {
			Login string `json:"login"`
		} `json:"owner"`
		Permissions GitHubRepositoryPermissions `json:"permissions"`
	}
	if err := c.get(ctx, path, &wire); err != nil {
		return GitHubRepository{}, requestFailure("provider_repository", ErrGitHubRepositoryDenied, err, 0)
	}
	owner := wire.Owner.Login
	if owner == "" {
		owner, _, _ = strings.Cut(wire.FullName, "/")
	}
	if wire.ID != ref.ID || wire.NodeID == "" || !strings.EqualFold(owner, ref.Owner) || !strings.EqualFold(wire.Name, ref.Name) || (wire.DefaultBranch != "" && !validBranchName(wire.DefaultBranch)) {
		return GitHubRepository{}, ErrGitHubRepositoryDenied
	}
	return GitHubRepository{ID: wire.ID, NodeID: wire.NodeID, Owner: owner, Name: wire.Name, DefaultBranch: wire.DefaultBranch, Permissions: wire.Permissions}, nil
}

func (c *githubUserClient) RepositoryByName(ctx context.Context, owner, name string) (GitHubRepository, error) {
	if !validGitHubName(owner) || !validGitHubName(name) {
		return GitHubRepository{}, ErrGitHubRepositoryDenied
	}
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
	var wire struct {
		ID            int64   `json:"id"`
		NodeID        string  `json:"node_id"`
		Name          string  `json:"name"`
		FullName      string  `json:"full_name"`
		DefaultBranch *string `json:"default_branch"`
		Owner         struct {
			Login string `json:"login"`
		} `json:"owner"`
		Permissions GitHubRepositoryPermissions `json:"permissions"`
	}
	if err := c.get(ctx, path, &wire); err != nil {
		return GitHubRepository{}, requestFailure("provider_repository", ErrGitHubRepositoryDenied, err, 0)
	}
	if wire.ID <= 0 || strings.TrimSpace(wire.NodeID) == "" || !validGitHubName(wire.Name) || !strings.EqualFold(wire.Name, name) ||
		!validGitHubName(wire.Owner.Login) || !strings.EqualFold(wire.Owner.Login, owner) ||
		!strings.EqualFold(wire.FullName, wire.Owner.Login+"/"+wire.Name) || wire.DefaultBranch == nil || (*wire.DefaultBranch != "" && !validBranchName(*wire.DefaultBranch)) {
		return GitHubRepository{}, ErrGitHubRepositoryDenied
	}
	return GitHubRepository{ID: wire.ID, NodeID: wire.NodeID, Owner: wire.Owner.Login, Name: wire.Name, DefaultBranch: *wire.DefaultBranch, Permissions: wire.Permissions}, nil
}

func (c *githubUserClient) DataTugRepositories(ctx context.Context) ([]GitHubRepository, error) {
	type installation struct {
		ID          int64           `json:"id"`
		AppID       int64           `json:"app_id"`
		SuspendedAt json.RawMessage `json:"suspended_at"`
		Permissions struct {
			Contents string `json:"contents"`
		} `json:"permissions"`
	}
	installations, err := listGitHubPages[installation](ctx, c, "/user/installations", "installations")
	if err != nil {
		return nil, ErrGitHubRepositoryDenied
	}

	result := make([]GitHubRepository, 0)
	seenInstallations := make(map[int64]struct{}, len(installations))
	seenRepositories := make(map[int64]struct{})
	seenRepositoryNames := make(map[string]struct{})
	inventoryRepositoryCount := 0
	for _, install := range installations {
		if install.ID <= 0 || install.AppID <= 0 || len(install.SuspendedAt) == 0 {
			return nil, ErrGitHubRepositoryDenied
		}
		if _, exists := seenInstallations[install.ID]; exists {
			return nil, ErrGitHubRepositoryDenied
		}
		seenInstallations[install.ID] = struct{}{}
		suspended := string(install.SuspendedAt) != "null"
		if suspended {
			var suspendedAt time.Time
			if json.Unmarshal(install.SuspendedAt, &suspendedAt) != nil || suspendedAt.IsZero() {
				return nil, ErrGitHubRepositoryDenied
			}
		}
		if install.AppID != DataTugGitHubAppID || suspended {
			continue
		}
		contents := strings.ToLower(install.Permissions.Contents)
		if contents != "read" && contents != "write" {
			return nil, ErrGitHubRepositoryDenied
		}
		path := fmt.Sprintf("/user/installations/%d/repositories", install.ID)
		type repositoryItem struct {
			ID            int64   `json:"id"`
			NodeID        string  `json:"node_id"`
			Name          string  `json:"name"`
			FullName      string  `json:"full_name"`
			DefaultBranch *string `json:"default_branch"`
			Owner         struct {
				Login string `json:"login"`
			} `json:"owner"`
			Permissions struct {
				Pull  *bool `json:"pull"`
				Push  *bool `json:"push"`
				Admin *bool `json:"admin"`
			} `json:"permissions"`
		}
		items, listErr := listGitHubPages[repositoryItem](ctx, c, path, "repositories")
		if listErr != nil {
			return nil, ErrGitHubRepositoryDenied
		}
		inventoryRepositoryCount += len(items)
		if inventoryRepositoryCount > maxGitHubInventoryItems {
			return nil, ErrGitHubRepositoryDenied
		}
		for _, item := range items {
			if item.ID <= 0 || strings.TrimSpace(item.NodeID) == "" || !validGitHubName(item.Owner.Login) || !validGitHubName(item.Name) ||
				!strings.EqualFold(item.FullName, item.Owner.Login+"/"+item.Name) || item.DefaultBranch == nil || (*item.DefaultBranch != "" && !validBranchName(*item.DefaultBranch)) ||
				item.Permissions.Pull == nil || item.Permissions.Push == nil || item.Permissions.Admin == nil {
				return nil, ErrGitHubRepositoryDenied
			}
			if _, exists := seenRepositories[item.ID]; exists {
				return nil, ErrGitHubRepositoryDenied
			}
			nameKey := strings.ToLower(item.FullName)
			if _, exists := seenRepositoryNames[nameKey]; exists {
				return nil, ErrGitHubRepositoryDenied
			}
			seenRepositories[item.ID] = struct{}{}
			seenRepositoryNames[nameKey] = struct{}{}
			userPermissions := GitHubRepositoryPermissions{Pull: *item.Permissions.Pull, Push: *item.Permissions.Push, Admin: *item.Permissions.Admin}
			if !userPermissions.Pull {
				continue
			}
			repository := GitHubRepository{ID: item.ID, NodeID: item.NodeID, Owner: item.Owner.Login, Name: item.Name, DefaultBranch: *item.DefaultBranch, Permissions: userPermissions, EffectivePermission: RepositoryRead}
			if contents == "write" && (userPermissions.Push || userPermissions.Admin) {
				repository.EffectivePermission = RepositoryWrite
			}
			result = append(result, repository)
			if len(result) > maxGitHubInventoryItems {
				return nil, ErrGitHubRepositoryDenied
			}
		}
	}
	return result, nil
}

func (c *githubUserClient) OAuthRepositories(ctx context.Context) ([]GitHubRepository, error) {
	const pageSize = 100
	seenIDs := map[int64]bool{}
	seenNames := map[string]bool{}
	result := make([]GitHubRepository, 0)
	for page := 1; page <= maxGitHubInventoryPages; page++ {
		path := fmt.Sprintf("/user/repos?per_page=%d&page=%d&affiliation=owner,collaborator,organization_member&sort=full_name", pageSize, page)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, githubAPIURL+path, nil)
		if err != nil {
			return nil, ErrGitHubRepositoryDenied
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
		req.Header.Set("Authorization", "Bearer "+c.accessToken)
		resp, err := doWithoutRedirects(c.client, req)
		if err != nil {
			return nil, ErrGitHubRepositoryDenied
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxGitHubResponseBytes+1))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || readErr != nil || len(body) > maxGitHubResponseBytes {
			return nil, ErrGitHubRepositoryDenied
		}
		var items []struct {
			ID            int64   `json:"id"`
			NodeID        string  `json:"node_id"`
			Name          string  `json:"name"`
			FullName      string  `json:"full_name"`
			DefaultBranch *string `json:"default_branch"`
			Owner         struct {
				Login string `json:"login"`
			} `json:"owner"`
			Permissions struct {
				Pull  *bool `json:"pull"`
				Push  *bool `json:"push"`
				Admin *bool `json:"admin"`
			} `json:"permissions"`
		}
		if json.Unmarshal(body, &items) != nil || items == nil {
			return nil, ErrGitHubRepositoryDenied
		}
		if len(items) > pageSize {
			return nil, ErrGitHubRepositoryDenied
		}
		for _, item := range items {
			if item.ID <= 0 || item.NodeID == "" || !validGitHubName(item.Owner.Login) || !validGitHubName(item.Name) || !strings.EqualFold(item.FullName, item.Owner.Login+"/"+item.Name) || item.DefaultBranch == nil || (*item.DefaultBranch != "" && !validBranchName(*item.DefaultBranch)) || item.Permissions.Pull == nil || item.Permissions.Push == nil || item.Permissions.Admin == nil {
				return nil, ErrGitHubRepositoryDenied
			}
			name := strings.ToLower(item.FullName)
			if seenIDs[item.ID] || seenNames[name] {
				return nil, ErrGitHubRepositoryDenied
			}
			seenIDs[item.ID] = true
			seenNames[name] = true
			permissions := GitHubRepositoryPermissions{Pull: *item.Permissions.Pull, Push: *item.Permissions.Push, Admin: *item.Permissions.Admin}
			if !permissions.Pull {
				continue
			}
			level := RepositoryRead
			if permissions.Push || permissions.Admin {
				level = RepositoryWrite
			}
			result = append(result, GitHubRepository{ID: item.ID, NodeID: item.NodeID, Owner: item.Owner.Login, Name: item.Name, DefaultBranch: *item.DefaultBranch, Permissions: permissions, EffectivePermission: level})
			if len(result) > maxGitHubInventoryItems {
				return nil, ErrGitHubRepositoryDenied
			}
		}
		if len(items) < pageSize {
			return result, nil
		}
	}
	return nil, ErrGitHubRepositoryDenied
}

func listGitHubPages[T any](ctx context.Context, client *githubUserClient, path, arrayField string) ([]T, error) {
	items := make([]T, 0)
	totalCount := -1
	for page := 1; page <= maxGitHubInventoryPages; page++ {
		pagePath := fmt.Sprintf("%s?per_page=%d&page=%d", path, githubInventoryPageSize, page)
		var envelope struct {
			TotalCount    int             `json:"total_count"`
			Installations json.RawMessage `json:"installations"`
			Repositories  json.RawMessage `json:"repositories"`
		}
		if err := client.get(ctx, pagePath, &envelope); err != nil || envelope.TotalCount < 0 || envelope.TotalCount > maxGitHubInventoryItems {
			return nil, ErrGitHubRepositoryDenied
		}
		if totalCount == -1 {
			totalCount = envelope.TotalCount
		} else if totalCount != envelope.TotalCount {
			return nil, ErrGitHubRepositoryDenied
		}
		pageJSON := envelope.Installations
		if arrayField == "repositories" {
			pageJSON = envelope.Repositories
		}
		var pageItems []T
		if len(pageJSON) == 0 || json.Unmarshal(pageJSON, &pageItems) != nil || pageItems == nil {
			return nil, ErrGitHubRepositoryDenied
		}
		remaining := totalCount - len(items)
		want := remaining
		if want > githubInventoryPageSize {
			want = githubInventoryPageSize
		}
		if want < 0 || len(pageItems) != want {
			return nil, ErrGitHubRepositoryDenied
		}
		items = append(items, pageItems...)
		if len(items) == totalCount {
			return items, nil
		}
	}
	return nil, ErrGitHubRepositoryDenied
}

func (c *githubUserClient) get(ctx context.Context, path string, target any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, githubAPIURL+path, nil)
	if err != nil {
		return requestFailure("github_request", errors.New("GitHub request could not be created"), err, 0)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("Authorization", "Bearer "+c.accessToken)
	resp, err := doWithoutRedirects(c.client, req)
	if err != nil {
		return requestFailure("github_transport", errors.New("GitHub authorization check failed"), err, 0)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return requestFailure("github_status", errors.New("GitHub authorization check was denied"), nil, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxGitHubResponseBytes+1))
	if err != nil || len(body) > maxGitHubResponseBytes {
		return requestFailure("github_decode", errors.New("GitHub authorization response was invalid"), err, 0)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err = decoder.Decode(target); err != nil {
		return requestFailure("github_decode", errors.New("GitHub authorization response was invalid"), err, 0)
	}
	if err = decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return requestFailure("github_decode", errors.New("GitHub authorization response was invalid"), err, 0)
	}
	return nil
}

func doWithoutRedirects(client *http.Client, request *http.Request) (*http.Response, error) {
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return copyClient.Do(request)
}

type bearerRoundTripper struct {
	base  http.RoundTripper
	token string
}

func (t bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.token == "" {
		return nil, ErrReauthorizationRequired
	}
	clone := req.Clone(req.Context())
	clone.Header = req.Header.Clone()
	clone.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(clone)
}

type repoBoundRoundTripper struct {
	base             http.RoundTripper
	repository       RepositoryRef
	repositoryNodeID string
	operation        RepositoryOperation
}

func (t repoBoundRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if !t.allowed(req) {
		return nil, ErrGitHubRepositoryDenied
	}
	return t.base.RoundTrip(req)
}

func (t repoBoundRoundTripper) allowed(req *http.Request) bool {
	if req.URL.Scheme != "https" || !strings.EqualFold(req.URL.Host, "api.github.com") || (req.Method != http.MethodGet && req.Method != http.MethodHead && t.operation != RepositoryWrite) {
		return false
	}
	if req.URL.Path == "/graphql" {
		return t.allowedGraphQL(req)
	}
	prefix := "/repos/" + t.repository.Owner + "/" + t.repository.Name + "/"
	if !strings.HasPrefix(strings.ToLower(req.URL.EscapedPath()), strings.ToLower(prefix)) {
		return false
	}
	if t.operation == RepositoryRead && req.Method != http.MethodGet && req.Method != http.MethodHead {
		return false
	}
	return true
}

func (t repoBoundRoundTripper) allowedGraphQL(req *http.Request) bool {
	if req.Method != http.MethodPost {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(req.Body, 1<<20))
	if err != nil {
		return false
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	var envelope struct {
		Query         string         `json:"query"`
		OperationName string         `json:"operationName"`
		Variables     map[string]any `json:"variables"`
	}
	if json.Unmarshal(body, &envelope) != nil || envelope.Query == "" {
		return false
	}
	operation := envelope.OperationName
	if operation == "" {
		operation = graphQLOperationName(envelope.Query)
	}
	if strings.Contains(strings.ToLower(envelope.Query), "mutation") && t.operation != RepositoryWrite {
		return false
	}
	switch strings.ToLower(operation) {
	case "createcommitonbranch":
		return t.operation == RepositoryWrite && hasRepositoryName(envelope.Variables, t.repository.Owner+"/"+t.repository.Name) && containsNonEmptyField(envelope.Variables, "expectedHeadOid")
	case "updaterefs":
		return t.operation == RepositoryWrite && hasRepositoryNodeID(envelope.Variables, t.repositoryNodeID) && validRefUpdates(envelope.Variables)
	case "createref":
		return t.operation == RepositoryWrite && hasRepositoryNodeID(envelope.Variables, t.repositoryNodeID)
	default:
		return !strings.Contains(strings.ToLower(envelope.Query), "mutation") && hasOwnerAndName(envelope.Variables, t.repository.Owner, t.repository.Name)
	}
}

func graphQLOperationName(query string) string {
	fields := strings.Fields(query)
	for i, field := range fields {
		if strings.EqualFold(field, "mutation") || strings.EqualFold(field, "query") {
			if i+1 < len(fields) && !strings.HasPrefix(fields[i+1], "{") {
				name := strings.Trim(fields[i+1], "{(")
				if end := strings.IndexAny(name, "({"); end >= 0 {
					name = name[:end]
				}
				return name
			}
			return ""
		}
	}
	return ""
}

func hasRepositoryName(value any, want string) bool {
	switch m := value.(type) {
	case map[string]any:
		if got, ok := m["repositoryNameWithOwner"].(string); ok && strings.EqualFold(got, want) {
			return true
		}
		for _, child := range m {
			if hasRepositoryName(child, want) {
				return true
			}
		}
	case []any:
		for _, child := range m {
			if hasRepositoryName(child, want) {
				return true
			}
		}
	}
	return hasOwnerAndName(value, strings.SplitN(want, "/", 2)[0], strings.SplitN(want, "/", 2)[1])
}

func hasOwnerAndName(value any, owner, name string) bool {
	switch v := value.(type) {
	case map[string]any:
		if gotOwner, ok := v["owner"].(string); ok {
			if gotName, ok := v["name"].(string); ok && strings.EqualFold(gotOwner, owner) && strings.EqualFold(gotName, name) {
				return true
			}
		}
		for _, child := range v {
			if hasOwnerAndName(child, owner, name) {
				return true
			}
		}
	case []any:
		for _, child := range v {
			if hasOwnerAndName(child, owner, name) {
				return true
			}
		}
	}
	return false
}

func hasRepositoryNodeID(value any, nodeID string) bool {
	if nodeID == "" {
		return false
	}
	switch v := value.(type) {
	case map[string]any:
		if got, ok := v["repositoryId"].(string); ok && got == nodeID {
			return true
		}
		for _, child := range v {
			if hasRepositoryNodeID(child, nodeID) {
				return true
			}
		}
	case []any:
		for _, child := range v {
			if hasRepositoryNodeID(child, nodeID) {
				return true
			}
		}
	}
	return false
}

func validRefUpdates(value any) bool {
	variables, ok := value.(map[string]any)
	if !ok {
		return false
	}
	input, ok := variables["input"].(map[string]any)
	if !ok {
		return false
	}
	updates, ok := input["refUpdates"].([]any)
	if !ok || len(updates) == 0 {
		return false
	}
	for _, update := range updates {
		fields, ok := update.(map[string]any)
		if !ok || strings.TrimSpace(stringField(fields, "name")) == "" || strings.TrimSpace(stringField(fields, "beforeOid")) == "" || strings.TrimSpace(stringField(fields, "afterOid")) == "" {
			return false
		}
		if force, ok := fields["force"].(bool); ok && force {
			return false
		}
	}
	return true
}

func containsNonEmptyField(value any, field string) bool {
	switch v := value.(type) {
	case map[string]any:
		if stringField(v, field) != "" {
			return true
		}
		for _, child := range v {
			if containsNonEmptyField(child, field) {
				return true
			}
		}
	case []any:
		for _, child := range v {
			if containsNonEmptyField(child, field) {
				return true
			}
		}
	}
	return false
}

func stringField(fields map[string]any, name string) string {
	value, _ := fields[name].(string)
	return value
}

func validCallbackURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

var _ appOAuthClient = (*GitHubAppClient)(nil)
var _ appOAuthClient = (*GitHubOAuthAppClient)(nil)

func (c *GitHubAppClient) String() string {
	return fmt.Sprintf("GitHub App client [%s]", DataTugGitHubAppSlug)
}
