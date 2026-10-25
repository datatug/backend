package quicksearch4datatug

import (
	"context"
	"time"
)

// A repository catalogue bounds only this repository/folder; other customers
// cannot exhaust its capacity. Entries remain until physical deletion is known.
const MaxKnownScopes = 256

func repositoryScope(scope Scope) Scope {
	return Scope{Storage: "github.com", RepositoryID: scope.RepositoryID, Project: scope.Project}
}
func catalogueKey(scope Scope) string {
	scope = repositoryScope(scope)
	scope.Audience = "repository-cleanup"
	return scope.Key()
}
func (s *Service) catalogue(ctx context.Context, scope Scope) (State, error) {
	return s.store.Read(ctx, catalogueKey(scope))
}
func (s *Service) cleanupScope(ctx context.Context, actor string, input Scope) (Scope, error) {
	authority, ok := s.authority.(CleanupAuthority)
	if !ok || actor == "" {
		return Scope{}, ErrDenied
	}
	scope, e := authority.ResolveCleanup(ctx, actor, input)
	if e != nil {
		return Scope{}, e
	}
	if scope.Storage != "github.com" || scope.RepositoryID <= 0 || scope.Project == "" || scope.SpaceID != "" || scope.Branch != "" || scope.Audience != "" {
		return Scope{}, ErrDenied
	}
	return scope, nil
}
func (s *Service) claim(ctx context.Context, scope Scope, epoch uint64, fn func(*State) error) error {
	if scope.Storage != "github.com" {
		return s.store.Update(ctx, scope.Key(), fn)
	}
	tx, ok := s.store.(TransactionalStore)
	if !ok {
		return ErrUnavailable
	}
	catalogue := catalogueKey(scope)
	key := scope.Key()
	return tx.UpdateMany(ctx, []string{catalogue, key}, func(states map[string]*State) error {
		gate := states[catalogue]
		if gate.CleanupEpoch != epoch || gate.Phase == "deleting" {
			return ErrConflict
		}
		known := false
		for _, old := range gate.KnownScopes {
			if old.Key() == key {
				known = true
			}
		}
		if !known {
			if len(gate.KnownScopes) >= MaxKnownScopes {
				return ErrCapacity
			}
			gate.KnownScopes = append(gate.KnownScopes, scope)
		}
		if e := fn(states[key]); e != nil {
			return e
		}
		gate.CatalogueInitialized = true
		gate.Phase = "ready"
		return nil
	})
}
func (s *Service) checkCatalogue(ctx context.Context, scope Scope, epoch uint64) error {
	if scope.Storage != "github.com" {
		return nil
	}
	gate, e := s.catalogue(ctx, scope)
	if e != nil {
		return ErrUnavailable
	}
	if gate.CleanupEpoch != epoch || gate.Phase == "deleting" {
		return ErrConflict
	}
	return nil
}
func (s *Service) readRetained(ctx context.Context, repo Scope) (State, map[string]State, error) {
	gate, e := s.catalogue(ctx, repo)
	if e != nil || !gate.CatalogueInitialized || len(gate.KnownScopes) > MaxKnownScopes || len(gate.KnownScopes) == 0 && gate.Phase != "disabled" && gate.Phase != "deleting" {
		return State{}, nil, ErrUnavailable
	}
	states := map[string]State{}
	for _, scope := range gate.KnownScopes {
		if scope.Storage != "github.com" || scope.SpaceID != "" || repositoryScope(scope).Key() != repo.Key() || scope.Audience != "public" && scope.Audience != "private" || scope.Branch == "" {
			return State{}, nil, ErrUnavailable
		}
		key := scope.Key()
		if _, duplicate := states[key]; duplicate {
			return State{}, nil, ErrUnavailable
		}
		st, e := s.store.Read(ctx, key)
		if e != nil || st.Scope.Key() != key {
			return State{}, nil, ErrUnavailable
		}
		states[key] = st
	}
	return gate, states, nil
}
func retained(st State) bool {
	return st.ConsentVersion != "" || st.Active != "" || st.Lease != "" || len(st.Collections) > 0
}
func cleanupStatus(gate State, states map[string]State) Status {
	result := Status{State: "disabled", CanManage: true, Provider: "Typesense", SourceCoverage: []Coverage{}}
	if gate.Phase == "deleting" {
		result.State = "deleting"
		result.Error = "cleanup_pending"
		return result
	}
	for _, st := range states {
		if retained(st) {
			result.State = "error"
			result.Error = "retained_index_requires_cleanup"
			break
		}
	}
	return result
}
func (s *Service) repositoryStatus(ctx context.Context, actor string, input Scope) (Status, map[string]State, error) {
	repo, e := s.cleanupScope(ctx, actor, input)
	if e != nil {
		return Status{}, nil, e
	}
	gate, states, e := s.readRetained(ctx, repo)
	if e != nil {
		return Status{}, nil, e
	}
	final, e := s.cleanupScope(ctx, actor, input)
	if e != nil || final.Key() != repo.Key() {
		return Status{}, nil, ErrDenied
	}
	current, e := s.catalogue(ctx, repo)
	if e != nil || current.CleanupEpoch != gate.CleanupEpoch {
		return Status{}, nil, ErrConflict
	}
	return cleanupStatus(gate, states), states, nil
}
func (s *Service) disableRepository(ctx context.Context, actor string, input Scope) (Status, error) {
	repo, e := s.cleanupScope(ctx, actor, input)
	if e != nil {
		return Status{}, e
	}
	if _, ok := s.store.(TransactionalStore); !ok {
		return Status{}, ErrUnavailable
	}
	gate, _, e := s.readRetained(ctx, repo)
	if e != nil {
		return Status{}, e
	}
	key := catalogueKey(repo)
	e = s.store.Update(ctx, key, func(st *State) error {
		if !st.CatalogueInitialized {
			return ErrUnavailable
		}
		st.CleanupEpoch++
		st.Phase = "deleting"
		gate = cloneCatalogue(*st)
		return nil
	})
	if e != nil {
		return Status{}, e
	}
	// Revoke every saved audience/branch before issuing any provider deletion.
	for _, scope := range gate.KnownScopes {
		if e = s.revokeScope(ctx, scope); e != nil {
			return Status{}, e
		}
	}
	for _, scope := range gate.KnownScopes {
		if e = s.disableState(ctx, scope); e != nil {
			return Status{}, e
		}
	}
	tx := s.store.(TransactionalStore)
	keys := []string{key}
	for _, scope := range gate.KnownScopes {
		keys = append(keys, scope.Key())
	}
	e = tx.UpdateMany(ctx, keys, func(states map[string]*State) error {
		current := states[key]
		if current.CleanupEpoch != gate.CleanupEpoch || current.Phase != "deleting" {
			return ErrConflict
		}
		for _, scope := range current.KnownScopes {
			st, ok := states[scope.Key()]
			if !ok || st.Scope.Key() != scope.Key() {
				return ErrUnavailable
			}
			if retained(*st) {
				return nil
			}
		}
		current.Phase = "disabled"
		current.KnownScopes = nil
		return nil
	})
	if e != nil {
		return Status{}, e
	}
	result, _, e := s.repositoryStatus(ctx, actor, input)
	return result, e
}
func cloneCatalogue(st State) State { st.KnownScopes = append([]Scope{}, st.KnownScopes...); return st }
func (s *Service) revokeScope(ctx context.Context, scope Scope) error {
	if e := s.clearNames(ctx, scope.Key()); e != nil {
		return e
	}
	return s.store.Update(ctx, scope.Key(), func(st *State) error {
		if st.Scope.Key() != scope.Key() {
			return ErrUnavailable
		}
		st.Generation++
		st.ConsentVersion = ""
		st.ConsentActor = ""
		st.ConsentAt = time.Time{}
		st.Active = ""
		st.Count = 0
		st.Coverage = nil
		st.NameKeys = nil
		st.Phase = "deleting"
		return nil
	})
}
