package facade4datatug

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
)

// CloudProjectClone is server supplied: Files comes from the source provider's
// immutable, verified tree reader. It cannot be supplied through JSON.
type CloudProjectClone struct {
	Source    m.GitHubProjectCloneSource
	ReadFiles func(context.Context) (map[string][]byte, error)
}

func (c *CloudProjectClone) valid() bool {
	if c == nil {
		return true
	}
	s := c.Source
	return c.ReadFiles != nil && s.Kind == "github-project" && (m.CloudProjectCloneSource{RepositoryID: s.RepositoryID, Owner: s.Owner, Name: s.Name, Folder: s.Folder, Branch: s.Branch, Commit: s.Commit, Tree: s.Tree, VersionStatus: "unavailable"}).Validate() == nil
}

type preparedCloudClone struct {
	source            *m.CloudProjectCloneSource
	archive           []byte
	queries           []clonedQuery
	assets            []clonedAsset
	definitions       []clonedAsset
	environments      []datatug.Environment
	connections       map[string]string
	folders           map[string]string
	readOnlyEntities  map[string]bool
	entityDefinitions map[string][]byte
}
type clonedQuery struct {
	readOnly   bool
	query      datatug.QueryDefWithFolderPath
	definition string
}
type clonedAsset struct {
	collection, id string
	content        []byte
}

