package quicksearch4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type memoryState struct {
	mu   sync.Mutex
	data map[string]State
}

func (m *memoryState) Read(_ context.Context, key string) (State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return clone(m.data[key]), nil
}
func clone(s State) State {
	b, _ := json.Marshal(s)
	var out State
	_ = json.Unmarshal(b, &out)
	return out
}
func (m *memoryState) Update(_ context.Context, key string, fn func(*State) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := clone(m.data[key])
	if e := fn(&s); e != nil {
		return e
	}
	m.data[key] = clone(s)
	return nil
}

type testAuthority struct {
	mu                      sync.Mutex
	denied, expired, reader bool
	revoked                 string
	scopeProject            string
	audience, defaultBranch string
	space, shared           string
	ownerID                 int64
	resolves                int
}

func (a *testAuthority) Resolve(_ context.Context, actor string, s Scope) (Access, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.resolves++
	audience := a.audience
	if audience == "" {
		audience = "private"
	}
	if a.denied || actor == "" && audience != "public" {
		return Access{}, ErrDenied
	}
	if a.scopeProject != "" {
		s.Project = a.scopeProject
	}
	if s.Branch == "HEAD" && a.defaultBranch != "" {
		s.Branch = a.defaultBranch
	}
	return Access{Scope: s, CanManage: !a.reader && actor != "", Eligible: !a.expired, Audience: audience, RegisteredSpaceID: a.space, SharedProjectID: a.shared, OwnerID: a.ownerID, DefaultBranch: a.defaultBranch}, nil
}
func (a *testAuthority) ResolveCleanup(_ context.Context, actor string, s Scope) (Scope, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.denied || a.reader || actor == "" {
		return Scope{}, ErrDenied
	}
	if a.scopeProject != "" {
		s.Project = a.scopeProject
	}
	return Scope{Storage: "github.com", RepositoryID: s.RepositoryID, Project: s.Project}, nil
}
func (a *testAuthority) Admit(_ context.Context, _ string, _ Access, d Document) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if d.ID == a.revoked {
		return ErrDenied
	}
	return nil
}

type testProvider struct {
	generation             string
	readErr                error
	onReplace              func()
	onDelete               func()
	mu                     sync.Mutex
	data                   map[string][]ProviderDocument
	calls                  int
	failImport, failDelete bool
	unknown                bool
	started, release       chan struct{}
	mutate                 func([]ProviderDocument) []ProviderDocument
	searches, reads        int
	searchHook             func()
	searchErr              error
	failOnRead             bool
	lastRequest            ProviderSearchRequest
}

