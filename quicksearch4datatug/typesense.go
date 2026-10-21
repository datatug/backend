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
	"strings"
)

type TypesenseOptions struct {
	Origin, APIKey, CollectionPrefix string
	CredentialGeneration             string
	HTTPClient                       *http.Client
}
type Typesense struct {
	origin, key, prefix  string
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
	return &Typesense{origin: strings.TrimRight(o.Origin, "/"), key: o.APIKey, prefix: o.CollectionPrefix, credentialGeneration: o.CredentialGeneration, client: &copyClient}, nil
}
func (t *Typesense) name(collection string) (string, error) {
	if !collectionPattern.MatchString(collection) {
		return "", ErrInvalid
	}
	return t.prefix + collection, nil
}
func (t *Typesense) request(ctx context.Context, method, path string, body []byte) ([]byte, int, error) {
	if e := checkWriterFence(ctx); e != nil {
		return nil, 0, e
	}
	req, e := http.NewRequestWithContext(ctx, method, t.origin+path, bytes.NewReader(body))
	if e != nil {
		return nil, 0, ErrProvider
	}
	req.Header.Set("X-TYPESENSE-API-KEY", t.key)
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
	// References are retained for backend admission/navigation, never searched
	// by the engine. Other metadata fields remain stored without dynamic schema
	// inference; the bounded export is filtered only after current admission.
	schema, _ := json.Marshal(map[string]any{
		"name": name, "enable_nested_fields": true,
		"fields": []map[string]any{{"name": "reference", "type": "object", "index": false, "optional": true}},
	})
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

// Read exports the bounded collection, preventing provider pagination from splitting
// same-name groups and ensuring totals/tags are derived solely after admission.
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
		var d ProviderDocument
		var raw map[string]json.RawMessage
		if json.Unmarshal(scanner.Bytes(), &raw) != nil {
			return nil, ErrProvider
		}
		var engineID, key string
		if json.Unmarshal(raw["id"], &engineID) != nil || json.Unmarshal(raw["key"], &key) != nil || engineID != key {
			return nil, ErrProvider
		}
		raw["id"] = raw["objectId"]
		delete(raw, "objectId")
		body, _ := json.Marshal(raw)
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&d) != nil {
			return nil, ErrProvider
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
