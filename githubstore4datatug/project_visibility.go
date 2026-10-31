package githubstore4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"sort"
	"strings"

	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
)

// VisibilityTargets describes project-owned definitions in this immutable
// source snapshot. Database/catalog resources merely referenced by a manifest
// are not manufactured into mutable project items. No execution history is read.
func (s *ProjectSnapshot) VisibilityTargets(ctx context.Context) ([]datatug.ProjectObjectUsage, error) {
	out := []datatug.ProjectObjectUsage{}
	seen := map[datatug.ProjectObjectRef]bool{}
	add := func(ref datatug.ProjectObjectRef, title, revision string) error {
		if ref.Validate() != nil {
			return ErrInvalidProjectSnapshot
		}
		if seen[ref] {
			return nil
		}
		seen[ref] = true
		out = append(out, datatug.ProjectObjectUsage{Ref: ref, Title: title, ContentRevision: revision, References: []datatug.ProjectObjectRef{}})
		return nil
	}
	names := make([]string, 0, len(s.files))
	for name := range s.files {
		names = append(names, name)
	}
	sort.Strings(names)
	total := 0
	for _, name := range names {
		ref, ok := visibilityFileObject(name)
		if !ok {
			continue
		}
		body, err := s.ReadFile(ctx, name)
		if err != nil {
			return nil, err
		}
		total += len(body)
		if total > 16<<20 {
			return nil, ErrInvalidProjectSnapshot
		}
		var head struct{ ID, Title, Name string }
		if json.Unmarshal(body, &head) != nil {
			return nil, ErrInvalidProjectSnapshot
		}
		expectedID := ref.ID
		if ref.Kind == "query" || ref.Kind == "server" {
			expectedID = path.Base(ref.ID)
		}
		if ref.Kind == "query-validator" {
			var definition detective.QueryValidators
			if json.Unmarshal(body, &definition) != nil || detective.ValidateQueryValidators(definition) != nil {
				return nil, ErrInvalidProjectSnapshot
			}
			sum := sha256.Sum256([]byte(definition.QueryID))
			short := "q-" + hex.EncodeToString(sum[:16])
			full := hex.EncodeToString(sum[:])
			if ref.ID != short && ref.ID != full {
				return nil, ErrInvalidProjectSnapshot
			}
			ref.ID = definition.QueryID
			head.Title = "Validators for " + definition.QueryID
		} else if head.ID != "" && head.ID != expectedID {
			return nil, ErrInvalidProjectSnapshot
		}
		title := head.Title
		if title == "" {
			title = head.Name
		}
		if title == "" {
			title = ref.ID
		}
		hash := sha256.Sum256(body)
		if err = add(ref, title, hex.EncodeToString(hash[:])); err != nil {
			return nil, err
		}
		if (ref.Kind == "query" || ref.Kind == "query-folder") && strings.Contains(ref.ID, "/") {
			parts := strings.Split(ref.ID, "/")
			for i := 0; i < len(parts)-1; i++ {
				if err = add(datatug.ProjectObjectRef{Kind: "query-folder", ID: strings.Join(parts[:i+1], "/")}, parts[i], ""); err != nil {
					return nil, err
				}
			}
		}
	}
	catalog, err := s.ConnectionCatalog(ctx)
	if err != nil {
		return nil, err
	}
	for _, body := range catalog.Connections {
		var head struct{ ID, Title, Label string }
		if json.Unmarshal(body, &head) != nil {
			return nil, ErrInvalidProjectSnapshot
		}
		if head.ID == "" {
			continue
		}
		title := head.Title
		if title == "" {
			title = head.Label
		}
		if title == "" {
			title = head.ID
		}
		if err = add(datatug.ProjectObjectRef{Kind: "connection", ID: head.ID}, title, ""); err != nil {
			return nil, err
		}
	}
	meanings, err := s.MeaningDocument(ctx)
	if err != nil {
		return nil, err
	}
	for _, entity := range meanings.Entities {
		if err = add(datatug.ProjectObjectRef{Kind: "meaning", ID: entity.DocumentID + "/" + entity.ConceptID}, entity.Name, ""); err != nil {
			return nil, err
		}
		for _, field := range entity.Fields {
			if err = add(datatug.ProjectObjectRef{Kind: "meaning", ID: field.DocumentID + "/" + field.ConceptID}, field.Name, ""); err != nil {
				return nil, err
			}
		}
	}
	if len(out) > 10000 {
		return nil, ErrInvalidProjectSnapshot
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Ref, out[j].Ref
		return a.Kind < b.Kind || a.Kind == b.Kind && a.ID < b.ID
	})
	return out, nil
}
func visibilityFileObject(name string) (datatug.ProjectObjectRef, bool) {
	if rest, ok := strings.CutPrefix(name, "query-validators/"); ok && !strings.Contains(rest, "/") && strings.HasSuffix(rest, ".json") {
		id := strings.TrimSuffix(rest, ".json")
		ref := datatug.ProjectObjectRef{Kind: "query-validator", ID: id}
		return ref, ref.Validate() == nil
	}
	return filestore.ProjectFileVisibilityObject(name)
}
