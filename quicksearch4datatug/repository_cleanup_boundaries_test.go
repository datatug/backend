package quicksearch4datatug

import (
	"context"
	"fmt"
	"testing"
)

type repositoryFaultStore struct {
	*memoryState
	read   func(string, State) (State, error)
	update func(string, func(*State) error) error
	many   func([]string, func(map[string]*State) error) error
}

func (s *repositoryFaultStore) Read(ctx context.Context, key string) (State, error) {
	st, e := s.memoryState.Read(ctx, key)
	if e != nil {
		return st, e
	}
	if s.read != nil {
		return s.read(key, st)
	}
	return st, nil
}
func (s *repositoryFaultStore) Update(ctx context.Context, key string, fn func(*State) error) error {
	if s.update != nil {
		return s.update(key, fn)
	}
	return s.memoryState.Update(ctx, key, fn)
}
func (s *repositoryFaultStore) UpdateMany(ctx context.Context, keys []string, fn func(map[string]*State) error) error {
	if s.many != nil {
		return s.many(keys, fn)
	}
	return s.memoryState.UpdateMany(ctx, keys, fn)
}
func repositoryFixture(t *testing.T) (*Service, *repositoryFaultStore, *testProvider, *changingRepositoryAuthority, Scope, Scope) {
	t.Helper()
	_, m, p, _, _ := setup()
	b := &repositoryFaultStore{memoryState: m}
	a := &changingRepositoryAuthority{audience: "public", branch: "main", repoID: 91}
	s, _ := NewService(b, p, a)
	input := Scope{Storage: "github.com", Project: "repo@owner@project", Branch: "HEAD"}
	mustIndex(t, s, input)
	canonical := Scope{Storage: "github.com", RepositoryID: 91, Project: "project", Branch: "main", Audience: "public"}
	return s, b, p, a, input, canonical
}

type invalidCleanupAuthority struct {
	*changingRepositoryAuthority
	result Scope
}

