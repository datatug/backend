package githubstore4datatug

import (
	"context"
	"encoding/json"
	"path"
	"sort"
	"strings"
)

const (
	// maxConnectionFiles bounds how many connections/*.json files one catalog
	// read opens; further files are reported, not read.
	maxConnectionFiles = 32
	// maxConnectionFileBytes bounds one declaration file.
	maxConnectionFileBytes = 256 << 10
	// maxConnectionCatalogBytes bounds the declaration bytes read in total.
	maxConnectionCatalogBytes = 2 << 20
)

// Typed per-file reasons a declaration file did not contribute connections.
const (
	SkipInvalidJSON     = "invalid_json"
	SkipInvalidCatalog  = "invalid_catalog"
	SkipFileTooLarge    = "file_too_large"
	SkipCatalogTooLarge = "catalog_too_large"
	SkipTooManyFiles    = "too_many_files"
)

const connectionFilesGlob = "connections/*.json"

// SkippedConnectionFile names a declaration file left out of the catalog.
type SkippedConnectionFile struct {
	File  string `json:"file"`
	Error string `json:"error"`
}

// ConnectionCatalog is the merge of every connections/*.json file. Its
// connections keep each declaration's own fields untouched, and the other
// top-level keys of the files that declare connections (format, source,
// comparisonFixtures, ...) are kept too, the first file in sorted order
// winning, so existing readers of the catalog keep working.
type ConnectionCatalog struct {
	Connections  []json.RawMessage
	SkippedFiles []SkippedConnectionFile
	Extra        map[string]json.RawMessage
}

// MarshalJSON writes the extra top-level keys, then connections and, only when
// files were skipped, skippedFiles; neither can be overridden by a file.
func (c ConnectionCatalog) MarshalJSON() ([]byte, error) {
	out := make(map[string]any, len(c.Extra)+2)
	for key, value := range c.Extra {
		out[key] = value
	}
	out["connections"] = c.Connections
	if len(c.SkippedFiles) > 0 {
		out["skippedFiles"] = c.SkippedFiles
	}
	return json.Marshal(out)
}

// ConnectionCatalog merges the project's connections/*.json files the same way
// the browser repository reader does: files in sorted-name order, the first
// declaration of an id wins, declarations without an id follow the keyed ones,
// and a file that is not a usable catalog is skipped rather than fatal.
func (s *ProjectSnapshot) ConnectionCatalog(ctx context.Context) (*ConnectionCatalog, error) {
	var names []string
	for name := range s.files {
		rest, found := strings.CutPrefix(name, "connections/")
		if found && !strings.Contains(rest, "/") && strings.EqualFold(path.Ext(rest), ".json") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	catalog := &ConnectionCatalog{Extra: map[string]json.RawMessage{}}
	if len(names) > maxConnectionFiles {
		names = names[:maxConnectionFiles]
		catalog.SkippedFiles = append(catalog.SkippedFiles, SkippedConnectionFile{File: connectionFilesGlob, Error: SkipTooManyFiles})
	}
	seen := make(map[string]bool)
	keyed, anonymous := []json.RawMessage{}, []json.RawMessage{}
	total := 0
	for _, name := range names {
		skip := func(reason string) {
			catalog.SkippedFiles = append(catalog.SkippedFiles, SkippedConnectionFile{File: name, Error: reason})
		}
		size := int(s.files[name].Size)
		if size > maxConnectionFileBytes {
			skip(SkipFileTooLarge)
			continue
		}
		if total+size > maxConnectionCatalogBytes {
			skip(SkipCatalogTooLarge)
			continue
		}
		content, err := s.ReadFile(ctx, name)
		if err != nil {
			return nil, err
		}
		total += size
		entries, extra, reason := decodeConnectionEntries(content)
		if reason != "" {
			skip(reason)
			continue
		}
		for key, value := range extra {
			if _, found := catalog.Extra[key]; !found {
				catalog.Extra[key] = value
			}
		}
		for _, entry := range entries {
			if entry.id == nil {
				anonymous = append(anonymous, entry.raw)
			} else if !seen[*entry.id] {
				seen[*entry.id] = true
				keyed = append(keyed, entry.raw)
			}
		}
	}
	catalog.Connections = append(keyed, anonymous...)
	return catalog, nil
}

type connectionEntry struct {
	id  *string
	raw json.RawMessage
}

func decodeConnectionEntries(content []byte) ([]connectionEntry, map[string]json.RawMessage, string) {
	if !json.Valid(content) {
		return nil, nil, SkipInvalidJSON
	}
	var document map[string]json.RawMessage
	if json.Unmarshal(content, &document) != nil {
		return nil, nil, SkipInvalidCatalog
	}
	list, declared := document["connections"]
	if !declared {
		return nil, nil, ""
	}
	delete(document, "connections")
	delete(document, "skippedFiles")
	var raws []json.RawMessage
	if json.Unmarshal(list, &raws) != nil {
		return nil, nil, SkipInvalidCatalog
	}
	entries := make([]connectionEntry, 0, len(raws))
	for _, raw := range raws {
		var declaration struct {
			ID *string `json:"id"`
		}
		if string(raw) == "null" || json.Unmarshal(raw, &declaration) != nil {
			return nil, nil, SkipInvalidCatalog
		}
		entries = append(entries, connectionEntry{id: declaration.ID, raw: raw})
	}
	return entries, document, ""
}
