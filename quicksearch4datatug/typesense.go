package quicksearch4datatug

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// TypesenseOptions: APIKey is the scoped lifecycle credential (create, import,
// export, delete). SearchAPIKey is a separate search-only credential; without it
// Search is unavailable while lifecycle operations keep working.
type TypesenseOptions struct {
	Origin, APIKey, CollectionPrefix string
	SearchAPIKey                     string
	CredentialGeneration             string
	HTTPClient                       *http.Client
}
type Typesense struct {
	origin, key, prefix  string
	searchKey            string
	credentialGeneration string
	client               *http.Client
}

var prefixPattern = regexp.MustCompile(`^datatug_project_[a-z0-9_]*$`)
var collectionPattern = regexp.MustCompile(`^[a-f0-9]{64}_[a-f0-9]{32}$`)

func NewTypesense(o TypesenseOptions) (*Typesense, error) {
	u, e := url.Parse(o.Origin)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || o.APIKey == "" || !validText(o.CredentialGeneration, 128, false) || !prefixPattern.MatchString(o.CollectionPrefix) || strings.Contains(u.Path, "..") {
		return nil, ErrUnavailable
	}
	client := o.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: operationTimeout}
	}
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Typesense{origin: strings.TrimRight(o.Origin, "/"), key: o.APIKey, searchKey: o.SearchAPIKey, prefix: o.CollectionPrefix, credentialGeneration: o.CredentialGeneration, client: &copyClient}, nil
}
func (t *Typesense) name(collection string) (string, error) {
	if !collectionPattern.MatchString(collection) {
		return "", ErrInvalid
	}
	return t.prefix + collection, nil
}
func (t *Typesense) request(ctx context.Context, method, path string, body []byte) ([]byte, int, error) {
	return t.requestWithKey(ctx, t.key, method, path, body)
}
func (t *Typesense) requestWithKey(ctx context.Context, key, method, path string, body []byte) ([]byte, int, error) {
	if e := checkWriterFence(ctx); e != nil {
		return nil, 0, e
	}
	req, e := http.NewRequestWithContext(ctx, method, t.origin+path, bytes.NewReader(body))
	if e != nil {
		return nil, 0, ErrProvider
	}
	req.Header.Set("X-TYPESENSE-API-KEY", key)
	req.Header.Set("Content-Type", "application/json")
	resp, e := t.client.Do(req)
	if e != nil {
		return nil, 0, ErrProviderUnknown
	}
	defer func() { _ = resp.Body.Close() }()
	b, e := io.ReadAll(io.LimitReader(resp.Body, 4<<20+1))
	if e != nil || len(b) > 4<<20 {
		return nil, resp.StatusCode, ErrProviderUnknown
	}
	return b, resp.StatusCode, nil
}
func (t *Typesense) Replace(ctx context.Context, collection string, docs []ProviderDocument) error {
	name, e := t.name(collection)
	if e != nil || len(docs) > MaxDocuments {
		return ErrInvalid
	}
	schema, _ := json.Marshal(collectionSchema(name))
	_, code, e := t.request(ctx, http.MethodPost, "/collections", schema)
	if e != nil {
		return e
	}
	if code != http.StatusCreated {
		return ErrProvider
	}
	if len(docs) == 0 {
		return nil
	}
	var body bytes.Buffer
	for _, d := range docs {
		raw, _ := json.Marshal(d)
		var object map[string]any
		_ = json.Unmarshal(raw, &object)
		object["objectId"] = d.ID
		object["id"] = d.Key
		object["s_name"] = Fold(d.Name)
		object["s_id"] = Fold(d.ID)
		object["s_qualified"] = Fold(d.QualifiedName)
		object["s_tags"] = foldAll(d.Tags)
		object["tag_keys"] = tagKeys(d.Tags)
		encoded, _ := json.Marshal(object) // JSON-decoded values cannot fail re-encoding.
		body.Write(encoded)
		body.WriteByte('\n')
	}
	b, code, e := t.request(ctx, http.MethodPost, "/collections/"+name+"/documents/import?action=create", body.Bytes())
	if e != nil {
		return e
	}
	if code != http.StatusOK {
		return ErrProvider
	}
	scanner := bufio.NewScanner(bytes.NewReader(b))
	count := 0
	for scanner.Scan() {
		var result struct {
			Success bool `json:"success"`
		}
		if json.Unmarshal(scanner.Bytes(), &result) != nil || !result.Success {
			return ErrProvider
		}
		count++
	}
	if scanner.Err() != nil || count != len(docs) {
		return ErrProvider
	}
	return nil
}

