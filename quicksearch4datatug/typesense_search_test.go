package quicksearch4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

var searchCollection = strings.Repeat("a", 64) + "_" + strings.Repeat("b", 32)
var searchPartition = strings.Repeat("c", 64)

func searchProviderWith(handler func(*http.Request) (*http.Response, error)) *Typesense {
	p, _ := NewTypesense(TypesenseOptions{Origin: "https://engine.test", APIKey: "key", SearchAPIKey: "search-key", CollectionPrefix: "datatug_project_", HTTPClient: &http.Client{Transport: roundTripFunc(handler)}})
	return p
}

// hitPage renders one engine page of `count` hits starting at the given offset.
func hitPage(found, offset, count int) string {
	hits := []string{}
	for i := offset; i < offset+count; i++ {
		d := ProviderDocument{Document: NamedDocument("table", fmt.Sprintf("T%d", i), fmt.Sprintf("T%d", i), []string{"sales"}, Reference{ObjectID: fmt.Sprintf("T%d", i)}), Partition: searchPartition, Generation: 3}
		d.Key = metadataKey(d.Document)
		raw, _ := json.Marshal(d)
		var object map[string]any
		_ = json.Unmarshal(raw, &object)
		object["objectId"], object["id"] = d.ID, d.Key
		encoded, _ := json.Marshal(map[string]any{"document": object, "text_match": 100 - i})
		hits = append(hits, string(encoded))
	}
	return fmt.Sprintf(`{"found":%d,"hits":[%s]}`, found, strings.Join(hits, ","))
}

func TestTypesenseSearchRequestShape(t *testing.T) {
	var seen *http.Request
	p := searchProviderWith(func(r *http.Request) (*http.Response, error) { seen = r; return response(200, hitPage(1, 0, 1)), nil })
	tag := TagKey("Sales")
	docs, e := p.Search(context.Background(), searchCollection, ProviderSearchRequest{Partition: searchPartition, Query: `custom' || id:=* "x"&filter_by=1`, Generation: 3, TagKeys: []string{tag}})
	if e != nil || len(docs) != 1 || docs[0].ID != "T0" || docs[0].Score != 100 {
		t.Fatal(docs, e)
	}
	if seen.Method != "GET" || seen.URL.Host != "engine.test" || seen.URL.Path != "/collections/datatug_project_"+searchCollection+"/documents/search" || seen.Header.Get("X-TYPESENSE-API-KEY") != "search-key" {
		t.Fatal(seen.URL)
	}
	q := seen.URL.Query()
	want := map[string]string{
		"query_by": "s_name,s_id,s_qualified,s_tags", "infix": "always,always,always,always", "prefix": "true", "num_typos": "1",
		"min_len_1typo": "4", "drop_tokens_threshold": "0", "prioritize_exact_match": "true", "per_page": "250", "page": "1",
		"filter_by":      "partition:=`" + searchPartition + "` && generation:=3 && tag_keys:=[" + tag + "]",
		"include_fields": searchFields,
		"q":              `custom' || id:=* "x"&filter_by=1`,
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Fatalf("%s=%q want %q", k, q.Get(k), v)
		}
	}
	if len(q) != len(want) {
		t.Fatal("unexpected parameters", q)
	}
	// User text is only ever a URL-encoded q value; filter_by stays server-derived.
	if strings.Contains(q.Get("filter_by"), "custom") || strings.Count(seen.URL.RawQuery, "filter_by=") != 1 {
		t.Fatal(seen.URL.RawQuery)
	}
}

