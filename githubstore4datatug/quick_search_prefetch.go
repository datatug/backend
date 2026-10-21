package githubstore4datatug

import (
	"context"
	"errors"
	qs "github.com/datatug/backend/quicksearch4datatug"
)

const searchMetadataByteLimit = 16 << 20

func searchMetadataPath(file string) bool {
	if file == "datatug-project.json" || qs.IsSchemaMetadataPath(file) {
		return true
	}
	for _, kind := range []string{"query", "dashboard", "entity", "environment", "check"} {
		if id, folder, ok := metadataFileIdentity(kind, file); ok && validMetadataIdentity(id, folder) {
			return true
		}
	}
	return false
}

// Prefetch only metadata consumed by the canonical projector. All workers are
// joined before projection or fresh authority/head verification can proceed.
func (s *ProjectSnapshot) prefetchSearchMetadata(ctx context.Context, paths []string) (func(string) ([]byte, error), error) {
	selected := []string{}
	seen := map[string]bool{}
	var listed int64
	for _, file := range paths {
		if seen[file] || !searchMetadataPath(file) {
			continue
		}
		seen[file] = true
		size := s.files[file].Size
		if size < 0 || size > searchMetadataByteLimit-listed {
			return nil, qs.ErrCapacity
		}
		listed += size
		selected = append(selected, file)
	}
	// ReadFile returns bytes only after exact length == immutable entry.Size and
	// OID verification. Unique selected paths therefore also bound actual memo
	// bytes by the preflight sum, including when some reads fail.
	bodies := make([][]byte, len(selected))
	outcomes := qs.ReadBatch(ctx, len(selected), func(i int) error {
		body, err := s.ReadFile(ctx, selected[i])
		bodies[i] = body
		return err
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, err := range outcomes {
		if errors.Is(err, qs.ErrCapacity) {
			return nil, qs.ErrCapacity
		}
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
	}
	indexes := map[string]int{}
	for i, file := range selected {
		indexes[file] = i
	}
	return func(file string) ([]byte, error) {
		if i, ok := indexes[file]; ok {
			return bodies[i], outcomes[i]
		}
		// Missing paths are resolved locally against the pinned complete tree.
		return nil, ErrProjectFileMissing
	}, nil
}
