package quicksearch4datatug

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"golang.org/x/time/rate"
)

func TestCanonicalProjectKeyFoldsOnlyOwnerAndRepository(t *testing.T) {
	if CanonicalProjectKey("Repo@OWNER@Folder/Sub") != "repo@owner@Folder/Sub" || CanonicalProjectKey("odd") != "odd" {
		t.Fatal(CanonicalProjectKey("Repo@OWNER@Folder/Sub"))
	}
	if nameKey("Repo@Owner@folder", "main") != nameKey("repo@OWNER@folder", "main") {
		t.Fatal("owner/repo case variants must share an alias")
	}
	if nameKey("repo@owner@Folder", "main") == nameKey("repo@owner@folder", "main") || nameKey("repo@owner@folder", "main") == nameKey("repo@owner@folder", "Main") {
		t.Fatal("folder and branch are case-sensitive")
	}
}

func publicFixture(t *testing.T) (*Service, *memoryState, *testAuthority, Scope) {
	t.Helper()
	s, m, _, a, scope := setup()
	a.audience, a.defaultBranch, a.scopeProject = "public", "main", "folder"
	scope.Project, scope.Branch = "repo@owner@folder", "HEAD"
	return s, m, a, scope
}

func TestAliasesAreOnlyDeletedByTheirOwnerAcrossADefaultBranchRename(t *testing.T) {
	ctx := context.Background()
	s, _, a, head := publicFixture(t)
	if _, e := s.Index(ctx, "admin", head, snapshot("Customers"), true); e != nil {
		t.Fatal(e)
	}
	// The default branch is renamed: the new default is indexed through HEAD.
	a.defaultBranch = "trunk"
	if _, e := s.Index(ctx, "admin", head, snapshot("Customers"), true); e != nil {
		t.Fatal(e)
	}
	// Disabling retires every saved scope; aliases owned by the old main scope go with it, and
	// a retired scope can never delete an alias that points elsewhere.
	old := Scope{Storage: "github.com", Project: "folder", Branch: "main", RepositoryID: 7, Audience: "public"}
	renamed := old
	renamed.Branch = "trunk"
	if st, e := s.store.Read(ctx, old.Key()); e != nil || len(st.NameKeys) == 0 {
		t.Fatal(st, e)
	}
	if e := s.clearNames(ctx, old.Key()); e != nil {
		t.Fatal(e)
	}
	for _, branch := range []string{"HEAD", "trunk"} {
		if enabled, e := s.anonymousGate(ctx, "", Scope{Storage: "github.com", Project: "repo@owner@folder", Branch: branch}); e != nil || !enabled {
			t.Fatal("alias deleted by a scope that no longer owns it", branch, e)
		}
	}
	if enabled, _ := s.anonymousGate(ctx, "", Scope{Storage: "github.com", Project: "repo@owner@folder", Branch: "main"}); enabled {
		t.Fatal("the old scope's own alias must be deleted")
	}
	_ = renamed
}

func TestRefreshDropsAliasesNoLongerProduced(t *testing.T) {
	ctx := context.Background()
	s, _, a, head := publicFixture(t)
	main := head
	main.Branch = "main"
	if _, e := s.Index(ctx, "admin", head, snapshot("Customers"), true); e != nil {
		t.Fatal(e)
	}
	if enabled, _ := s.anonymousGate(ctx, "", head); !enabled {
		t.Fatal("HEAD alias missing")
	}
	// The default branch moves on; an explicit refresh of the old branch no longer owns HEAD.
	a.defaultBranch = "trunk"
	if _, e := s.Index(ctx, "admin", main, snapshot("Customers"), false); e != nil {
		t.Fatal(e)
	}
	if enabled, _ := s.anonymousGate(ctx, "", head); enabled {
		t.Fatal("stale HEAD alias survived the refresh")
	}
	if enabled, _ := s.anonymousGate(ctx, "", main); !enabled {
		t.Fatal("current alias lost")
	}
	// A refresh whose stale alias now belongs to another scope must not delete it.
	a.defaultBranch = "main"
	if _, e := s.Index(ctx, "admin", main, snapshot("Customers"), false); e != nil {
		t.Fatal(e)
	}
	if e := s.dropNames(ctx, "someone-else", []string{nameKey(head.Project, "HEAD")}); e != nil {
		t.Fatal(e)
	}
	if enabled, _ := s.anonymousGate(ctx, "", head); !enabled {
		t.Fatal("alias deleted by a non-owner")
	}
}

