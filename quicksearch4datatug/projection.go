package quicksearch4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
)

func MetadataTags(tags []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag != "" && !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
		}
	}
	return out
}
func NamedDocument(kind, id, title string, tags []string, ref Reference) Document {
	if title == "" {
		title = ref.ObjectID
	}
	if title == "" {
		title = id
	}
	return Document{Kind: kind, ID: id, Name: title, Tags: MetadataTags(tags), Reference: ref}
}
func SchemaDocument(modelID, modelTitle, schema, table, column, parentKind string, tags []string) Document {
	if modelTitle == "" {
		modelTitle = modelID
	}
	id := strings.Join([]string{modelID, schema, parentKind, table}, "/")
	qualified := []string{}
	for _, part := range []string{schema, table} {
		if part != "" {
			qualified = append(qualified, part)
		}
	}
	d := Document{Kind: parentKind, ID: id, Name: table, QualifiedName: strings.Join(qualified, "."), SourceName: modelTitle, Tags: MetadataTags(tags), Reference: Reference{DBModelID: modelID, Schema: schema, Table: table}}
	if column != "" {
		d.Kind = "column"
		d.ID = id + "/" + column
		d.Name = column
		d.ParentID = id
		d.ParentName = table
		d.QualifiedName = strings.Join(append(qualified, column), ".")
		d.Reference.Column = column
	}
	return d
}

// EqualMetadata compares the entire uploaded projection, including navigation.
// No provider-controlled name/tag/source label survives an existence-only check.
func EqualMetadata(uploaded, canonical Document) bool {
	uploaded.Tags = MetadataTags(uploaded.Tags)
	canonical.Tags = MetadataTags(canonical.Tags)
	return reflect.DeepEqual(uploaded, canonical)
}
func RawTags(value any) []string {
	tags, ok := value.([]any)
	if !ok {
		return []string{}
	}
	out := []string{}
	for _, tag := range tags {
		if s, ok := tag.(string); ok {
			out = append(out, s)
		}
	}
	return MetadataTags(out)
}
func NamedDocumentJSON(kind, id string, body []byte, ref Reference) (Document, error) {
	raw, e := metadataObject(body)
	if e != nil {
		return Document{}, ErrDenied
	}
	title, e := metadataText(raw["title"], true)
	if e != nil {
		return Document{}, ErrDenied
	}
	tags, e := metadataTags(raw["tags"])
	if e != nil {
		return Document{}, ErrDenied
	}
	return NamedDocument(kind, id, title, tags, ref), nil
}

func documentKey(body []byte) string { h := sha256.Sum256(body); return hex.EncodeToString(h[:]) }

func metadataKey(d Document) string {
	b, _ := json.Marshal(struct {
		Kind, ID string
		Ref      Reference
	}{d.Kind, d.ID, d.Reference})
	return documentKey(b)
}
