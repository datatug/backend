package githubstore4datatug

import (
	"context"
	"path"
	"sort"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
)

// ServerDiscoveryRefs enumerates every owned native server in this immutable
// tree, including unlisted files, and emits identities only. The authenticated
// caller must supply an authoritative visibility overlay, even when empty.
func (s *ProjectSnapshot) ServerDiscoveryRefs(ctx context.Context) ([]datatug.ProjectObjectRef, error) {
	if s == nil || ctx == nil || s.ArchivedItems == nil {
		return nil, ErrInvalidProjectSnapshot
	}
	names := make([]string, 0)
	total := int64(0)
	for name, entry := range s.files {
		ref, mapped := filestore.ProjectFileVisibilityObject(name)
		parts := strings.Split(name, "/")
		candidate := (parts[0] == "dbs" || parts[0] == "servers" || parts[0] == "dbservers") && (strings.HasSuffix(name, ".dbserver.json") || strings.HasSuffix(name, ".server.json") || path.Base(name) == "server.json" || path.Base(name) == ".datatug-dbserver.json")
		if name != "datatug-project.json" && (!mapped || ref.Kind != "server") && !candidate {
			continue
		}
		// Admit immutable metadata before any selected body is fetched. ReadFile
		// independently verifies each actual body's size and content hash.
		if len(names) >= 4096 || len(name) > 1024 || entry.Size < 0 || entry.Size > 4<<20 || int64(len(name))+entry.Size > (8<<20)-total {
			return nil, facade4datatug.ErrSharedProjectQueryUnavailable
		}
		total += int64(len(name)) + entry.Size
		names = append(names, name)
	}
	sort.Strings(names)
	files := map[string][]byte{}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		body, err := s.ReadFile(ctx, name)
		if err != nil {
			return nil, err
		}
		files[name] = body
	}
	refs, err := facade4datatug.ProjectServerDefinitionRefs(ctx, files)
	if err != nil {
		return nil, err
	}
	out := make([]datatug.ProjectObjectRef, 0, len(refs))
	for _, ref := range refs {
		if !s.ArchivedItems[ref] {
			out = append(out, ref)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