func TestQueryOperatorsAreNeutralized(t *testing.T) {
	for in, want := range map[string]string{
		"customer":       "customer",
		"-customer":      "customer",
		`"customer"`:     "customer",
		`"dim customer"`: "dim customer",
		"dim --customer": "dim customer",
		"-":              "",
		`""`:             "",
		"*":              "*",
		"  a   -b  ":     "a b",
		`cust"omer`:      "cust omer",
		"a-b":            "a-b",
	} {
		if got := neutralizeQuery(in); got != want {
			t.Fatalf("%q -> %q want %q", in, got, want)
		}
	}
	s, _, p, _, scope := setup()
	mustIndex(t, s, scope)
	ctx := context.Background()
	for _, q := range []string{"*", " * ", "-", `""`, "- -"} {
		if _, e := s.Search(ctx, "owner", scope, Query{Q: q}); !errors.Is(e, ErrInvalid) {
			t.Fatal(q, e)
		}
	}
	if _, e := s.Search(ctx, "owner", scope, Query{Q: `-"Customers"`}); e != nil || p.lastRequest.Query != "customers" {
		t.Fatal(e, p.lastRequest.Query)
	}
}

func TestClaimAndCatalogueAreNoOpsForHostedScopes(t *testing.T) {
	s, m, _, _, _ := setup()
	hosted := Scope{Storage: "firestore", SpaceID: "s", Project: "p"}
	if e := s.claim(context.Background(), hosted, 0, func(st *State) error { st.Generation = 4; return nil }); e != nil {
		t.Fatal(e)
	}
	if st, _ := m.Read(context.Background(), hosted.Key()); st.Generation != 4 {
		t.Fatal(st)
	}
	if e := s.checkCatalogue(context.Background(), hosted, 9); e != nil {
		t.Fatal(e)
	}
}

func TestIsSearchPathMarksOnlySearchRequests(t *testing.T) {
	if IsSearchPath(context.Background()) {
		t.Fatal("plain context")
	}
	s, _, _, _, scope := indexed(t)
	seen := false
	s.authority = hookAuthority{func(ctx context.Context) { seen = IsSearchPath(ctx) }, s.authority}
	if _, e := s.Search(context.Background(), "owner", scope, Query{Q: "Customers"}); e != nil || !seen {
		t.Fatal(e, seen)
	}
	seen = true
	if _, e := s.Status(context.Background(), "owner", scope); e != nil || seen {
		t.Fatal("status must not be a search-path request", e)
	}
}

type hookAuthority struct {
	hook func(context.Context)
	Authority
}

func (h hookAuthority) Resolve(ctx context.Context, actor string, scope Scope) (Access, error) {
	h.hook(ctx)
	return h.Authority.Resolve(ctx, actor, scope)
}

func TestAuthorityCacheKeysAreCaseInsensitiveForRepositories(t *testing.T) {
	var calls int
	v := NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		resp := response(200, repoBody)
		resp.Header.Set("ETag", `"v"`)
		return resp, nil
	})})
	for _, name := range []string{"/repos/Owner/Repo", "/repos/owner/repo", "/repos/OWNER/REPO"} {
		_ = v.get(context.Background(), name, &struct{}{})
	}
	if len(v.cache) != 1 {
		t.Fatal("case variants must share one conditional-request entry", len(v.cache))
	}
	// Content paths are case-sensitive and never cached.
	if canonicalEndpoint("/repositories/9/contents/Folder/A.json") != "/repositories/9/contents/Folder/A.json" {
		t.Fatal("content path folded")
	}
}

func TestRevalidatedRequestsAndSeparateBudgets(t *testing.T) {
	v := NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("If-None-Match") != "" {
			return response(304, ""), nil
		}
		resp := response(200, repoBody)
		resp.Header.Set("ETag", `"v"`)
		return resp, nil
	})})
	v.anonBudget = rate.NewLimiter(rate.Every(1<<62), 2)
	anon := context.Background()
	for i := 0; i < 10; i++ {
		if e := v.get(anon, "/repos/o/r", &struct{}{}); e != nil {
			t.Fatal("304 revalidations consumed the budget", i, e)
		}
	}
	// Only the first, quota-consuming response was charged.
	if e := v.get(anon, "/repos/o/other", &struct{}{}); e != nil {
		t.Fatal(e)
	}
	if e := v.get(anon, "/repos/o/third", &struct{}{}); e != ErrUnavailable {
		t.Fatal("anonymous budget not enforced", e)
	}
	// Registered users have their own budget.
	if e := v.get(withActor(anon, "alice"), "/repos/o/third", &struct{}{}); e != nil {
		t.Fatal("anonymous load denied an authenticated user", e)
	}
}