func TestTypesenseSearchPaging(t *testing.T) {
	for _, found := range []int{0, 1, 250, 251, 1000} {
		t.Run(fmt.Sprint(found), func(t *testing.T) {
			pages := []string{}
			p := searchProviderWith(func(r *http.Request) (*http.Response, error) {
				page := 1
				_, _ = fmt.Sscan(r.URL.Query().Get("page"), &page)
				pages = append(pages, r.URL.Query().Get("page"))
				offset := (page - 1) * 250
				return response(200, hitPage(found, offset, min(250, found-offset))), nil
			})
			docs, e := p.Search(context.Background(), searchCollection, ProviderSearchRequest{Partition: searchPartition, Query: "t", Generation: 3})
			wantPages := max(1, (found+249)/250)
			if e != nil || len(docs) != found || len(pages) != wantPages {
				t.Fatal(e, len(docs), pages)
			}
		})
	}
}

func TestTypesenseSearchFailsClosed(t *testing.T) {
	req := ProviderSearchRequest{Partition: searchPartition, Query: "t", Generation: 3}
	ctx := context.Background()
	cases := map[string]func(*http.Request) (*http.Response, error){
		"found over cap": func(*http.Request) (*http.Response, error) { return response(200, hitPage(1001, 0, 250)), nil },
		"found changes": func(r *http.Request) (*http.Response, error) {
			if r.URL.Query().Get("page") == "1" {
				return response(200, hitPage(300, 0, 250)), nil
			}
			return response(200, hitPage(301, 250, 51)), nil
		},
		"short page":      func(*http.Request) (*http.Response, error) { return response(200, hitPage(300, 0, 100)), nil },
		"more than found": func(*http.Request) (*http.Response, error) { return response(200, hitPage(1, 0, 2)), nil },
		"engine error":    func(*http.Request) (*http.Response, error) { return response(500, `{}`), nil },
		"bad json":        func(*http.Request) (*http.Response, error) { return response(200, `nope`), nil },
		"transport":       func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF },
		"id mismatch": func(*http.Request) (*http.Response, error) {
			return response(200, strings.Replace(hitPage(1, 0, 1), `"id":"`, `"id":"x`, 1)), nil
		},
		"unknown field": func(*http.Request) (*http.Response, error) {
			return response(200, strings.Replace(hitPage(1, 0, 1), `"objectId"`, `"extra":1,"objectId"`, 1)), nil
		},
	}
	for name, handler := range cases {
		if _, e := searchProviderWith(handler).Search(ctx, searchCollection, req); e == nil {
			t.Fatal(name, "was not rejected")
		}
	}
	p := searchProviderWith(func(*http.Request) (*http.Response, error) { t.Fatal("request sent"); return nil, nil })
	for name, bad := range map[string]ProviderSearchRequest{
		"empty query":   {Partition: searchPartition, Generation: 1},
		"bad partition": {Partition: "x`|| true", Query: "q", Generation: 1},
		"bad tag key":   {Partition: searchPartition, Query: "q", Generation: 1, TagKeys: []string{"x] || [y"}},
	} {
		if _, e := p.Search(ctx, searchCollection, bad); e == nil {
			t.Fatal(name)
		}
	}
	if _, e := p.Search(ctx, "bad-collection", req); e == nil {
		t.Fatal("collection name")
	}
}

