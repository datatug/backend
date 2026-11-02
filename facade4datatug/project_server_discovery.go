package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path"
	"sort"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
)

// ReadProjectServerDiscoveryRefs exposes only active owned definition identities.
// It uses the ordinary project ACL and reads source and visibility in one session.
func (s *SharedProjectService) ReadProjectServerDiscoveryRefs(ctx context.Context, actor, space, project string) ([]datatug.ProjectObjectRef, error) {
	if s == nil || !validSharedProjectQueryRequest(ctx, actor, space, project) || sharedProjectPortAbsent(s.db) {
		return nil, ErrSharedProjectQueryInvalid
	}
	var out []datatug.ProjectObjectRef
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.readProjectAccessAdmittingPrivateOwner(ctx, tx, actor, space, project, false)
		if err != nil {
			return err
		}
		rec, value := models4datatug.NewSharedLinkedProjectRecord(space, project)
		if err := tx.Get(ctx, rec); err != nil {
			return err
		}
		if value.Storage != models4datatug.FirestoreStoreID {
			return ErrSharedProjectQueryUnavailable
		}
		if value.CloneSource == nil {
			// These persisted markers are written only by create_cloud_project.
			// Older projects without this source proof cannot claim an empty set.
			if !value.DedicatedSpace || value.ConnectionCatalog != models4datatug.ConnectionCatalogOwn || len(value.CloneFiles) != 0 {
				return ErrSharedProjectQueryUnavailable
			}
			out = []datatug.ProjectObjectRef{}
			return nil
		}
		if value.CloneSource.Validate() != nil || len(value.CloneFiles) == 0 {
			return ErrSharedProjectQueryUnavailable
		}
		files, err := copiedProjectFiles(value.CloneFiles)
		if err != nil {
			return err
		}
		// Source managers already receive owning identities through lifecycle management.
		// Ordinary readers may only receive the identities already present in their
		// full summary headers; an incomplete projection is an explicit limitation.
		refs, err := projectServerDefinitionRefs(ctx, files, !access.CanSave || access.Demo)
		if err != nil {
			return err
		}
		shards := map[byte]bool{}
		for _, ref := range refs {
			shards[projectLifecycleShard(ref)] = true
		}
		state, err := readProjectLifecycleState(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: space, Project: project}, shards)
		if err != nil {
			return err
		}
		out = []datatug.ProjectObjectRef{}
		for _, ref := range refs {
			if !state.archived[ref] {
				out = append(out, ref)
			}
		}
		return nil
	})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ProjectServerDefinitionRefs validates a complete, already authorized native
// source map and returns owning-file identities. Native IDs can contain host
// names and ports, so callers must authorize disclosure of those identities.
// The manifest is a consistency check; unlisted owned files are included too.
func ProjectServerDefinitionRefs(ctx context.Context, files map[string][]byte) ([]datatug.ProjectObjectRef, error) {
	return projectServerDefinitionRefs(ctx, files, false)
}

