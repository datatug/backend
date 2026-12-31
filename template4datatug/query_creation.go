package template4datatug

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"time"
)

// StampClonedQueryCreation assigns creation metadata to the new destination's
// saved queries without narrowing or discarding rich source metadata.
func StampClonedQueryCreation(files map[string][]byte, at time.Time) error {
	if at.IsZero() {
		return ErrInvalidTemplate
	}
	stamp, _ := json.Marshal(at.UTC().Format(time.RFC3339Nano))
	for name, content := range files {
		if !strings.Contains("/"+name, "/queries/") || (!strings.HasSuffix(name, ".query.json") && !strings.HasSuffix(name, ".sql.json")) {
			continue
		}
		var fields map[string]jsontext.Value
		if json.Unmarshal(content, &fields) != nil || fields == nil {
			return ErrInvalidTemplate
		}
		fields["createdAt"] = stamp
		// RawMessages came from a successful JSON decode; adding a JSON string
		// cannot make this map unencodable.
		encoded, _ := json.Marshal(fields, json.Deterministic(true), jsontext.WithIndent("  "))
		files[name] = append(encoded, '\n')
	}
	return nil
}