func TestDisableBetweenPublishAndAliasWriteLeavesNoLiveAlias(t *testing.T) {
	ctx := context.Background()
	s, b, _, _, a, scope := faultFixture()
	a.audience, a.defaultBranch, a.scopeProject = "public", "main", "folder"
	scope.Project, scope.Branch = "repo@owner@folder", "HEAD"
	entry := nameKey(scope.Project, "HEAD")
	disabled := false
	b.update = func(key string, fn func(*State) error) error {
		if key == entry && !disabled {
			disabled = true
			if _, e := s.Disable(ctx, "owner", scope); e != nil {
				t.Fatal(e)
			}
		}
		return b.Store.Update(ctx, key, fn)
	}
	if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e != nil && !errors.Is(e, ErrDenied) && !errors.Is(e, ErrConsent) {
		t.Log("index result after concurrent disable:", e)
	}
	if !disabled {
		t.Fatal("interleaving did not happen")
	}
	b.update = nil
	for _, branch := range []string{"HEAD", "main"} {
		anon := scope
		anon.Branch = branch
		if enabled, e := s.anonymousGate(ctx, "", anon); e != nil || enabled {
			t.Fatal("alias resurrected for a disabled scope", branch, e)
		}
	}
}

func TestMatchEverythingQueriesAreInvalid(t *testing.T) {
	s, _, _, _, scope := setup()
	mustIndex(t, s, scope)
	for _, q := range []string{"*", "* *", "**", " ** * ", `"*"`, "-*"} {
		if _, e := s.Search(context.Background(), "owner", scope, Query{Q: q}); !errors.Is(e, ErrInvalid) {
			t.Fatal(q, e)
		}
	}
	if _, e := s.Search(context.Background(), "owner", scope, Query{Q: "cust*"}); errors.Is(e, ErrInvalid) {
		t.Fatal("a wildcard inside a real token is not match-everything")
	}
}

func TestAliasSyncStoreFaultsAndConcurrentRevocation(t *testing.T) {
	ctx := context.Background()
	resolved := Scope{Storage: "github.com", Project: "folder", Branch: "main", RepositoryID: 7, Audience: "public"}
	entry := nameKey("repo@owner@folder", "main")
	// The owning scope cannot be re-read after the alias write.
	s, b, _, _, _, _ := faultFixture()
	b.read = func(key string, st State) (State, error) {
		if key == resolved.Key() {
			return State{}, ErrUnavailable
		}
		return st, nil
	}
	if e := s.syncNames(ctx, resolved, 1, []string{entry}, nil); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
	// The scope is not live, so the alias is dropped; a failing drop is reported.
	s, b, _, _, _, _ = faultFixture()
	writes := 0
	b.update = func(key string, fn func(*State) error) error {
		if key == entry {
			writes++
			if writes == 2 {
				return ErrUnavailable
			}
		}
		return b.Store.Update(ctx, key, fn)
	}
	if e := s.syncNames(ctx, resolved, 1, []string{entry}, nil); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
}

func TestIndexAndDisableStoreFaultPaths(t *testing.T) {
	ctx := context.Background()
	// A concurrent consent generation bump between claim and publication is a conflict.
	s, _, m, p, _, scope := faultFixture()
	p.onReplace = func() {
		canonical := scope
		canonical.Audience = "private"
		_ = m.Update(ctx, canonical.Key(), func(st *State) error { st.Generation++; return nil })
	}
	if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	// The repository catalogue cannot be read while resolving for Index.
	s, b, _, _, _, scope := faultFixture()
	b.read = func(key string, st State) (State, error) {
		if key == catalogueKey(scope) {
			return State{}, ErrUnavailable
		}
		return st, nil
	}
	if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
	// Hosted disable: alias listing fails, then the post-update state read fails.
	hosted := Scope{Storage: "firestore", SpaceID: "space", Project: "project"}
	s, b, _, _, _, _ = faultFixture()
	b.read = func(string, State) (State, error) { return State{}, ErrUnavailable }
	if _, e := s.Disable(ctx, "owner", hosted); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
	reads := 0
	b.read = func(_ string, st State) (State, error) {
		reads++
		if reads == 2 {
			return State{}, ErrUnavailable
		}
		return st, nil
	}
	if _, e := s.Disable(ctx, "owner", hosted); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
}
