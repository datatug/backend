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
		if _, err := s.readProjectAccessAdmittingPrivateOwner(ctx, tx, actor, space, project, false); err != nil {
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
		refs, err := ProjectServerDefinitionRefs(ctx, files)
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
// source map and returns owning-file identities, never connection information.
// The manifest is a consistency check; unlisted owned files are included too.
func ProjectServerDefinitionRefs(ctx context.Context, files map[string][]byte) ([]datatug.ProjectObjectRef, error) {
	if ctx == nil || len(files) == 0 || len(files) > 4096 {
		return nil, ErrSharedProjectQueryUnavailable
	}
	manifest, err := serverDiscoveryObject(files["datatug-project.json"])
	if err != nil {
		return nil, err
	}
	seen := map[datatug.ProjectObjectRef]bool{}
	total := 0
	for name, body := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		total += len(name) + len(body)
		if name == "" || len(name) > 1024 || path.Clean(name) != name || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") || len(body) > 4<<20 || total > 8<<20 {
			return nil, ErrSharedProjectQueryUnavailable
		}
		ref, owned := filestore.ProjectFileVisibilityObject(name)
		parts := strings.Split(name, "/")
		if len(parts) == 4 && parts[0] == "dbs" && parts[3] == ".datatug-dbserver.json" {
			ref = datatug.ProjectObjectRef{Kind: "server", ID: parts[1] + "/" + parts[2]}
			owned = ref.Validate() == nil
		}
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
		seen[ref] = true
	}
	for _, key := range []string{"servers", "dbServers"} {
		if raw, declared := manifest[key]; declared {
			var headers []struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(raw, &headers) != nil || headers == nil {
				return nil, ErrSharedProjectQueryUnavailable
			}
			for _, header := range headers {
				if !seen[datatug.ProjectObjectRef{Kind: "server", ID: header.ID}] {
					return nil, ErrSharedProjectQueryUnavailable
				}
			}
		}
	}
	out := make([]datatug.ProjectObjectRef, 0, len(seen))
	for ref := range seen {
		out = append(out, ref)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func serverDiscoveryObject(body []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, ErrSharedProjectQueryUnavailable
	}
	out := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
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
