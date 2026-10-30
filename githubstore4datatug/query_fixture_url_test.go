package githubstore4datatug

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestBrowserSqliteConnectionAcceptsOnlyReviewedFixtureURLs(t *testing.T) {
	files, err := template4datatug.DemoProjectFiles("demo-project-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		url   string
		valid bool
	}{
		{"https://chinook.demodb.dev/data/chinook.sqlite", true},
		{"/assets/showcase/chinook.sqlite", true},
		{"https://foreign.example/chinook.sqlite", false},
		{"/assets/showcase/other.sqlite", false},
		{"assets/showcase/chinook.sqlite", false},
		{"/assets/showcase/../chinook.sqlite", false},
		{"/assets/showcase/chinook.sqlite?source=other", false},
		{"https://chinook.demodb.dev/data/chinook.sqlite#other", false},
	} {
		t.Run(tc.url, func(t *testing.T) {
			var catalog map[string]any
			if err := json.Unmarshal(files["demo-project-1/connections/demo-db.json"], &catalog); err != nil {
				t.Fatal(err)
			}
			for _, item := range catalog["connections"].([]any) {
				c := item.(map[string]any)
				if c["id"] == "chinook-sqlite" {
					c["browserFixture"].(map[string]any)["url"] = tc.url
				}
			}
			body, err := json.Marshal(catalog)
			if err != nil {
				t.Fatal(err)
			}
			client := minimalCloneSnapshotClient(t)
			addSnapshotFile(t, client, "connections/demo-db.json", string(body))
			snapshot, err := OpenProjectSnapshot(context.Background(), client, "demo-project-1", "work")
			if err != nil {
				t.Fatal(err)
			}
			err = validateBrowserSqliteConnection(context.Background(), snapshot, datatug.QueryDef{Type: "SQL", ConnectionID: "chinook-sqlite"})
			if (err == nil) != tc.valid {
				t.Fatalf("reviewed URL admission mismatch: %s: %v", tc.url, err)
			}
		})
	}
}
