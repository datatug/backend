package quicksearch4datatug

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"sort"
	"strings"
)

// Metadata decoding rejects ambiguous case aliases and copies only identifiers and tags.
func metadataObject(body []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, e := decoder.Token()
	if e != nil || token != json.Delim('{') {
		return nil, ErrInvalid
	}
	out := map[string]json.RawMessage{}
	for decoder.More() {
		token, e := decoder.Token()
		if e != nil {
			return nil, ErrInvalid
		}
		key := strings.ToLower(token.(string))
		if _, exists := out[key]; exists {
			return nil, ErrInvalid
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, ErrInvalid
		}
		out[key] = value
	}
	if _, e := decoder.Token(); e != nil {
		return nil, ErrInvalid
	}
	if _, e := decoder.Token(); e != io.EOF {
		return nil, ErrInvalid
	}
	return out, nil
}
func metadataArray(raw json.RawMessage, optional bool) ([]json.RawMessage, error) {
	if len(raw) == 0 && optional {
		return nil, nil
	}
	var values []json.RawMessage
	if string(raw) == "null" || json.Unmarshal(raw, &values) != nil {
		return nil, ErrInvalid
	}
	return values, nil
}
func metadataText(raw json.RawMessage, optional bool) (string, error) {
	if len(raw) == 0 && optional {
		return "", nil
	}
	var value string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", ErrInvalid
	}
	return value, nil
}
func metadataTags(raw json.RawMessage) ([]string, error) {
	values, e := metadataArray(raw, true)
	if e != nil {
		return nil, e
	}
	tags := []string{}
	for _, raw := range values {
		value, e := metadataText(raw, false)
		if e != nil {
			return nil, e
		}
		tags = append(tags, value)
	}
	return MetadataTags(tags), nil
}
func schemaColumns(raw json.RawMessage, optional bool) ([]struct {
	Name string
	Tags []string
}, error) {
	values, e := metadataArray(raw, optional)
	if e != nil {
		return nil, e
	}
	out := []struct {
		Name string
		Tags []string
	}{}
	seen := map[string]bool{}
	for _, value := range values {
		object, e := metadataObject(value)
		if e != nil {
			return nil, e
		}
		name, e := metadataText(object["name"], false)
		if e != nil || name == "" || seen[name] {
			return nil, ErrInvalid
		}
		seen[name] = true
		tags, e := metadataTags(object["tags"])
		if e != nil {
			return nil, e
		}
		out = append(out, struct {
			Name string
			Tags []string
		}{name, tags})
	}
	return out, nil
}
func inlineSchemaDocuments(model string, body []byte) ([]Document, []string, bool, error) {
	raw, e := metadataObject(body)
	if e != nil {
		return nil, nil, false, e
	}
	id, e := metadataText(raw["id"], true)
	if e != nil || id != "" && id != model {
		return nil, nil, false, ErrInvalid
	}
	title, e := metadataText(raw["title"], true)
	if e != nil {
		return nil, nil, false, e
	}
	if _, ok := raw["schemas"]; !ok {
		return nil, nil, false, nil
	}
	schemas, e := metadataArray(raw["schemas"], false)
	if e != nil {
		return nil, nil, false, e
	}
	docs := []Document{}
	ids := []string{}
	seen := map[string]bool{}
	for _, value := range schemas {
		schema, e := metadataObject(value)
		if e != nil {
			return nil, nil, false, e
		}
		name, e := metadataText(schema["id"], false)
		if e != nil || seen[name] {
			return nil, nil, false, ErrInvalid
		}
		seen[name] = true
		ids = append(ids, name)
		for _, category := range []string{"tables", "views"} {
			tables, e := metadataArray(schema[category], true)
			if e != nil {
				return nil, nil, false, e
			}
			kind := "table"
			if category == "views" {
				kind = "view"
			}
			tableNames := map[string]bool{}
			for _, value := range tables {
				table, e := metadataObject(value)
				if e != nil {
					return nil, nil, false, e
				}
				tableName, e := metadataText(table["name"], false)
				if e != nil || tableName == "" || tableNames[tableName] {
					return nil, nil, false, ErrInvalid
				}
				tableNames[tableName] = true
				tags, e := metadataTags(table["tags"])
				if e != nil {
					return nil, nil, false, e
				}
				docs = append(docs, SchemaDocument(model, title, name, tableName, "", kind, tags))
				columns, e := schemaColumns(table["columns"], true)
				if e != nil {
					return nil, nil, false, e
				}
				for _, column := range columns {
					docs = append(docs, SchemaDocument(model, title, name, tableName, column.Name, kind, column.Tags))
				}
			}
		}
	}
	return docs, ids, true, nil
}
func SplitSchemaDocuments(model, schema, table, kind string, body []byte) ([]Document, error) {
	raw, e := metadataObject(body)
	if e != nil {
		return nil, e
	}
	tags, e := metadataTags(raw["tags"])
	if e != nil {
		return nil, e
	}
	columns, e := schemaColumns(raw["columns"], false)
	if e != nil {
		return nil, e
	}
	docs := []Document{SchemaDocument(model, "", schema, table, "", kind, tags)}
	for _, column := range columns {
		docs = append(docs, SchemaDocument(model, "", schema, table, column.Name, kind, column.Tags))
	}
	return docs, nil
}
func schemaSetsEqual(a, b []Document, normalizeSource bool) bool {
	a = append([]Document{}, a...)
	b = append([]Document{}, b...)
	if normalizeSource {
		for i := range a {
			a[i].SourceName = a[i].Reference.DBModelID
		}
		for i := range b {
			b[i].SourceName = b[i].Reference.DBModelID
		}
	}
	sort.Slice(a, func(i, j int) bool { return a[i].ID < a[j].ID })
	sort.Slice(b, func(i, j int) bool { return b[i].ID < b[j].ID })
	return reflect.DeepEqual(a, b)
}

