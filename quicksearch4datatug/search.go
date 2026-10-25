package quicksearch4datatug

import (
	"context"
	"sort"
	"strings"
	"sync"
)

func (s *Service) Search(ctx context.Context, actor string, scope Scope, q Query) (Results, error) {
	empty := Results{Items: []Document{}, Tags: []string{}}
	text := neutralizeQuery(Fold(q.Q))
	if strings.Trim(text, "* ") == "" || !validText(q.Q, 256, true) || len(q.Kinds) > 10 || len(q.Tags) > 32 {
		return empty, ErrInvalid
	}
	for _, k := range q.Kinds {
		if !validKind(k) {
			return empty, ErrInvalid
		}
	}
	for _, t := range q.Tags {
		if !validText(t, 128, true) {
			return empty, ErrInvalid
		}
	}
	if enabled, err := s.anonymousGate(ctx, actor, scope); err != nil {
		return empty, err
	} else if !enabled {
		return empty, ErrConsent
	}
	ctx = context.WithValue(ctx, searchPathKey{}, true)
	// A: live authority first. The scope key needs the repository ID and branch it resolves.
	done := stage(ctx, "auth")
	a, e := s.resolveSource(ctx, actor, scope, false, true)
	done()
	if e != nil {
		return empty, e
	}
	if a.Scope.Storage == "firestore" {
		return empty, ErrUnsupportedStorage
	}
	// B: scope state and the repository catalogue gate, in parallel.
	key := a.Scope.Key()
	done = stage(ctx, "state")
	st, _, e := s.readStateAndGate(ctx, a.Scope)
	done()
	if e != nil {
		return empty, e
	}
	if st.Active == "" || st.ConsentVersion != ConsentVersion {
		return empty, ErrConsent
	}
	if st.SchemaVersion < SearchSchemaVersion {
		return empty, ErrReindexRequired
	}
	if !st.bindingMatches(a) {
		return empty, ErrDenied
	}
	// C and D, retried once when a concurrent publish replaced the generation.
	for attempt := 0; ; attempt++ {
		result, e := s.searchProvider(ctx, key, st, q, text)
		if e != nil {
			return empty, e
		}
		// D: consent, generation and active collection must be unchanged. Revocation of
		// access is detected at A, at most one request duration before the response.
		done = stage(ctx, "fence")
		current, e := s.store.Read(ctx, key)
		done()
		if e != nil {
			return empty, ErrConflict
		}
		if current.Generation == st.Generation && current.Active == st.Active && current.ConsentVersion == ConsentVersion {
			return result, nil
		}
		if attempt > 0 || current.Active == "" || current.ConsentVersion != ConsentVersion || current.SchemaVersion < SearchSchemaVersion || !current.bindingMatches(a) {
			return empty, ErrConflict
		}
		st = current
	}
}

type scoredDocument struct {
	Document
	score int64
}

// searchProvider runs C: the provider search, hit validation, derived tags, kind filter and ranking.
func (s *Service) searchProvider(ctx context.Context, key string, st State, q Query, text string) (Results, error) {
	empty := Results{Items: []Document{}, Tags: []string{}}
	request := ProviderSearchRequest{Partition: key, Query: text, Generation: st.ActiveGeneration, TagKeys: []string{}}
	seenKeys := map[string]bool{}
	for _, tag := range q.Tags {
		if k := TagKey(tag); !seenKeys[k] {
			seenKeys[k] = true
			request.TagKeys = append(request.TagKeys, k)
		}
	}
	done := stage(ctx, "provider")
	call, cancel := context.WithTimeout(ctx, operationTimeout)
	docs, e := s.provider.Search(call, st.Active, request)
	cancel()
	done()
	if e != nil || len(docs) > MaxDocuments {
		return empty, ErrProvider
	}
	seen := map[string]bool{}
	for _, hit := range docs {
		if hit.Partition != key || hit.Generation != st.ActiveGeneration || hit.Validate() != nil || hit.Key != metadataKey(hit.Document) || seen[hit.Key] {
			return empty, ErrProvider
		}
		seen[hit.Key] = true
	}
	items := []scoredDocument{}
	tags := map[string]bool{}
	derivedTags := map[string]string{}
	needle := request.Query
	for _, hit := range docs {
		d := hit.Document
		matchTags := true
		for _, tag := range q.Tags {
			found := false
			for _, t := range d.Tags {
				if Fold(t) == Fold(tag) {
					found = true
				}
			}
			if !found {
				matchTags = false
			}
		}
		if !matchTags {
			continue
		}
		for _, tag := range d.Tags {
			if textMatches(tag, needle) {
				derivedTags[Fold(tag)] = tag
			}
		}
		if len(q.Kinds) > 0 && !contains(q.Kinds, d.Kind) {
			continue
		}
		items = append(items, scoredDocument{d, hit.Score})
		for _, t := range d.Tags {
			tags[t] = true
		}
	}
	if len(q.Kinds) == 0 || contains(q.Kinds, "tag") {
		names := make([]string, 0, len(derivedTags))
		for normalized := range derivedTags {
			names = append(names, normalized)
		}
		sort.Strings(names)
		for _, normalized := range names {
			tag := derivedTags[normalized]
			present := false
			for _, item := range items {
				if item.Kind == "tag" && Fold(item.Name) == normalized {
					present = true
					break
				}
			}
			if !present {
				items = append(items, scoredDocument{Document{Kind: "tag", ID: tag, Name: tag, Tags: []string{}, Reference: Reference{ObjectID: tag}}, 0})
			}
		}
	}
	// Relevance bucket, then engine text-match order, then folded name.
	sort.SliceStable(items, func(i, j int) bool {
		ri, rj := relevance(items[i].Document, needle), relevance(items[j].Document, needle)
		if ri != rj {
			return ri < rj
		}
		if items[i].score != items[j].score {
			return items[i].score > items[j].score
		}
		return Fold(items[i].Name) < Fold(items[j].Name)
	})
	result := empty
	for _, item := range items {
		result.Items = append(result.Items, item.Document)
	}
	result.ItemCount = len(result.Items)
	for tag := range tags {
		result.Tags = append(result.Tags, tag)
	}
	sort.Strings(result.Tags)
	return result, nil
}

