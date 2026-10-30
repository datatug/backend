package githubstore4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
)

const maxQueryPreviewBytes = 4 << 20

var ErrInvalidQuerySnapshot = errors.New("invalid query snapshot")
var ErrUnsupportedExistingQuery = errors.New("existing query contains unsupported metadata")

type dirEntryReader interface {
	ReadDir(n int) ([]os.DirEntry, error)
	Close() error
}

type rootFS interface {
	Close() error
	MkdirAll(path string, perm os.FileMode) error
	WriteFile(name string, data []byte, perm os.FileMode) error
	Open(name string) (dirEntryReader, error)
	ReadFile(name string) ([]byte, error)
}

type osRootWrapper struct {
	*os.Root
}

func (w osRootWrapper) Open(name string) (dirEntryReader, error) {
	return w.Root.Open(name)
}

var (
	mkdirTemp       = os.MkdirTemp
	openScratchRoot = func(dir string) (rootFS, error) {
		r, err := os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
		return osRootWrapper{Root: r}, nil
	}
	newProjectStore = func(project, path string) any {
		return filestore.NewProjectStore(project, path)
	}
)

type QueryFileChange struct {
	Path    string
	Content []byte
	Delete  bool
}

type QueryMutationPreview struct {
	Changes  []QueryFileChange
	Response dto.SaveQueryResponse
	// BodyChanged is false when the previous sidecar cannot be proved exactly;
	// ambiguity never makes an otherwise valid save billable or changes its
	// existing mutation eligibility.
	BodyChanged bool
}

// PreviewQueryMutation runs the published Core revisioned query store
// in a fresh private scratch directory. The returned changes are the exact
// metadata/body files to send together in one Git commit at an expected head.
// All temp data is removed on every result, including conflicts and faults.
// The snapshot contains only the target query pair at one immutable commit.
func PreviewQueryMutation(ctx context.Context, request dto.SaveQueryRequest, snapshot map[string][]byte) (out *QueryMutationPreview, resultErr error) {
	if err := request.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := request.Query
	if query.FolderPath == "~" {
		query.FolderPath = ""
	}
	queryDir := "queries"
	if query.FolderPath != "" {
		queryDir = path.Join(queryDir, query.FolderPath)
	}
	prefix := query.ID + ".query."
	if len(snapshot) > 3 {
		return nil, ErrInvalidQuerySnapshot
	}
	var total int
	for name, content := range snapshot {
		if path.Dir(name) != queryDir || !strings.HasPrefix(path.Base(name), prefix) || path.Clean(name) != name || len(content) > maxQueryPreviewBytes {
			return nil, ErrInvalidQuerySnapshot
		}
		total += len(content)
	}
	if total > maxQueryPreviewBytes {
		return nil, ErrInvalidQuerySnapshot
	}
	metadataPath := path.Join(queryDir, query.ID+".query.json")
	var previousType datatug.QueryType
	metadata, hadPrevious := snapshot[metadataPath]
	if hadPrevious {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(metadata, &raw); err != nil || raw == nil {
			return nil, ErrUnsupportedExistingQuery
		}
		for field := range raw {
			switch field {
			case "id", "title", "type", "draft", "connectionId", "createdAt", "federation", "semanticModel", "http":
			default:
				return nil, fmt.Errorf("%w: %s", ErrUnsupportedExistingQuery, field)
			}
		}
		decoder := json.NewDecoder(bytes.NewReader(metadata))
		decoder.DisallowUnknownFields()
		var existing datatug.QueryDef
		if err := decoder.Decode(&existing); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnsupportedExistingQuery, err)
		}
		previousType = existing.Type
	}
	var previousBody []byte
	previousBodyCount := 0
	previousBodyMatched := false
	for name, content := range snapshot {
		if name == metadataPath {
			continue
		}
		previousBodyCount++
		expectedBody := path.Join(queryDir, query.ID+".query."+strings.ToLower(string(previousType)))
		matchesBody := name == expectedBody || previousType == datatug.QueryTypeTugQL && name == expectedBody+".yaml"
		if hadPrevious && previousType != "" && matchesBody {
			previousBody = content
			previousBodyMatched = true
		}
	}
	previousBodyProved := previousBodyCount == 0 && !hadPrevious || previousBodyCount == 1 && hadPrevious && previousBodyMatched
	tmp, err := mkdirTemp("", "datatug-query-preview-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	root := filepath.Join(tmp, "project")
	if err := os.Mkdir(root, 0o700); err != nil {
		return nil, err
	}
	scratch, err := openScratchRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = scratch.Close() }()
	if err := scratch.MkdirAll(queryDir, 0o700); err != nil {
		return nil, err
	}
	for name, content := range snapshot {
		if err := scratch.WriteFile(name, content, 0o600); err != nil {
			return nil, err
		}
	}
	store, ok := newProjectStore("preview", root).(datatug.RevisionedQueriesStore)
	if !ok {
		return nil, fmt.Errorf("core query store has no revisioned contract")
	}
	saved, err := store.PutQuery(ctx, &query, datatug.QueryWriteCondition{IfNoneMatch: request.IfNoneMatch, IfMatch: datatug.QueryRevision(request.IfMatch)})
	if err != nil {
		return nil, err
	}
	dir, err := scratch.Open(queryDir)
	if err != nil {
		return nil, err
	}
	entries, readErr := dir.ReadDir(-1)
	closeErr := dir.Close()
	if readErr != nil || closeErr != nil {
		return nil, errors.Join(readErr, closeErr)
	}
	result := &QueryMutationPreview{Response: dto.SaveQueryResponse{Query: saved.Query, Revision: string(saved.Revision)}}
	result.Response.Query.FolderPath = request.Query.FolderPath
	result.BodyChanged = previousBodyProved && !bytes.Equal(previousBody, []byte(saved.Query.Text)) && (len(previousBody) > 0 || saved.Query.Text != "")
	seen := make(map[string]bool, len(snapshot))
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		if !entry.Type().IsRegular() {
			return nil, ErrInvalidQuerySnapshot
		}
		name := path.Join(queryDir, entry.Name())
		content, err := scratch.ReadFile(name)
		if err != nil || len(content) > maxQueryPreviewBytes {
			return nil, ErrInvalidQuerySnapshot
		}
		seen[name] = true
		if previous, exists := snapshot[name]; !exists || !bytes.Equal(previous, content) {
			result.Changes = append(result.Changes, QueryFileChange{Path: name, Content: content})
		}
	}
	for name := range snapshot {
		if !seen[name] {
			result.Changes = append(result.Changes, QueryFileChange{Path: name, Delete: true})
		}
	}
	if len(result.Changes) == 0 {
		return nil, ErrInvalidQuerySnapshot
	}
	sort.Slice(result.Changes, func(i, j int) bool { return result.Changes[i].Path < result.Changes[j].Path })
	return result, nil
}
