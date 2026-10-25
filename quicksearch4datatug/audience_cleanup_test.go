package quicksearch4datatug

import (
	"context"
	"errors"
	"testing"
)

type changingRepositoryAuthority struct {
	onAdmit                 func()
	onCleanup               func()
	audience, branch        string
	readDenied, adminDenied bool
	repoID                  int64
}

func (a *changingRepositoryAuthority) Resolve(_ context.Context, actor string, input Scope) (Access, error) {
	if a.readDenied {
		return Access{}, ErrDenied
	}
	input.RepositoryID = a.repoID
	input.Project = "project"
	input.Branch = a.branch
	return Access{Scope: input, Audience: a.audience, CanManage: actor != "", Eligible: true}, nil
}
func (a *changingRepositoryAuthority) Admit(context.Context, string, Access, Document) error {
	if a.onAdmit != nil {
		a.onAdmit()
	}
	return nil
}

// This independent capability deliberately works after source metadata disappears.
func (a *changingRepositoryAuthority) ResolveCleanup(_ context.Context, actor string, input Scope) (Scope, error) {
	if a.onCleanup != nil {
		a.onCleanup()
	}
	if actor == "" || a.adminDenied {
		return Scope{}, ErrDenied
	}
	return Scope{Storage: "github.com", RepositoryID: a.repoID, Project: "project"}, nil
}
func TestQuickSearchCleanupRetiresSavedAudienceAndBranchScopes(t *testing.T) {
	for _, mode := range []string{"public-private", "private-public", "manifest-removed", "default-branch-changed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			_, store, provider, _, _ := setup()
			a := &changingRepositoryAuthority{audience: "public", branch: "old-main", repoID: 91}
			s, _ := NewService(store, provider, a)
			scope := Scope{Storage: "github.com", Project: "repo@owner@project", Branch: "HEAD"}
			if mode == "private-public" {
				a.audience = "private"
			}
			if _, e := s.Index(ctx, "admin", scope, snapshot("Customers"), true); e != nil {
				t.Fatal(e)
			}
			old := Scope{Storage: "github.com", Project: "project", Branch: "old-main", RepositoryID: 91, Audience: a.audience}
			switch mode {
			case "public-private":
				a.audience = "private"
			case "private-public":
				a.audience = "public"
			case "manifest-removed":
				a.readDenied = true
			case "default-branch-changed":
				a.branch = "new-main"
			}
			status, e := s.Disable(ctx, "admin", scope)
			if e != nil {
				t.Fatalf("fresh repo admin cannot remove retained index: %v", e)
			}
			st, _ := store.Read(ctx, old.Key())
			if st.ConsentVersion != "" || len(st.Collections) > 0 || len(provider.data) > 0 {
				t.Fatalf("retained old scope survived cleanup: %+v", st)
			}
			if status.DocumentCount != 0 || len(status.SourceCoverage) != 0 || status.LastIndexedAt != nil {
				t.Fatalf("cleanup disclosed private metadata: %+v", status)
			}
		})
	}
}
func TestQuickSearchCleanupRequiresIndependentCurrentAdmin(t *testing.T) {
	ctx := context.Background()
	_, store, provider, _, _ := setup()
	a := &changingRepositoryAuthority{audience: "public", branch: "main", repoID: 91}
	s, _ := NewService(store, provider, a)
	scope := Scope{Storage: "github.com", Project: "repo@owner@project", Branch: "HEAD"}
	if _, e := s.Index(ctx, "admin", scope, snapshot("Customers"), true); e != nil {
		t.Fatal(e)
	}
	a.adminDenied = true
	if _, e := s.Disable(ctx, "admin", scope); !errors.Is(e, ErrDenied) {
		t.Fatalf("lost repo admin cleanup admitted: %v", e)
	}
	if len(provider.data) != 1 {
		t.Fatal("unauthorized cleanup touched provider")
	}
}

