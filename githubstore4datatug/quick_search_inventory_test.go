package githubstore4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"strings"
	"testing"
)

func TestQuickSearchCanonicalInventoryUsesBodiesAndActualLayouts(t *testing.T) {
	f := newSnapshotFake(t)
	f.tree = nil
	f.files = map[string][]byte{}
	files := map[string]string{
		"datatug-project.json":                     `{"id":"demo","title":"Demo","access":"private","boards":[{"id":"customers","title":"Old brief"}],"dbModels":[{"id":"chinook"}],"environments":[{"id":"prod"}],"tags":{"Customers":{}}}`,
		"boards/customers/board.json":              `{"id":"customers","title":"Customers","tags":["CRM"],"sql":"NEVER_RETURN"}`,
		"entities/Customers/Customers.entity.json": `{"id":"Customers","title":"Customers","tags":["CRM"]}`,
		"environments/prod/prod.env.json":          `{"id":"prod","title":"Production","tags":["private"],"password":"NEVER_RETURN"}`,
		"queries/reports/customer.sql.json":        `{"sql":"NEVER_RETURN","tags":["CRM"]}`,
		"checks/customer.json":                     `{"id":"customer","title":"Customers","steps":[{"id":"read","kind":"query","queryId":"reports/customer"}]}`,
		"dbmodels/chinook/chinook.dbmodel.json":    `{"schemas":[{"id":"dbo","tables":[{"name":"Customers","Columns":[{"name":"ID"}]}]}]}`,
	}
	for p, b := range files {
		addSnapshotFile(t, f, "demo-project-1/"+p, b)
	}
	s, e := OpenProjectSnapshot(context.Background(), f, "demo-project-1", "main")
	if e != nil {
		t.Fatal(e)
	}
	snapshot, e := s.SearchMetadata(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	if len(snapshot.Documents) != 8 {
		t.Fatal(len(snapshot.Documents), snapshot)
	}
	raw, _ := json.Marshal(snapshot)
	if strings.Contains(string(raw), "NEVER_RETURN") || strings.Contains(string(raw), "password") || strings.Contains(string(raw), "Old brief") {
		t.Fatal(string(raw))
	}
	for _, d := range snapshot.Documents {
		if d.Kind == "query" && (d.Name != "customer" || d.ID != "reports/customer" || d.Reference.Folder != "reports") {
			t.Fatal(d)
		}
		if d.Kind == "dashboard" && (d.Name != "Customers" || strings.Join(d.Tags, ",") != "CRM") {
			t.Fatal(d)
		}
	}
	for _, c := range snapshot.SourceCoverage {
		if c.Kind == "server" && c.Status != "unavailable" {
			t.Fatal(c)
		}
		if c.Kind == "check" && (c.Status != "complete" || c.Count != 1) {
			t.Fatal(c)
		}
	}
}
func TestQuickSearchInventoryFailsWholeCategoryAndBoundsReads(t *testing.T) {
	for _, files := range []map[string]string{
		{"datatug-project.json": `{"boards":[{"id":"missing"}],"dbModels":[{"id":"missing"}],"environments":null}`},
		{"datatug-project.json": `{`},
		{"datatug-project.json": `{}`, "queries/X.query.json": `{`},
		{"datatug-project.json": `{}`, "queries/X.query.json": `{"title":"X"}`, "queries/X.sql.json": `{"title":"Y"}`},
		{"datatug-project.json": `{}`, "boards/X.board.json": `{"title":"X"}`, "boards/X/board.json": `{"title":"Y"}`},
		{"datatug-project.json": `{}`, "entities/X.entity.json": `{"title":"X","description":"A"}`, "entities/X/X.entity.json": `{"title":"X","description":"B"}`},
		{"datatug-project.json": `{}`, "entities/X/X.entity.json": `{"id":"wrong","title":"X"}`},
		{"datatug-project.json": `{}`, "checks/X.json": `{}`},
		{"datatug-project.json": `{}`, "boards/bad id.board.json": `{"title":"X"}`},
		{"datatug-project.json": `{"tags":[]}`},
		{"datatug-project.json": `{"dbModels":null}`},
		{"datatug-project.json": `{}`, "queries/.query.json": `{}`},
	} {
		f := newSnapshotFake(t)
		f.tree = nil
		f.files = map[string][]byte{}
		for p, b := range files {
			addSnapshotFile(t, f, "demo-project-1/"+p, b)
		}
		s, e := OpenProjectSnapshot(context.Background(), f, "demo-project-1", "main")
		if e != nil {
			t.Fatal(e)
		}
		out, e := s.SearchMetadata(context.Background())
		if e == nil {
			for _, c := range out.SourceCoverage {
				if c.Status == "unavailable" && c.Count != 0 {
					t.Fatal(c)
				}
			}
			for _, d := range out.Documents {
				if d.Kind == "dashboard" || d.Kind == "query" || d.Kind == "check" || d.Kind == "entity" {
					t.Fatal("partial invalid category", d)
				}
			}
		}
	}
	f := newSnapshotFake(t)
	f.tree = nil
	f.files = map[string][]byte{}
	addSnapshotFile(t, f, "demo-project-1/datatug-project.json", `{}`)
	for i := 0; i < 1001; i++ {
		addSnapshotFile(t, f, fmt.Sprintf("demo-project-1/queries/q%d.query.json", i), `{"title":"q"}`)
	}
	s, e := OpenProjectSnapshot(context.Background(), f, "demo-project-1", "main")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SearchMetadata(context.Background()); e != qs.ErrCapacity {
		t.Fatal(e)
	}
	f = newSnapshotFake(t)
	f.tree = nil
	f.files = map[string][]byte{}
	addSnapshotFile(t, f, "demo-project-1/datatug-project.json", `{}`)
	for i := 0; i < 5; i++ {
		addSnapshotFile(t, f, fmt.Sprintf("demo-project-1/queries/q%d.query.json", i), `{"sql":"`+strings.Repeat("s", (4<<20)-100)+`"}`)
	}
	s, e = OpenProjectSnapshot(context.Background(), f, "demo-project-1", "main")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SearchMetadata(context.Background()); e != qs.ErrCapacity {
		t.Fatal(e)
	}
	f.corrupt = true
	if _, e = s.SearchMetadata(context.Background()); e == nil {
		t.Fatal("corrupted source returned")
	}
}
func TestQuickSearchMetadataPathRecognition(t *testing.T) {
	for _, tc := range []struct {
		kind, file, id, folder string
		ok                     bool
	}{
		{"dashboard", "boards/X.board.json", "X", "~", true}, {"dashboard", "boards/X/board.json", "X", "~", true}, {"entity", "entities/X/X.entity.json", "X", "~", true}, {"entity", "entities/X/entity.json", "", "", false}, {"query", "queries/X.query.json", "X", "~", true}, {"query", "queries/reports/X.sql.json", "X", "reports", true}, {"query", "other/X.query.json", "", "~", false}, {"query", "queries/X.sql", "", "~", false}, {"query", "queries/.query.json", "", "~", true}, {"server", "servers/X.json", "", "~", false},
		{"dashboard", "boards/X/X.board.json", "", "", false}, {"check", "checks/X/X.json", "", "", false}, {"environment", "environments/X/more/env.json", "", "", false}, {"check", "checks/X.txt", "", "", false},
	} {
		id, folder, ok := metadataFileIdentity(tc.kind, tc.file)
		if id != tc.id || folder != tc.folder || ok != tc.ok {
			t.Fatal(tc, id, folder, ok)
		}
	}
}
func TestQuickSearchDeclaredTagCatalogShapes(t *testing.T) {
	for _, raw := range []string{``, `[]`, `{}`, `{"Customers":{}}`, `["Customers"]`, `[{"name":"Customers"}]`, `[{"id":"Customers"}]`} {
		if _, e := projectTagDocuments([]byte(raw)); e != nil {
			t.Fatal(raw, e)
		}
	}
	for _, raw := range []string{`{`, `null`, `true`, `[1]`, `[{}]`, `["X","X"]`, `{"":{}}`} {
		if _, e := projectTagDocuments([]byte(raw)); e == nil {
			t.Fatal(raw)
		}
	}
}
func TestQuickSearchInventoryBudgetIncludesDerivedTags(t *testing.T) {
	f := newSnapshotFake(t)
	f.tree = nil
	f.files = map[string][]byte{}
	addSnapshotFile(t, f, "datatug-project.json", `{}`)
	for i := 0; i < qs.MaxDocuments; i++ {
		addSnapshotFile(t, f, fmt.Sprintf("queries/q%d.query.json", i), `{"title":"q","tags":["Customers"]}`)
	}
	s, e := OpenProjectSnapshot(context.Background(), f, "demo-project-1", "main")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.SearchMetadata(context.Background()); e != qs.ErrCapacity {
		t.Fatal(e)
	}
}
