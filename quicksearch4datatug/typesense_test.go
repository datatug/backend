package quicksearch4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}
func TestQuickSearchTypesenseOriginAndPartialImport(t *testing.T) {
	for _, origin := range []string{"http://engine.test", "https://user:pass@engine.test", "https://engine.test/?key=x", "https://engine.test/#x"} {
		if _, e := NewTypesense(TypesenseOptions{Origin: origin, APIKey: "key", CollectionPrefix: "datatug_project_"}); e == nil {
			t.Fatal(origin)
		}
	}
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host != "engine.test" || !strings.HasPrefix(r.URL.Path, "/quick/collections") || r.Header.Get("X-TYPESENSE-API-KEY") != "scoped-key" {
			t.Fatal(r.URL)
		}
		if calls == 1 {
			return response(201, `{}`), nil
		}
		return response(200, "{\"success\":true}\n{\"success\":false,\"error\":\"secret\"}"), nil
	})}
	provider, e := NewTypesense(TypesenseOptions{Origin: "https://engine.test/quick/", APIKey: "scoped-key", CollectionPrefix: "datatug_project_", HTTPClient: client})
	if e != nil {
		t.Fatal(e)
	}
	docs := []ProviderDocument{{Document: snapshot("Customers").Documents[0], Key: "one"}, {Document: snapshot("Orders").Documents[0], Key: "two"}}
	if e = provider.Replace(context.Background(), strings.Repeat("a", 64)+"_"+strings.Repeat("b", 32), docs); e != ErrProvider || calls != 2 {
		t.Fatal(e, calls)
	}
}
func TestQuickSearchTypesenseRoundtripPreservesDistinctObjectIDs(t *testing.T) {
	var imported string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "import") {
			b, _ := io.ReadAll(r.Body)
			imported = string(b)
			return response(200, "{\"success\":true}\n"), nil
		}
		if strings.Contains(r.URL.Path, "export") {
			return response(200, imported), nil
		}
		var schema struct {
			Nested bool `json:"enable_nested_fields"`
			Fields []struct {
				Name, Type string
				Index      bool
				Optional   bool
			}
		}
		if json.NewDecoder(r.Body).Decode(&schema) != nil || !schema.Nested {
			t.Fatalf("unsafe schema: %+v", schema)
		}
		for _, f := range schema.Fields {
			if f.Name == "reference" && (f.Type != "object" || f.Index || !f.Optional) {
				t.Fatalf("unsafe reference schema: %+v", schema)
			}
		}
		return response(201, `{}`), nil
	})}
	provider, _ := NewTypesense(TypesenseOptions{Origin: "https://engine.test/quick", APIKey: "key", CollectionPrefix: "datatug_project_", HTTPClient: client})
	collection := strings.Repeat("a", 64) + "_" + strings.Repeat("b", 32)
	d := ProviderDocument{Document: snapshot("Customers").Documents[0], Key: "unique-provider-key", Partition: "partition", Generation: 1}
	if e := provider.Replace(context.Background(), collection, []ProviderDocument{d}); e != nil {
		t.Fatal(e)
	}
	docs, e := provider.Read(context.Background(), collection)
	if e != nil || len(docs) != 1 || docs[0].ID != "Customers" || docs[0].Key != d.Key || !reflect.DeepEqual(docs[0].Reference, d.Reference) {
		t.Fatal(docs, e)
	}
}
func TestQuickSearchPublicGitHubFreshVisibilityAndFixedHost(t *testing.T) {
	private := false
	manifest := base64.StdEncoding.EncodeToString([]byte(`{"id":"project"}`))
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" {
			t.Fatal(r.URL)
		}
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			return response(200, fmt.Sprintf(`{"id":9,"name":"repo","default_branch":"main","owner":{"id":5,"login":"owner"},"private":%t,"visibility":"public"}`, private)), nil
		}
		body, _ := json.Marshal(map[string]any{"type": "file", "encoding": "base64", "content": manifest, "size": 16})
		return response(200, string(body)), nil
	})}
	verifier := NewPublicGitHubVerifier(client)
	if _, e := verifier.Resolve(context.Background(), "owner", "repo", "datatug", "main"); e != nil {
		t.Fatal(e)
	}
	resolved, e := verifier.Resolve(context.Background(), "owner", "repo", "datatug", "HEAD")
	if e != nil || resolved.Branch != "main" {
		t.Fatal("HEAD was not canonicalized", resolved, e)
	}
	private = true
	if _, e := verifier.Resolve(context.Background(), "owner", "repo", "datatug", "main"); e == nil {
		t.Fatal("old public visibility reused")
	}
	if _, e := verifier.Resolve(context.Background(), "evil/host", "repo", "datatug", "main"); e == nil {
		t.Fatal("host injection admitted")
	}
}
