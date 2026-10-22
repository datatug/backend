package quicksearch4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// strictAuthority fails the test if the search/status path admits any item.
type strictAuthority struct{ *testAuthority }

func (strictAuthority) Admit(context.Context, string, Access, Document) error {
	panic("Authority.Admit on the search/status path")
}
func (strictAuthority) AdmitBatch(context.Context, string, Access, []Document) []error {
	panic("Authority.AdmitBatch on the search/status path")
}

func indexed(t *testing.T) (*Service, *memoryState, *testProvider, *testAuthority, Scope) {
	t.Helper()
	s, m, p, a, scope := setup()
	mustIndex(t, s, scope)
	return s, m, p, a, scope
}

func TestSearchAndStatusNeverReadExportOrAdmitItems(t *testing.T) {
	s, _, p, a, scope := indexed(t)
	s.authority = strictAuthority{a}
	p.failOnRead = true
	ctx := context.Background()
	if r, e := s.Search(ctx, "owner", scope, Query{Q: "Customers"}); e != nil || r.ItemCount != 1 {
		t.Fatal(r, e)
	}
	if st, e := s.Status(ctx, "owner", scope); e != nil || st.DocumentCount != 1 || st.SchemaVersion != SearchSchemaVersion {
		t.Fatal(st, e)
	}
	if p.reads != 0 || p.searches != 1 {
		t.Fatal("unexpected provider traffic", p.reads, p.searches)
	}
}

func TestSearchRejectsForgedProviderHits(t *testing.T) {
	for name, mutate := range map[string]func([]ProviderDocument) []ProviderDocument{
		"partition":  func(d []ProviderDocument) []ProviderDocument { d[0].Partition = "foreign"; return d },
		"generation": func(d []ProviderDocument) []ProviderDocument { d[0].Generation = 99; return d },
		"key":        func(d []ProviderDocument) []ProviderDocument { d[0].Key = "forged"; return d },
		"duplicate":  func(d []ProviderDocument) []ProviderDocument { return append(d, d[0]) },
		"invalid":    func(d []ProviderDocument) []ProviderDocument { d[0].Name = ""; return d },
		"too-many": func(d []ProviderDocument) []ProviderDocument {
			return make([]ProviderDocument, MaxDocuments+1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, p, _, scope := indexed(t)
			p.mutate = mutate
			if r, e := s.Search(context.Background(), "owner", scope, Query{Q: "Customers"}); !errors.Is(e, ErrProvider) || len(r.Items) != 0 {
				t.Fatal(r, e)
			}
		})
	}
}

func TestDeniedActorGetsUniformDenialWithoutProviderCall(t *testing.T) {
	for _, withIndex := range []bool{true, false} {
		s, _, p, a, scope := setup()
		if withIndex {
			mustIndex(t, s, scope)
		}
		a.denied = true
		if _, e := s.Search(context.Background(), "owner", scope, Query{Q: "Customers"}); !errors.Is(e, ErrDenied) || p.searches != 0 {
			t.Fatal(withIndex, e, p.searches)
		}
	}
}

func TestRegistrationBindingMismatchIsDenied(t *testing.T) {
	s, _, p, a, scope := setup()
	a.space, a.shared = "space-1", "shared-1"
	mustIndex(t, s, scope)
	if _, e := s.Search(context.Background(), "owner", scope, Query{Q: "Customers"}); e != nil {
		t.Fatal(e)
	}
	for _, change := range []func(){func() { a.space = "space-2" }, func() { a.space, a.shared = "space-1", "shared-2" }, func() { a.shared, a.ownerID = "shared-1", 5 }} {
		change()
		before := p.searches
		if _, e := s.Search(context.Background(), "owner", scope, Query{Q: "Customers"}); !errors.Is(e, ErrDenied) || p.searches != before {
			t.Fatal(e)
		}
		// Status falls back to the manager's cleanup view, never to the indexed counts.
		if st, e := s.Status(context.Background(), "owner", scope); e != nil && !errors.Is(e, ErrDenied) || e == nil && (st.Eligible || st.DocumentCount != 0) {
			t.Fatal(st, e)
		}
	}
}

