package api4datatug

import (
	"encoding/json"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// Annotate a transport copy of managed summary headers. The immutable owning
// manifest and all reference-bearing arrays/schema remain complete and unchanged.
func gitHubSummaryVisibility(manifest json.RawMessage, archived map[datatug.ProjectObjectRef]bool) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(manifest, &fields) != nil || fields == nil {
		return nil, githubstore4datatug.ErrInvalidProjectSnapshot
	}
	for key, kind := range map[string]string{"environments": "environment", "boards": "board", "cards": "card", "entities": "entity", "dbModels": "data-model", "servers": "server", "dbServers": "server"} {
		raw, exists := fields[key]
		if !exists {
			continue
		}
		var headers []map[string]json.RawMessage
		if json.Unmarshal(raw, &headers) != nil {
			return nil, githubstore4datatug.ErrInvalidProjectSnapshot
		}
		for _, header := range headers {
			var id string
			if header == nil || json.Unmarshal(header["id"], &id) != nil || id == "" {
				return nil, githubstore4datatug.ErrInvalidProjectSnapshot
			}
			ref := datatug.ProjectObjectRef{Kind: kind, ID: id}
			if ref.Validate() != nil {
				return nil, githubstore4datatug.ErrInvalidProjectSnapshot
			}
			if archived[ref] {
				header["archived"] = json.RawMessage(`true`)
			}
		}
		// Every raw value came from valid JSON; the only addition is a JSON boolean.
		fields[key], _ = json.Marshal(headers)
	}
	body, _ := json.Marshal(fields)
	return body, nil
}
