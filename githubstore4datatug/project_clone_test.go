package githubstore4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/datatug/backend/models4datatug"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/template4datatug"
)

func TestCloneFilesPinnedDemo(t *testing.T) {
	snapshot, expected := verifiedDemoTemplateSnapshot(t)
	files, err := snapshot.CloneFiles(context.Background(), snapshot.tree)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != template4datatug.DemoProjectFileCount {
		t.Fatalf("files=%d", len(files))
	}
	proof, _ := json.Marshal(files)
	t.Logf("embedded demo: files=%d serialized proof=%d", len(files), len(proof))
	for name, body := range expected {
		if name != cloneMeaningUsesFile && !bytes.Equal(files[name], body) {
			t.Fatalf("changed source %s", name)
		}
	}
	if _, err = snapshot.CloneFiles(context.Background(), "wrong"); err == nil {
		t.Fatal("accepted wrong source tree")
	}
}

func TestCloneRejectsCredentialsAndWorkflows(t *testing.T) {
	for _, test := range []struct{ name, content string }{
		{"connections/prod.json", `{"password":"literal"}`},
		{"environments/prod.yaml", `"password": "live-password"`},
		{"environments/prod.yaml", "safe: true\n---\n\"password\": \"live-password\""},
		{"environments/prod.yaml", "nested:\n  \"api_key\": literal"},
		{"connections/prod.json", `{"nested":{"api_key":"literal"}}`},
		{"connections/prod.json", `{"token":{"secret":"literal"}}`},
		{"queries/request.query.http", "GET / HTTP/1.1\nAuthorization: Bearer literal"},
		{"queries/data.sql", "connect postgres://admin:password@host/db"},
		{".github/workflows/execute.yaml", "run: execute"},
		{"fixtures/unreviewed.db", "SQLite format 3\x00unreviewed fixture"},
		{"fixtures/unreviewed.txt", "unreviewed evidence"},
	} {
		t.Run(test.name+test.content, func(t *testing.T) {
			client := minimalCloneSnapshotClient(t)
			oid := testGitBlobOID([]byte(test.content))
			client.files[oid] = []byte(test.content)
			client.tree = append(client.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1", Type: "tree", OID: createTreeOID}, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/" + test.name, Type: "blob", Mode: "100644", OID: oid, Size: int64(len(test.content))})
			snapshot, err := OpenProjectSnapshotAtHead(context.Background(), client, "demo-project-1", "main", createCommittedHead)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = snapshot.CloneFiles(context.Background(), createTreeOID); err == nil {
				t.Fatal("unsafe clone accepted")
			}
		})
	}
}

func TestCloneCurrentProjectCheckout(t *testing.T) {
	root := os.Getenv("DATATUG_CLONE_TEST_PROJECT")
	if root == "" {
		t.Skip("set DATATUG_CLONE_TEST_PROJECT for exact source checkout verification")
	}
	client := &snapshotFake{files: map[string][]byte{}}
	err := filepath.WalkDir(root, func(filename string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(filename)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, filename)
		if err != nil {
			return err
		}
		oid := testGitBlobOID(content)
		client.files[oid] = content
		client.tree = append(client.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/" + relative, Type: "blob", Mode: "100644", OID: oid, Size: int64(len(content))})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	client.tree = append(client.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1", Type: "tree", OID: createTreeOID})
	snapshot, err := OpenProjectSnapshotAtHead(context.Background(), client, "demo-project-1", "main", createCommittedHead)
	if err != nil {
		t.Fatal(err)
	}
	files, err := snapshot.CloneFiles(context.Background(), createTreeOID)
	if err != nil {
		t.Fatal(err)
	}
	if expected := os.Getenv("DATATUG_CLONE_TEST_TREE"); expected != "" && cloneGitTree(files) != expected {
		t.Fatalf("tree=%s expected=%s", cloneGitTree(files), expected)
	}
	destination := map[string][]byte{}
	for name, content := range files {
		destination["demo-project-copy/"+name] = content
	}
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(destination["demo-project-copy/datatug-project.json"], &manifest); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 18, 21, 0, 0, 0, time.UTC)
	for key, value := range map[string]any{"id": strings.Repeat("p", 64), "title": "My Chinook project", "access": "protected", "created": map[string]string{"at": at.Format(time.RFC3339Nano)}} {
		manifest[key], _ = json.Marshal(value)
	}
	destination["demo-project-copy/datatug-project.json"], _ = json.MarshalIndent(manifest, "", "  ")
	destination["README.md"] = []byte("## DataTug projects\n\n- [demo-project-copy](demo-project-copy/) <!-- datatug:setup:" + strings.Repeat("a", 64) + " -->\n")
	destination[setupWorkflowPath("demo-project-copy")] = []byte(setupWorkflow("demo-project-copy", "main"))
	operation := models4datatug.GitHubProjectCreateOperation{Version: 1, ActorID: "firebase-actor", OperationID: "clone-operation", SpaceID: "space", ProjectID: strings.Repeat("p", 64), RequestDigest: strings.Repeat("a", 64), Binding: models4datatug.GitHubProjectBinding{RepositoryID: 91, Owner: "owner", Name: "repo", Folder: "demo-project-copy", Branch: "main"}, ExpectedHead: strings.Repeat("a", 40), TemplateID: "github-project", TemplateCommit: "10363ed86ee8e40725e1ec8ee2a7dff0a269c17e", SetupFiles: destination, Status: "pending_merge", CreatedAt: at, SetupDigest: strings.Repeat("a", 64), SetupPR: models4datatug.GitHubProjectSetupPR{RepositoryID: 91, Number: 1, URL: "https://github.com/owner/repo/pull/1"}}
	fullProof, _ := json.Marshal(operation)
	t.Logf("final operation including manifest rewrite + generated README/workflow: %d bytes", len(fullProof))
	if len(fullProof) > 768*1024 {
		t.Fatal("full operation exceeds Firestore safety budget")
	}
	proof, _ := json.Marshal(destination)
	t.Logf("current checkout: files=%d serialized proof=%d", len(files), len(proof))
	if len(proof) > 500*1024 {
		t.Fatal("proof exceeds bound")
	}
}