func TestVersionOneStateRequiresReindex(t *testing.T) {
	s, m, p, _, scope := indexed(t)
	canonical := scope
	canonical.Audience = "private"
	_ = m.Update(context.Background(), canonical.Key(), func(st *State) error { st.SchemaVersion = 0; return nil })
	if _, e := s.Search(context.Background(), "owner", scope, Query{Q: "Customers"}); !errors.Is(e, ErrReindexRequired) || p.searches != 0 {
		t.Fatal(e)
	}
	if st, e := s.Status(context.Background(), "owner", scope); e != nil || st.SchemaVersion != 0 {
		t.Fatal(st, e)
	}
	// A refresh publishes a version-2 generation under the same consent.
	if _, e := s.Index(context.Background(), "owner", scope, snapshot("Customers"), false); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Search(context.Background(), "owner", scope, Query{Q: "Customers"}); e != nil {
		t.Fatal(e)
	}
}

func TestHostedStorageIsUnsupportedButDisableWorks(t *testing.T) {
	s, _, p, _, _ := setup()
	hosted := Scope{Storage: "firestore", SpaceID: "space", Project: "project"}
	ctx := context.Background()
	if _, e := s.Search(ctx, "owner", hosted, Query{Q: "x"}); !errors.Is(e, ErrUnsupportedStorage) || p.searches != 0 {
		t.Fatal(e)
	}
	if _, e := s.Index(ctx, "owner", hosted, snapshot("Customers"), true); !errors.Is(e, ErrUnsupportedStorage) {
		t.Fatal(e)
	}
	st, e := s.Status(ctx, "owner", hosted)
	if e != nil || st.Error != "unsupported_storage" || st.CountsUnavailable != "unsupported_storage" {
		t.Fatal(st, e)
	}
	if st, e = s.Disable(ctx, "owner", hosted); e != nil || st.State != "disabled" {
		t.Fatal(st, e)
	}
}

func TestSearchRequestCarriesOnlyFoldedQueryAndTagHashes(t *testing.T) {
	s, _, p, _, scope := indexed(t)
	if _, e := s.Search(context.Background(), "owner", scope, Query{Q: "  ＣUSTOMERS ", Tags: []string{"Sales", " sales", "Other"}}); e != nil {
		t.Fatal(e)
	}
	r := p.lastRequest
	canonical := scope
	canonical.Audience = "private"
	if r.Query != "customers" || r.Partition != canonical.Key() || r.Generation != 1 || len(r.TagKeys) != 2 || r.TagKeys[0] != TagKey("sales") || r.TagKeys[1] != TagKey("other") {
		t.Fatalf("%+v", r)
	}
}

func TestSearchOrderIsRelevanceThenEngineScoreThenName(t *testing.T) {
	s, _, p, _, scope := setup()
	if _, e := s.Index(context.Background(), "owner", scope, snapshot("Beta Customers", "Alpha Customers", "Customers", "Gamma Customers", "Customers Zeta"), true); e != nil {
		t.Fatal(e)
	}
	p.mutate = func(d []ProviderDocument) []ProviderDocument {
		for i := range d {
			if d[i].Name == "Gamma Customers" {
				d[i].Score = 10 // better engine score beats the name within one bucket
			}
		}
		return d
	}
	r, e := s.Search(context.Background(), "owner", scope, Query{Q: "customers"})
	got := []string{}
	for _, item := range r.Items {
		got = append(got, item.Name)
	}
	want := []string{"Customers", "Customers Zeta", "Gamma Customers", "Alpha Customers", "Beta Customers"}
	if e != nil || len(got) != len(want) {
		t.Fatal(got, e)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatal(got, want)
		}
	}
}

func TestStageTimingsAreRecorded(t *testing.T) {
	s, _, p, _, scope := indexed(t)
	p.searchHook = func() { time.Sleep(3 * time.Millisecond) }
	ctx, timings := WithTimings(context.Background())
	if _, e := s.Search(ctx, "owner", scope, Query{Q: "Customers"}); e != nil {
		t.Fatal(e)
	}
	if timings.Stage("provider") < 3*time.Millisecond || timings.Stage("auth") <= 0 || timings.Stage("state") <= 0 || timings.Stage("fence") <= 0 {
		t.Fatal(timings.stages)
	}
}

