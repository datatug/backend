package quicksearch4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// The anonymous name index maps a requested public GitHub tuple to its consented scope so an
// anonymous request for an unindexed name makes no GitHub call. Entries are written at
// publication and removed with the scope.
func nameKey(project, branch string) string {
	h := sha256.Sum256([]byte("public-name-index\x00" + strings.ToLower(project) + "\x00" + branch))
	return hex.EncodeToString(h[:])
}

// anonymousGate reports false when an anonymous request names no consented public index.
// Authenticated requests and hosted scopes always proceed to the live authority check.
func (s *Service) anonymousGate(ctx context.Context, actor string, scope Scope) (bool, error) {
	if actor != "" || scope.Storage != "github.com" {
		return true, nil
	}
	entry, e := s.store.Read(ctx, nameKey(scope.Project, scope.Branch))
	if e != nil {
		return false, ErrUnavailable
	}
	return entry.Scope.Project != "", nil
}

// publishNames writes the name entries for a public scope and returns their keys.
func (s *Service) publishNames(ctx context.Context, requested, resolved Scope, defaultBranch string) ([]string, error) {
	branches := []string{requested.Branch, resolved.Branch}
	if defaultBranch != "" && resolved.Branch == defaultBranch {
		branches = append(branches, "HEAD")
	}
	keys := []string{}
	seen := map[string]bool{}
	for _, branch := range branches {
		key := nameKey(requested.Project, branch)
		if seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
		if e := s.store.Update(ctx, key, func(st *State) error { st.Scope = resolved; st.Phase = "ready"; return nil }); e != nil {
			return nil, ErrUnavailable
		}
	}
	return keys, nil
}

// clearNames removes name entries; callers keep the list on the scope state until this succeeds.
func (s *Service) clearNames(ctx context.Context, scopeKey string) error {
	st, e := s.store.Read(ctx, scopeKey)
	if e != nil {
		return ErrUnavailable
	}
	for _, key := range st.NameKeys {
		if e = s.store.Update(ctx, key, func(entry *State) error { *entry = State{}; return nil }); e != nil {
			return ErrUnavailable
		}
	}
	return nil
}