// IsSchemaMetadataPath selects exactly supported model descriptors and split
// columns wrappers, excluding DDL and unrelated model files.
func IsSchemaMetadataPath(file string) bool {
	if !strings.HasPrefix(file, "dbmodels/") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(file, "dbmodels/"), "/")
	if len(parts) == 1 {
		return strings.HasSuffix(parts[0], ".dbmodel.json") && validSchemaModelID(strings.TrimSuffix(parts[0], ".dbmodel.json"))
	}
	if len(parts) == 2 {
		return validSchemaModelID(parts[0]) && file == schemaDescriptorPaths(parts[0])[1]
	}
	return len(parts) == 5 && validSchemaModelID(parts[0]) && (parts[2] == "tables" || parts[2] == "views") && file == schemaColumnsFile(parts[0], parts[1], parts[3], parts[2])
}

func validSchemaModelID(id string) bool { return id != "" && id != "." && id != ".." }

func schemaDescriptorPaths(model string) []string {
	return []string{"dbmodels/" + model + ".dbmodel.json", "dbmodels/" + model + "/" + model + ".dbmodel.json"}
}
func schemaColumnsFile(model, schema, table, collection string) string {
	return "dbmodels/" + model + "/" + schema + "/" + collection + "/" + table + "/" + schema + "." + table + ".columns.json"
}