func TestAnonymousNameIndexMakesNoAuthorityCallForUnindexedNames(t *testing.T) {
	s, _, p, a, scope := setup()
	a.audience, a.defaultBranch, a.scopeProject = "public", "main", "folder"
	scope.Project = "Repo@Owner@folder"
	scope.Branch = "HEAD"
	ctx := context.Background()
	if _, e := s.Search(ctx, "", scope, Query{Q: "Customers"}); !errors.Is(e, ErrConsent) || a.resolves != 0 || p.searches != 0 {
		t.Fatal(e, a.resolves)
	}
	if st, e := s.Status(ctx, "", scope); e != nil || st.State != "disabled" || a.resolves != 0 {
		t.Fatal(st, e, a.resolves)
	}
	if _, e := s.Index(ctx, "admin", scope, snapshot("Customers"), true); e != nil {
		t.Fatal(e)
	}
	before := a.resolves
	for _, tuple := range [][2]string{{"repo@owner@folder", "HEAD"}, {"REPO@OWNER@folder", "main"}} {
		anon := scope
		anon.Project, anon.Branch = tuple[0], tuple[1]
		if r, e := s.Search(ctx, "", anon, Query{Q: "Customers"}); e != nil || r.ItemCount != 1 {
			t.Fatal(tuple, r, e)
		}
	}
	if a.resolves != before+2 {
		t.Fatal("indexed anonymous search skipped the live check", a.resolves)
	}
	other := scope
	other.Project = "repo@owner@other"
	before = a.resolves
	if _, e := s.Search(ctx, "", other, Query{Q: "Customers"}); !errors.Is(e, ErrConsent) || a.resolves != before {
		t.Fatal(e)
	}
	if _, e := s.Disable(ctx, "admin", scope); e != nil {
		t.Fatal(e)
	}
	before = a.resolves
	if _, e := s.Search(ctx, "", scope, Query{Q: "Customers"}); !errors.Is(e, ErrConsent) || a.resolves != before {
		t.Fatal("name entry survived disable", e)
	}
}

func TestStatusWarnsWhenDefaultBranchChanged(t *testing.T) {
	s, _, _, a, scope := setup()
	a.defaultBranch = "main"
	ctx := context.Background()
	mustIndex(t, s, scope)
	moved := scope
	moved.Branch = "trunk"
	a.defaultBranch = "trunk"
	st, e := s.Status(ctx, "owner", moved)
	if e != nil || st.Warning != "default_branch_changed" {
		t.Fatal(st, e)
	}
	if st, e = s.Status(ctx, "owner", scope); e != nil || st.Warning != "" {
		t.Fatal(st, e)
	}
	a.reader = true
	if st, e = s.Status(ctx, "owner", moved); e != nil || st.Warning != "" {
		t.Fatal("warning shown to a non-manager", st, e)
	}
}

func TestStatusJSONOmitsCountsOnlyWhenUnavailable(t *testing.T) {
	ok, _ := json.Marshal(Status{State: "ready", DocumentCount: 0, SourceCoverage: []Coverage{{Kind: "table", Status: "complete", Count: 0}}})
	if !strings.Contains(string(ok), `"documentCount":0`) || !strings.Contains(string(ok), `"count":0`) {
		t.Fatal(string(ok))
	}
	hidden, _ := json.Marshal(Status{State: "ready", CountsUnavailable: "not_eligible", DocumentCount: 5, SourceCoverage: []Coverage{{Kind: "table", Status: "complete", Count: 5}}})
	if strings.Contains(string(hidden), "documentCount") || strings.Contains(string(hidden), `"count"`) || !strings.Contains(string(hidden), `"countsUnavailable":"not_eligible"`) || !strings.Contains(string(hidden), `"kind":"table"`) {
		t.Fatal(string(hidden))
	}
}

func TestSearchWithoutIndexAndDefensiveFilters(t *testing.T) {
	s, _, p, _, scope := setup()
	ctx := context.Background()
	if _, e := s.Search(ctx, "owner", scope, Query{Q: "x"}); !errors.Is(e, ErrConsent) || p.searches != 0 {
		t.Fatal(e)
	}
	mustIndex(t, s, scope)
	// An engine hit that ignores the tag filter is dropped by the backend.
	p.mutate = func(d []ProviderDocument) []ProviderDocument { return d }
	r, e := s.Search(ctx, "owner", scope, Query{Q: "Customers", Tags: []string{"absent"}})
	if e != nil || len(r.Items) != 0 {
		t.Fatal(r, e)
	}
	forged := NamedDocument("table", "Untagged", "Untagged Customers", nil, Reference{ObjectID: "u"})
	p.mutate = func(d []ProviderDocument) []ProviderDocument {
		canonical := scope
		canonical.Audience = "private"
		return append(d, ProviderDocument{Document: forged, Partition: canonical.Key(), Generation: 1, Key: metadataKey(forged)})
	}
	if r, e = s.Search(ctx, "owner", scope, Query{Q: "Customers", Tags: []string{"sales"}}); e != nil || len(r.Items) != 1 || r.Items[0].Name != "Customers" {
		t.Fatal(r, e)
	}
}

