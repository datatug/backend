package quicksearch4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
)

// publicationPauseStore pauses only after generation two has durably published,
// before its caller can discover or delete any obsolete provider resources.
type publicationPauseStore struct {
	Store
	mu                 sync.Mutex
	paused             bool
	published, release chan struct{}
}

func (s *publicationPauseStore) UpdateMany(ctx context.Context, keys []string, fn func(map[string]*State) error) error {
	return s.Store.(TransactionalStore).UpdateMany(ctx, keys, fn)
}
func (s *publicationPauseStore) Update(ctx context.Context, key string, fn func(*State) error) error {
	pause := false
	err := s.Store.Update(ctx, key, func(st *State) error {
		oldActive := st.Active
		if e := fn(st); e != nil {
			return e
		}
		if oldActive != st.Active && st.Generation == 2 && st.Phase == "ready" {
			pause = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	if pause {
		s.mu.Lock()
		first := !s.paused
		s.paused = true
		s.mu.Unlock()
		if first {
			close(s.published)
			<-s.release
		}
	}
	return nil
}
func TestQuickSearchOldCleanupCannotDeleteLaterCandidateOrPublication(t *testing.T) {
	for _, phase := range []string{"candidate", "published"} {
		t.Run(phase, func(t *testing.T) {
			ctx := context.Background()
			_, m, p, a, scope := setup()
			store := &publicationPauseStore{Store: m, published: make(chan struct{}), release: make(chan struct{})}
			s, _ := NewService(store, p, a)
			if _, e := s.Index(ctx, "owner", scope, snapshot("Original"), true); e != nil {
				t.Fatal(e)
			}
			aDone := make(chan error, 1)
			go func() { _, e := s.Index(ctx, "owner", scope, snapshot("A"), false); aDone <- e }()
			<-store.published
			bDone := make(chan error, 1)
			if phase == "candidate" {
				p.mu.Lock()
				p.started = make(chan struct{})
				p.release = make(chan struct{})
				p.mu.Unlock()
			}
			go func() { _, e := s.Index(ctx, "owner", scope, snapshot("B"), false); bDone <- e }()
			if phase == "candidate" {
				<-p.started
			} else {
				if e := <-bDone; e != nil {
					t.Fatal(e)
				}
			}
			canonical := scope
			canonical.Audience = "private"
			before, e := m.Read(ctx, canonical.Key())
			if e != nil {
				t.Fatal(e)
			}
			var target string
			if phase == "candidate" {
				for _, name := range before.Collections {
					if before.CleanupOwners[name] == "" && name != before.Active {
						target = name
					}
				}
			} else {
				target = before.Active
			}
			if target == "" {
				t.Fatal("later generation not registered", before)
			}
			close(store.release)
			if e := <-aDone; e != nil && !errors.Is(e, ErrConflict) {
				t.Fatal(e)
			}
			if phase == "candidate" {
				close(p.release)
				if e := <-bDone; e != nil {
					t.Fatal(e)
				}
			}
			p.mu.Lock()
			_, present := p.data[target]
			p.mu.Unlock()
			if !present {
				t.Fatal("old cleanup deleted newer generation", phase, target)
			}
			result, e := s.Search(ctx, "owner", scope, Query{Q: "B"})
			if e != nil || len(result.Items) != 1 || result.Items[0].Name != "B" {
				t.Fatal(result, e)
			}
		})
	}
}
func TestQuickSearchStatusOmitsCountsWhenNotEligible(t *testing.T) {
	s, _, p, a, scope := setup()
	ctx := context.Background()
	if _, e := s.Index(ctx, "owner", scope, snapshot("Customers"), true); e != nil {
		t.Fatal(e)
	}
	p.failOnRead = true
	a.mu.Lock()
	a.expired = true
	a.mu.Unlock()
	status, e := s.Status(ctx, "owner", scope)
	if e != nil || status.Eligible || !status.CanManage || status.CountsUnavailable != "not_eligible" || status.DocumentCount != 0 || status.SourceCoverage[0].Count != 0 {
		t.Fatal("expired status leaked counts", status, e)
	}
	raw, _ := json.Marshal(status)
	if strings.Contains(string(raw), "documentCount") || strings.Contains(string(raw), `"count"`) {
		t.Fatal("counts serialized", string(raw))
	}
}
func TestQuickSearchDisableRecordsCurrentCredentialGeneration(t *testing.T) {
	ctx := context.Background()
	s, _, p, _, scope := setup()
	p.generation = "old-key"
	mustIndex(t, s, scope)
	p.generation = "new-key"
	started, release := make(chan struct{}), make(chan struct{})
	p.onDelete = func() { close(started); <-release }
	done := make(chan error, 1)
	go func() { _, err := s.Disable(ctx, "owner", scope); done <- err }()
	<-started
	canonical := scope
	canonical.Audience = "private"
	operation, err := s.CurrentOperation(ctx, canonical)
	if err != nil || operation.CredentialGeneration != "new-key" {
		t.Fatal(operation, err)
	}
	close(release)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}
func TestQuickSearchDisablePendingWriterKeepsOriginalKeyAndFinalAuthority(t *testing.T) {
	ctx := context.Background()
	s, b, m, p, a, scope := faultFixture()
	canonical := scope
	canonical.Audience = "private"
	mustIndex(t, s, scope)
	_ = m.Update(ctx, canonical.Key(), func(st *State) error { st.Lease = "in-flight"; st.CredentialGeneration = "original-key"; return nil })
	p.generation = "rotated-key"
	status, err := s.Disable(ctx, "owner", scope)
	if err != nil || status.State != "deleting" {
		t.Fatal(status, err)
	}
	operation, err := s.CurrentOperation(ctx, canonical)
	if err != nil || operation.CredentialGeneration != "original-key" {
		t.Fatal(operation, err)
	}
	b.read = func(_ string, st State) (State, error) { a.denied = true; return st, nil }
	if _, err = s.Disable(ctx, "owner", scope); err != ErrDenied {
		t.Fatal("pending disable skipped final authority", err)
	}
}
