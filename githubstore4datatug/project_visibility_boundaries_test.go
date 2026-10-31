package githubstore4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func visibilitySnapshotFiles(files map[string][]byte) *ProjectSnapshot {
	client := &cloneMemoryClient{files: map[string][]byte{}}
	snapshot := &ProjectSnapshot{client: client, Folder: "project", Branch: "main", Head: strings.Repeat("a", 40), files: map[string]githubauth4datatug.GitHubTreeEntry{}}
	for name, body := range files {
		oid := testGitBlobOID(body)
		client.files[oid] = body
		snapshot.files[name] = githubauth4datatug.GitHubTreeEntry{Path: name, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(body))}
	}
	return snapshot
}
func TestGitHubVisibilityRejectsCorruptAndMisboundSourceDefinitions(t *testing.T) {
	for _, mode := range []string{"source blob", "definition JSON", "definition identity", "query validator body", "query validator filename", "total bytes", "catalog blob", "catalog field", "connection identity", "meaning blob", "target count"} {
		t.Run(mode, func(t *testing.T) {
			files := map[string][]byte{}
			switch mode {
			case "source blob":
				files["queries/q.sql.json"] = []byte(`{}`)
			case "definition JSON":
				files["boards/b.board.json"] = []byte(`[]`)
			case "definition identity":
				files["dbs/postgres/server.dbserver.json"] = []byte(`{"id":"different"}`)
			case "query validator body":
				files["query-validators/v.json"] = []byte(`{"queryId":"q","validators":false}`)
			case "query validator filename":
				files["query-validators/wrong.json"] = []byte(`{"queryId":"q","version":1,"validators":[{"id":"v","scope":"row","kind":"non-null","severity":"error","field":"id"}]}`)
			case "total bytes":
				for i := 0; i < 18; i++ {
					files[fmt.Sprintf("queries/q%d.sql.json", i)] = []byte(`{"title":"` + strings.Repeat("x", 1<<20) + `"}`)
				}
			case "catalog blob":
				files["connections/catalog.json"] = []byte(`{"connections":[]}`)
			case "catalog field":
				files["connections/catalog.json"] = []byte(`{"connections":[{"id":"c","title":false}]}`)
			case "connection identity":
				files["connections/catalog.json"] = []byte(`{"connections":[{"id":"../outside"}]}`)
			case "meaning blob":
				files[meaningsFile] = []byte(`{}`)
			case "target count":
				for page := 0; page < 4; page++ {
					entries := []map[string]string{}
					for i := 0; i < 2600; i++ {
						entries = append(entries, map[string]string{"id": fmt.Sprintf("c%d-%d", page, i)})
					}
					body, _ := json.Marshal(map[string]any{"connections": entries})
					files[fmt.Sprintf("connections/c%d.json", page)] = body
				}
			}
			snapshot := visibilitySnapshotFiles(files)
			if mode == "source blob" || mode == "catalog blob" {
				for name, entry := range snapshot.files {
					entry.Size++
					snapshot.files[name] = entry
				}
			}
			if _, err := snapshot.VisibilityTargets(context.Background()); err == nil {
				t.Fatal("unreadable or unbound source published")
			}
		})
	}
}
func TestGitHubVisibilityPreservesAliasesMeaningsAndConnectionTitles(t *testing.T) {
	document := datatug.ProjectMeaningsDocument{Version: 1, Entities: []datatug.MeaningEntity{{MeaningIdentity: datatug.MeaningIdentity{DocumentID: "project", ConceptID: "person"}, Name: "Person", Description: "Person", Origin: "project", Fields: []datatug.MeaningField{{MeaningIdentity: datatug.MeaningIdentity{DocumentID: "project", ConceptID: "person-name"}, Name: "Name", Description: "Person name"}}}}}
	meanings, _ := json.Marshal(document)
	snapshot := visibilitySnapshotFiles(map[string][]byte{"boards/b.board.json": []byte(`{"id":"b"}`), "boards/b/board.json": []byte(`{"id":"b"}`), "queries/reports/q.sql.json": []byte(`{"name":"Report"}`), "connections/c.json": []byte(`{"connections":[{"id":"label","label":"Label"},{"id":"id"},{"label":"anonymous"}]}`), meaningsFile: meanings})
	targets, err := snapshot.VisibilityTargets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := map[datatug.ProjectObjectRef]string{}
	boards := 0
	for _, target := range targets {
		found[target.Ref] = target.Title
		if target.Ref.Kind == "board" {
			boards++
		}
	}
	if boards != 1 {
		t.Fatal("asset alias became duplicate target", targets)
	}
	for _, expected := range []struct{ kind, id, title string }{{"query", "reports/q", "Report"}, {"query-folder", "reports", "reports"}, {"meaning", "project/person", "Person"}, {"meaning", "project/person-name", "Name"}, {"connection", "label", "Label"}, {"connection", "id", "id"}} {
		if found[datatug.ProjectObjectRef{Kind: expected.kind, ID: expected.id}] != expected.title {
			t.Fatal(expected, found)
		}
	}
}