func TestStatusZeroesCountsWithoutActiveGeneration(t *testing.T) {
	s, m, _, _, scope := setup()
	canonical := scope
	canonical.Audience = "private"
	_ = m.Update(context.Background(), canonical.Key(), func(st *State) error {
		st.Count, st.Coverage = 4, []Coverage{{Kind: "table", Status: "complete", Count: 4}}
		return nil
	})
	st, e := s.Status(context.Background(), "owner", scope)
	if e != nil || st.DocumentCount != 0 || st.SourceCoverage[0].Count != 0 {
		t.Fatal(st, e)
	}
}

func TestNameIndexStoreFaults(t *testing.T) {
	ctx := context.Background()
	failing := func(match func(string) bool) (*Service, *boundaryStore, *testAuthority, Scope) {
		s, b, _, _, a, scope := faultFixture()
		a.audience, a.defaultBranch, a.scopeProject = "public", "main", "folder"
		scope.Project = "repo@owner@folder"
		return s, b, a, scope
	}
	// Anonymous gate read failure is unavailable, never a silent not-enabled.
	s, b, _, scope := failing(nil)
	b.read = func(string, State) (State, error) { return State{}, ErrUnavailable }
	if _, e := s.Search(ctx, "", scope, Query{Q: "x"}); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
	if _, e := s.Status(ctx, "", scope); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
	// Name entry write failure fails the publication.
	s, b, _, scope = failing(nil)
	entry := nameKey(scope.Project, scope.Branch)
	b.update = func(key string, fn func(*State) error) error {
		if key == entry {
			return ErrUnavailable
		}
		return b.Store.Update(ctx, key, fn)
	}
	if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e == nil {
		t.Fatal("publication ignored a name index failure")
	}
	// Name entry cleanup failures surface on disable and keep the list for a retry.
	s, b, _, scope = failing(nil)
	mustIndex(t, s, scope)
	b.update = func(key string, fn func(*State) error) error {
		if key == entry {
			return ErrUnavailable
		}
		return b.Store.Update(ctx, key, fn)
	}
	if _, e := s.Disable(ctx, "owner", scope); e == nil {
		t.Fatal("disable ignored a name index failure")
	}
	b.update = nil
	if _, e := s.Disable(ctx, "owner", scope); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Search(ctx, "", scope, Query{Q: "x"}); !errors.Is(e, ErrConsent) {
		t.Fatal(e)
	}
	// Read failure while listing the entries.
	s, b, _, scope = failing(nil)
	mustIndex(t, s, scope)
	b.read = func(key string, st State) (State, error) {
		if st.NameKeys != nil {
			return State{}, ErrUnavailable
		}
		return st, nil
	}
	canonical := scope
	canonical.Project, canonical.Audience = "folder", "public"
	if e := s.clearNames(ctx, canonical.Key()); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
}

func TestFenceReadFailureIsConflict(t *testing.T) {
	s, b, _, p, _, scope := faultFixture()
	mustIndex(t, s, scope)
	p.searchHook = func() { b.read = func(string, State) (State, error) { return State{}, ErrUnavailable } }
	if _, e := s.Search(context.Background(), "owner", scope, Query{Q: "Customers"}); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
}

func TestResolveCataloguesFailureIsUnavailable(t *testing.T) {
	s, b, _, _, _, scope := faultFixture()
	mustIndex(t, s, scope)
	b.read = func(key string, st State) (State, error) {
		if key == catalogueKey(scope) {
			return State{}, ErrUnavailable
		}
		return st, nil
	}
	if _, e := s.Disable(context.Background(), "owner", scope); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
	if _, e := s.Search(context.Background(), "owner", scope, Query{Q: "Customers"}); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
}

func TestGitHubDisableNeedsCleanupAuthority(t *testing.T) {
	s, _, _, a, scope := setup()
	s.authority = struct{ Authority }{a}
	if _, e := s.Disable(context.Background(), "owner", scope); !errors.Is(e, ErrDenied) {
		t.Fatal(e)
	}
}

func TestHostedDisableFailurePaths(t *testing.T) {
	ctx := context.Background()
	hosted := Scope{Storage: "firestore", SpaceID: "space", Project: "project"}
	s, b, _, _, a, _ := faultFixture()
	a.denied = true
	if _, e := s.Disable(ctx, "owner", hosted); !errors.Is(e, ErrDenied) {
		t.Fatal(e)
	}
	a.denied = false
	b.update = func(string, func(*State) error) error { return ErrUnavailable }
	if _, e := s.Disable(ctx, "owner", hosted); !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
}