func prepareCloudClone(ctx context.Context, clone *CloudProjectClone) (*preparedCloudClone, error) {
	if clone == nil {
		return nil, nil
	}
	if !clone.valid() {
		return nil, ErrSharedProjectInvalid
	}
	files, err := clone.ReadFiles(ctx)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 || len(files) > 4096 {
		return nil, ErrSharedProjectInvalid
	}
	var total int
	for name, body := range files {
		if name == "" || path.Clean(name) != name || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") || len(name) > 1024 {
			return nil, ErrSharedProjectInvalid
		}
		total += len(name) + len(body)
		if len(body) > 4<<20 || total > 8<<20 {
			return nil, ErrSharedProjectInvalid
		}
	}
	var manifest map[string]json.RawMessage
	if json.Unmarshal(files["datatug-project.json"], &manifest) != nil || manifest == nil {
		return nil, ErrSharedProjectInvalid
	}
	s := clone.Source
	provenance := &m.CloudProjectCloneSource{RepositoryID: s.RepositoryID, Owner: s.Owner, Name: s.Name, Folder: s.Folder, Branch: s.Branch, Commit: s.Commit, Tree: s.Tree, VersionStatus: "unavailable"}
	if version, found := manifest["version"]; found {
		if json.Unmarshal(version, &provenance.Version) != nil {
			return nil, ErrSharedProjectInvalid
		}
		provenance.VersionStatus = "declared"
	}
	if provenance.Validate() != nil {
		return nil, ErrSharedProjectInvalid
	}
	// Retain every pinned declarative input supplied by the verified reader,
	// including fields newer than current typed readers. The public source reader
	// explicitly normalizes meaning-use URIs to this commit before import.
	// These concrete values have no custom encoders, and the destination is
	// an in-memory buffer: encoding and gzip writes cannot fail.
	raw, _ := json.Marshal(files)
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	_, _ = gz.Write(raw)
	_ = gz.Close()
	if archive.Len() > 700<<10 {
		return nil, ErrSharedProjectInvalid
	}
	out := &preparedCloudClone{source: provenance, archive: archive.Bytes(), connections: map[string]string{}, folders: map[string]string{}, readOnlyEntities: map[string]bool{}, entityDefinitions: map[string][]byte{}}
	var catalogPath string
	if body := manifest["connectionCatalog"]; len(body) > 0 && json.Unmarshal(body, &catalogPath) != nil {
		return nil, ErrSharedProjectInvalid
	}
	if catalogPath != "" {
		var catalog struct {
			Connections []json.RawMessage `json:"connections"`
		}
		if json.Unmarshal(files[catalogPath], &catalog) != nil {
			return nil, ErrSharedProjectInvalid
		}
		for _, entry := range catalog.Connections {
			var head struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(entry, &head) != nil || head.ID == "" || out.connections[head.ID] != "" {
				return nil, ErrSharedProjectInvalid
			}
			out.connections[head.ID] = string(entry)
		}
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		body := files[name]
		if strings.HasPrefix(name, "queries/") && strings.HasSuffix(name, "/.datatug-query-folder.json") {
			folder := strings.TrimSuffix(strings.TrimPrefix(name, "queries/"), "/.datatug-query-folder.json")
			var declaration struct {
				Version int    `json:"version"`
				Name    string `json:"name"`
			}
			if len(body) > 4096 || strictAssetDecode(body, &declaration) != nil || declaration.Version != 1 || declaration.Name != path.Base(folder) || validSharedQueryLocation(folder, "placeholder") != nil || len(out.folders) >= 1000 {
				return nil, ErrSharedProjectInvalid
			}
			out.folders[folder] = declaration.Name
		}
		if strings.HasPrefix(name, "queries/") && strings.HasSuffix(name, ".json") {
			q, ok, e := decodeCloudCloneQuery(name, body, files)
			if e != nil {
				return nil, fmt.Errorf("clone query file %s: %w", name, e)
			}
			if ok {
				out.queries = append(out.queries, q)
			}
		}
		if strings.HasPrefix(name, "environments/") && strings.HasSuffix(name, ".env.json") {
			var env datatug.Environment
			if json.Unmarshal(body, &env) != nil {
				return nil, ErrSharedProjectInvalid
			}
			if env.Title == "" {
				env.Title = env.ID
			}
			if env.Validate() != nil || m.ValidateSharedProjectIdentifier(env.ID) != nil || name != "environments/"+env.ID+"/"+env.ID+".env.json" {
				return nil, fmt.Errorf("clone environment %s: %v: %w", name, env.Validate(), ErrSharedProjectInvalid)
			}
			encoded, e := json.Marshal(env)
			if e != nil || len(encoded) > dalgostore.MaxProjectAssetBytes {
				return nil, ErrSharedProjectInvalid
			}
			out.environments = append(out.environments, env)
		}
		for _, spec := range []struct{ root, collection string }{{"checks/", m.DetectiveChecksCollection}, {"scenarios/", m.DetectiveScenariosCollection}, {"validators/", m.DetectiveValidatorsCollection}, {"query-validators/", m.DetectiveQueryValidatorsCollection}} {
			rest, inside := strings.CutPrefix(name, spec.root)
			if !inside || strings.Contains(rest, "/") || !strings.HasSuffix(rest, ".json") {
				continue
			}
			var head struct {
				ID      string `json:"id"`
				QueryID string `json:"queryId"`
			}
			if json.Unmarshal(body, &head) != nil {
				return nil, ErrSharedProjectInvalid
			}
			id := head.ID
			var e error
			switch spec.collection {
			case m.DetectiveChecksCollection:
				var v detective.Check
				if json.Unmarshal(body, &v) != nil {
					return nil, ErrSharedProjectInvalid
				}
				e = detective.ValidateCheck(v)
			case m.DetectiveScenariosCollection:
				var v detective.Scenario
				if json.Unmarshal(body, &v) != nil {
					return nil, ErrSharedProjectInvalid
				}
				e = detective.ValidateScenario(v)
			case m.DetectiveValidatorsCollection:
				var v detective.PublishedValidator
				if json.Unmarshal(body, &v) != nil {
					return nil, ErrSharedProjectInvalid
				}
				e = detective.ValidatePublishedValidator(v)
			case m.DetectiveQueryValidatorsCollection:
				var v detective.QueryValidators
				if json.Unmarshal(body, &v) != nil {
					return nil, ErrSharedProjectInvalid
				}
				e = detective.ValidateQueryValidators(v)
				id = queryDocumentID(v.QueryID)
			}
			stem := strings.TrimSuffix(rest, ".json")
			if stem != id {
				for _, suffix := range []string{".check", ".scenario", ".validator", ".query-validator"} {
					stem = strings.TrimSuffix(stem, suffix)
				}
			}
			sourceID := id
			if spec.collection == m.DetectiveQueryValidatorsCollection && len(id) == 64 {
				sourceID = "q-" + id[:32]
			}
			if e != nil || !detectiveID(id) || (stem != id && stem != sourceID) {
				return nil, ErrSharedProjectInvalid
			}
			out.definitions = append(out.definitions, clonedAsset{spec.collection, id, body})
		}
		for _, kind := range []struct{ collection, suffix, nested string }{{"boards", ".board.json", "board.json"}, {"cards", ".card.json", "card.json"}, {"entities", ".entity.json", ""}} {
			rest, inside := strings.CutPrefix(name, kind.collection+"/")
			if !inside {
				continue
			}
			parts := strings.Split(rest, "/")
			id := ""
			if len(parts) == 1 && strings.HasSuffix(rest, kind.suffix) {
				id = strings.TrimSuffix(rest, kind.suffix)
			}
			if len(parts) == 2 && ((kind.nested != "" && parts[1] == kind.nested) || (kind.collection == "entities" && parts[1] == parts[0]+kind.suffix)) {
				id = parts[0]
			}
			if id == "" {
				continue
			}
			var value any
			switch kind.collection {
			case "boards":
				v := new(datatug.Board)
				value = v
				if json.Unmarshal(body, v) == nil {
					v.SetID(id)
					err = v.Validate()
				} else {
					err = ErrSharedProjectInvalid
				}
			case "cards":
				v := new(datatug.Card)
				value = v
				if json.Unmarshal(body, v) == nil {
					v.ID = id
					err = v.Validate()
				} else {
					err = ErrSharedProjectInvalid
				}
			case "entities":
				v := new(datatug.Entity)
				value = v
				if json.Unmarshal(body, v) == nil {
					v.ID = id
					if v.Title == "" {
						v.Title = id
					}
					err = v.Validate()
				} else {
					err = ErrSharedProjectInvalid
				}
			}
			if err != nil {
				return nil, fmt.Errorf("clone %s: %w", name, ErrSharedProjectInvalid)
			}
			encoded, e := json.Marshal(value)
			if kind.collection == "entities" {
				var fields map[string]json.RawMessage
				if json.Unmarshal(body, &fields) != nil || fields == nil {
					return nil, ErrSharedProjectInvalid
				}
				// Preserve fields newer than the current Entity DTO. Only path-owned
				// identity and the existing title fallback are authoritative overlays.
				entity := value.(*datatug.Entity)
				fields["id"], _ = json.Marshal(entity.ID)
				fields["title"], _ = json.Marshal(entity.Title)
				fullDefinition, _ := json.Marshal(fields)
				if len(fullDefinition) > dalgostore.MaxProjectAssetBytes {
					return nil, ErrSharedProjectInvalid
				}
				var strict datatug.Entity
				out.readOnlyEntities[id] = strictAssetDecode(body, &strict) != nil
				if out.readOnlyEntities[id] {
					out.entityDefinitions[id] = fullDefinition
				}
			}
			if e != nil || len(encoded) > dalgostore.MaxProjectAssetBytes {
				return nil, ErrSharedProjectInvalid
			}
			duplicate := false
			for _, previous := range out.assets {
				if previous.collection == kind.collection && previous.id == id {
					if !bytes.Equal(previous.content, encoded) {
						return nil, ErrSharedProjectInvalid
					}
					duplicate = true
				}
			}
			if !duplicate {
				out.assets = append(out.assets, clonedAsset{kind.collection, id, encoded})
			}
		}
	}
	if len(out.queries) > maxSharedProjectQueryList || len(out.assets)+len(out.queries)+len(out.environments)+len(out.definitions) > 400 {
		return nil, ErrSharedProjectInvalid
	}
	return out, nil
}

