package api4datatug

import (
	qs "github.com/datatug/backend/quicksearch4datatug"
	"testing"
)

func TestQuickSearchGitHubSchemaProjectionUsesExactCurrentSource(t *testing.T) {
	path := "dbmodels/chinook/dbo/tables/Customers/dbo.Customers.columns.json"
	body := []byte(`{"columns":[{"name":"Name","tags":["customer-name"]}],"tags":["sales"]}`)
	read := func(file string) ([]byte, error) {
		if file == path {
			return body, nil
		}
		return nil, qs.ErrDenied
	}
	table := qs.SchemaDocument("chinook", "", "dbo", "Customers", "", "table", []string{"sales"})
	if e := admitGitHubSchema(read, table); e != nil {
		t.Fatal(e)
	}
	column := qs.SchemaDocument("chinook", "", "dbo", "Customers", "Name", "table", []string{"customer-name"})
	if e := admitGitHubSchema(read, column); e != nil {
		t.Fatal(e)
	}
	for name, mutate := range map[string]func(*qs.Document){"source": func(d *qs.Document) { d.SourceName = "secret" }, "tags": func(d *qs.Document) { d.Tags = []string{"fabricated"} }, "parent": func(d *qs.Document) { d.ParentID = "different" }, "qualified": func(d *qs.Document) { d.QualifiedName = "different" }, "navigation": func(d *qs.Document) { d.Reference.ObjectID = "other" }} {
		t.Run(name, func(t *testing.T) {
			forged := column
			mutate(&forged)
			if admitGitHubSchema(read, forged) == nil {
				t.Fatal("forgery admitted")
			}
		})
	}
	body = []byte(`{"columns":[{"name":"Different"}],"tags":[]}`)
	if admitGitHubSchema(read, column) == nil || admitGitHubSchema(read, table) == nil {
		t.Fatal("stale source metadata remains admitted")
	}
}
