package githubstore4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/datatug/backend/githubauth4datatug"
)

func TestProjectSummaryAndClonePreserveOpaqueDataModels(t *testing.T) {
	manifest, err := os.ReadFile("../testdata/project-data-models-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body string }{
		{"v1", string(manifest)},
		{"future version", strings.Replace(string(manifest), `"version": 1`, `"version": 99`, 1)},
		{"unknown reference grammar", strings.Replace(string(manifest), "modelspec://", "future-model://", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &snapshotFake{files: map[string][]byte{}}
			addSnapshotFile(t, client, "datatug-project.json", tc.body)
			client.tree = append(client.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1", Type: "tree", OID: createTreeOID})
			snapshot, err := OpenProjectSnapshotAtHead(context.Background(), client, "demo-project-1", "main", createCommittedHead)
			if err != nil {
				t.Fatal(err)
			}
			summary, err := snapshot.ProjectSummary(context.Background())
			if err != nil || !bytes.Equal(summary, []byte(tc.body)) {
				t.Fatalf("summary changed opaque metadata: %s, %v", summary, err)
			}
			files, err := snapshot.CloneFiles(context.Background(), createTreeOID)
			if err != nil || len(files) != 1 || !bytes.Equal(files["datatug-project.json"], []byte(tc.body)) {
				t.Fatalf("clone changed opaque metadata: %s, %v", files["datatug-project.json"], err)
			}
			if client.refReads != 0 {
				t.Fatal("pinned metadata transport refreshed source branch")
			}
		})
	}
}

func TestProjectSummaryPreservesNumberBeyondCloneInspectionRange(t *testing.T) {
	manifest := `{"id":"source","title":"Source","access":"public","opaque":1e1000}`
	client := &snapshotFake{files: map[string][]byte{}}
	addSnapshotFile(t, client, "datatug-project.json", manifest)
	client.tree = append(client.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1", Type: "tree", OID: createTreeOID})
	snapshot, err := OpenProjectSnapshotAtHead(context.Background(), client, "demo-project-1", "main", createCommittedHead)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := snapshot.ProjectSummary(context.Background())
	if err != nil || string(summary) != manifest {
		t.Fatalf("raw summary=%s, err=%v", summary, err)
	}
	// Clone's existing security inspection decodes numbers as float64. Keep its
	// fail-closed refusal rather than bypassing inspection on a decode error.
	files, err := snapshot.CloneFiles(context.Background(), createTreeOID)
	if !errors.Is(err, ErrInvalidProjectSnapshot) || files != nil {
		t.Fatalf("out-of-range clone returned files=%v, err=%v", files, err)
	}
	again, err := snapshot.ProjectSummary(context.Background())
	if err != nil || !bytes.Equal(summary, again) {
		t.Fatalf("refused clone changed source summary=%s, err=%v", again, err)
	}
}

func TestQuickSearchKeepsPhysicalDBModelsSeparateFromLogicalDataModels(t *testing.T) {
	manifest, err := os.ReadFile("../testdata/project-data-models-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	// The same schema must be projected with or without the logical model pin.
	var baseline any
	for _, metadata := range []string{`{}`, string(manifest), strings.Replace(string(manifest), `"version": 1`, `"version": 99`, 1)} {
		for _, physicalID := range []string{"chinook", "missing"} {
			client := &snapshotFake{files: map[string][]byte{}}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(metadata), &fields); err != nil {
				t.Fatal(err)
			}
			fields["dbModels"] = json.RawMessage(`[{"id":"` + physicalID + `"}]`)
			body, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			addSnapshotFile(t, client, "datatug-project.json", string(body))
			addSnapshotFile(t, client, "dbmodels/chinook/chinook.dbmodel.json", `{"schemas":[{"id":"main","tables":[{"name":"Customer","Columns":[{"name":"CustomerId"}]}]}]}`)
			snapshot, err := OpenProjectSnapshotAtHead(context.Background(), client, "demo-project-1", "main", createCommittedHead)
			if err != nil {
				t.Fatal(err)
			}
			got, err := snapshot.SearchMetadata(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range got.SourceCoverage {
				if c.Kind == "table" || c.Kind == "column" || c.Kind == "view" {
					want := "complete"
					if physicalID == "missing" {
						want = "unavailable"
					}
					if c.Status != want {
						t.Fatalf("physical %s: coverage=%+v", physicalID, c)
					}
				}
			}
			if physicalID == "missing" {
				if len(got.Documents) != 0 {
					t.Fatalf("logical model admitted missing physical schema: %+v", got.Documents)
				}
				continue
			}
			if len(got.Documents) != 2 || got.Documents[0].Reference.DBModelID != "chinook" || got.Documents[1].Reference.DBModelID != "chinook" {
				t.Fatalf("physical schema projection=%+v", got.Documents)
			}
			if baseline == nil {
				baseline = got
			} else if !reflect.DeepEqual(baseline, got) {
				t.Fatalf("logical reference changed physical search: %+v", got)
			}
		}
	}
}