// schemaVersion2 is the explicit collection schema. References are stored for typed
// navigation but never indexed; s_* hold Fold()-normalised searchable text.
func collectionSchema(name string) map[string]any {
	searchable := func(name, typ string, optional bool) map[string]any {
		f := map[string]any{"name": name, "type": typ, "index": true, "infix": true}
		if optional {
			f["optional"] = true
		}
		return f
	}
	stored := func(name, typ string) map[string]any {
		return map[string]any{"name": name, "type": typ, "index": false, "optional": true}
	}
	return map[string]any{
		"name": name, "enable_nested_fields": true,
		"token_separators": []string{"_", ".", "-", "/"},
		"fields": []map[string]any{
			{"name": "objectId", "type": "string", "index": false},
			{"name": "key", "type": "string", "index": false},
			{"name": "partition", "type": "string", "index": true},
			{"name": "generation", "type": "int64", "index": true},
			{"name": "kind", "type": "string", "index": true},
			searchable("s_name", "string", false),
			searchable("s_id", "string", false),
			searchable("s_qualified", "string", true),
			searchable("s_tags", "string[]", true),
			{"name": "tag_keys", "type": "string[]", "index": true, "optional": true},
			stored("name", "string"), stored("qualifiedName", "string"), stored("sourceName", "string"),
			stored("parentId", "string"), stored("parentName", "string"), stored("tags", "string[]"),
			{"name": "reference", "type": "object", "index": false, "optional": true},
		},
	}
}
func foldAll(values []string) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = Fold(v)
	}
	return out
}
func tagKeys(tags []string) []string {
	out := []string{}
	for _, tag := range tags {
		out = append(out, TagKey(tag))
	}
	return out
}

const searchPageSize = 250
const searchFields = "id,objectId,key,partition,generation,kind,name,qualifiedName,sourceName,parentId,parentName,tags,reference"

// searchParams carries only the folded query, an integer generation and tag hashes:
// no user text ever reaches filter_by.
func searchParams(req ProviderSearchRequest, page int) url.Values {
	filter := "partition:=`" + req.Partition + "` && generation:=" + strconv.FormatUint(req.Generation, 10)
	for _, k := range req.TagKeys {
		filter += " && tag_keys:=[" + k + "]"
	}
	return url.Values{
		"q": {req.Query}, "query_by": {"s_name,s_id,s_qualified,s_tags"},
		"infix": {"always,always,always,always"}, "prefix": {"true"},
		"num_typos": {"1"}, "min_len_1typo": {"4"}, "drop_tokens_threshold": {"0"},
		"prioritize_exact_match": {"true"}, "filter_by": {filter},
		"include_fields": {searchFields}, "per_page": {strconv.Itoa(searchPageSize)},
		"page": {strconv.Itoa(page)},
	}
}