func decodeCloudCloneQuery(name string, body []byte, files map[string][]byte) (clonedQuery, bool, error) {
	var base, kind string
	for _, entry := range []struct{ suffix, kind string }{{".query.json", ""}, {".sql.json", "SQL"}, {".tugql.json", "TugQL"}, {".http.json", "HTTP"}} {
		if strings.HasSuffix(name, entry.suffix) {
			base = strings.TrimSuffix(name, entry.suffix)
			kind = entry.kind
			break
		}
	}
	if base == "" {
		return clonedQuery{}, false, nil
	}
	var q datatug.QueryDefWithFolderPath
	// Legacy/richer nested definitions stay readable without lossy editor round trips.
	readOnly := false
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&q); err != nil {
		readOnly = true
		var head struct {
			Title        string            `json:"title"`
			Type         datatug.QueryType `json:"type"`
			Text         string            `json:"text"`
			ConnectionID string            `json:"connectionId"`
		}
		if json.Unmarshal(body, &head) != nil {
			return clonedQuery{}, false, ErrSharedProjectInvalid
		}
		if json.Unmarshal(body, &q) != nil {
			q = datatug.QueryDefWithFolderPath{}
			q.Title = head.Title
			q.Type = head.Type
			q.Text = head.Text
			q.ConnectionID = head.ConnectionID
		}

	}
	q.ID = path.Base(base)
	q.FolderPath = strings.TrimPrefix(path.Dir(base), "queries")
	q.FolderPath = strings.TrimPrefix(q.FolderPath, "/")
	if q.FolderPath == "" {
		q.FolderPath = "~"
	}
	if kind != "" {
		q.Type = datatug.QueryType(kind)
	}
	prefix := base + ".query."
	if !strings.HasSuffix(name, ".query.json") {
		prefix = base + "."
	}
	candidates := []string{}
	switch q.Type {
	case datatug.QueryTypeSQL:
		candidates = []string{prefix + "sql"}
	case datatug.QueryTypeTugQL:
		candidates = []string{prefix + "tugql.yaml", prefix + "tugql"}
	case datatug.QueryTypeHTTP:
		candidates = []string{prefix + "http"}
	default:
		return clonedQuery{}, false, ErrSharedProjectInvalid
	}
	found := false
	for _, candidate := range candidates {
		if text, ok := files[candidate]; ok {
			if found {
				return clonedQuery{}, false, ErrSharedProjectInvalid
			}
			q.Text = string(text)
			q.StructuredBody = strings.HasSuffix(candidate, ".tugql.yaml")
			found = true
		}
	}
	if !found && q.Text == "" {
		return clonedQuery{}, false, ErrSharedProjectInvalid
	}
	if q.Title == "" {
		q.Title = q.ID
	}
	return clonedQuery{query: q, definition: string(body), readOnly: readOnly}, true, nil
}

