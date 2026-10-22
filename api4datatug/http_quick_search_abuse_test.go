package api4datatug

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/datatug/backend/githubauth4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"golang.org/x/time/rate"
)

type publicFixture struct {
	service        *qs.Service
	provider       *quickSearchMemoryProvider
	github         *routeProvider
	repoCalls      atomic.Int32
	contentCalls   atomic.Int32
	scope          qs.Scope
	status, search http.HandlerFunc
	ownerID        atomic.Int64
	private        atomic.Bool
}

func newPublicFixture(t *testing.T) *publicFixture {
	t.Helper()
	f := &publicFixture{}
	f.ownerID.Store(5)
	client := &http.Client{Transport: quickSearchRoundTrip(func(r *http.Request) (*http.Response, error) {
		var body string
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			f.repoCalls.Add(1)
			raw, _ := json.Marshal(map[string]any{"id": 9, "name": "repo", "owner": map[string]any{"id": f.ownerID.Load(), "login": "owner"}, "private": f.private.Load(), "visibility": "public", "default_branch": "main"})
			body = string(raw)
		} else {
			f.contentCalls.Add(1)
			content := `{"id":"project","tags":{"Customers":{}}}`
			if strings.HasSuffix(r.URL.Path, ".columns.json") {
				content = `{"columns":[{"name":"ID"}]}`
			}
			raw, _ := json.Marshal(map[string]any{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content)), "size": len(content)})
			body = string(raw)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	f.github = &routeProvider{listedRepos: []githubauth4datatug.GitHubRepository{{ID: 9, Owner: "owner", Name: "repo", Permissions: githubauth4datatug.GitHubRepositoryPermissions{Admin: true}}}}
	authority := quickSearchAuthority{github: GitHubProjectRouteOptions{providerOverride: f.github}, public: qs.NewPublicGitHubVerifier(client)}
	provider := &quickSearchMemoryProvider{data: map[string][]qs.ProviderDocument{}}
	service, e := qs.NewService(qs.DALStore{DB: sneatcoretesting.NewMemoryDB()}, provider, authority)
	if e != nil {
		t.Fatal(e)
	}
	f.service = service
	f.provider = provider
	f.scope = qs.Scope{Storage: "github.com", Project: "repo@owner@datatug", Branch: "HEAD"}
	table := qs.SchemaDocument("chinook", "", "dbo", "Customers", "", "table", nil)
	snapshot := qs.Snapshot{Consent: true, ConsentVersion: qs.ConsentVersion, Documents: []qs.Document{table}, SourceCoverage: []qs.Coverage{{Kind: "table", Status: "complete", Count: 1}}}
	if _, e = service.Index(context.Background(), "firebase-actor", f.scope, snapshot, true); e != nil {
		t.Fatal(e)
	}
	f.repoCalls.Store(0)
	f.contentCalls.Store(0)
	f.github.resolved = 0
	f.search = quickSearchHTTP(QuickSearchRouteOptions{Service: service}, "search")
	f.status = quickSearchHTTP(QuickSearchRouteOptions{Service: service}, "status")
	return f
}

func (f *publicFixture) call(h http.HandlerFunc, target, forwardedFor, remote string) *httptest.ResponseRecorder {
	method, body := "POST", `{"q":"Customers"}`
	if strings.HasSuffix(target, "#status") {
		method, body, target = "GET", "", strings.TrimSuffix(target, "#status")
	}
	r := httptest.NewRequest(method, "/?storage=github.com&project="+target+"&branch=HEAD", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if forwardedFor != "" {
		r.Header.Set("X-Forwarded-For", forwardedFor)
	}
	if remote != "" {
		r.RemoteAddr = remote
	}
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func withLimiter(t *testing.T, ip, scope float64) {
	t.Helper()
	old := quickSearchLimits
	l := newQuickSearchLimiter()
	l.ipRate, l.scope = rate.Limit(ip), rate.Limit(scope)
	l.now = func() time.Time { return time.Unix(1000, 0) } // frozen: no refill during the test
	quickSearchLimits = l
	t.Cleanup(func() { quickSearchLimits = old })
}

func TestQuickSearchPublicSearchCostsOneGitHubCall(t *testing.T) {
	f := newPublicFixture(t)
	w := f.call(f.search, "repo@owner@datatug", "", "")
	if w.Code != 200 || f.repoCalls.Load() != 1 || f.contentCalls.Load() != 0 || f.github.resolved != 0 {
		t.Fatal(w.Code, w.Body.String(), f.repoCalls.Load(), f.contentCalls.Load(), f.github.resolved)
	}
	if h := w.Header().Get("Server-Timing"); !strings.HasPrefix(h, "auth;dur=") || !strings.Contains(h, "provider;dur=") || !strings.Contains(h, "total;dur=") {
		t.Fatal(h)
	}
}

func TestQuickSearchUnindexedAnonymousNamesMakeNoGitHubCalls(t *testing.T) {
	f := newPublicFixture(t)
	for i := 0; i < 20; i++ {
		w := f.call(f.search, fmt.Sprintf("repo@owner@other%d", i), "", "")
		if w.Code != 409 || !strings.Contains(w.Body.String(), "consent_required") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if f.repoCalls.Load() != 0 {
		t.Fatal("arbitrary names spent GitHub quota", f.repoCalls.Load())
	}
}

func TestQuickSearchSustainedLoadIsThrottledBeforeGitHub(t *testing.T) {
	f := newPublicFixture(t)
	withLimiter(t, 5, 1000)
	ok, limited := 0, 0
	for i := 0; i < 200; i++ {
		switch f.call(f.search, "repo@owner@datatug", "9.9.9.9", "").Code {
		case 200:
			ok++
		case 429:
			limited++
		}
	}
	if ok != 5 || limited != 195 || f.repoCalls.Load() != 5 {
		t.Fatal(ok, limited, f.repoCalls.Load())
	}
	w := f.call(f.search, "repo@owner@datatug", "9.9.9.9", "")
	if w.Code != 429 || !strings.Contains(w.Body.String(), "quick_search_rate_limited") || w.Header().Get("Retry-After") == "" {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestQuickSearchPerScopeThrottleAcrossClients(t *testing.T) {
	f := newPublicFixture(t)
	withLimiter(t, 5, 10)
	ok := 0
	for i := 0; i < 40; i++ {
		if f.call(f.status, "repo@owner@datatug#status", fmt.Sprintf("8.8.8.%d", i), "").Code == 200 {
			ok++
		}
	}
	if ok != 10 || f.repoCalls.Load() > 10 {
		t.Fatal(ok, f.repoCalls.Load())
	}
}

func TestQuickSearchClientIPUsesLastForwardedEntry(t *testing.T) {
	for _, test := range []struct{ xff, cf, remote, want string }{
		{"203.0.113.7", "", "10.0.0.1:1234", "203.0.113.7"},
		{"6.6.6.6, 203.0.113.7", "", "10.0.0.1:1234", "203.0.113.7"},
		{"6.6.6.6,   203.0.113.7  ", "", "10.0.0.1:1234", "203.0.113.7"},
		{"", "", "10.0.0.1:1234", "10.0.0.1"},
		{"6.6.6.6, ", "", "10.0.0.1:1234", "10.0.0.1"},
		{"", "", "unix-peer", "unix-peer"},
		// Behind Cloudflare the last hop is a Cloudflare edge: CF-Connecting-IP names the client.
		{"198.51.100.9, 172.69.1.2", "198.51.100.77", "10.0.0.1:1", "198.51.100.77"},
		{"172.69.1.2", "2001:db8:1:2:3:4:5:6", "10.0.0.1:1", "2001:db8:1:2::/64"},
		{"2606:4700::1", "198.51.100.77", "10.0.0.1:1", "198.51.100.77"},
		{"172.69.1.2", "not-an-ip", "10.0.0.1:1", "172.69.1.2"},
		{"172.69.1.2", "", "10.0.0.1:1", "172.69.1.2"},
		// A spoofed CF-Connecting-IP from a non-Cloudflare last hop is ignored.
		{"203.0.113.7", "198.51.100.77", "10.0.0.1:1", "203.0.113.7"},
		{"", "198.51.100.77", "10.0.0.1:1", "10.0.0.1"},
		{"", "198.51.100.77", "172.69.1.2:443", "198.51.100.77"},
		// IPv6 clients aggregate to their /64; mapped IPv4 collapses to IPv4.
		{"2001:db8:aa:bb:1:2:3:4", "", "", "2001:db8:aa:bb::/64"},
		{"2001:db8:aa:bb:ffff::1", "", "", "2001:db8:aa:bb::/64"},
		{"::ffff:203.0.113.8", "", "", "203.0.113.8"},
		{"", "", "[2001:db8::1]:99", "2001:db8::/64"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = test.remote
		if test.xff != "" {
			r.Header.Set("X-Forwarded-For", test.xff)
		}
		if test.cf != "" {
			r.Header.Set("CF-Connecting-IP", test.cf)
		}
		if got := clientIP(r); got != test.want {
			t.Fatal(test, got)
		}
	}
	// A client-supplied earlier entry or CF header cannot buy a fresh budget.
	f := newPublicFixture(t)
	withLimiter(t, 2, 1000)
	codes := []int{}
	for i := 0; i < 4; i++ {
		codes = append(codes, f.call(f.search, "repo@owner@datatug", fmt.Sprintf("spoof-%d, 203.0.113.7", i), "").Code)
	}
	if codes[2] != 429 || codes[3] != 429 {
		t.Fatal(codes)
	}
	// IPv6 address rotation inside one /64 shares one budget.
	withLimiter(t, 2, 1000)
	codes = nil
	for i := 0; i < 4; i++ {
		codes = append(codes, f.call(f.search, "repo@owner@datatug", fmt.Sprintf("2001:db8:1:1::%x", i+1), "").Code)
	}
	if codes[2] != 429 || codes[3] != 429 {
		t.Fatal(codes)
	}
	// The limiter stays bounded under a flood of distinct clients.
	l := newQuickSearchLimiter()
	for i := 0; i < quickSearchLimiterMax+10; i++ {
		l.allow(fmt.Sprint(i), fmt.Sprint(i))
	}
	if len(l.ips) > quickSearchLimiterMax || len(l.scopes) > quickSearchLimiterMax {
		t.Fatal(len(l.ips))
	}
}

func TestQuickSearchScopeLimiterFoldsOwnerAndRepositoryCaseOnly(t *testing.T) {
	f := newPublicFixture(t)
	withLimiter(t, 1000, 6)
	ok := 0
	for i, project := range []string{"repo@owner@datatug", "Repo@Owner@datatug", "REPO@OWNER@datatug", "repo@OWNER@datatug", "RePo@owner@datatug", "repo@owner@datatug", "Repo@owner@datatug", "repo@Owner@datatug"} {
		if f.call(f.search, project, fmt.Sprintf("9.9.9.%d", i), "").Code != 429 {
			ok++
		}
	}
	if ok != 6 {
		t.Fatal("case variants did not share one scope budget", ok)
	}
	// The folder is a repository path: it is case-sensitive and has its own budget.
	if code := f.call(f.search, "repo@owner@DataTug", "9.9.9.99", "").Code; code == 429 {
		t.Fatal("a different folder must not share the budget")
	}
}

func TestQuickSearchPublicOwnerTransferAndVisibilityFlipAreDenied(t *testing.T) {
	f := newPublicFixture(t)
	if w := f.call(f.search, "repo@owner@datatug", "", ""); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	// The repository changed hands: same immutable ID, different owner ID.
	f.ownerID.Store(6)
	provider := f.provider
	before := provider.calls
	if w := f.call(f.search, "repo@owner@datatug", "", ""); w.Code != 403 || !strings.Contains(w.Body.String(), "project_denied") || provider.calls != before {
		t.Fatal(w.Code, w.Body.String(), provider.calls, before)
	}
	// Anonymous status for the transferred repository does not expose counts either.
	if w := f.call(f.status, "repo@owner@datatug#status", "", ""); w.Code != 403 {
		t.Fatal(w.Code, w.Body.String())
	}
	f.ownerID.Store(5)
	if w := f.call(f.search, "repo@owner@datatug", "", ""); w.Code != 200 {
		t.Fatal(w.Code)
	}
	// Public to private flip: anonymous search stops at the live check.
	f.private.Store(true)
	before = provider.calls
	if w := f.call(f.search, "repo@owner@datatug", "", ""); w.Code != 403 || provider.calls != before {
		t.Fatal(w.Code, w.Body.String(), provider.calls, before)
	}
}

func TestQuickSearchRegisteredPrivatePathCallCountAndBinding(t *testing.T) {
	var publicCalls int
	client := &http.Client{Transport: quickSearchRoundTrip(func(r *http.Request) (*http.Response, error) {
		publicCalls++
		raw, _ := json.Marshal(map[string]any{"id": 91, "name": "repo", "owner": map[string]any{"id": 5, "login": "owner"}, "private": true, "visibility": "private", "default_branch": "main"})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(raw)), Header: make(http.Header)}, nil
	})}
	options, provider, service := routeOptions(t, githubauth4datatug.RepositoryRead)
	shared := 0
	authority := quickSearchAuthority{github: options, public: qs.NewPublicGitHubVerifier(client), accessOverride: func(_ context.Context, actor, space, project string, github bool) (bool, bool, error) {
		shared++
		if actor != "firebase-actor" || space != "space" || project != "shared-project" || !github {
			t.Fatal(actor, space, project, github)
		}
		return false, true, nil
	}}
	ctx := qsSearchContext()
	access, e := authority.Resolve(ctx, "firebase-actor", qs.Scope{Storage: "github.com", Project: "repo@owner@datatug", Branch: "HEAD"})
	if e != nil || access.Audience != "private" || access.RegisteredSpaceID != "space" || access.SharedProjectID != "shared-project" || access.OwnerID != 0 || access.Scope.RepositoryID != 91 || access.Scope.Branch != "main" || access.CanManage {
		t.Fatal(access, e)
	}
	// One public probe, one repository resolve, one read authorization, one registration lookup,
	// one membership read: no manifest and no snapshot.
	if publicCalls != 1 || provider.resolved != 1 || provider.authorized != 1 || service.readCalls != 1 || shared != 1 {
		t.Fatal(publicCalls, provider.resolved, provider.authorized, service.readCalls, shared)
	}
	// After a public-to-private flip the private scope has no index: consent_required, no provider call.
	memory := &quickSearchMemoryProvider{data: map[string][]qs.ProviderDocument{}}
	svc, _ := qs.NewService(qs.DALStore{DB: sneatcoretesting.NewMemoryDB()}, memory, authority)
	if _, err := svc.Search(context.Background(), "firebase-actor", qs.Scope{Storage: "github.com", Project: "repo@owner@datatug", Branch: "HEAD"}, qs.Query{Q: "Customers"}); !errors.Is(err, qs.ErrConsent) || memory.calls != 0 {
		t.Fatal(err, memory.calls)
	}
}

func qsSearchContext() context.Context { return context.Background() }

func TestQuickSearchTimingHeaderAndLogCarryOnlyDurations(t *testing.T) {
	var logs bytes.Buffer
	old := quickSearchTimingWriter
	quickSearchTimingWriter = &logs
	defer func() { quickSearchTimingWriter = old }()
	f := newPublicFixture(t)
	for _, call := range []struct {
		h      http.HandlerFunc
		target string
	}{{f.search, "repo@owner@datatug"}, {f.status, "repo@owner@datatug#status"}} {
		w := f.call(call.h, call.target, "", "")
		if w.Code != 200 || w.Header().Get("Server-Timing") == "" {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 2 {
		t.Fatal(logs.String())
	}
	for _, line := range lines {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["event"] != "quick_search_timing" {
			t.Fatal(line)
		}
		for k := range record {
			if k != "severity" && k != "event" && k != "op" && k != "ok" && !strings.HasSuffix(k, "_ms") {
				t.Fatal("unexpected log field", k)
			}
		}
		for _, secret := range []string{"Customers", "repo", "owner", "datatug", "Bearer"} {
			if strings.Contains(line, secret) {
				t.Fatal("log leaks", secret, line)
			}
		}
	}
}

func TestQuickSearchErrorMappingForNewCodes(t *testing.T) {
	for err, want := range map[error]struct {
		status int
		code   string
	}{
		qs.ErrReindexRequired:    {409, "quick_search_reindex_required"},
		qs.ErrUnsupportedStorage: {409, "quick_search_unsupported_storage"},
		qs.ErrRateLimited:        {429, "quick_search_rate_limited"},
		qs.ErrUnavailable:        {503, "search_unavailable"},
		qs.ErrDenied:             {403, "project_denied"},
	} {
		w := httptest.NewRecorder()
		quickSearchError(w, err)
		if w.Code != want.status || !strings.Contains(w.Body.String(), want.code) {
			t.Fatal(err, w.Code, w.Body.String())
		}
	}
}

func TestQuickSearchPublicAuthorityUnavailableOnStatusPath(t *testing.T) {
	client := &http.Client{Transport: quickSearchRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 503, Body: http.NoBody, Header: make(http.Header)}, nil
	})}
	authority := quickSearchAuthority{public: qs.NewPublicGitHubVerifier(client)}
	scope := qs.Scope{Storage: "github.com", Project: "repo@owner@datatug", Branch: "main"}
	// Status and index resolve with the manifest read; a GitHub incident is unavailable, not denied.
	if _, e := authority.Resolve(context.Background(), "", scope); !errors.Is(e, qs.ErrUnavailable) {
		t.Fatal(e)
	}
}
