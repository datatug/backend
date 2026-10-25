package githubstore4datatug

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/datatug/datatug-core/pkg/datatug"
)

type QueryReadResult struct {
	Query                 json.RawMessage `json:"query"`
	Revision              string          `json:"revision"`
	BranchHead            string          `json:"branchHead"`
	SaveSupported         bool            `json:"saveSupported"`
	UnsupportedSaveReason string          `json:"unsupportedSaveReason,omitempty"`
}

// ReadQueryRevision retains unknown and legacy metadata in the read response.
// Only a current narrow Core pair receives a writable Core revision. Rich
// definitions are readable but cannot be round-tripped through narrow saves.
func (s *ProjectSnapshot) ReadQueryRevision(ctx context.Context, folderPath, id string) (out *QueryReadResult, resultErr error) {
	pair, kind, err := s.QueryFiles(ctx, folderPath, id)
	if err != nil {
		return nil, err
	}
	var definition, body []byte
	var definitionPath, bodyPath string
	for name, content := range pair {
		if strings.HasSuffix(name, ".json") {
			definitionPath = name
			definition = content
		} else {
			bodyPath = name
			body = content
		}
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(definition, &fields)
	if err := validateQueryCreationFields(fields); err != nil {
		return nil, err
	}
	var declaredID string
	identityMatches := json.Unmarshal(fields["id"], &declaredID) == nil && declaredID == id
	if folderPath == "" {
		folderPath = "~"
	}
	fields["folderPath"], _ = json.Marshal(folderPath)
	fields["id"], _ = json.Marshal(id)
	fields["type"], _ = json.Marshal(kind)
	fields["text"], _ = json.Marshal(string(body))
	_, persistedStructuredBody := fields["structuredBody"]
	structuredBody := kind == "TugQL" && strings.HasSuffix(bodyPath, ".query.tugql.yaml")
	if structuredBody || persistedStructuredBody {
		fields["structuredBody"], _ = json.Marshal(structuredBody)
	}
	encoded, _ := json.Marshal(fields)
	result := &QueryReadResult{Query: encoded, BranchHead: s.Head, SaveSupported: false, UnsupportedSaveReason: "This definition contains metadata outside the supported save contract."}
	checksum := sha256.Sum256(append(append([]byte(nil), definition...), body...))
	result.Revision = "read-" + hex.EncodeToString(checksum[:])
	if !identityMatches || !strings.HasSuffix(definitionPath, ".query.json") || (kind != "SQL" && kind != "TugQL" && kind != "HTTP") {
		return result, nil
	}
	for key := range fields {
		switch key {
		case "folderPath", "id", "title", "type", "text", "draft", "federation", "connectionId", "createdAt", "http":
		case "structuredBody":
			// Core records this flag only in the body's filename. A persisted
			// sidecar field stays outside the supported metadata save contract.
			if persistedStructuredBody {
				return result, nil
			}
		default:
			return result, nil
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(definition))
	decoder.DisallowUnknownFields()
	var query datatug.QueryDef
	if err := decoder.Decode(&query); err != nil {
		return result, nil
	}
	tmp, err := mkdirTemp("", "datatug-query-read-")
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
	for name, content := range pair {
		if err := scratch.MkdirAll(path.Dir(name), 0o700); err != nil {
			return nil, err
		}
		if err := scratch.WriteFile(name, content, 0o600); err != nil {
			return nil, err
		}
	}
	store, ok := newProjectStore("read", root).(datatug.RevisionedQueriesStore)
	if !ok {
		return nil, errors.New("core query revision reader unavailable")
	}
	location := id
	if folderPath != "~" {
		location = path.Join(folderPath, id)
	}
	stored, err := store.LoadQueryRevision(ctx, location)
	if err != nil {
		return result, nil
	}
	result.Revision = string(stored.Revision)
	result.SaveSupported = true
	result.UnsupportedSaveReason = ""
	return result, nil
}
