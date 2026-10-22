package quicksearch4datatug

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

const repoBody = `{"id":9,"name":"repo","default_branch":"trunk","owner":{"id":5,"login":"owner"},"private":false,"visibility":"public"}`

func TestPublicResolveRepositoryIsOneCallWithoutManifest(t *testing.T) {
	var paths []string
	v := NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		return response(200, repoBody), nil
	})})
	got, e := v.ResolveRepository(context.Background(), "owner", "repo", "datatug", "HEAD")
	if e != nil || got.RepositoryID != 9 || got.OwnerID != 5 || got.Branch != "trunk" || got.DefaultBranch != "trunk" || len(paths) != 1 || paths[0] != "/repos/owner/repo" {
		t.Fatal(got, e, paths)
	}
}

func TestPublicAuthorityErrorMapping(t *testing.T) {
	for code, want := range map[int]error{404: ErrDenied, 401: ErrUnavailable, 403: ErrUnavailable, 429: ErrUnavailable, 500: ErrUnavailable, 502: ErrUnavailable} {
		v := githubResponseVerifier("{}", code)
		if _, e := v.ResolveRepository(context.Background(), "owner", "repo", "datatug", "main"); e != want {
			t.Fatal(code, e)
		}
		if _, e := v.Resolve(context.Background(), "owner", "repo", "datatug", "main"); e != want {
			t.Fatal(code, e)
		}
	}
	// A manifest read hitting a GitHub incident is unavailable, not a denial.
	v := NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			return response(200, repoBody), nil
		}
		return response(503, "{}"), nil
	})})
	if _, e := v.Resolve(context.Background(), "owner", "repo", "datatug", "main"); e != ErrUnavailable {
		t.Fatal(e)
	}
	if _, e := v.ReadFile(context.Background(), PublicRepository{RepositoryID: 9}, "main", "datatug/x.json"); e != ErrUnavailable {
		t.Fatal(e)
	}
	// An owner without an immutable ID is refused.
	v = githubResponseVerifier(`{"id":9,"name":"repo","owner":{"login":"owner"},"private":false,"visibility":"public"}`, 200)
	if _, e := v.ResolveRepository(context.Background(), "owner", "repo", "datatug", "main"); e != ErrDenied {
		t.Fatal(e)
	}
}

func TestPublicAuthorityUsesConditionalRequests(t *testing.T) {
	var calls, conditional int
	v := NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("If-None-Match") == `"v1"` {
			conditional++
			return response(304, ""), nil
		}
		resp := response(200, repoBody)
		resp.Header.Set("ETag", `"v1"`)
		return resp, nil
	})})
	for i := 0; i < 3; i++ {
		got, e := v.ResolveRepository(context.Background(), "owner", "repo", "datatug", "main")
		if e != nil || got.RepositoryID != 9 {
			t.Fatal(got, e)
		}
	}
	// Every request still reaches GitHub: a 304 is a fresh check, not a cache hit.
	if calls != 3 || conditional != 2 {
		t.Fatal(calls, conditional)
	}
	// A 304 without a cached body is unusable.
	v.cache = map[string]cachedResponse{}
	v2 := githubResponseVerifier("", 304)
	if _, e := v2.ResolveRepository(context.Background(), "owner", "repo", "datatug", "main"); e != ErrUnavailable {
		t.Fatal(e)
	}
}

func TestPublicAuthoritySharesConcurrentCallsPerActorOnly(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{}, 8)
	v := NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		started <- struct{}{}
		<-release
		return response(200, repoBody), nil
	})})
	run := func(actor string, n int, wg *sync.WaitGroup) {
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, e := v.ResolveRepository(withActor(context.Background(), actor), "owner", "repo", "datatug", "main"); e != nil {
					t.Error(e)
				}
			}()
		}
	}
	var wg sync.WaitGroup
	run("", 5, &wg)
	<-started
	run("alice", 1, &wg)
	<-started
	// Identical calls of one actor wait for the in-flight request.
	time.Sleep(100 * time.Millisecond) // let the sharing callers join the in-flight requests
	close(release)
	wg.Wait()
	if calls.Load() != 2 {
		t.Fatal("expected one call per actor identity", calls.Load())
	}
	// Nothing is reused after completion.
	release = make(chan struct{})
	close(release)
	if _, e := v.ResolveRepository(context.Background(), "owner", "repo", "datatug", "main"); e != nil || calls.Load() != 3 {
		t.Fatal(e, calls.Load())
	}
}

func TestPublicAuthorityGlobalBudgetAnswersUnavailable(t *testing.T) {
	var calls int
	v := NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return response(200, repoBody), nil
	})})
	v.anonBudget = rate.NewLimiter(rate.Every(1<<62), 3)
	for i := 0; i < 3; i++ {
		if _, e := v.ResolveRepository(context.Background(), "owner", "repo", "datatug", "main"); e != nil {
			t.Fatal(i, e)
		}
	}
	if _, e := v.ResolveRepository(context.Background(), "owner", "repo", "datatug", "main"); e != ErrUnavailable || calls != 3 {
		t.Fatal("budget not enforced", e, calls)
	}
	if GitHubBudgetPerHour != 2000 {
		t.Fatal("budget constant")
	}
	// File reads (index/preview admission) do not draw on the authority budget.
	if _, e := v.ReadFile(context.Background(), PublicRepository{RepositoryID: 9}, "main", "datatug/x.json"); e == ErrUnavailable {
		t.Fatal("file read charged to authority budget")
	}
}

func TestETagCacheIsBounded(t *testing.T) {
	v := NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		resp := response(200, repoBody)
		resp.Header.Set("ETag", `"x"`)
		return resp, nil
	})})
	for i := 0; i < maxConditionalEntries+5; i++ {
		_ = v.get(context.Background(), "/repos/o/r"+strings.Repeat("x", i), &struct{}{})
	}
	if len(v.cache) > maxConditionalEntries {
		t.Fatal(len(v.cache))
	}
}

func TestPublicAuthorityBodyReadFailureAndCancelledFollower(t *testing.T) {
	v := NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: failingBody{}, Header: make(http.Header)}, nil
	})})
	if e := v.get(context.Background(), "/repos/o/r", &struct{}{}); e != ErrUnavailable {
		t.Fatal(e)
	}
	release := make(chan struct{})
	started := make(chan struct{})
	v = NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		close(started)
		<-release
		return response(200, repoBody), nil
	})})
	go func() { _ = v.get(context.Background(), "/repos/o/r", &struct{}{}) }()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if e := v.get(ctx, "/repos/o/r", &struct{}{}); e != ErrUnavailable {
		t.Fatal(e)
	}
	close(release)
}
