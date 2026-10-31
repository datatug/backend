package githubstore4datatug

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"github.com/datatug/backend/githubauth4datatug"
	"strings"
	"testing"
)

func TestPinnedSourceVisibilityRecognizesDefinitionsAndLegacyQueries(t *testing.T) {
	fake := newSnapshotFake(t)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	items, err := snapshot.VisibilityTargets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	queries, folders, connections, environments, checks, scenarios, models := 0, 0, 0, 0, 0, 0, 0
	for _, item := range items {
		switch item.Ref.Kind {
		case "query":
			queries++
		case "query-folder":
			folders++
		case "connection":
			connections++
		case "environment":
			environments++
		case "check":
			checks++
		case "scenario":
			scenarios++
		case "data-model":
			models++
		}
	}
	if queries < 60 || folders == 0 || connections < 2 || environments != 5 || checks != 4 || scenarios != 1 || models != 1 {
		t.Fatalf("queries=%d folders=%d connections=%d environments=%d checks=%d scenarios=%d models=%d", queries, folders, connections, environments, checks, scenarios, models)
	}
	for _, name := range []string{"queries/nested/report.sql.json", "queries/nested/report.tugql.json", "queries/nested/report.http.json"} {
		ref, ok := visibilityFileObject(name)
		if !ok || ref.ID != "nested/report" || ref.Kind != "query" {
			t.Fatalf("%s => %+v %v", name, ref, ok)
		}
	}
	for _, name := range []string{"runs/history.run.json", "runs/history.check.json", "dataModels/schema.json"} {
		if ref, ok := visibilityFileObject(name); ok {
			t.Fatalf("non-definition %s => %+v", name, ref)
		}
	}
}

func TestGitHubVisibilityUsesCanonicalQueryValidatorIdentity(t *testing.T) {
	fake := newSnapshotFake(t)
	queryID := "reports/recent-orders"
	sum := sha256.Sum256([]byte(queryID))
	filename := "q-" + hex.EncodeToString(sum[:16]) + ".json"
	body := []byte(`{"queryId":"reports/recent-orders","version":1,"validators":[{"id":"count","scope":"set","kind":"row-count","severity":"error","expected":{"type":"integer","value":"1"}}]}`)
	oid := testGitBlobOID(body)
	fake.files[oid] = body
	fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/query-validators/" + filename, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(body))})
	source, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	targets, err := source.VisibilityTargets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, target := range targets {
		if target.Ref.Kind == "query-validator" {
			if target.Ref.ID != queryID {
				t.Fatalf("hashed filename became lifecycle identity: %+v", target)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("query validators missing from source lifecycle")
	}
}

func TestGitHubCloneAndDiscoveryRetainEmptyFolderDeclarations(t *testing.T) {
	files := map[string][]byte{"datatug-project.json": []byte(`{"id":"demo","title":"Demo","access":"public"}`), "queries/reports/empty/.datatug-query-folder.json": []byte(`{"version":1,"name":"empty"}`)}
	client := &cloneMemoryClient{files: map[string][]byte{}}
	source := &ProjectSnapshot{client: client, Folder: "demo-project-1", Branch: "main", Head: strings.Repeat("a", 40), tree: cloneGitTree(files), files: map[string]githubauth4datatug.GitHubTreeEntry{}}
	for name, body := range files {
		oid := testGitBlobOID(body)
		client.files[oid] = body
		source.files[name] = githubauth4datatug.GitHubTreeEntry{Path: name, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(body))}
	}
	cloned, err := source.CloneFiles(context.Background(), source.tree)
	if err != nil || !bytes.Equal(cloned["queries/reports/empty/.datatug-query-folder.json"], files["queries/reports/empty/.datatug-query-folder.json"]) {
		t.Fatal("empty folder export lost", err)
	}
	root, err := source.AllQueries(context.Background())
	if err != nil || len(root.Folders) != 1 || root.Folders[0].ID != "reports" || len(root.Folders[0].Folders) != 1 || root.Folders[0].Folders[0].ID != "empty" {
		t.Fatalf("empty folder normal discovery=%+v %v", root, err)
	}
}
