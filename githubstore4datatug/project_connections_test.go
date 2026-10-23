package githubstore4datatug

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// openConnectionsSnapshot opens a snapshot whose connections/ directory holds
// exactly the given files.
func openConnectionsSnapshot(t *testing.T, files map[string]string) *ProjectSnapshot {
	t.Helper()
	fake := newSnapshotFake(t)
	kept := fake.tree[:0]
	for _, entry := range fake.tree {
		if !strings.HasPrefix(entry.Path, "demo-project-1/connections/") {
			kept = append(kept, entry)
		}
	}
	fake.tree = kept
	for name, body := range files {
		addSnapshotFile(t, fake, name, body)
	}
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func connectionIDs(t *testing.T, catalog *ConnectionCatalog) []string {
	t.Helper()
	ids := []string{}
	for _, raw := range catalog.Connections {
		var c struct{ ID *string }
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		if c.ID == nil {
			ids = append(ids, "<anonymous>")
		} else {
			ids = append(ids, *c.ID)
		}
	}
	return ids
}

func TestConnectionCatalogMergesAllFilesFirstIDWins(t *testing.T) {
	snapshot := openConnectionsSnapshot(t, map[string]string{
		"connections/b-shipping.json":  `{"connections":[{"id":"shipping","storage":"b"},{"id":"dup","storage":"b"},{"storage":"anon-b"}]}`,
		"connections/a-demo.JSON":      `{"format":"x","connections":[{"id":"chinook","storage":"a"},{"id":"dup","storage":"a"},{"storage":"anon-a"}]}`,
		"connections/log-sources.json": `{"format":"datatug-log-sources/v1","sources":[]}`,
		"connections/notes.txt":        `not a catalog`,
		"connections/nested/x.json":    `{"connections":[{"id":"nested"}]}`,
	})
	catalog, err := snapshot.ConnectionCatalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(connectionIDs(t, catalog), ","); got != "chinook,dup,shipping,<anonymous>,<anonymous>" {
		t.Fatalf("ids=%s", got)
	}
	if !strings.Contains(string(catalog.Connections[1]), `"a"`) {
		t.Fatalf("first declaration of dup must win: %s", catalog.Connections[1])
	}
	if len(catalog.SkippedFiles) != 0 {
		t.Fatalf("skipped=%+v", catalog.SkippedFiles)
	}
	// Top-level keys survive from the first file that declares connections;
	// a file without connections (log-sources) never donates its format.
	body, err := json.Marshal(catalog)
	if err != nil || !strings.Contains(string(body), `"format":"x"`) || strings.Contains(string(body), "log-sources") {
		t.Fatalf("body=%s err=%v", body, err)
	}
}

func TestConnectionCatalogExtraKeysCannotOverrideReservedOnes(t *testing.T) {
	snapshot := openConnectionsSnapshot(t, map[string]string{
		"connections/a.json": `{"format":"f","skippedFiles":"forged","connections":[{"id":"a"}]}`,
		"connections/b.json": `{"format":"other","comparisonFixtures":[1],"connections":[]}`,
	})
	catalog, err := snapshot.ConnectionCatalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(catalog)
	if string(body) != `{"comparisonFixtures":[1],"connections":[{"id":"a"}],"format":"f"}` {
		t.Fatalf("body=%s", body)
	}
}

func TestConnectionCatalogSkipsBadFilesWithTypedErrors(t *testing.T) {
	snapshot := openConnectionsSnapshot(t, map[string]string{
		"connections/1-good.json":      `{"connections":[{"id":"ok"}]}`,
		"connections/2-malformed.json": `{not json`,
		"connections/3-array.json":     `[]`,
		"connections/4-notlist.json":   `{"connections":{"id":"x"}}`,
		"connections/5-badentry.json":  `{"connections":[{"id":"y"},7]}`,
		"connections/6-badid.json":     `{"connections":[{"id":9}]}`,
		"connections/7-null.json":      `{"connections":[null]}`,
	})
	catalog, err := snapshot.ConnectionCatalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(connectionIDs(t, catalog), ","); got != "ok" {
		t.Fatalf("ids=%s", got)
	}
	want := []SkippedConnectionFile{
		{"connections/2-malformed.json", SkipInvalidJSON},
		{"connections/3-array.json", SkipInvalidCatalog},
		{"connections/4-notlist.json", SkipInvalidCatalog},
		{"connections/5-badentry.json", SkipInvalidCatalog},
		{"connections/6-badid.json", SkipInvalidCatalog},
		{"connections/7-null.json", SkipInvalidCatalog},
	}
	if body, err := json.Marshal(catalog); err != nil || !strings.Contains(string(body), `"skippedFiles":[{"file":"connections/2-malformed.json","error":"invalid_json"}`) {
		t.Fatalf("body=%s err=%v", body, err)
	}
	if len(catalog.SkippedFiles) != len(want) {
		t.Fatalf("skipped=%+v", catalog.SkippedFiles)
	}
	for i := range want {
		if catalog.SkippedFiles[i] != want[i] {
			t.Fatalf("skipped[%d]=%+v want %+v", i, catalog.SkippedFiles[i], want[i])
		}
	}
}

func TestConnectionCatalogEmptyDirectoryIsEmptyNotMissing(t *testing.T) {
	snapshot := openConnectionsSnapshot(t, nil)
	catalog, err := snapshot.ConnectionCatalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(catalog)
	if string(body) != `{"connections":[]}` {
		t.Fatalf("body=%s", body)
	}
}

func TestConnectionCatalogFileWithoutConnectionsContributesNothing(t *testing.T) {
	snapshot := openConnectionsSnapshot(t, map[string]string{"connections/empty.json": `{}`})
	catalog, err := snapshot.ConnectionCatalog(context.Background())
	if err != nil || len(catalog.Connections) != 0 || len(catalog.SkippedFiles) != 0 {
		t.Fatalf("catalog=%+v err=%v", catalog, err)
	}
}

func TestConnectionCatalogCapsFileCount(t *testing.T) {
	files := map[string]string{}
	for i := 0; i <= maxConnectionFiles; i++ {
		files["connections/f"+strconv.Itoa(1000+i)+".json"] = `{"connections":[{"id":"c` + strconv.Itoa(i) + `"}]}`
	}
	snapshot := openConnectionsSnapshot(t, files)
	catalog, err := snapshot.ConnectionCatalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Connections) != maxConnectionFiles {
		t.Fatalf("connections=%d", len(catalog.Connections))
	}
	if len(catalog.SkippedFiles) != 1 || catalog.SkippedFiles[0] != (SkippedConnectionFile{File: "connections/*.json", Error: SkipTooManyFiles}) {
		t.Fatalf("skipped=%+v", catalog.SkippedFiles)
	}
}

