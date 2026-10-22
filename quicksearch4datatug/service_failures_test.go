package quicksearch4datatug

import (
	"context"
	"testing"
	"time"
)

type boundaryStore struct {
	Store
	read   func(string, State) (State, error)
	update func(string, func(*State) error) error
}

func (s *boundaryStore) Read(ctx context.Context, key string) (State, error) {
	st, e := s.Store.Read(ctx, key)
	if e != nil {
		return st, e
	}
	if s.read != nil {
		return s.read(key, st)
	}
	return st, nil
}
func (s *boundaryStore) Update(ctx context.Context, key string, fn func(*State) error) error {
	if s.update != nil {
		return s.update(key, fn)
	}
	return s.Store.Update(ctx, key, fn)
}
func (s *boundaryStore) UpdateMany(ctx context.Context, keys []string, fn func(map[string]*State) error) error {
	return s.Store.(TransactionalStore).UpdateMany(ctx, keys, fn)
}
func faultFixture() (*Service, *boundaryStore, *memoryState, *testProvider, *testAuthority, Scope) {
	_, m, p, a, scope := setup()
	b := &boundaryStore{Store: m}
	s, _ := NewService(b, p, a)
	return s, b, m, p, a, scope
}
func mustIndex(t *testing.T, s *Service, scope Scope) {
	t.Helper()
	if _, e := s.Index(context.Background(), "owner", scope, snapshot("Customers"), true); e != nil {
		t.Fatal(e)
	}
}
func TestQuickSearchServiceBoundaryFailures(t *testing.T) {
	ctx := context.Background()
	if _, e := NewService(nil, nil, nil); e != ErrUnavailable {
		t.Fatal(e)
	}
	t.Run("default-disabled", func(t *testing.T) {
		s, _, _, p, _, scope := faultFixture()
		st, e := s.Status(ctx, "owner", scope)
		if e != nil || st.State != "disabled" || p.calls != 0 {
			t.Fatal(st, e)
		}
	})
	t.Run("authority-denied", func(t *testing.T) {
		s, _, _, p, a, scope := faultFixture()
		a.denied = true
		if _, e := s.Status(ctx, "owner", scope); e != ErrDenied {
			t.Fatal(e)
		}
		if _, e := s.Disable(ctx, "owner", scope); e != ErrDenied || p.calls != 0 {
			t.Fatal(e)
		}
	})
	t.Run("storage-read", func(t *testing.T) {
		s, b, _, _, _, scope := faultFixture()
		b.read = func(string, State) (State, error) { return State{}, ErrUnavailable }
		if _, e := s.Status(ctx, "owner", scope); e != ErrUnavailable {
			t.Fatal(e)
		}
		if _, e := s.Search(ctx, "owner", scope, Query{Q: "Customers"}); e != ErrUnavailable {
			t.Fatal(e)
		}
		if _, e := s.Disable(ctx, "owner", scope); e != ErrUnavailable {
			t.Fatal(e)
		}
	})
	t.Run("storage-write", func(t *testing.T) {
		s, b, _, _, _, scope := faultFixture()
		b.update = func(string, func(*State) error) error { return ErrUnavailable }
		if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e != ErrUnavailable {
			t.Fatal(e)
		}
		if _, e := s.Disable(ctx, "owner", scope); e != ErrUnavailable {
			t.Fatal(e)
		}
	})
	t.Run("provider-read", func(t *testing.T) {
		s, _, _, p, _, scope := faultFixture()
		mustIndex(t, s, scope)
		p.failOnRead = true
		st, e := s.Status(ctx, "owner", scope)
		if e != nil || st.DocumentCount != 1 || st.Error != "" {
			t.Fatal(st, e)
		}
		p.searchErr = ErrProvider
		if _, e = s.Search(ctx, "owner", scope, Query{Q: "Customers"}); e != ErrProvider {
			t.Fatal(e)
		}
	})
	t.Run("malformed-status-hit", func(t *testing.T) {
		s, _, _, p, _, scope := faultFixture()
		mustIndex(t, s, scope)
		p.mutate = func(d []ProviderDocument) []ProviderDocument { d[0].Key = "forged"; return d }
		if _, e := s.Search(ctx, "owner", scope, Query{Q: "Customers"}); e != ErrProvider {
			t.Fatal(e)
		}
		if _, e := s.Status(ctx, "owner", scope); e != nil {
			t.Fatal("status must not read hits", e)
		}
	})
	t.Run("final-consent", func(t *testing.T) {
		s, _, m, p, _, scope := faultFixture()
		mustIndex(t, s, scope)
		p.mutate = func(d []ProviderDocument) []ProviderDocument {
			_ = m.Update(ctx, d[0].Partition, func(st *State) error { st.Generation++; return nil })
			return d
		}
		if _, e := s.Search(ctx, "owner", scope, Query{Q: "Customers"}); e != ErrConflict {
			t.Fatal(e)
		}
	})
	t.Run("generation-replaced-once-retries", func(t *testing.T) {
		s, _, m, p, _, scope := faultFixture()
		mustIndex(t, s, scope)
		bumped := false
		p.mutate = func(d []ProviderDocument) []ProviderDocument {
			if !bumped {
				bumped = true
				_ = m.Update(ctx, d[0].Partition, func(st *State) error { st.Generation++; return nil })
			}
			return d
		}
		if r, e := s.Search(ctx, "owner", scope, Query{Q: "Customers"}); e != nil || len(r.Items) != 1 || p.searches != 2 {
			t.Fatal(r, e, p.searches)
		}
	})
	t.Run("invalid-and-revoked-upload", func(t *testing.T) {
		s, _, _, _, a, scope := faultFixture()
		bad := snapshot("Customers")
		bad.Documents[0].Name = ""
		if _, e := s.Index(ctx, "owner", scope, bad, true); e != ErrInvalid {
			t.Fatal(e)
		}
		a.revoked = "Customers"
		if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e != ErrDenied {
			t.Fatal(e)
		}
	})
	t.Run("consent-contract", func(t *testing.T) {
		s, _, _, _, _, scope := faultFixture()
		if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), false); e != ErrConsent {
			t.Fatal(e)
		}
		mustIndex(t, s, scope)
		if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e != ErrConflict {
			t.Fatal(e)
		}
		downgrade := Snapshot{SourceCoverage: []Coverage{{Kind: "table", Status: "unavailable"}, {Kind: "tag", Status: "complete"}}}
		if _, e := s.Index(ctx, "owner", scope, downgrade, false); e != ErrInvalid {
			t.Fatal(e)
		}
	})
	t.Run("unavailable-coverage-refresh", func(t *testing.T) {
		s, _, _, _, _, scope := faultFixture()
		snap := snapshot("Customers")
		snap.SourceCoverage = append(snap.SourceCoverage, Coverage{Kind: "check", Status: "unavailable"})
		if _, e := s.Index(ctx, "owner", scope, snap, true); e != nil {
			t.Fatal(e)
		}
		if _, e := s.Index(ctx, "owner", scope, snap, false); e != nil {
			t.Fatal(e)
		}
	})
	t.Run("writer-already-running", func(t *testing.T) {
		s, _, m, _, _, scope := faultFixture()
		canonical := scope
		canonical.Audience = "private"
		_ = m.Update(ctx, canonical.Key(), func(st *State) error { st.Lease = "writer"; return nil })
		if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e != ErrConflict {
			t.Fatal(e)
		}
	})
	t.Run("final-upload-scope", func(t *testing.T) {
		s, _, _, p, a, scope := faultFixture()
		p.onReplace = func() { a.scopeProject = "new-owner" }
		if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e != ErrProvider {
			t.Fatal(e)
		}
	})
	t.Run("publication-storage-error", func(t *testing.T) {
		s, b, m, _, _, scope := faultFixture()
		calls := 0
		b.update = func(key string, fn func(*State) error) error {
			calls++
			if calls == 1 {
				return ErrUnavailable
			}
			return m.Update(ctx, key, fn)
		}
		if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e != ErrUnavailable {
			t.Fatal(e)
		}
	})
	t.Run("lost-writer", func(t *testing.T) {
		s, _, m, p, _, scope := faultFixture()
		p.onReplace = func() {
			canonical := scope
			canonical.Audience = "private"
			_ = m.Update(ctx, canonical.Key(), func(st *State) error { st.Lease = "replacement"; return nil })
		}
		if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e != ErrConflict {
			t.Fatal(e)
		}
	})
	t.Run("pre-provider-fence", func(t *testing.T) {
		s, b, _, _, _, scope := faultFixture()
		b.read = func(_ string, st State) (State, error) {
			if st.Lease != "" {
				return State{}, ErrUnavailable
			}
			return st, nil
		}
		if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e != ErrProvider {
			t.Fatal(e)
		}
	})
}
func TestQuickSearchCleanupAndDisableAcknowledgeOnlyOwnedResources(t *testing.T) {
	ctx := context.Background()
	s, b, m, p, _, scope := faultFixture()
	mustIndex(t, s, scope)
	p.mu.Lock()
	p.calls = 0
	p.mu.Unlock()
	key := scope.Key()
	_ = m.Update(ctx, key, func(st *State) error {
		st.Collections = []string{"old"}
		st.CleanupOwners = map[string]string{"old": "owner"}
		return nil
	})
	s.cleanupOld(ctx, key, "foreign", []string{"old"})
	if p.calls != 0 {
		t.Fatal("unowned deletion")
	}
	p.failDelete = true
	s.cleanupOld(ctx, key, "owner", []string{"old"})
	p.failDelete = false
	p.onDelete = func() {
		_ = m.Update(ctx, key, func(st *State) error { st.CleanupOwners["old"] = "new-owner"; return nil })
	}
	s.cleanupOld(ctx, key, "owner", []string{"old"})
	p.onDelete = nil
	canonical := scope
	canonical.Audience = "private"
	_ = m.Update(ctx, canonical.Key(), func(st *State) error { st.Collections = []string{"candidate"}; return nil })
	b.update = func(key string, fn func(*State) error) error { return m.Update(ctx, key, fn) }
	p.onDelete = func() {
		_ = m.Update(ctx, canonical.Key(), func(st *State) error { st.Lease = "replacement"; return nil })
	}
	if _, e := s.Disable(ctx, "owner", scope); e != ErrConflict {
		t.Fatal(e)
	}
}
func TestQuickSearchRecoveryInformationAndRaces(t *testing.T) {
	s, b, m, _, _, scope := faultFixture()
	ctx := context.Background()
	if e := s.RecoverWriter(ctx, scope, "", nil); e != ErrDenied {
		t.Fatal(e)
	}
	if e := s.RecoverWriter(ctx, scope, "absent", &recoveryBarrier{}); e != ErrConflict {
		t.Fatal(e)
	}
	_ = m.Update(ctx, scope.Key(), func(st *State) error {
		st.Scope = scope
		st.Lease = "old"
		st.Phase = "indexing"
		st.CredentialGeneration = "g1"
		st.LeaseUntil = time.Now()
		return nil
	})
	if op, _, e := s.CurrentWriter(ctx, scope); e != nil || op != "old" {
		t.Fatal(op, e)
	}
	if op, e := s.CurrentOperation(ctx, scope); e != nil || op.CredentialGeneration != "g1" {
		t.Fatal(op, e)
	}
	b.update = func(key string, fn func(*State) error) error {
		return m.Update(ctx, key, func(st *State) error { st.Lease = "new"; return fn(st) })
	}
	if e := s.RecoverWriter(ctx, scope, "old", &recoveryBarrier{}); e != ErrConflict {
		t.Fatal(e)
	}
	b.update = nil
	if e := s.RecoverWriter(ctx, scope, "old", &recoveryBarrier{}); e != nil {
		t.Fatal(e)
	}
	st, _ := m.Read(ctx, scope.Key())
	if st.Error != "index_interrupted" {
		t.Fatal(st)
	}
}
func TestQuickSearchSearchValidationFilteringRankingAndFinalFences(t *testing.T) {
	ctx := context.Background()
	s, _, m, p, a, scope := faultFixture()
	for _, q := range []Query{{}, {Q: "Customers", Kinds: []string{"invalid"}}, {Q: "Customers", Tags: []string{"bad\n"}}} {
		if _, e := s.Search(ctx, "owner", scope, q); e != ErrInvalid {
			t.Fatal(q, e)
		}
	}
	snap := snapshot("Customers", "CustomersArchive", "OldCustomers", "OneCustomers", "Revenue")
	snap.Documents[4].QualifiedName = "dbo.Customers"
	snap.Documents = append(snap.Documents, NamedDocument("tag", "sales", "sales", nil, Reference{ObjectID: "sales"}))
	snap.SourceCoverage = append(snap.SourceCoverage, Coverage{Kind: "tag", Status: "complete", Count: 1})
	if _, e := s.Index(ctx, "owner", scope, snap, true); e != nil {
		t.Fatal(e)
	}
	result, e := s.Search(ctx, "owner", scope, Query{Q: "Customers", Kinds: []string{"table"}})
	if e != nil || len(result.Items) != 5 || result.Items[0].Name != "Customers" || result.Items[1].Name != "CustomersArchive" {
		t.Fatal(result, e)
	}
	if result, e = s.Search(ctx, "owner", scope, Query{Q: "Customers", Tags: []string{"absent"}}); e != nil || len(result.Items) != 0 {
		t.Fatal(result, e)
	}
	if result, e = s.Search(ctx, "owner", scope, Query{Q: "sales"}); e != nil || len(result.Items) != 6 {
		t.Fatal(result, e)
	}
	_ = a
	p.mutate = func(d []ProviderDocument) []ProviderDocument {
		_ = m.Update(ctx, d[0].Partition, func(st *State) error { st.Generation++; return nil })
		return d
	}
	if _, e = s.Search(ctx, "owner", scope, Query{Q: "Customers"}); e != ErrConflict {
		t.Fatal(e)
	}
	s.provider = struct{ Provider }{p}
	if s.providerCredentialGeneration() != "" {
		t.Fatal("unversioned provider inherited credential generation")
	}
}
