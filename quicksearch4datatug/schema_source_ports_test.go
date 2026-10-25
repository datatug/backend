package quicksearch4datatug

import (
	"errors"
	"os"
	"reflect"
	"testing"
)

func TestPortsSchemaMetadataPathsExcludeExecutionAndTraversal(t *testing.T) {
	for path, want := range map[string]bool{
		"dbmodels/m.dbmodel.json": true, "dbmodels/m/m.dbmodel.json": true,
		"dbmodels/m/dbo/tables/T/dbo.T.columns.json": true, "dbmodels/m/dbo/views/V/dbo.V.columns.json": true,
		"queries/m.query.json": false, "dbmodels/.dbmodel.json": false, "dbmodels/../...dbmodel.json": false,
		"dbmodels/m/other.dbmodel.json": false, "dbmodels/m/dbo/functions/F/dbo.F.columns.json": false,
		"dbmodels/m/dbo/tables/T/ddl.sql": false, "dbmodels/m/dbo/tables/T/other.columns.json": false,
	} {
		if got := IsSchemaMetadataPath(path); got != want {
			t.Errorf("metadata selection %q=%v, want %v", path, got, want)
		}
	}
	docs, err := SchemaInventory([]string{"README.md"}, func(string) ([]byte, error) { t.Fatal("unrelated source read"); return nil, nil })
	if err != nil || len(docs) != 0 {
		t.Fatalf("unrelated project file: %v %v", docs, err)
	}
}

func TestPortsSchemaCurrentSourceReAdmission(t *testing.T) {
	const split = `{"columns":[{"name":"ID","tags":["key"]}]}`
	for _, kind := range []string{"table", "view"} {
		t.Run(kind, func(t *testing.T) {
			docs, err := SplitSchemaDocuments("m", "dbo", "T", kind, []byte(split))
			if err != nil {
				t.Fatal(err)
			}
			category := "tables"
			if kind == "view" {
				category = "views"
			}
			path := "dbmodels/m/dbo/" + category + "/T/dbo.T.columns.json"
			for _, doc := range docs {
				var reads []string
				actual, err := SchemaDocumentFromSource(func(name string) ([]byte, error) {
					reads = append(reads, name)
					if name != path {
						return nil, os.ErrNotExist
					}
					return []byte(split), nil
				}, doc)
				if err != nil || !reflect.DeepEqual(actual, doc) || len(reads) != 1 {
					t.Fatalf("current %s document not admitted: %+v %v reads%v", doc.Kind, actual, err, reads)
				}
			}
			forged := docs[0]
			forged.ID += "-absent"
			if _, err := SchemaDocumentFromSource(func(string) ([]byte, error) { return []byte(split), nil }, forged); !errors.Is(err, ErrDenied) {
				t.Fatalf("missing current document admitted: %v", err)
			}
			if _, err := SchemaDocumentFromSource(func(string) ([]byte, error) { return []byte(`{"columns":null}`), nil }, docs[0]); err == nil {
				t.Fatal("malformed split metadata fell through to stale source")
			}
		})
	}
	const inline = `{"id":"m","schemas":[{"id":"dbo","tables":[{"name":"T","columns":[{"name":"ID"}]}]}]}`
	docs, _, _, err := inlineSchemaDocuments("m", []byte(inline))
	if err != nil {
		t.Fatal(err)
	}
	for _, descriptor := range []string{"dbmodels/m.dbmodel.json", "dbmodels/m/m.dbmodel.json"} {
		for _, doc := range docs {
			actual, err := SchemaDocumentFromSource(func(path string) ([]byte, error) {
				if path == descriptor {
					return []byte(inline), nil
				}
				return nil, os.ErrNotExist
			}, doc)
			if err != nil || !reflect.DeepEqual(actual, doc) {
				t.Fatalf("inline current admission %s: %+v %v", descriptor, actual, err)
			}
		}
	}
	stale := docs[0]
	stale.Name = "Stale indexed name"
	if _, err := SchemaDocumentFromSource(func(path string) ([]byte, error) {
		if path == "dbmodels/m.dbmodel.json" {
			return []byte(inline), nil
		}
		return nil, os.ErrNotExist
	}, stale); !errors.Is(err, ErrDenied) {
		t.Fatal("changed indexed metadata admitted", err)
	}
	if _, err := SchemaDocumentFromSource(func(string) ([]byte, error) { return nil, os.ErrNotExist }, docs[0]); !errors.Is(err, ErrDenied) {
		t.Fatal("deleted source admitted", err)
	}
	if _, err := InlineSchemaDocument([]byte(`{`), docs[0]); err == nil {
		t.Fatal("invalid inline source admitted")
	}
	absent := docs[0]
	absent.ID = "missing"
	if _, err := InlineSchemaDocument([]byte(inline), absent); !errors.Is(err, ErrDenied) {
		t.Fatal("absent inline document admitted", err)
	}
	for _, mutate := range []func(*Document){
		func(d *Document) { d.Reference.DBModelID = "../m" }, func(d *Document) { d.Reference.Schema = ".." }, func(d *Document) { d.Reference.Table = "a/b" }, func(d *Document) { d.Reference.Column = `a\b` },
		func(d *Document) { d.Reference.DBModelID = "" }, func(d *Document) { d.Reference.Table = "" }, func(d *Document) { d.Kind = "column"; d.ID = "unrelated/column/ID" },
	} {
		d := docs[0]
		mutate(&d)
		_, err := SchemaDocumentFromSource(func(string) ([]byte, error) { t.Fatal("invalid indexed reference reached source"); return nil, nil }, d)
		if !errors.Is(err, ErrDenied) {
			t.Fatal("invalid reference admitted", err)
		}
	}
}