func projectServerDefinitionRefs(ctx context.Context, files map[string][]byte, requireListed bool) ([]datatug.ProjectObjectRef, error) {
	if ctx == nil || len(files) == 0 || len(files) > 4096 {
		return nil, ErrSharedProjectQueryUnavailable
	}
	total := 0
	for name, body := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		total += len(name) + len(body)
		if name == "" || len(name) > 1024 || path.Clean(name) != name || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") || len(body) > 4<<20 || total > 8<<20 {
			return nil, ErrSharedProjectQueryUnavailable
		}
	}
	manifest, err := serverDiscoveryObjectWithHeaderKeys(files["datatug-project.json"], requireListed)
	if err != nil {
		return nil, err
	}
	seen := map[datatug.ProjectObjectRef]bool{}
	for name, body := range files {
		ref, owned := filestore.ProjectFileVisibilityObject(name)
		parts := strings.Split(name, "/")
		potential := (parts[0] == "dbs" || parts[0] == "servers" || parts[0] == "dbservers") && (strings.HasSuffix(name, ".dbserver.json") || strings.HasSuffix(name, ".server.json") || path.Base(name) == "server.json" || path.Base(name) == ".datatug-dbserver.json")
		if !owned || ref.Kind != "server" {
			if potential {
				return nil, ErrSharedProjectQueryUnavailable
			}
			continue
		}
		object, err := serverDiscoveryObject(body)
		if err != nil || seen[ref] {
			return nil, ErrSharedProjectQueryUnavailable
		}
		if raw, declared := object["id"]; declared {
			var id string
			if json.Unmarshal(raw, &id) != nil || id != path.Base(ref.ID) {
				return nil, ErrSharedProjectQueryUnavailable
			}
		}
		server, canonical := object["server"]
		if canonical || path.Base(name) == ".datatug-dbserver.json" {
			if _, err := serverDiscoveryObject(server); err != nil {
				return nil, ErrSharedProjectQueryUnavailable
			}
			var identity datatug.ServerRef
			if json.Unmarshal(server, &identity) != nil || identity.Validate() != nil || identity.GetID() != path.Base(ref.ID) || parts[0] == "dbs" && identity.Driver != parts[1] {
				return nil, ErrSharedProjectQueryUnavailable
			}
		}
		seen[ref] = true
	}
	listed := map[string]bool{}
	for _, key := range []string{"servers", "dbServers"} {
		if raw, declared := manifest[key]; declared {
			if err := validateServerDiscoveryHeadersInto(raw, seen, listed, requireListed); err != nil {
				return nil, err
			}
		}
	}
	if requireListed && len(listed) != len(seen) {
		return nil, dto.ErrUnsupportedCapability
	}
	out := make([]datatug.ProjectObjectRef, 0, len(seen))
	for ref := range seen {
		out = append(out, ref)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func validateServerDiscoveryHeaders(raw []byte, owned map[datatug.ProjectObjectRef]bool) error {
	return validateServerDiscoveryHeadersInto(raw, owned, nil, false)
}

func validateServerDiscoveryHeadersInto(raw []byte, owned map[datatug.ProjectObjectRef]bool, union map[string]bool, exactKeys bool) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('[') {
		return ErrSharedProjectQueryUnavailable
	}
	listed := map[string]bool{}
	for decoder.More() {
		if len(listed) >= len(owned) {
			return ErrSharedProjectQueryUnavailable
		}
		var body json.RawMessage
		if decoder.Decode(&body) != nil {
			return ErrSharedProjectQueryUnavailable
		}
		header, err := serverDiscoveryObjectWithHeaderKeys(body, exactKeys)
		if err != nil {
			return err
		}
		var id string
		if json.Unmarshal(header["id"], &id) != nil || listed[id] || !owned[datatug.ProjectObjectRef{Kind: "server", ID: id}] {
			return ErrSharedProjectQueryUnavailable
		}
		listed[id] = true
		if union != nil {
			union[id] = true
		}
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim(']') || decoder.Decode(new(any)) != io.EOF {
		return ErrSharedProjectQueryUnavailable
	}
	return nil
}

func serverDiscoveryObject(body []byte) (map[string]json.RawMessage, error) {
	return serverDiscoveryObjectWithHeaderKeys(body, false)
}

func serverDiscoveryObjectWithHeaderKeys(body []byte, exactKeys bool) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, ErrSharedProjectQueryUnavailable
	}
	out := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		// Match encoding/json's case-insensitive interpretation of identity
		// fields, while leaving unrelated future metadata keys untouched.
		for _, field := range [...]string{"id", "server", "driver", "host", "port", "dbms", "servers", "dbServers"} {
			if strings.EqualFold(key, field) {
				// Full native sources retain existing case-insensitive compatibility.
				// Viewer disclosure requires the exact keys used by summary headers.
				if exactKeys && key != field && (field == "id" || field == "servers" || field == "dbServers") {
					return nil, dto.ErrUnsupportedCapability
				}
				key = field
				break
			}
		}
		if err != nil || !ok || out[key] != nil {
			return nil, ErrSharedProjectQueryUnavailable
		}
		var raw json.RawMessage
		if decoder.Decode(&raw) != nil {
			return nil, ErrSharedProjectQueryUnavailable
		}
		out[key] = raw
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') || decoder.Decode(new(any)) != io.EOF {
		return nil, ErrSharedProjectQueryUnavailable
	}
	return out, nil
}
