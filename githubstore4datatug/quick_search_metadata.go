package githubstore4datatug

import (
	"context"
	"encoding/json"
	"errors"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"path"
	"reflect"
	"sort"
	"strings"
)

// SearchMetadata projects only names, tags and typed navigation from a complete immutable tree.
func (s *ProjectSnapshot) SearchMetadata(ctx context.Context) (qs.MetadataSnapshot, error) {
	out := qs.MetadataSnapshot{Documents: []qs.Document{}, SourceCoverage: []qs.Coverage{}}
	paths := make([]string, 0, len(s.files))
	for p := range s.files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	total := 0
	read := func(p string) ([]byte, error) {
		b, e := s.ReadFile(ctx, p)
		total += len(b)
		if total > 16<<20 {
			return nil, qs.ErrCapacity
		}
		return b, e
	}
	manifestBody, err := read("datatug-project.json")
	if err != nil {
		return out, qs.ErrUnavailable
	}
	var manifest map[string]json.RawMessage
	if json.Unmarshal(manifestBody, &manifest) != nil {
		return out, qs.ErrUnavailable
	}
	schema, e := qs.SchemaInventory(paths, read)
	if e == nil {
		if raw, exists := manifest["dbModels"]; exists {
			var declared []struct {
				ID string `json:"id"`
			}
			if string(raw) == "null" || json.Unmarshal(raw, &declared) != nil {
				e = qs.ErrUnavailable
			}
			for _, model := range declared {
				found := false
				for _, p := range paths {
					if p == "dbmodels/"+model.ID+".dbmodel.json" || strings.HasPrefix(p, "dbmodels/"+model.ID+"/") {
						found = true
					}
				}
				if !found || model.ID == "" {
					e = qs.ErrUnavailable
				}
			}
		}
	}

	for _, kind := range []string{"table", "column", "view", "query", "dashboard", "entity", "environment", "check", "server", "tag"} {
		docs := []qs.Document{}
		var failure error
		switch kind {
		case "table", "column", "view":
			failure = e
			for _, d := range schema {
				if d.Kind == kind {
					docs = append(docs, d)
				}
			}
		case "server":
			failure = qs.ErrUnavailable
		case "tag":
			docs, failure = projectTagDocuments(manifest["tags"])

		default:
			chosen := map[string]qs.Document{}
			canonicalAssets := map[string]any{}
			for _, p := range paths {
				id, folder, ok := metadataFileIdentity(kind, p)
				if !ok {
					continue
				}
				if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\") || strings.Contains(folder, "\\") {
					failure = qs.ErrUnavailable
					break
				}
				b, err := read(p)
				if err != nil {
					failure = err
					break
				}
				if kind == "dashboard" || kind == "entity" {
					if !validProjectAssetID(id) {
						failure = qs.ErrUnavailable
						break
					}
					var asset any
					if kind == "dashboard" {
						asset, err = decodeBoard(b, id)
					} else {
						var document json.RawMessage
						_, document, err = decodeEntityDocument(b, id)
						asset = string(document)
					}
					if err != nil {
						failure = qs.ErrUnavailable
						break
					}
					if previous, exists := canonicalAssets[id]; exists && !reflect.DeepEqual(previous, asset) {
						failure = qs.ErrUnavailable
						break
					}
					canonicalAssets[id] = asset
				}
				if ValidateQuickSearchAsset(kind, id, b) != nil {
					failure = qs.ErrUnavailable
					break
				}
				ref := qs.Reference{ObjectID: id}
				key := id
				if kind == "environment" {
					ref.EnvironmentID = id
				}
				if kind == "query" {
					ref.Folder = folder
					if folder != "~" {
						key = folder + "/" + id
					}
				}
				doc, err := qs.NamedDocumentJSON(kind, key, b, ref)
				if err != nil || doc.Validate() != nil {
					failure = qs.ErrUnavailable
					break
				}
				if old, exists := chosen[key]; exists && !qs.EqualMetadata(old, doc) {
					failure = qs.ErrUnavailable
					break
				}
				chosen[key] = doc
			}
			keys := []string{}
			for key := range chosen {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				docs = append(docs, chosen[key])
			}
		}
		if failure == nil {
			field := map[string]string{"dashboard": "boards", "entity": "entities", "environment": "environments", "check": "checks"}[kind]
			if raw, exists := manifest[field]; field != "" && exists {
				var declared []struct {
					ID string `json:"id"`
				}
				if string(raw) == "null" || json.Unmarshal(raw, &declared) != nil {
					failure = qs.ErrUnavailable
				}
				for _, item := range declared {
					found := false
					for _, d := range docs {
						if d.ID == item.ID {
							found = true
						}
					}
					if !found || item.ID == "" {
						failure = qs.ErrUnavailable
					}
				}
			}
		}
		coverage := qs.Coverage{Kind: kind, Status: "complete", Count: len(docs)}
		if failure != nil {
			if errors.Is(failure, qs.ErrCapacity) {
				return qs.MetadataSnapshot{}, qs.ErrCapacity
			}
			docs = nil
			coverage.Status = "unavailable"
			coverage.Count = 0
			coverage.Error = "source_unavailable"
		}
		out.Documents = append(out.Documents, docs...)
		out.SourceCoverage = append(out.SourceCoverage, coverage)
	}
	if len(out.Documents) > qs.MaxDocuments {
		return qs.MetadataSnapshot{}, qs.ErrCapacity
	}
	if (qs.Snapshot{Documents: out.Documents, SourceCoverage: out.SourceCoverage}).Validate() != nil {
		return qs.MetadataSnapshot{}, qs.ErrCapacity
	}
	return out, nil
}
func metadataFileIdentity(kind, file string) (id, folder string, ok bool) {
	folder = "~"
	switch kind {
	case "query":
		if !strings.HasPrefix(file, "queries/") {
			return
		}
		p := strings.TrimPrefix(file, "queries/")
		suffix := ".query.json"
		if strings.HasSuffix(p, ".sql.json") {
			suffix = ".sql.json"
		}
		if !strings.HasSuffix(p, suffix) {
			return
		}
		id = strings.TrimSuffix(path.Base(p), suffix)
		if dir := path.Dir(p); dir != "." {
			folder = dir
		}
		return id, folder, true
	case "dashboard":
		return metadataObjectIdentity(file, "boards/", ".board.json", "board.json", false)
	case "entity":
		return metadataObjectIdentity(file, "entities/", ".entity.json", "", true)
	case "environment":
		return metadataObjectIdentity(file, "environments/", ".env.json", "", true)
	case "check":
		return metadataObjectIdentity(file, "checks/", ".json", "", false)
	}
	return
}
func metadataObjectIdentity(file, prefix, suffix, nested string, nestedID bool) (string, string, bool) {
	if !strings.HasPrefix(file, prefix) {
		return "", "", false
	}
	p := strings.TrimPrefix(file, prefix)
	parts := strings.Split(p, "/")
	if len(parts) == 1 && strings.HasSuffix(p, suffix) {
		id := strings.TrimSuffix(p, suffix)
		return id, "~", true
	}
	if len(parts) == 2 && (parts[1] == nested && nested != "" || nestedID && parts[1] == parts[0]+suffix) {
		return parts[0], "~", true
	}
	return "", "", false
}

