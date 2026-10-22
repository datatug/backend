package quicksearch4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"golang.org/x/time/rate"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type PublicGitHubVerifier struct {
	client   *http.Client
	mu       sync.Mutex
	cache    map[string]cachedResponse
	inflight map[string]*inflightCall
	// Budgets cap quota-consuming authority round trips per instance; spent means unavailable.
	// Anonymous and authenticated callers draw on separate budgets so anonymous load cannot
	// deny registered users.
	anonBudget, authBudget *rate.Limiter
}

// GitHubBudgetPerHour keeps headroom in the server-owned OAuth app quota (5,000/hour).
const GitHubBudgetPerHour = 2000

func newGitHubBudget() *rate.Limiter {
	return rate.NewLimiter(rate.Every(time.Hour/GitHubBudgetPerHour), GitHubBudgetPerHour)
}

// canonicalEndpoint folds the case of repository endpoints (GitHub owner/repo names are
// case-insensitive) so case variants share one cache entry, one flight and one budget view.
func canonicalEndpoint(endpoint string) string {
	if strings.HasPrefix(endpoint, "/repos/") {
		return strings.ToLower(endpoint)
	}
	return endpoint
}

// cachedResponse backs conditional requests: a 304 is still a fresh authority check.
type cachedResponse struct {
	etag string
	body []byte
}
type inflightCall struct {
	done   chan struct{}
	body   []byte
	status int
	err    error
}

// maxConditionalEntries bounds the in-process ETag cache.
const maxConditionalEntries = 256

type PublicRepository struct {
	RepositoryID  int64
	OwnerID       int64
	DefaultBranch string
	Owner, Name   string
	Branch        string
}

var githubName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

func NewPublicGitHubVerifier(client *http.Client) *PublicGitHubVerifier {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &PublicGitHubVerifier{client: &c, cache: map[string]cachedResponse{}, inflight: map[string]*inflightCall{}, anonBudget: newGitHubBudget(), authBudget: newGitHubBudget()}
}

