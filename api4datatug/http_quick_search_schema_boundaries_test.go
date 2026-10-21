package api4datatug

import (
	"encoding/json"
	"errors"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"os"
	"strings"
	"testing"
)

func TestQuickSearchRealChinookAndFrontendSchemaMetadata(t *testing.T) {
	// Public source: datatug/datatug-demo-projects, demo-project-1/dbmodels/chinook/main/tables/Customer/main.Customer.columns.json.
	// The fixture is copied verbatim; execution metadata must never enter the projection.
	body, err := os.ReadFile("testdata/quicksearch/chinook-customer.columns.json")
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) ([]byte, error) {
		if path == "dbmodels/chinook/main/tables/Customer/main.Customer.columns.json" {
			return body, nil
		}
		return nil, errors.New("missing")
	}
	for _, column := range []string{"", "CustomerId", "FirstName"} {
		d := qs.SchemaDocument("chinook", "", "main", "Customer", column, "table", nil)
		if e := admitGitHubSchema(read, d); e != nil {
			t.Fatalf("real public schema %s: %v", column, e)
		}
		d.SourceName = "fabricated"
		if admitGitHubSchema(read, d) == nil {
			t.Fatal("fabricated source label admitted")
		}
	}
	// IDbModelFull uses lowercase schemas/tables and capital Columns, as in the frontend pure projector.
	model := []byte(`{"id":"chinook","title":"Chinook","schemas":[null,{"id":"main","tables":[null,{"name":"Customer","tags":["CRM"],"Columns":[null,{"name":"CustomerId","tags":["key"],"sql":"secret"}]}],"views":[{"name":"CustomerView","Columns":[{"name":"CustomerId"}]}]}]}`)
	for _, tc := range []struct {
		table, column, kind string
		tags                []string
	}{{"Customer", "", "table", []string{"CRM"}}, {"Customer", "CustomerId", "table", []string{"key"}}, {"CustomerView", "CustomerId", "view", nil}} {
		d := qs.SchemaDocument("chinook", "Chinook", "main", tc.table, tc.column, tc.kind, tc.tags)
		got, e := schemaMetadataDocument(model, d, tc.kind)
		if e != nil || !qs.EqualMetadata(d, got) {
			t.Fatalf("frontend projection mismatch: %+v %v", got, e)
		}
		raw, _ := json.Marshal(got)
		if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), `"sql"`) {
			t.Fatal("execution data escaped")
		}
	}
	for _, raw := range []string{`{`, `{"id":"other"}`, `{"schemas":[{"id":"other"}]}`, `{"schemas":[{"id":"main","tables":[{"name":"other"}]}]}`, `{"schemas":[{"id":"main","tables":[{"name":"Customer","Columns":[]}]}]}`} {
		d := qs.SchemaDocument("chinook", "", "main", "Customer", "CustomerId", "table", nil)
		if _, e := schemaMetadataDocument([]byte(raw), d, "table"); e == nil {
			t.Fatalf("invalid source admitted: %s", raw)
		}
	}
}

func TestQuickSearchSchemaSourceLayoutsAndInvalidMetadata(t *testing.T) {
	missing := errors.New("missing")
	d := qs.SchemaDocument("model", "", "main", "Customers", "", "table", nil)
	for _, tc := range []struct {
		path, body string
		ok         bool
	}{
		{"dbmodels/model.dbmodel.json", `{"id":"model","schemas":[{"id":"main","tables":[{"name":"Customers"}]}]}`, true},
		{"dbmodels/model/model.dbmodel.json", `{"schemas":[{"id":"main","tables":[{"name":"Customers"}]}]}`, true},
		{"dbmodels/model.dbmodel.json", `{`, false},
		{"dbmodels/model/main/tables/Customers/main.Customers.columns.json", `{`, false},
		{"dbmodels/model/main/tables/Customers/main.Customers.columns.json", `{"columns":{}}`, false},
		{"", ``, false},
	} {
		read := func(p string) ([]byte, error) {
			if p == tc.path {
				return []byte(tc.body), nil
			}
			return nil, missing
		}
		if got := admitGitHubSchema(read, d) == nil; got != tc.ok {
			t.Fatalf("layout %s: %v", tc.path, got)
		}
	}
	for _, change := range []func(*qs.Document){func(d *qs.Document) { d.Reference.Table = ".." }, func(d *qs.Document) { d.Reference.DBModelID = "" }, func(d *qs.Document) { d.Reference.Schema = "a/b" }, func(d *qs.Document) { d.Kind = "column"; d.ID = "wrong" }} {
		bad := d
		change(&bad)
		if admitGitHubSchema(func(string) ([]byte, error) { return nil, missing }, bad) == nil {
			t.Fatal("invalid locator admitted")
		}
	}
	col := qs.SchemaDocument("model", "", "main", "Customers", "id", "view", nil)
	if admitGitHubSchema(func(string) ([]byte, error) { return []byte(`{"columns":[null,{"name":"other"}]}`), nil }, col) == nil {
		t.Fatal("missing column admitted")
	}
	for _, tc := range []struct {
		v    any
		name string
		ok   bool
	}{{[]any{"tag"}, "tag", true}, {[]any{map[string]any{"name": "tag"}}, "tag", true}, {[]any{map[string]any{"id": "tag"}}, "tag", true}, {[]any{"other", nil}, "tag", false}, {map[string]any{"tag": nil}, "tag", true}, {nil, "tag", false}} {
		if currentTagExists(tc.v, tc.name) != tc.ok {
			t.Fatalf("tag catalog: %#v", tc)
		}
	}
}
