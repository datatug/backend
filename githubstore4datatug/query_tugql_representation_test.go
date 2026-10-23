package githubstore4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/datatug/backend/githubauth4datatug"
)

func TestTugQLSnapshotReadsCoreRepresentationsWithoutInspectingBody(t *testing.T) {
	ctx := context.Background()
	// Identical YAML-looking bytes in either representation prove the filename
	// and explicit Core flag select the format, rather than content inspection.
	body := "# exact source bytes\r\nfrom:\r\n  name: Customer\r\n"
	for _, structured := range []bool{false, true} {
		t.Run(map[bool]string{false: "text", true: "structured"}[structured], func(t *testing.T) {
			request := queryRequest()
			request.Query.ID, request.Query.Title = "customers", "Customers"
			request.Query.Text, request.Query.StructuredBody = body, structured
			created, err := PreviewQueryMutation(ctx, request, nil)
			if err != nil {
				t.Fatal(err)
			}
			client := &snapshotFake{files: map[string][]byte{}}
			addSnapshotFile(t, client, "datatug-project.json", `{"id":"demo","title":"Demo","access":"public"}`)
			suffix := ".query.tugql"
			if structured {
				suffix += ".yaml"
			}
			bodyPath := "queries/customers" + suffix
			for _, change := range created.Changes {
				addSnapshotFile(t, client, change.Path, string(change.Content))
				if strings.HasSuffix(change.Path, ".query.json") && bytes.Contains(change.Content, []byte("structuredBody")) {
					t.Fatal("representation flag persisted in metadata sidecar")
				}
			}
			client.tree = append(client.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1", Type: "tree", OID: createTreeOID})
			snapshot, err := OpenProjectSnapshotAtHead(ctx, client, "demo-project-1", "main", createCommittedHead)
			if err != nil {
				t.Fatal(err)
			}
			pair, kind, err := snapshot.QueryFiles(ctx, "~", "customers")
			if err != nil || kind != "TugQL" || len(pair) != 2 || string(pair[bodyPath]) != body {
				t.Fatalf("Core representation pair=%v kind=%q err=%v", pair, kind, err)
			}
			cloned, err := snapshot.CloneFiles(ctx, createTreeOID)
			if err != nil || string(cloned[bodyPath]) != body {
				t.Fatalf("clone changed representation bytes: %v, %v", cloned, err)
			}
			read, err := snapshot.ReadQueryRevision(ctx, "~", "customers")
			if err != nil {
				t.Fatal(err)
			}
			var query struct {
				Type, Text     string
				StructuredBody bool
			}
			if json.Unmarshal(read.Query, &query) != nil || query.Type != "TugQL" || query.Text != body || query.StructuredBody != structured || !read.SaveSupported || read.Revision != created.Response.Revision {
				t.Fatalf("revision read=%+v query=%+v", read, query)
			}
			request.IfNoneMatch, request.IfMatch = false, read.Revision
			request.Query.Title = "Renamed customers"
			updated, err := PreviewQueryMutation(ctx, request, pair)
			if err != nil || updated.BodyChanged || updated.Response.Query.StructuredBody != structured {
				t.Fatalf("metadata-only update=%+v err=%v", updated, err)
			}
			request.Query.Text += "# edited\n"
			changed, err := PreviewQueryMutation(ctx, request, pair)
			if err != nil || !changed.BodyChanged {
				t.Fatalf("body update=%+v err=%v", changed, err)
			}

			// A foreign sidecar cannot override filename representation or
			// become writable through the narrow metadata save contract.
			var metadata map[string]json.RawMessage
			metadataPath := "queries/customers.query.json"
			if err := json.Unmarshal(pair[metadataPath], &metadata); err != nil {
				t.Fatal(err)
			}
			metadata["structuredBody"], _ = json.Marshal(!structured)
			foreignMetadata, _ := json.Marshal(metadata)
			entry := snapshot.files[metadataPath]
			entry.OID, entry.Size = testGitBlobOID(foreignMetadata), int64(len(foreignMetadata))
			snapshot.files[metadataPath], client.files[entry.OID] = entry, foreignMetadata
			read, err = snapshot.ReadQueryRevision(ctx, "~", "customers")
			if err != nil || read.SaveSupported || json.Unmarshal(read.Query, &query) != nil || query.StructuredBody != structured || query.Text != body {
				t.Fatalf("foreign representation flag read=%+v query=%+v err=%v", read, query, err)
			}
			if !bytes.Equal(client.files[entry.OID], foreignMetadata) {
				t.Fatal("read rewrote foreign metadata")
			}
		})
	}
}

func TestTugQLSnapshotRefusesAmbiguousRepresentations(t *testing.T) {
	client := &snapshotFake{files: map[string][]byte{}}
	addSnapshotFile(t, client, "datatug-project.json", `{}`)
	addSnapshotFile(t, client, "queries/q.query.json", `{"id":"q","title":"Q","type":"TugQL","createdAt":"2026-10-01T00:00:00Z"}`)
	for _, ext := range []string{"tugql", "tugql.yaml"} {
		addSnapshotFile(t, client, "queries/q.query."+ext, "from Customer")
	}
	client.tree = append(client.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1", Type: "tree", OID: createTreeOID})
	snapshot, err := OpenProjectSnapshotAtHead(context.Background(), client, "demo-project-1", "main", createCommittedHead)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := snapshot.QueryFiles(context.Background(), "~", "q"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf("ambiguous representation accepted: %v", err)
	}
	if _, err := snapshot.ReadQueryRevision(context.Background(), "~", "q"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf("ambiguous revision admitted: %v", err)
	}
}

func TestTugQLRepresentationTransitionKeepsBodyAccountingExact(t *testing.T) {
	request := queryRequest()
	request.Query.ID, request.Query.Title = "customers", "Customers"
	request.Query.Text = "from:\n  name: Customer\n"
	created, err := PreviewQueryMutation(context.Background(), request, nil)
	if err != nil {
		t.Fatal(err)
	}
	pair := map[string][]byte{}
	for _, change := range created.Changes {
		pair[change.Path] = change.Content
	}
	request.IfNoneMatch, request.IfMatch = false, created.Response.Revision
	for _, structured := range []bool{true, false} {
		request.Query.StructuredBody = structured
		updated, err := PreviewQueryMutation(context.Background(), request, pair)
		if err != nil || updated.BodyChanged || updated.Response.Query.StructuredBody != structured {
			t.Fatalf("representation transition=%+v err=%v", updated, err)
		}
		var deleted bool
		for _, change := range updated.Changes {
			if change.Delete {
				delete(pair, change.Path)
				deleted = true
			} else {
				pair[change.Path] = change.Content
			}
		}
		ext := ".query.tugql"
		if structured {
			ext += ".yaml"
		}
		if !deleted || len(pair) != 2 || string(pair["queries/customers"+ext]) != request.Query.Text {
			t.Fatalf("transition did not replace exact sidecar: %v", pair)
		}
		request.IfMatch = updated.Response.Revision
	}
}

func TestTugQLCloneMeaningTargetsUseExplicitBodyRepresentation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		exts  []string
		valid bool
	}{
		{"text", []string{"tugql"}, true},
		{"structured", []string{"tugql.yaml"}, true},
		{"missing", nil, false},
		{"ambiguous", []string{"tugql", "tugql.yaml"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := meaningCloneFiles()
			metadataPath := "queries/nested/q.query.json"
			files[metadataPath] = bytes.Replace(files[metadataPath], []byte(`"type":"SQL"`), []byte(`"type":"TugQL"`), 1)
			delete(files, "queries/nested/q.query.sql")
			body := []byte("from:\r\n  name: Customer\r\n")
			for _, ext := range tc.exts {
				files["queries/nested/q.query."+ext] = body
			}
			explicit := "meaning://github.com/meaninggraph/core/customer-id?ref=" + strings.Repeat("b", 40)
			files[cloneMeaningUsesFile] = bytes.Replace(files[cloneMeaningUsesFile], []byte(`"customer-id"`), []byte(`"`+explicit+`"`), 1)
			snapshot := meaningCloneSnapshot(files)
			cloned, err := snapshot.CloneFiles(context.Background(), snapshot.tree)
			if !tc.valid {
				if !errors.Is(err, ErrInvalidProjectSnapshot) || cloned != nil {
					t.Fatalf("unproven target cloned=%v err=%v", cloned, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for name, original := range files {
				if !bytes.Equal(cloned[name], original) {
					t.Fatalf("clone changed %s", name)
				}
			}
		})
	}
}
