package githubstore4datatug

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/datatug/datatug-core/pkg/datatug"
)

// Environments reads only declared environment metadata from this pinned
// project snapshot. Connection secrets and source rows never leave the reader.
func (s *ProjectSnapshot) Environments(ctx context.Context) (datatug.Environments, error) {
	paths := map[string]string{}
	for name := range s.files {
		parts := strings.Split(name, "/")
		if len(parts) != 3 || parts[0] != "environments" || parts[1] == "" {
			continue
		}
		id := parts[1]
		if parts[2] == id+".env.json" {
			paths[id] = name
		} else if parts[2] == "environment-summary.json" && paths[id] == "" {
			paths[id] = name
		}
	}
	if len(paths) == 0 || len(paths) > 100 {
		return nil, ErrInvalidProjectSnapshot
	}
	ids := make([]string, 0, len(paths))
	for id := range paths {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make(datatug.Environments, 0, len(ids))
	for _, id := range ids {
		content, err := s.ReadFile(ctx, paths[id])
		if err != nil || len(content) > 256<<10 {
			return nil, ErrInvalidProjectSnapshot
		}
		var env datatug.Environment
		if json.Unmarshal(content, &env) != nil || env.ID != id || env.Validate() != nil {
			return nil, ErrInvalidProjectSnapshot
		}
		out = append(out, &env)
	}
	return out, nil
}