// ValidateQuickSearchAsset uses the same current source decoder as the serving
// GitHub asset reader, without returning SQL/configuration to the search engine.
func ValidateQuickSearchAsset(kind, id string, body []byte) error {
	switch kind {
	case "dashboard":
		_, e := decodeBoard(body, id)
		return e
	case "check":
		var check detective.Check
		if json.Unmarshal(body, &check) != nil || check.ID != id {
			return ErrInvalidProjectSnapshot
		}
		return detective.ValidateCheck(check)
	case "entity":
		_, _, e := decodeEntityDocument(body, id)
		return e
	}
	return nil
}

func projectTagDocuments(raw json.RawMessage) ([]qs.Document, error) {
	names := []string{}
	if len(raw) > 0 {
		if raw[0] == '{' {
			var catalog map[string]json.RawMessage
			if json.Unmarshal(raw, &catalog) != nil {
				return nil, qs.ErrUnavailable
			}
			for name := range catalog {
				names = append(names, name)
			}
		} else {
			var values []json.RawMessage
			if string(raw) == "null" || json.Unmarshal(raw, &values) != nil {
				return nil, qs.ErrUnavailable
			}
			for _, value := range values {
				var name string
				if json.Unmarshal(value, &name) != nil {
					var item struct {
						Name string `json:"name"`
						ID   string `json:"id"`
					}
					if json.Unmarshal(value, &item) != nil {
						return nil, qs.ErrUnavailable
					}
					name = item.Name
					if name == "" {
						name = item.ID
					}
				}
				if name == "" {
					return nil, qs.ErrUnavailable
				}
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	docs := []qs.Document{}
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			return nil, qs.ErrUnavailable
		}
		seen[name] = true
		d := qs.NamedDocument("tag", name, name, []string{name}, qs.Reference{ObjectID: name})
		if d.Validate() != nil {
			return nil, qs.ErrUnavailable
		}
		docs = append(docs, d)
	}
	return docs, nil
}