// fetch performs one GitHub GET. Concurrent identical calls in this process share one
// in-flight request and nothing is reused after it completes, except through a
// conditional request whose 304 reply proves the cached body is still current.
func (v *PublicGitHubVerifier) fetch(ctx context.Context, endpoint string) ([]byte, int, error) {
	actor := actorFrom(ctx)
	canonical := canonicalEndpoint(endpoint)
	flight := actor + "\x00" + canonical
	v.mu.Lock()
	if call, ok := v.inflight[flight]; ok {
		v.mu.Unlock()
		select {
		case <-call.done:
			return call.body, call.status, call.err
		case <-ctx.Done():
			return nil, 0, ErrUnavailable
		}
	}
	call := &inflightCall{done: make(chan struct{})}
	v.inflight[flight] = call
	cached := v.cache[canonical]
	v.mu.Unlock()
	budget := v.anonBudget
	if actor != "" {
		budget = v.authBudget
	}
	charged := budget != nil && strings.HasPrefix(endpoint, "/repos/")
	if charged && budget.TokensAt(time.Now()) < 1 {
		call.err = ErrUnavailable
	} else {
		var revalidated bool
		call.body, call.status, revalidated, call.err = v.roundTrip(context.WithoutCancel(ctx), endpoint, canonical, cached)
		// A 304 does not consume GitHub quota, so it does not consume the budget either.
		if charged && !revalidated {
			budget.Allow()
		}
	}
	v.mu.Lock()
	delete(v.inflight, flight)
	v.mu.Unlock()
	close(call.done)
	return call.body, call.status, call.err
}
func (v *PublicGitHubVerifier) roundTrip(ctx context.Context, endpoint, canonical string, cached cachedResponse) ([]byte, int, bool, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com"+endpoint, nil)
	if e != nil {
		return nil, 0, false, ErrDenied
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if cached.etag != "" {
		req.Header.Set("If-None-Match", cached.etag)
	}
	resp, e := v.client.Do(req)
	if e != nil {
		return nil, 0, false, ErrUnavailable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified && cached.etag != "" {
		return cached.body, 200, true, nil
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if e != nil {
		return nil, 0, false, ErrUnavailable
	}
	if resp.StatusCode == 200 && len(b) <= 1<<20 && strings.HasPrefix(endpoint, "/repos/") {
		if etag := resp.Header.Get("ETag"); etag != "" {
			v.mu.Lock()
			if len(v.cache) >= maxConditionalEntries {
				v.cache = map[string]cachedResponse{}
			}
			v.cache[canonical] = cachedResponse{etag: etag, body: b}
			v.mu.Unlock()
		}
	}
	return b, resp.StatusCode, false, nil
}
func (v *PublicGitHubVerifier) get(ctx context.Context, endpoint string, target any) error {
	b, status, e := v.fetch(ctx, endpoint)
	if e != nil {
		return e
	}
	switch {
	case status == 200:
	case status == 401 || status == 403 || status == 429 || status >= 500 || status == http.StatusNotModified:
		// A GitHub incident or rate limit is not an access decision.
		return ErrUnavailable
	default:
		return ErrDenied
	}
	if len(b) > 1<<20 || json.Unmarshal(b, target) != nil {
		return ErrDenied
	}
	return nil
}

// Resolve verifies live public visibility and that the folder holds a DataTug project manifest.
func (v *PublicGitHubVerifier) Resolve(ctx context.Context, owner, name, folder, branch string) (PublicRepository, error) {
	result, e := v.ResolveRepository(ctx, owner, name, folder, branch)
	if e != nil {
		return PublicRepository{}, e
	}
	body, e := v.ReadFile(ctx, result, result.Branch, folder+"/datatug-project.json")
	var manifest struct {
		ID string `json:"id"`
	}
	if errors.Is(e, ErrUnavailable) {
		return PublicRepository{}, ErrUnavailable
	}
	if e != nil || json.Unmarshal(body, &manifest) != nil || manifest.ID == "" {
		return PublicRepository{}, ErrDenied
	}
	return result, nil
}

// ResolveRepository is the one-call search-path check: live repository identity and public
// visibility (404 denies; 401/403/429/5xx and transport errors are unavailable). It does not
// read the project manifest.
func (v *PublicGitHubVerifier) ResolveRepository(ctx context.Context, owner, name, folder, branch string) (PublicRepository, error) {
	var result PublicRepository
	if v == nil || !githubName.MatchString(owner) || !githubName.MatchString(name) || !safeRelative(folder) || !validText(branch, 256, true) {
		return result, ErrInvalid
	}
	var repo struct {
		ID            int64  `json:"id"`
		Private       *bool  `json:"private"`
		Visibility    string `json:"visibility"`
		Name          string `json:"name"`
		DefaultBranch string `json:"default_branch"`
		Owner         struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
		} `json:"owner"`
	}
	if e := v.get(ctx, "/repos/"+owner+"/"+name, &repo); errors.Is(e, ErrUnavailable) {
		return result, e
	} else if e != nil || repo.ID <= 0 || repo.Owner.ID <= 0 || repo.Private == nil || *repo.Private || repo.Visibility != "public" || !strings.EqualFold(repo.Name, name) || !strings.EqualFold(repo.Owner.Login, owner) {
		return result, ErrDenied
	}
	if branch == "HEAD" {
		branch = repo.DefaultBranch
		if !validText(branch, 256, true) {
			return PublicRepository{}, ErrDenied
		}
	}
	return PublicRepository{RepositoryID: repo.ID, OwnerID: repo.Owner.ID, Owner: repo.Owner.Login, Name: repo.Name, Branch: branch, DefaultBranch: repo.DefaultBranch}, nil
}
func safeRelative(p string) bool {
	return p != "" && path.Clean(p) == p && !strings.HasPrefix(p, "/") && !strings.Contains(p, "\\") && p != ".." && !strings.HasPrefix(p, "../")
}
func (v *PublicGitHubVerifier) ReadFile(ctx context.Context, repo PublicRepository, branch, file string) ([]byte, error) {
	if repo.RepositoryID <= 0 || !safeRelative(file) {
		return nil, ErrDenied
	}
	var item struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
		Size     int    `json:"size"`
	}
	endpoint := "/repositories/" + strconv.FormatInt(repo.RepositoryID, 10) + "/contents/"
	parts := strings.Split(file, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	endpoint += strings.Join(parts, "/") + "?ref=" + url.QueryEscape(branch)
	if e := v.get(ctx, endpoint, &item); errors.Is(e, ErrUnavailable) {
		return nil, e
	} else if e != nil || item.Type != "file" || item.Encoding != "base64" || item.Size < 1 || item.Size > 256<<10 {
		return nil, ErrDenied
	}
	body, e := base64.StdEncoding.DecodeString(strings.ReplaceAll(item.Content, "\n", ""))
	if e != nil || len(body) != item.Size || !json.Valid(body) {
		return nil, ErrDenied
	}
	return body, nil
}