func (p *testProvider) Replace(_ context.Context, key string, d []ProviderDocument) error {
	p.mu.Lock()
	p.calls++
	p.data[key] = nil // Collection creation precedes a paused import.
	started, release, fail := p.started, p.release, p.failImport
	p.mu.Unlock()
	if started != nil {
		close(started)
		<-release
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, exists := p.data[key]; !exists {
		return ErrProvider
	}
	p.data[key] = append([]ProviderDocument(nil), d...)
	if p.onReplace != nil {
		p.onReplace()
	}
	if p.unknown {
		return ErrProviderUnknown
	}
	if fail {
		return ErrProvider
	}
	return nil
}

// Search matches in memory with the previous Go semantics and engine-style filters, so the
// service tests exercise validation and the request path rather than a matcher.
func (p *testProvider) Search(_ context.Context, key string, req ProviderSearchRequest) ([]ProviderDocument, error) {
	p.mu.Lock()
	hook := p.searchHook
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.searches++
	p.lastRequest = req
	if p.searchErr != nil {
		return nil, p.searchErr
	}
	out := []ProviderDocument{}
	for _, d := range p.data[key] {
		if d.Generation != req.Generation {
			continue
		}
		match := textMatches(d.Name, req.Query) || textMatches(d.ID, req.Query) || textMatches(d.QualifiedName, req.Query)
		for _, t := range d.Tags {
			match = match || textMatches(t, req.Query)
		}
		have := map[string]bool{}
		for _, t := range d.Tags {
			have[TagKey(t)] = true
		}
		for _, k := range req.TagKeys {
			match = match && have[k]
		}
		if match {
			out = append(out, d)
		}
	}
	if p.mutate != nil {
		out = p.mutate(out)
	}
	return out, nil
}
func (p *testProvider) Read(_ context.Context, key string) ([]ProviderDocument, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	p.reads++
	if p.failOnRead {
		panic("Read called on the search/status path")
	}
	if p.readErr != nil {
		return nil, p.readErr
	}
	d := append([]ProviderDocument(nil), p.data[key]...)
	if p.mutate != nil {
		d = p.mutate(d)
	}
	return d, nil
}
func (p *testProvider) Delete(_ context.Context, key string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.onDelete != nil {
		p.onDelete()
	}
	if p.failDelete {
		return ErrProvider
	}
	delete(p.data, key)
	return nil
}
func setup() (*Service, *memoryState, *testProvider, *testAuthority, Scope) {
	m := &memoryState{data: map[string]State{}}
	p := &testProvider{data: map[string][]ProviderDocument{}}
	a := &testAuthority{}
	s, _ := NewService(m, p, a)
	return s, m, p, a, Scope{Storage: "github.com", Project: "project", Branch: "main", RepositoryID: 7}
}
func snapshot(names ...string) Snapshot {
	s := Snapshot{Consent: true, ConsentVersion: ConsentVersion}
	for _, name := range names {
		s.Documents = append(s.Documents, Document{Kind: "table", ID: name, Name: name, Tags: []string{"sales"}, Reference: Reference{DBModelID: "chinook", SourceID: "chinook", EnvironmentID: "prod", Table: name}})
	}
	s.SourceCoverage = []Coverage{{Kind: "table", Status: "complete", Count: len(names)}}
	return s
}
func TestQuickSearchConsentAuthorityAndRefresh(t *testing.T) {
	s, _, p, a, scope := setup()
	ctx := context.Background()
	bad := snapshot("Customers")
	bad.Consent = false
	if _, e := s.Index(ctx, "owner", scope, bad, true); !errors.Is(e, ErrConsent) || p.calls != 0 {
		t.Fatal("provider reached without consent", e, p.calls)
	}
	a.reader = true
	if _, e := s.Index(ctx, "reader", scope, snapshot("Customers"), true); !errors.Is(e, ErrDenied) || p.calls != 0 {
		t.Fatal("reader managed index")
	}
	a.reader = false
	if _, e := s.Index(ctx, "owner", scope, snapshot("Customers", "Orders"), true); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Index(ctx, "owner", scope, snapshot("Clients"), false); e != nil {
		t.Fatal(e)
	}
	r, e := s.Search(ctx, "owner", scope, Query{Q: "sales", Kinds: []string{"table"}, Tags: []string{"sales"}})
	if e != nil || r.ItemCount != 1 || r.Items[0].Name != "Clients" {
		t.Fatal(r, e)
	}
	a.expired = true
	before := p.searches
	if _, e = s.Search(ctx, "owner", scope, Query{Q: "Clients"}); !errors.Is(e, ErrDenied) || before != p.searches {
		t.Fatal("expired read reached provider")
	}
	status, e := s.Disable(ctx, "owner", scope)
	if e != nil || status.State != "disabled" {
		t.Fatal(status, e)
	}
}
func TestQuickSearchObjectRevocationAndForeignProviderHit(t *testing.T) {
	s, _, p, a, scope := setup()
	ctx := context.Background()
	if _, e := s.Index(ctx, "owner", scope, snapshot("Customers", "Orders"), true); e != nil {
		t.Fatal(e)
	}
	// Content freshness is index-time: search never re-admits items against the source.
	a.revoked = "Customers"
	r, e := s.Search(ctx, "owner", scope, Query{Q: "Customers"})
	if e != nil || r.ItemCount != 1 {
		t.Fatal("search re-admitted items", r, e)
	}
	p.mutate = func(d []ProviderDocument) []ProviderDocument { d[0].Partition = "foreign"; return d }
	if _, e = s.Search(ctx, "owner", scope, Query{Q: "Orders"}); !errors.Is(e, ErrProvider) {
		t.Fatal(e)
	}
}
func TestQuickSearchFailedRefreshPreservesCompleteSnapshot(t *testing.T) {
	s, _, p, _, scope := setup()
	ctx := context.Background()
	if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e != nil {
		t.Fatal(e)
	}
	p.failImport = true
	if _, e := s.Index(ctx, "owner", scope, snapshot("Orders"), false); !errors.Is(e, ErrProvider) {
		t.Fatal(e)
	}
	r, e := s.Search(ctx, "owner", scope, Query{Q: "Customers"})
	if e != nil || r.ItemCount != 1 {
		t.Fatal(r, e)
	}
}
func TestQuickSearchDisableFencesPausedWriterAndDeleteRetry(t *testing.T) {
	s, m, p, _, scope := setup()
	ctx := context.Background()
	p.started = make(chan struct{})
	p.release = make(chan struct{})
	finished := make(chan error, 1)
	go func() { _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); finished <- e }()
	<-p.started
	status, e := s.Disable(ctx, "owner", scope)
	if e != nil || status.State != "deleting" || scopeError(t, m, scope) != "writer_pending" {
		t.Fatal(status, e)
	}
	s.now = func() time.Time { return time.Now().Add(24 * time.Hour) }
	status, e = s.Disable(ctx, "owner", scope)
	if e != nil || status.State != "deleting" {
		t.Fatal("TTL falsely completed deletion", status, e)
	}
	if _, e = s.Search(ctx, "owner", scope, Query{Q: "Customers"}); !errors.Is(e, ErrConsent) {
		t.Fatal(e)
	}
	close(p.release)
	// Repository cleanup closes the catalogue gate, so the publishing writer fails closed.
	if e = <-finished; !errors.Is(e, ErrProvider) {
		t.Fatal(e)
	}
	p.failDelete = true
	status, e = s.Disable(ctx, "owner", scope)
	if e != nil || status.State != "deleting" {
		t.Fatal(status, e)
	}
	p.failDelete = false
	status, e = s.Disable(ctx, "owner", scope)
	if e != nil || status.State != "disabled" || len(p.data) != 0 {
		t.Fatal(status, e)
	}
	p.started = nil
	if _, e = s.Index(ctx, "owner", scope, snapshot("Fresh"), true); e != nil {
		t.Fatal(e)
	}
}
func TestQuickSearchMetadataAllowlistAndMatching(t *testing.T) {
	s := snapshot("Customers")
	s.Documents[0].Name = "bad\nname"
	if s.Validate() == nil {
		t.Fatal("control character admitted")
	}
	s = snapshot("Customers")
	s.SourceCoverage[0].Status = "unavailable"
	if s.Validate() == nil {
		t.Fatal("partial snapshot admitted")
	}
	if !textMatches("Customers", "Custmers") || textMatches("Orders", "Customers") || Fold("Ｃustomers") != "customers" {
		t.Fatal("matching")
	}
}

