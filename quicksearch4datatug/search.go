package quicksearch4datatug

import (
	"context"
	"sort"
	"strings"
)

func (s *Service) Search(ctx context.Context, actor string, scope Scope, q Query) (Results, error) {
	empty := Results{Items: []Document{}, Tags: []string{}}
	if !validText(q.Q, 256, true) || len(q.Kinds) > 10 || len(q.Tags) > 32 {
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
	a, e := s.resolve(ctx, actor, scope, false, true)
	if e != nil {
		return empty, e
	}
	key := a.Scope.Key()
	st, e := s.store.Read(ctx, key)
	if e != nil {
		return empty, ErrUnavailable
	}
	if st.Active == "" || st.ConsentVersion != ConsentVersion {
		return empty, ErrConsent
	}
	call, cancel := context.WithTimeout(ctx, operationTimeout)
	docs, e := s.provider.Read(call, st.Active)
	cancel()
	if e != nil || len(docs) > MaxDocuments || len(docs) != st.Count {
		return empty, ErrProvider
	}
	result := empty
	seen := map[string]bool{}
	tags := map[string]bool{}
	derivedTags := map[string]string{}
	needle := Fold(q.Q)
	for _, hit := range docs {
		if hit.Partition != key || hit.Generation != st.ActiveGeneration || hit.Validate() != nil || hit.Key != metadataKey(hit.Document) || seen[hit.Key] {
			return empty, ErrProvider
		}
		seen[hit.Key] = true
	}
	documents := make([]Document, len(docs))
	for i, hit := range docs {
		documents[i] = hit.Document
	}
	outcomes := s.admitDocuments(ctx, actor, a, documents)
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	for i, hit := range docs {
		if outcomes[i] != nil {
			continue
		}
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
		match := textMatches(d.Name, needle) || textMatches(d.ID, needle) || textMatches(d.QualifiedName, needle)
		for _, t := range d.Tags {
			match = match || textMatches(t, needle)
		}
		if !match {
			continue
		}
		result.Items = append(result.Items, d)
		for _, t := range d.Tags {
			tags[t] = true
		}
	}
	if len(q.Kinds) == 0 || contains(q.Kinds, "tag") {
		for normalized, tag := range derivedTags {
			present := false
			for _, item := range result.Items {
				if item.Kind == "tag" && Fold(item.Name) == normalized {
					present = true
					break
				}
			}
			if !present {
				result.Items = append(result.Items, Document{Kind: "tag", ID: tag, Name: tag, Tags: []string{}, Reference: Reference{ObjectID: tag}})
			}
		}
	}
	// Recheck both current authority and visibility after provider/object reads.
	final, err := s.resolve(ctx, actor, scope, false, true)
	if err != nil {
		return empty, err
	}
	if final.Scope.Key() != a.Scope.Key() || final.Audience != a.Audience {
		return empty, ErrDenied
	}
	current, e := s.store.Read(ctx, key)
	if e != nil || current.Generation != st.Generation || current.Active != st.Active || current.ConsentVersion != ConsentVersion {
		return empty, ErrConflict
	}
	sort.SliceStable(result.Items, func(i, j int) bool {
		ri, rj := relevance(result.Items[i], needle), relevance(result.Items[j], needle)
		if ri != rj {
			return ri < rj
		}
		return Fold(result.Items[i].Name) < Fold(result.Items[j].Name)
	})
	result.ItemCount = len(result.Items)
	for tag := range tags {
		result.Tags = append(result.Tags, tag)
	}
	sort.Strings(result.Tags)
	return result, nil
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
