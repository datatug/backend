package quicksearch4datatug

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestCanonicalSchemaInventoryLayoutsAndAmbiguity(t *testing.T) {
	inline := `{"id":"m","title":" Model ","schemas":[{"id":"dbo","tables":[{"name":"Customers","tags":["CRM"],"Columns":[{"name":"ID","tags":["key"],"sql":"never copy"}]}],"views":[]}]}`
	split := `{"tags":["CRM"],"columns":[{"name":"ID","tags":["key"]}]}`
	for _, files := range []map[string]string{
		{"dbmodels/m.dbmodel.json": inline},
		{"dbmodels/m/m.dbmodel.json": inline},
		{"dbmodels/m.dbmodel.json": inline, "dbmodels/m/m.dbmodel.json": inline},
		{"dbmodels/m.dbmodel.json": inline, "dbmodels/m/dbo/tables/Customers/dbo.Customers.columns.json": split, "dbmodels/m/dbo/views/.gitkeep": ""},
		{"dbmodels/m/m.dbmodel.json": `{"id":"m"}`, "dbmodels/m/dbo/tables/Customers/dbo.Customers.columns.json": split},
		{"dbmodels/m.dbmodel.json": `{"schemas":[]}`},
		{},
	} {
		paths := []string{}
		for p := range files {
			paths = append(paths, p)
		}
		docs, e := SchemaInventory(paths, func(p string) ([]byte, error) { return []byte(files[p]), nil })
		if e != nil {
			t.Fatalf("%v: %v", files, e)
		}
		if strings.Contains(strings.Join(func() []string {
			out := []string{}
			for _, d := range docs {
				out = append(out, d.Name, d.SourceName)
			}
			return out
		}(), " "), "never copy") {
			t.Fatal("execution data copied")
		}
	}
	for _, files := range []map[string]string{
		{"dbmodels/m.dbmodel.json": `{"schemas":null}`},
		{"dbmodels/m/m.dbmodel.json": `{}`},
		{"dbmodels/m/dbo/tables/X/other.json": `{}`},
		{"dbmodels/m/dbo/unknown/X/x.json": `{}`},
		{"dbmodels/m.dbmodel.json": inline, "dbmodels/m/m.dbmodel.json": strings.ReplaceAll(inline, " Model ", "Other")},
		{"dbmodels/m.dbmodel.json": inline, "dbmodels/m/dbo/tables/Customers/dbo.Customers.columns.json": `{"columns":[]}`},
		{"dbmodels/.dbmodel.json": `{}`},
	} {
		paths := []string{}
		for p := range files {
			paths = append(paths, p)
		}
		if _, e := SchemaInventory(paths, func(p string) ([]byte, error) { return []byte(files[p]), nil }); e == nil {
			t.Fatal("ambiguous/missing inventory", files)
		}
	}
	_, e := SchemaInventory([]string{"dbmodels/m.dbmodel.json"}, func(string) ([]byte, error) { return nil, ErrUnavailable })
	if !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
	for _, body := range []string{`null`, `{`, `{"id":"m","ID":"m"}`, `{"id":"m","id":"m"}`, `{"id":null}`, `{"title":1}`, `{"schemas":{}}`, `{"schemas":[null]}`, `{"schemas":[{"id":null}]}`, `{"schemas":[{"id":"dbo"},{"id":"dbo"}]}`, `{"schemas":[{"id":"dbo","tables":{}}]}`, `{"schemas":[{"id":"dbo","tables":[null]}]}`, `{"schemas":[{"id":"dbo","tables":[{"name":null}]}]}`, `{"schemas":[{"id":"dbo","tables":[{"name":"X","tags":[4]}]}]}`, `{"schemas":[{"id":"dbo","tables":[{"name":"X","columns":[null]}]}]}`, `{"schemas":[{"id":"dbo","tables":[{"name":"X","columns":[{"name":"I"},{"name":"I"}]}]}]}`, `{"schemas":[{"id":"dbo","tables":[{"name":"X"},{"name":"X"}]}]}`} {
		if _, _, _, e := inlineSchemaDocuments("m", []byte(body)); e == nil {
			t.Fatalf("malformed model accepted: %s", body)
		}
	}
	for _, body := range []string{`{`, `{"columns":null}`, `{"tags":null,"columns":[]}`, `{"columns":[{"name":"I","tags":[1]}]}`} {
		if _, e := SplitSchemaDocuments("m", "dbo", "X", "table", []byte(body)); e == nil {
			t.Fatal(body)
		}
	}
}
func TestMetadataDecoderRejectsTruncatedOrTrailingJSON(t *testing.T) {
	for _, body := range []string{`{"a":}`, `{"a":1`, `{} {}`, `{"a":1,3}`} {
		if _, e := metadataObject([]byte(body)); e == nil {
			t.Fatal(body)
		}
	}
	if _, e := NamedDocumentJSON("query", "q", []byte(`{"title":1}`), Reference{ObjectID: "q"}); e == nil {
		t.Fatal("invalid title")
	}
	if _, e := NamedDocumentJSON("query", "q", []byte(`{"tags":[1]}`), Reference{ObjectID: "q"}); e == nil {
		t.Fatal("invalid tag")
	}
	if tags := RawTags([]any{"CRM", 1, "CRM"}); len(tags) != 1 || tags[0] != "CRM" {
		t.Fatal(tags)
	}
}
func TestSchemaInventorySplitViewFailuresAndCapacity(t *testing.T) {
	p := "dbmodels/m/dbo/views/V/dbo.V.columns.json"
	if _, e := SchemaInventory([]string{p}, func(string) ([]byte, error) { return nil, ErrUnavailable }); e != ErrUnavailable {
		t.Fatal(e)
	}
	if _, e := SchemaInventory([]string{p}, func(string) ([]byte, error) { return []byte(`{}`), nil }); e == nil {
		t.Fatal("missing columns")
	}
	docs, e := SchemaInventory([]string{p}, func(string) ([]byte, error) { return []byte(`{"columns":[{"name":"ID"}]}`), nil })
	if e != nil || len(docs) != 2 || docs[0].Kind != "view" {
		t.Fatal(docs, e)
	}
	columns := []string{}
	for i := 0; i < MaxDocuments; i++ {
		columns = append(columns, `{"name":"C`+fmt.Sprint(i)+`"}`)
	}
	if _, e := SchemaInventory([]string{p}, func(string) ([]byte, error) { return []byte(`{"columns":[` + strings.Join(columns, ",") + `]}`), nil }); e != ErrCapacity {
		t.Fatal(e)
	}
}
func TestSchemaInventoryRejectsUnsupportedIdentifiersAndStrayModel(t *testing.T) {
	if _, e := metadataObject([]byte(`{"a":1]`)); e == nil {
		t.Fatal("wrong closing delimiter")
	}
	for _, files := range []map[string]string{
		{"dbmodels/m/other.dbmodel.json": `{}`, "dbmodels/m/dbo/tables/X/dbo.X.columns.json": `{"columns":[]}`},
		{"dbmodels/m.dbmodel.json": `{"schemas":[{"id":"dbo","tables":[{"name":"bad/name"}]}]}`},
		{"dbmodels/m/dbo/tables/stray.json": `{}`},
		{"dbmodels/m/dbo/tables": `{}`},
	} {
		paths := []string{}
		for p := range files {
			paths = append(paths, p)
		}
		if _, e := SchemaInventory(paths, func(p string) ([]byte, error) { return []byte(files[p]), nil }); e == nil {
			t.Fatal(files)
		}
	}
}