type cloudCloneAssetDocument struct {
	Content         []byte     `json:"content" firestore:"content"`
	CloneReadOnly   bool       `json:"cloneReadOnly,omitempty" firestore:"cloneReadOnly,omitempty"`
	CloneDefinition []byte     `json:"cloneDefinition,omitempty" firestore:"cloneDefinition,omitempty"`
	UpdatedAt       *time.Time `json:"updatedAt,omitempty" firestore:"updatedAt,omitempty"`
}

func (c *preparedCloudClone) records(space, project string, at time.Time) ([]record.Record, error) {
	if c == nil {
		return nil, nil
	}
	parent, _ := m.NewSharedProjectRecord(space, project)
	rows := []record.Record{}
	for _, item := range c.queries {
		q := item.query
		q.CreatedAt = at.Format(time.RFC3339Nano)
		if q.Validate() != nil || q.ValidateCreationMetadata() != nil {
			return nil, fmt.Errorf("clone query %s: %w", q.ID, ErrSharedProjectInvalid)
		}
		r, value := m.NewSharedProjectQueryRecord(space, project, q.FolderPath, q.ID)
		*value = m.SharedProjectQuery{Version: 1, SpaceID: space, ProjectID: project, FolderPath: q.FolderPath, QueryID: q.ID, Query: q, Revision: m.SharedProjectQueryRevision(q), UpdatedAt: at, CloneDefinition: item.definition, CloneReadOnly: item.readOnly}
		encoded, e := json.Marshal(value)
		if value.Validate() != nil || e != nil || len(encoded) > m.MaxSharedProjectQueryBytes {
			return nil, ErrSharedProjectInvalid
		}
		rows = append(rows, r)
	}
	for _, definition := range c.definitions {
		r, doc := m.NewDetectiveDocumentRecord(space, project, definition.collection, definition.id)
		if err := prepareDetectiveDocument(doc, space, project, definition.collection, definition.id, 1, json.RawMessage(definition.content), at, time.Time{}); err != nil {
			return nil, err
		}
		rows = append(rows, r)
	}
	for _, asset := range c.assets {
		var definition []byte
		if asset.collection == "entities" {
			definition = c.entityDefinitions[asset.id]
		}
		rows = append(rows, record.NewRecordWithData(record.NewKeyWithParentAndID(parent.Key(), asset.collection, asset.id), &cloudCloneAssetDocument{Content: asset.content, UpdatedAt: &at, CloneReadOnly: asset.collection == "entities" && c.readOnlyEntities[asset.id], CloneDefinition: definition}))
	}
	for _, env := range c.environments {
		if env.ID == CloudProjectEnvironmentID {
			continue
		}
		// Preparation already encoded and validated this immutable environment.
		body, _ := json.Marshal(env)
		rows = append(rows, record.NewRecordWithData(record.NewKeyWithParentAndID(parent.Key(), "environments", env.ID), &cloudCloneAssetDocument{Content: body, UpdatedAt: &at}))
	}
	// The visibility adapter bounds each native collection's serialized reads.
	// Reject an import before publication if its retained metadata would exceed
	// that same budget; successful copies must remain discoverable/archivable.
	sizes := map[string]int{}
	for _, row := range rows {
		body, _ := json.Marshal(row.Data())
		collection := row.Key().Collection()
		sizes[collection] += len(body)
		if sizes[collection] > 16<<20 {
			return nil, ErrSharedProjectInvalid
		}
	}
	return rows, nil
}