func TestPrivateCloneBoundsBeforeBlobReads(t *testing.T) {
	client := newSnapshotFake(t)
	snapshot, err := OpenProjectSnapshotAtHead(context.Background(), client, "demo-project-1", "main", createCommittedHead)
	if err != nil {
		t.Fatal(err)
	}
	// Removing blobs proves an oversized snapshot is rejected before any fetch.
	client.files = nil
	if _, err = snapshot.PrivateCloneFiles(context.Background(), createTreeOID); !errors.Is(err, ErrCloneSourceTooLarge) {
		t.Fatalf("oversized private source: %v", err)
	}
}

func TestCloneLogFixturePolicy(t *testing.T) {
	for _, tc := range []struct {
		name, file, content string
		valid               bool
	}{
		{"plain log", "fixtures/logs/input.log", "INFO healthy\nWARN retry\n", true},
		{"LF controls", "fixtures/logs/input.jsonl", "{\"message\":\"ok\"}\n\nnot-json-control-record\n[1,true,null]\n42\n\"safe\"\n", true},
		{"CRLF controls", "fixtures/logs/input.jsonl", "{\"message\":\"ok\"}\r\n\r\nnot-json-control-record\r\n", true},
		{"long line", "fixtures/logs/input.jsonl", `{"message":"` + strings.Repeat("x", 70*1024) + `"}` + "\n", true},
		{"log wrong root", "queries/input.log", "INFO healthy", false},
		{"jsonl wrong root", "data/input.jsonl", "{}", false},
		{"uppercase", "fixtures/input.JSONL", "{}", false},
		{"HTML", "fixtures/guide.html", "<p>guide</p>", false},
		{"PNG", "fixtures/screen.png", "PNG", false},
		{"quoted key", "fixtures/input.jsonl", `{"password":"literal"}`, false},
		{"nested array", "fixtures/input.jsonl", `[{"nested":{"api_key":"literal"}}]`, false},
		{"escaped key", "fixtures/input.jsonl", `{"pass\u0077ord":"literal"}`, false},
		{"escaped token scalar", "fixtures/input.jsonl", `"\u0067hp_abc"`, false},
		{"escaped URI", "fixtures/input.jsonl", `{"message":"postgres:\/\/admin:pwd@host/db"}`, false},
		{"escaped auth", "fixtures/input.jsonl", `{"message":"Authorization\u003a Bearer literal"}`, false},
		{"malformed raw secret", "fixtures/input.jsonl", "not-json password=literal", false},
		{"log raw secret", "fixtures/input.log", "Authorization: Bearer literal", false},
		{"long line secret", "fixtures/input.jsonl", `{"message":"` + strings.Repeat("x", 70*1024) + `","secret":"literal"}`, false},
		{"raw budget", "fixtures/input.log", strings.Repeat("x", 600*1024), false},
		{"file limit", "fixtures/input.log", strings.Repeat("x", maxProjectReadFile+1), false},
		{"JSON decoded URI", "connections/input.json", `{"message":"postgres:\/\/admin:pwd@host/db"}`, false},
		{"YAML decoded URI", "fixtures/input.yaml", `message: "postgres:\/\/admin:pwd@host/db"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := minimalCloneSnapshotClient(t)
			addSnapshotFile(t, fake, tc.file, tc.content)
			fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1", Type: "tree", OID: createTreeOID})
			snapshot, err := OpenProjectSnapshotAtHead(context.Background(), fake, "demo-project-1", "main", createCommittedHead)
			var files map[string][]byte
			if err == nil {
				files, err = snapshot.CloneFiles(context.Background(), createTreeOID)
			}
			if !tc.valid {
				if err == nil {
					t.Fatal("unsafe or unsupported fixture accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(files[tc.file], []byte(tc.content)) {
				t.Fatal("fixture bytes changed")
			}
		})
	}
}