func (a invalidCleanupAuthority) ResolveCleanup(context.Context, string, Scope) (Scope, error) {
	return a.result, nil
}
func TestQuickSearchCleanupFailsClosedWithoutCatalogueOrAtomicStorage(t *testing.T) {
	ctx := context.Background()
	s, b, p, a, input, canonical := repositoryFixture(t)
	s.authority = &testAuthority{}
	if _, e := s.Disable(ctx, "admin", input); e != ErrDenied {
		t.Fatal(e)
	}
	s.authority = invalidCleanupAuthority{a, Scope{Storage: "github.com", Project: "project", RepositoryID: 91, Audience: "public"}}
	if _, e := s.Disable(ctx, "admin", input); e != ErrDenied {
		t.Fatal(e)
	}
	s.authority = a
	s.store = &boundaryStore{Store: b.memoryState}
	if _, e := s.Disable(ctx, "admin", input); e != ErrUnavailable {
		t.Fatal(e)
	}
	a.branch = "new"
	if _, e := s.Index(ctx, "admin", input, snapshot("New"), true); e != ErrUnavailable {
		t.Fatal(e)
	}
	s.store = b
	if e := b.memoryState.Update(ctx, catalogueKey(canonical), func(st *State) error { *st = State{}; return nil }); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Disable(ctx, "admin", input); e != ErrUnavailable {
		t.Fatal("orphan state falsely declared deleted", e)
	}
	if len(p.data) != 1 {
		t.Fatal("missing catalogue touched provider")
	}
}
func TestQuickSearchCleanupRejectsCorruptSavedScopeIdentity(t *testing.T) {
	for _, mode := range []string{"wrong-repository", "duplicate", "missing-state"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, b, _, _, input, canonical := repositoryFixture(t)
			if e := b.memoryState.Update(ctx, catalogueKey(canonical), func(st *State) error {
				switch mode {
				case "wrong-repository":
					st.KnownScopes[0].RepositoryID = 92
				case "duplicate":
					st.KnownScopes = append(st.KnownScopes, st.KnownScopes[0])
				case "missing-state":
					st.KnownScopes[0].Branch = "missing"
				}
				return nil
			}); e != nil {
				t.Fatal(e)
			}
			if _, e := s.Disable(ctx, "admin", input); e != ErrUnavailable {
				t.Fatal("corrupt identity accepted", e)
			}
		})
	}
}
func TestQuickSearchCatalogueAndResourceCapacityDoesNotPreventCleanup(t *testing.T) {
	ctx := context.Background()
	s, b, p, a, input, canonical := repositoryFixture(t)
	if e := b.memoryState.Update(ctx, canonical.Key(), func(st *State) error {
		for i := 1; i < MaxTrackedCollections; i++ {
			name := fmt.Sprintf("resource-%d", i)
			st.Collections = append(st.Collections, name)
			p.data[name] = nil
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	before := p.calls
	if _, e := s.Index(ctx, "admin", input, snapshot("Customers"), false); e != ErrCapacity || p.calls != before {
		t.Fatal("resource cap allowed upload", e)
	}
	scopes := []Scope{canonical}
	for i := 1; i < MaxKnownScopes; i++ {
		scope := canonical
		scope.Branch = fmt.Sprintf("branch-%d", i)
		scopes = append(scopes, scope)
		if e := b.memoryState.Update(ctx, scope.Key(), func(st *State) error { st.Scope = scope; return nil }); e != nil {
			t.Fatal(e)
		}
	}
	if e := b.memoryState.Update(ctx, catalogueKey(canonical), func(st *State) error { st.KnownScopes = scopes; return nil }); e != nil {
		t.Fatal(e)
	}
	a.branch = "over-cap"
	if _, e := s.Index(ctx, "admin", input, snapshot("Customers"), true); e != ErrCapacity {
		t.Fatal("scope cap allowed upload", e)
	}
	started, release := make(chan struct{}), make(chan struct{})
	a.onAdmit = func() { close(started); <-release }
	stale := make(chan error, 1)
	go func() { _, e := s.Index(ctx, "admin", input, snapshot("Stale"), true); stale <- e }()
	<-started
	if status, e := s.Disable(ctx, "admin", input); e != nil || status.State != "disabled" {
		t.Fatal("capacity blocked cleanup", status, e)
	}
	close(release)
	if e := <-stale; e != ErrConflict {
		t.Fatal("prior-epoch request survived capacity cleanup", e)
	}
	a.onAdmit = nil
	a.branch = "fresh-after-cleanup"
	if _, e := s.Index(ctx, "admin", input, snapshot("Fresh"), true); e != nil {
		t.Fatal("cleaned catalogue imposed lifetime scope cap", e)
	}
	if status, e := s.Disable(ctx, "admin", input); e != nil || status.State != "disabled" {
		t.Fatal(status, e)
	}

	if len(p.data) != 0 {
		t.Fatal("capacity cleanup left resources")
	}
}
func TestQuickSearchCleanupDurableFailureBoundaries(t *testing.T) {
	for _, mode := range []string{"catalogue-read", "epoch-read", "claim-epoch-read", "begin-write", "begin-missing", "revoke-write", "revoke-invalid-state", "delete-write", "final-missing-state", "final-read-epoch"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, b, _, a, input, canonical := repositoryFixture(t)
			gateKey := catalogueKey(canonical)
			switch mode {
			case "catalogue-read":
				b.read = func(string, State) (State, error) { return State{}, ErrUnavailable }
				if _, e := s.Status(ctx, "admin", input); e != ErrUnavailable {
					t.Fatal(e)
				}
				return
			case "epoch-read":
				reads := 0
				b.read = func(key string, st State) (State, error) {
					if key == gateKey {
						reads++
						if reads == 2 {
							return State{}, ErrUnavailable
						}
					}
					return st, nil
				}
				if _, e := s.Index(ctx, "admin", input, snapshot("Customers"), false); e != ErrUnavailable {
					t.Fatal(e)
				}
				return
			case "claim-epoch-read":
				a.onAdmit = func() {
					b.read = func(key string, st State) (State, error) {
						if key == gateKey {
							return State{}, ErrUnavailable
						}
						return st, nil
					}
				}
				if _, e := s.Index(ctx, "admin", input, snapshot("Customers"), false); e != ErrProvider {
					t.Fatal(e)
				}
				return
			case "begin-write":
				b.update = func(string, func(*State) error) error { return ErrUnavailable }
			case "begin-missing":
				b.update = func(key string, fn func(*State) error) error {
					return b.memoryState.Update(ctx, key, func(st *State) error { st.CatalogueInitialized = false; return fn(st) })
				}
			case "revoke-write":
				b.update = func(key string, fn func(*State) error) error {
					if key == canonical.Key() {
						return ErrUnavailable
					}
					return b.memoryState.Update(ctx, key, fn)
				}
			case "revoke-invalid-state":
				b.update = func(key string, fn func(*State) error) error {
					return b.memoryState.Update(ctx, key, func(st *State) error {
						if key == canonical.Key() {
							st.Scope.RepositoryID = 92
						}
						return fn(st)
					})
				}
			case "delete-write":
				writes := 0
				b.update = func(key string, fn func(*State) error) error {
					if key == canonical.Key() {
						writes++
						if writes == 2 {
							return ErrUnavailable
						}
					}
					return b.memoryState.Update(ctx, key, fn)
				}
			case "final-missing-state":
				b.many = func(keys []string, fn func(map[string]*State) error) error {
					return b.memoryState.UpdateMany(ctx, keys, func(states map[string]*State) error {
						extra := canonical
						extra.Branch = "unregistered"
						states[gateKey].KnownScopes = append(states[gateKey].KnownScopes, extra)
						return fn(states)
					})
				}
			case "final-read-epoch":
				reads := 0
				a.onCleanup = func() {
					reads++
					if reads == 3 {
						_ = b.memoryState.Update(ctx, gateKey, func(st *State) error { st.CleanupEpoch++; return nil })
					}
				}
			}
			if _, e := s.Disable(ctx, "admin", input); e == nil {
				t.Fatal("storage failure reported successful cleanup")
			}
		})
	}
}

func TestQuickSearchCleanupBeginningAfterAtomicClaimStopsProviderCreation(t *testing.T) {
	ctx := context.Background()
	s, b, p, a, input, _ := repositoryFixture(t)
	a.branch = "new-branch"
	once := true
	b.many = func(keys []string, fn func(map[string]*State) error) error {
		err := b.memoryState.UpdateMany(ctx, keys, fn)
		if err == nil && once {
			once = false
			status, e := s.Disable(ctx, "admin", input)
			if e != nil || status.State != "deleting" {
				t.Fatal(status, e)
			}
		}
		return err
	}
	if _, e := s.Index(ctx, "admin", input, snapshot("NeverCreated"), true); e != ErrProvider {
		t.Fatal("writer crossed newly committed cleanup gate", e)
	}
	// Only the old completed partition could have reached the provider; the newly claimed partition never created metadata.
	if len(p.data) != 0 {
		t.Fatal("post-claim fence allowed provider create")
	}
}