func (c *preparedCloudClone) environmentIndex() []dto.EnvironmentBrief {
	if c == nil {
		return []dto.EnvironmentBrief{{ID: CloudProjectEnvironmentID, Title: CloudProjectEnvironmentID}}
	}
	out := []dto.EnvironmentBrief{}
	hasDev := false
	for _, env := range c.environments {
		out = append(out, dto.EnvironmentBrief{ID: env.ID, Title: env.Title})
		hasDev = hasDev || env.ID == CloudProjectEnvironmentID
	}
	if !hasDev {
		out = append(out, dto.EnvironmentBrief{ID: CloudProjectEnvironmentID, Title: CloudProjectEnvironmentID})
	}
	return out
}

// copiedProjectManifest makes preserved source declaration metadata available to
// normal Cloud summaries. The caller overlays every authoritative Cloud scope,
// access, lifecycle and environment member before returning it.
func copiedProjectFiles(archive []byte) (map[string][]byte, error) {
	if len(archive) == 0 {
		return map[string][]byte{}, nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(reader, 16<<20))
	_ = reader.Close()
	if err != nil {
		return nil, err
	}
	if len(raw) >= 16<<20 {
		return nil, ErrSharedProjectQueryUnavailable
	}
	var files map[string][]byte
	if json.Unmarshal(raw, &files) != nil {
		return nil, ErrSharedProjectQueryUnavailable
	}
	return files, nil
}
func copiedProjectManifest(archive []byte) (map[string]json.RawMessage, error) {
	files, err := copiedProjectFiles(archive)
	if err != nil {
		return nil, err
	}
	var manifest map[string]json.RawMessage
	if json.Unmarshal(files["datatug-project.json"], &manifest) != nil || manifest == nil {
		return nil, ErrSharedProjectQueryUnavailable
	}
	return manifest, nil
}