// Search pages sequentially so a same-name group is never split, failing closed when the
// total exceeds the document cap or changes between pages.
func (t *Typesense) Search(ctx context.Context, collection string, req ProviderSearchRequest) ([]ProviderDocument, error) {
	name, e := t.name(collection)
	if e != nil {
		return nil, e
	}
	if req.Query == "" || !partitionPattern.MatchString(req.Partition) || len(req.TagKeys) > 32 {
		return nil, ErrInvalid
	}
	if t.searchKey == "" {
		return nil, ErrUnavailable
	}
	for _, k := range req.TagKeys {
		if !tagKeyPattern.MatchString(k) {
			return nil, ErrInvalid
		}
	}
	docs := []ProviderDocument{}
	found := -1
	for page := 1; ; page++ {
		b, code, e := t.requestWithKey(ctx, t.searchKey, http.MethodGet, "/collections/"+name+"/documents/search?"+searchParams(req, page).Encode(), nil)
		if e != nil || code != http.StatusOK {
			return nil, ErrProvider
		}
		var body struct {
			Found int `json:"found"`
			Hits  []struct {
				Document  map[string]json.RawMessage `json:"document"`
				TextMatch int64                      `json:"text_match"`
			} `json:"hits"`
		}
		if json.Unmarshal(b, &body) != nil || body.Found < 0 || body.Found > MaxDocuments || found >= 0 && body.Found != found || len(body.Hits) > searchPageSize {
			return nil, ErrProvider
		}
		found = body.Found
		for _, hit := range body.Hits {
			d, e := decodeEngineDocument(hit.Document)
			if e != nil {
				return nil, e
			}
			d.Score = hit.TextMatch
			docs = append(docs, d)
		}
		if len(docs) > found || len(docs) < found && len(body.Hits) < searchPageSize {
			return nil, ErrProvider
		}
		if len(docs) == found {
			return docs, nil
		}
	}
}

var partitionPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var tagKeyPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

// decodeEngineDocument maps the engine id/objectId pair back exactly as stored and
// requires the engine id to equal the metadata key.
func decodeEngineDocument(raw map[string]json.RawMessage) (ProviderDocument, error) {
	var d ProviderDocument
	var engineID, key string
	if json.Unmarshal(raw["id"], &engineID) != nil || json.Unmarshal(raw["key"], &key) != nil || engineID != key {
		return d, ErrProvider
	}
	raw["id"] = raw["objectId"]
	delete(raw, "objectId")
	body, _ := json.Marshal(raw)
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&d) != nil {
		return d, ErrProvider
	}
	return d, nil
}

// Read exports the bounded collection. Maintenance and migration only: Search and
// Status never call it.
func (t *Typesense) Read(ctx context.Context, collection string) ([]ProviderDocument, error) {
	name, e := t.name(collection)
	if e != nil {
		return nil, e
	}
	b, code, e := t.request(ctx, http.MethodGet, "/collections/"+name+"/documents/export", nil)
	if e != nil || code != http.StatusOK {
		return nil, ErrProvider
	}
	docs := []ProviderDocument{}
	scanner := bufio.NewScanner(bytes.NewReader(b))
	scanner.Buffer(make([]byte, 4096), 64<<10)
	for scanner.Scan() {
		var raw map[string]json.RawMessage
		if json.Unmarshal(scanner.Bytes(), &raw) != nil {
			return nil, ErrProvider
		}
		// The export carries the search-only fields too; they are not part of the document.
		for _, f := range []string{"s_name", "s_id", "s_qualified", "s_tags", "tag_keys"} {
			delete(raw, f)
		}
		d, e := decodeEngineDocument(raw)
		if e != nil {
			return nil, e
		}
		docs = append(docs, d)
		if len(docs) > MaxDocuments {
			return nil, ErrProvider
		}
	}
	if scanner.Err() != nil {
		return nil, ErrProvider
	}
	return docs, nil
}
func (t *Typesense) Delete(ctx context.Context, collection string) error {
	name, e := t.name(collection)
	if e != nil {
		return e
	}
	_, code, e := t.request(ctx, http.MethodDelete, "/collections/"+name, nil)
	if e != nil || code != http.StatusOK && code != http.StatusNotFound {
		return ErrProvider
	}
	return nil
}

func (t *Typesense) CredentialGeneration() string { return t.credentialGeneration }