type recoveryBarrier struct {
	called bool
	fail   bool
}

func (b *recoveryBarrier) FenceWriter(context.Context, Scope, string) error {
	b.called = true
	if b.fail {
		return ErrUnavailable
	}
	return nil
}
func TestQuickSearchRestartDoesNotInferWriterDeathFromLease(t *testing.T) {
	s, m, p, a, scope := setup()
	scope.Audience = "private"
	ctx := context.Background()
	_ = m.Update(ctx, catalogueKey(scope), func(st *State) error {
		st.CatalogueInitialized, st.Phase, st.KnownScopes = true, "ready", []Scope{scope}
		return nil
	})
	_ = m.Update(ctx, scope.Key(), func(st *State) error {
		st.Scope = scope
		st.Generation = 1
		st.ConsentVersion = ConsentVersion
		st.Phase = "indexing"
		st.Lease = "crashed-operation"
		st.LeaseUntil = time.Now().Add(-time.Hour)
		st.Collections = []string{scope.Key() + "_" + strings.Repeat("a", 32)}
		return nil
	})
	restarted, _ := NewService(m, p, a)
	status, e := restarted.Disable(ctx, "owner", scope)
	if e != nil || status.State != "deleting" || scopeError(t, m, scope) != "writer_pending" {
		t.Fatal(status, e)
	}
	barrier := &recoveryBarrier{fail: true}
	if e = s.RecoverWriter(ctx, scope, "crashed-operation", barrier); e == nil || !barrier.called {
		t.Fatal(e)
	}
	status, e = restarted.Disable(ctx, "owner", scope)
	if e != nil || status.State != "deleting" {
		t.Fatal(status, e)
	}
	barrier.fail = false
	if e = s.RecoverWriter(ctx, scope, "crashed-operation", barrier); e != nil {
		t.Fatal(e)
	}
	status, e = restarted.Disable(ctx, "owner", scope)
	if e != nil || status.State != "disabled" {
		t.Fatal(status, e)
	}
}

func TestQuickSearchUnknownProviderCompletionCannotBeFinallyDeleted(t *testing.T) {
	s, m, p, _, scope := setup()
	ctx := context.Background()
	p.unknown = true
	if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); !errors.Is(e, ErrProvider) {
		t.Fatal(e)
	}
	status, e := s.Disable(ctx, "owner", scope)
	if e != nil || status.State != "deleting" || scopeError(t, m, scope) != "writer_pending" {
		t.Fatal("unknown create/import treated complete", status, e)
	}
	canonical := scope
	canonical.Audience = "private"
	state, e := m.Read(ctx, canonical.Key())
	if e != nil || state.Lease == "" || len(state.Collections) != 1 {
		t.Fatal(state, e)
	}
	s.now = func() time.Time { return time.Now().Add(24 * time.Hour) }
	status, e = s.Disable(ctx, "owner", scope)
	if e != nil || status.State != "deleting" {
		t.Fatal("timeout inferred completion", status, e)
	}
	if e = s.RecoverWriter(ctx, canonical, state.Lease, &recoveryBarrier{}); e != nil {
		t.Fatal(e)
	}
	status, e = s.Disable(ctx, "owner", scope)
	if e != nil || status.State != "disabled" {
		t.Fatal(status, e)
	}
}

func (p *testProvider) CredentialGeneration() string { return p.generation }

// scopeError reads the persisted lifecycle error of a (private) scope.
func scopeError(t *testing.T, m *memoryState, scope Scope) string {
	t.Helper()
	scope.Audience = "private"
	st, e := m.Read(context.Background(), scope.Key())
	if e != nil {
		t.Fatal(e)
	}
	return st.Error
}