// SchemaInventory consumes an already complete, pinned project file inventory.
func SchemaInventory(paths []string, read func(string) ([]byte, error)) ([]Document, error) {
	type candidate struct {
		inline       [][]Document
		schemaIDs    [][]string
		split        []Document
		splitSchemas map[string]bool
		descriptor   bool
	}
	models := map[string]*candidate{}
	files := map[string]bool{}
	get := func(id string) *candidate {
		v := models[id]
		if v == nil {
			v = &candidate{splitSchemas: map[string]bool{}}
			models[id] = v
		}
		return v
	}
	for _, path := range paths {
		files[path] = true
		if !strings.HasPrefix(path, "dbmodels/") {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(path, "dbmodels/"), "/")
		if len(parts) == 1 && strings.HasSuffix(parts[0], ".dbmodel.json") {
			get(strings.TrimSuffix(parts[0], ".dbmodel.json"))
		}
		if len(parts) > 1 {
			get(parts[0])
		}
	}
	ids := []string{}
	for id := range models {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := []Document{}
	for _, id := range ids {
		value := models[id]
		if !validSchemaModelID(id) {
			return nil, ErrInvalid
		}
		for _, path := range schemaDescriptorPaths(id) {
			if !files[path] {
				continue
			}
			body, e := read(path)
			if e != nil {
				return nil, e
			}
			docs, schemas, present, e := inlineSchemaDocuments(id, body)
			if e != nil {
				return nil, e
			}
			if present {
				value.inline = append(value.inline, docs)
				value.schemaIDs = append(value.schemaIDs, schemas)
			} else {
				value.descriptor = true
			}
		}
		prefix := "dbmodels/" + id + "/"
		tables := map[string]bool{}
		for _, path := range paths {
			if !strings.HasPrefix(path, prefix) {
				continue
			}
			parts := strings.Split(strings.TrimPrefix(path, prefix), "/")
			if len(parts) < 2 {
				if strings.HasSuffix(parts[0], ".dbmodel.json") && parts[0] != id+".dbmodel.json" {
					return nil, ErrInvalid
				}
				continue
			}
			if parts[1] != "tables" && parts[1] != "views" {
				return nil, ErrInvalid
			}
			if len(parts) == 2 || len(parts) == 3 && parts[2] != ".gitkeep" {
				return nil, ErrInvalid
			}
			value.splitSchemas[parts[0]] = true
			if len(parts) >= 4 {
				tables[strings.Join(parts[:3], "/")] = true
			}
		}
		tableIDs := []string{}
		for key := range tables {
			tableIDs = append(tableIDs, key)
		}
		sort.Strings(tableIDs)
		for _, key := range tableIDs {
			parts := strings.Split(key, "/")
			path := schemaColumnsFile(id, parts[0], parts[2], parts[1])
			if !files[path] {
				return nil, ErrInvalid
			}
			body, e := read(path)
			if e != nil {
				return nil, e
			}
			kind := "table"
			if parts[1] == "views" {
				kind = "view"
			}
			docs, e := SplitSchemaDocuments(id, parts[0], parts[2], kind, body)
			if e != nil {
				return nil, e
			}
			value.split = append(value.split, docs...)
		}
		hasSplit := len(value.splitSchemas) > 0
		if value.descriptor && !hasSplit || !hasSplit && len(value.inline) == 0 {
			return nil, ErrInvalid
		}
		chosen := value.split
		schemas := []string{}
		for name := range value.splitSchemas {
			schemas = append(schemas, name)
		}
		if !hasSplit {
			chosen = value.inline[0]
			schemas = value.schemaIDs[0]
		}
		sort.Strings(schemas)
		for i, inline := range value.inline {
			other := append([]string{}, value.schemaIDs[i]...)
			sort.Strings(other)
			if !reflect.DeepEqual(schemas, other) || !schemaSetsEqual(chosen, inline, hasSplit) {
				return nil, ErrInvalid
			}
		}
		for _, d := range chosen {
			if d.Validate() != nil || !validSchemaReference(d.Reference) {
				return nil, ErrInvalid
			}
		}
		out = append(out, chosen...)
		if len(out) > MaxDocuments {
			return nil, ErrCapacity
		}
	}
	return out, nil
}

// SchemaDocumentFromSource is shared by current-source per-item admission.
func SchemaDocumentFromSource(read func(string) ([]byte, error), d Document) (Document, error) {
	r := d.Reference
	if !validSchemaReference(r) {
		return Document{}, ErrDenied
	}
	if r.DBModelID == "" || r.Table == "" {
		return Document{}, ErrDenied
	}
	kind := d.Kind
	if kind == "column" {
		prefix := r.DBModelID + "/" + r.Schema + "/"
		if strings.HasPrefix(d.ID, prefix+"table/") {
			kind = "table"
		} else if strings.HasPrefix(d.ID, prefix+"view/") {
			kind = "view"
		} else {
			return Document{}, ErrDenied
		}
	}
	category := "tables"
	if kind == "view" {
		category = "views"
	}
	path := "dbmodels/" + r.DBModelID + "/" + r.Schema + "/" + category + "/" + r.Table + "/" + r.Schema + "." + r.Table + ".columns.json"
	if body, e := read(path); e == nil {
		docs, e := SplitSchemaDocuments(r.DBModelID, r.Schema, r.Table, kind, body)
		if e != nil {
			return Document{}, e
		}
		for _, doc := range docs {
			if doc.ID == d.ID {
				return doc, nil
			}
		}
		return Document{}, ErrDenied
	}
	for _, path := range []string{"dbmodels/" + r.DBModelID + ".dbmodel.json", "dbmodels/" + r.DBModelID + "/" + r.DBModelID + ".dbmodel.json"} {
		body, e := read(path)
		if e != nil {
			continue
		}
		doc, e := InlineSchemaDocument(body, d)
		if e == nil && EqualMetadata(doc, d) {
			return doc, nil
		}
	}
	return Document{}, ErrDenied
}
func InlineSchemaDocument(body []byte, d Document) (Document, error) {
	docs, _, _, e := inlineSchemaDocuments(d.Reference.DBModelID, body)
	if e != nil {
		return Document{}, e
	}
	for _, doc := range docs {
		if doc.ID == d.ID {
			return doc, nil
		}
	}
	return Document{}, ErrDenied
}

func validSchemaReference(r Reference) bool {
	for _, part := range []string{r.DBModelID, r.Schema, r.Table, r.Column} {
		if strings.ContainsAny(part, "/\\") || part == "." || part == ".." {
			return false
		}
	}
	return true
}