// readStateAndGate reads the scope state and, for GitHub, the repository catalogue gate in parallel.
func (s *Service) readStateAndGate(ctx context.Context, scope Scope) (State, State, error) {
	var gate State
	var gateErr error
	var wait sync.WaitGroup
	if scope.Storage == "github.com" {
		wait.Add(1)
		go func() {
			defer wait.Done()
			gate, gateErr = s.catalogue(ctx, scope)
		}()
	}
	st, e := s.store.Read(ctx, scope.Key())
	wait.Wait()
	if gateErr != nil || e != nil {
		return State{}, State{}, ErrUnavailable
	}
	if gate.Phase == "deleting" {
		return State{}, State{}, ErrConsent
	}
	return st, gate, nil
}

// bindingMatches compares the private registration persisted at publication with the current one.
// Version-1 states predate the binding and are answered with a reindex request instead.
func (st State) bindingMatches(a Access) bool {
	return st.SchemaVersion < SearchSchemaVersion || st.RegisteredSpaceID == a.RegisteredSpaceID && st.SharedProjectID == a.SharedProjectID && st.OwnerID == a.OwnerID && st.Scope.RepositoryID == a.Scope.RepositoryID
}
func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

// textMatches admits one typo for tokens of at least four runes. Exact and
// prefix matches remain ahead of typo matches in the stable result ordering.
func textMatches(text, needle string) bool {
	text = Fold(text)
	needle = Fold(needle)
	if strings.Contains(text, needle) {
		return true
	}
	if len([]rune(needle)) < 4 {
		return false
	}
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == ' ' || r == '.' || r == '_' || r == '-' || r == '/' }) {
		if oneEdit(part, needle) {
			return true
		}
	}
	return false
}
func oneEdit(a, b string) bool {
	x, y := []rune(a), []rune(b)
	if len(x) > len(y)+1 || len(y) > len(x)+1 {
		return false
	}
	i, j, edits := 0, 0, 0
	for i < len(x) && j < len(y) {
		if x[i] == y[j] {
			i++
			j++
			continue
		}
		edits++
		if edits > 1 {
			return false
		}
		if len(x) > len(y) {
			i++
		} else if len(x) < len(y) {
			j++
		} else {
			i++
			j++
		}
	}
	if i < len(x) || j < len(y) {
		edits++
	}
	return edits <= 1
}
func relevance(d Document, q string) int {
	name := Fold(d.Name)
	if name == q {
		return 0
	}
	if strings.HasPrefix(name, q) {
		return 1
	}
	if strings.Contains(name, q) {
		return 2
	}
	if strings.Contains(Fold(d.QualifiedName), q) {
		return 3
	}
	return 4
}

// neutralizeQuery removes the engine's query operators from user text: double quotes (phrase
// search) are dropped and leading '-' (term exclusion) is stripped from every token. A query
// that is only operators, or a bare '*' (match everything), is invalid.
func neutralizeQuery(q string) string {
	tokens := []string{}
	for _, token := range strings.Fields(strings.ReplaceAll(q, `"`, " ")) {
		if token = strings.TrimLeft(token, "-"); token != "" {
			tokens = append(tokens, token)
		}
	}
	return strings.Join(tokens, " ")
}
