package quicksearch4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// CanonicalProjectKey lowercases only the owner and repository of a "repo@owner@folder"
// project key: GitHub names are case-insensitive, repository paths are not.
func CanonicalProjectKey(project string) string {
	parts := strings.SplitN(project, "@", 3)
	if len(parts) != 3 {
		return project
	}
	return strings.ToLower(parts[0]) + "@" + strings.ToLower(parts[1]) + "@" + parts[2]
}

// The anonymous name index maps a requested public GitHub tuple to its consented scope so an
// anonymous request for an unindexed name makes no GitHub call. Each alias records the scope
// that owns it; an alias is only ever deleted by its owner.
func nameKey(project, branch string) string {
	h := sha256.Sum256([]byte("public-name-index\x00" + CanonicalProjectKey(project) + "\x00" + branch))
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

// nameKeysFor lists the aliases of a public scope: the requested and resolved branch, and
// HEAD when the resolved branch is the repository's default branch.
func nameKeysFor(requested, resolved Scope, defaultBranch string) []string {
	branches := []string{requested.Branch, resolved.Branch}
	if defaultBranch != "" && resolved.Branch == defaultBranch {
		branches = append(branches, "HEAD")
	}
	keys := []string{}
	seen := map[string]bool{}
	for _, branch := range branches {
		key := nameKey(requested.Project, branch)
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	return keys
}

// syncNames runs after a successful, fenced publication: it points every current alias at the
// scope and drops aliases the previous publication produced that the scope no longer owns.
func (s *Service) syncNames(ctx context.Context, resolved Scope, generation uint64, current, previous []string) error {
	have := map[string]bool{}
	for _, key := range current {
		have[key] = true
		if e := s.store.Update(ctx, key, func(st *State) error { st.Scope = resolved; st.Phase = "ready"; return nil }); e != nil {
			return ErrUnavailable
		}
		// A disable or newer publication may have landed since the fenced publication: never
		// leave a live alias for a scope that is no longer consented and active at this generation.
		owner, e := s.store.Read(ctx, resolved.Key())
		if e != nil {
			return ErrUnavailable
		}
		live := owner.ConsentVersion == ConsentVersion && owner.Active != "" && owner.ActiveGeneration == generation
		listed := false
		for _, k := range owner.NameKeys {
			listed = listed || k == key
		}
		if !live || !listed {
			if e := s.dropNames(ctx, resolved.Key(), []string{key}); e != nil {
				return e
			}
		}
	}
	var stale []string
	for _, key := range previous {
		if !have[key] {
			stale = append(stale, key)
		}
	}
	return s.dropNames(ctx, resolved.Key(), stale)
}

// dropNames deletes only aliases that still point at the given scope.
func (s *Service) dropNames(ctx context.Context, scopeKey string, keys []string) error {
	for _, key := range keys {
		if e := s.store.Update(ctx, key, func(entry *State) error {
			if entry.Scope.Key() == scopeKey {
				*entry = State{}
			}
			return nil
		}); e != nil {
			return ErrUnavailable
		}
	}
	return nil
}

// clearNames removes a scope's aliases; callers keep the list on the scope state until this succeeds.
func (s *Service) clearNames(ctx context.Context, scopeKey string) error {
	st, e := s.store.Read(ctx, scopeKey)
	if e != nil {
		return ErrUnavailable
	}
	return s.dropNames(ctx, scopeKey, st.NameKeys)
}