func TestTypesenseSchemaVersionTwoAndDocumentFields(t *testing.T) {
	var schema map[string]any
	var imported []byte
	p := searchProviderWith(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/collections") {
			_ = json.Unmarshal(b, &schema)
			return response(201, `{}`), nil
		}
		imported = b
		return response(200, "{\"success\":true}\n"), nil
	})
	d := ProviderDocument{Document: NamedDocument("table", "Dim_Customer", "Dim Customer", []string{"Sales", "ＶIP"}, Reference{ObjectID: "o"}), Partition: searchPartition, Generation: 3}
	d.QualifiedName = "dbo.DimCustomer"
	d.Key = metadataKey(d.Document)
	if e := p.Replace(context.Background(), searchCollection, []ProviderDocument{d}); e != nil {
		t.Fatal(e)
	}
	if schema["name"] != "datatug_project_"+searchCollection || schema["enable_nested_fields"] != true {
		t.Fatal(schema)
	}
	if fmt.Sprint(schema["token_separators"]) != "[_ . - /]" {
		t.Fatal(schema["token_separators"])
	}
	fields := map[string]map[string]any{}
	for _, f := range schema["fields"].([]any) {
		m := f.(map[string]any)
		fields[m["name"].(string)] = m
	}
	for _, name := range []string{"s_name", "s_id", "s_qualified", "s_tags"} {
		if fields[name]["infix"] != true || fields[name]["index"] != true {
			t.Fatal(name, fields[name])
		}
	}
	if fields["s_tags"]["type"] != "string[]" || fields["tag_keys"]["type"] != "string[]" || fields["generation"]["type"] != "int64" || fields["partition"]["index"] != true || fields["kind"]["index"] != true {
		t.Fatal(fields)
	}
	for _, name := range []string{"objectId", "key", "name", "qualifiedName", "sourceName", "parentId", "parentName", "tags", "reference"} {
		if fields[name]["index"] != false {
			t.Fatal(name, "must be stored only", fields[name])
		}
	}
	if len(fields) != 17 {
		t.Fatal("explicit schema drifted", len(fields))
	}
	var doc map[string]any
	if e := json.Unmarshal(imported, &doc); e != nil {
		t.Fatal(e, string(imported))
	}
	if doc["s_name"] != "dim customer" || doc["s_id"] != "dim_customer" || doc["s_qualified"] != "dbo.dimcustomer" || fmt.Sprint(doc["s_tags"]) != "[sales vip]" {
		t.Fatal(doc)
	}
	if fmt.Sprint(doc["tag_keys"]) != fmt.Sprint([]string{TagKey("sales"), TagKey("vip")}) || doc["id"] != d.Key || doc["objectId"] != "Dim_Customer" {
		t.Fatal(doc)
	}
	if TagKey("Sales") != TagKey(" sales ") || len(TagKey("x")) != 64 {
		t.Fatal("tag key not folded")
	}
}

func TestTypesenseReadStripsSearchFields(t *testing.T) {
	p := searchProviderWith(func(*http.Request) (*http.Response, error) {
		var page map[string]any
		_ = json.Unmarshal([]byte(hitPage(1, 0, 1)), &page)
		doc := page["hits"].([]any)[0].(map[string]any)["document"].(map[string]any)
		doc["s_name"], doc["s_id"], doc["s_qualified"], doc["s_tags"], doc["tag_keys"] = "x", "x", "", []string{}, []string{}
		raw, _ := json.Marshal(doc)
		return response(200, string(raw)), nil
	})
	docs, e := p.Read(context.Background(), searchCollection)
	if e != nil || len(docs) != 1 || docs[0].ID != "T0" {
		t.Fatal(docs, e)
	}
}

func TestTypesenseSearchUsesSearchOnlyKey(t *testing.T) {
	var key string
	p := searchProviderWith(func(r *http.Request) (*http.Response, error) {
		key = r.Header.Get("X-TYPESENSE-API-KEY")
		return response(200, hitPage(1, 0, 1)), nil
	})
	if _, e := p.Search(context.Background(), searchCollection, ProviderSearchRequest{Query: "t0", Partition: searchPartition, Generation: 3}); e != nil || key != "search-key" {
		t.Fatalf("search must use the search-only key: %q %v", key, e)
	}
}

func TestTypesenseSearchWithoutSearchKeyIsUnavailable(t *testing.T) {
	calls := 0
	p, _ := NewTypesense(TypesenseOptions{Origin: "https://engine.test", APIKey: "key", CollectionPrefix: "datatug_project_", HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return response(200, hitPage(1, 0, 1)), nil
	})}})
	if _, e := p.Search(context.Background(), searchCollection, ProviderSearchRequest{Query: "t0", Partition: searchPartition, Generation: 3}); e != ErrUnavailable || calls != 0 {
		t.Fatalf("missing search key must be unavailable without a provider call: %v %d", e, calls)
	}
}