func TestQuickSearchCleanupRevokesAllPartitionsBeforeUnknownWriterRecovery(t *testing.T) {
	ctx := context.Background()
	_, store, provider, _, _ := setup()
	a := &changingRepositoryAuthority{audience: "public", branch: "old-main", repoID: 91}
	s, _ := NewService(store, provider, a)
	request := Scope{Storage: "github.com", Project: "repo@owner@project", Branch: "HEAD"}
	if _, e := s.Index(ctx, "admin", request, snapshot("PublicCustomers"), true); e != nil {
		t.Fatal(e)
	}
	first := Scope{Storage: "github.com", Project: "project", Branch: "old-main", RepositoryID: 91, Audience: "public"}
	a.audience = "private"
	a.branch = "private-branch"
	if _, e := s.Index(ctx, "admin", request, snapshot("PrivateCustomers"), true); e != nil {
		t.Fatal(e)
	}
	second := Scope{Storage: "github.com", Project: "project", Branch: "private-branch", RepositoryID: 91, Audience: "private"}
	if e := store.Update(ctx, first.Key(), func(st *State) error {
		st.Lease = "unknown-old-writer"
		st.CredentialGeneration = "old-key"
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	a.readDenied = true
	status, e := s.Disable(ctx, "admin", request)
	if e != nil || status.State != "deleting" {
		t.Fatalf("unknown writer must remain pending: %+v %v", status, e)
	}
	for _, scope := range []Scope{first, second} {
		st, _ := store.Read(ctx, scope.Key())
		if st.ConsentVersion != "" || st.Active != "" {
			t.Fatalf("old partition still searchable: %+v", st)
		}
	}
	st, _ := store.Read(ctx, first.Key())
	if st.Lease != "unknown-old-writer" || len(st.Collections) != 1 {
		t.Fatal("unknown writer/resource lost", st)
	}
	if len(provider.data) != 1 {
		t.Fatal("completed partition was not physically deleted")
	}
}

func (m *memoryState) UpdateMany(_ context.Context, keys []string, fn func(map[string]*State) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	states := map[string]*State{}
	for _, key := range keys {
		st := clone(m.data[key])
		states[key] = &st
	}
	if e := fn(states); e != nil {
		return e
	}
	for _, key := range keys {
		m.data[key] = clone(*states[key])
	}
	return nil
}

func TestQuickSearchAtomicCatalogueClaimRejectsRequestFromPriorCleanupEpoch(t *testing.T) {
	ctx := context.Background()
	_, store, p, _, _ := setup()
	a := &changingRepositoryAuthority{audience: "public", branch: "main", repoID: 91}
	s, _ := NewService(store, p, a)
	input := Scope{Storage: "github.com", Project: "repo@owner@project", Branch: "HEAD"}
	mustIndex(t, s, input)
	a.branch = "new-branch"
	started, release := make(chan struct{}), make(chan struct{})
	a.onAdmit = func() { close(started); <-release }
	done := make(chan error, 1)
	go func() { _, e := s.Index(ctx, "admin", input, snapshot("LaterCustomers"), true); done <- e }()
	<-started
	if status, e := s.Disable(ctx, "admin", input); e != nil || status.State != "disabled" {
		t.Fatal(status, e)
	}
	before := p.calls
	close(release)
	if e := <-done; e != ErrConflict {
		t.Fatalf("stale epoch claim admitted: %v", e)
	}
	late := Scope{Storage: "github.com", Project: "project", Branch: "new-branch", RepositoryID: 91, Audience: "public"}
	st, _ := store.Read(ctx, late.Key())
	if st.ConsentVersion != "" || st.Lease != "" || p.calls != before {
		t.Fatal("stale request wrote consent or reached provider", st)
	}
	gate, _ := s.catalogue(ctx, late)
	if len(gate.KnownScopes) != 0 || !gate.CatalogueInitialized {
		t.Fatal("failed claim registered a scope")
	}
}
func TestQuickSearchConcurrentCleanupCannotClearNewerGate(t *testing.T) {
	ctx := context.Background()
	_, store, p, _, _ := setup()
	a := &changingRepositoryAuthority{audience: "public", branch: "main", repoID: 91}
	s, _ := NewService(store, p, a)
	input := Scope{Storage: "github.com", Project: "repo@owner@project", Branch: "HEAD"}
	mustIndex(t, s, input)
	started, release := make(chan struct{}), make(chan struct{})
	p.onDelete = func() { close(started); <-release }
	done := make(chan error, 1)
	go func() { _, e := s.Disable(ctx, "admin", input); done <- e }()
	<-started
	status, e := s.Disable(ctx, "admin", input)
	if e != nil || status.State != "deleting" {
		t.Fatal(status, e)
	}
	// All fresh branches and audiences are blocked while an earlier delete remains live.
	a.branch = "other"
	a.audience = "private"
	if _, e = s.Index(ctx, "admin", input, snapshot("Forbidden"), true); e == nil {
		t.Fatal("cleanup gate allowed a fresh claim")
	}
	close(release)
	if e = <-done; e != ErrConflict {
		t.Fatalf("old coordinator cleared newer gate: %v", e)
	}
	gate, _ := s.catalogue(ctx, Scope{Storage: "github.com", RepositoryID: 91, Project: "project"})
	if gate.Phase != "deleting" {
		t.Fatal("new gate cleared", gate)
	}
	p.onDelete = nil
	status, e = s.Disable(ctx, "admin", input)
	if e != nil || status.State != "disabled" {
		t.Fatal(status, e)
	}
	if _, e = s.Index(ctx, "admin", input, snapshot("FreshConsent"), true); e != nil {
		t.Fatal("fresh explicit consent rejected after physical cleanup", e)
	}
}
func TestQuickSearchCleanupStatusAndImmutableRepositoryIdentity(t *testing.T) {
	ctx := context.Background()
	_, store, p, _, _ := setup()
	a := &changingRepositoryAuthority{audience: "public", branch: "secret-old-branch", repoID: 91}
	s, _ := NewService(store, p, a)
	input := Scope{Storage: "github.com", Project: "repo@owner@project", Branch: "HEAD"}
	mustIndex(t, s, input)
	a.branch = "new-main"
	status, e := s.Status(ctx, "admin", input)
	if e != nil || status.State != "error" || status.Error != "retained_index_requires_cleanup" || status.Eligible || !status.CanManage || status.DocumentCount != 0 || len(status.SourceCoverage) != 0 || status.LastIndexedAt != nil || status.Revision != 0 {
		t.Fatal(status, e)
	}
	a.readDenied = true
	status, e = s.Status(ctx, "admin", input)
	if e != nil || status.State != "error" {
		t.Fatal(status, e)
	}
	a.adminDenied = true
	if _, e = s.Status(ctx, "admin", input); e != ErrDenied {
		t.Fatal("nonadmin gained historical state", e)
	}
	a.adminDenied = false
	a.repoID = 92
	if _, e = s.Disable(ctx, "admin", input); e != ErrUnavailable {
		t.Fatal("new repoID gained old catalogue", e)
	}
	if len(p.data) != 1 {
		t.Fatal("reused repository name deleted old ID")
	}
	a.repoID = 91
	calls := 0
	a.onCleanup = func() {
		calls++
		if calls == 2 {
			a.repoID = 92
		}
	}
	if _, _, e = s.repositoryStatus(ctx, "admin", input); e != ErrDenied {
		t.Fatal("repository changed during status", e)
	}
}