func TestConnectionCatalogCapsFileAndTotalSize(t *testing.T) {
	pad := func(id string, n int) string {
		return `{"connections":[{"id":"` + id + `","pad":"` + strings.Repeat("x", n) + `"}]}`
	}
	files := map[string]string{"connections/big.json": pad("big", maxConnectionFileBytes)}
	for i := 0; i < 9; i++ {
		files["connections/p"+strconv.Itoa(i)+".json"] = pad("p"+strconv.Itoa(i), 250<<10)
	}
	snapshot := openConnectionsSnapshot(t, files)
	catalog, err := snapshot.ConnectionCatalog(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(connectionIDs(t, catalog), ","); got != "p0,p1,p2,p3,p4,p5,p6,p7" {
		t.Fatalf("ids=%s", got)
	}
	want := []SkippedConnectionFile{
		{"connections/big.json", SkipFileTooLarge},
		{"connections/p8.json", SkipCatalogTooLarge},
	}
	if len(catalog.SkippedFiles) != 2 || catalog.SkippedFiles[0] != want[0] || catalog.SkippedFiles[1] != want[1] {
		t.Fatalf("skipped=%+v", catalog.SkippedFiles)
	}
}

func TestConnectionCatalogFailsClosedOnBlobMismatch(t *testing.T) {
	fake := newSnapshotFake(t)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	fake.corrupt = true
	if _, err := snapshot.ConnectionCatalog(context.Background()); err != ErrInvalidProjectSnapshot {
		t.Fatalf("err=%v", err)
	}
}
