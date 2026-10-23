package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/datatug/backend/template4datatug"
	"os"
	"strings"
	"testing"
	"time"
)

func TestGitHubCloneIdentityRewritePreservesOpaqueDataModels(t *testing.T) {
	fixture, err := os.ReadFile("../testdata/project-data-models-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	compact := func(raw json.RawMessage) string {
		t.Helper()
		var out bytes.Buffer
		if err := json.Compact(&out, raw); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	for _, tc := range []struct{ name, body string }{
		{"v1", string(fixture)},
		{"future version", strings.Replace(string(fixture), `"version": 1`, `"version": 99`, 1)},
		{"unknown reference grammar", strings.Replace(string(fixture), "modelspec://", "future-model://", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := cloneCommand()
			command.ReadSource = func(context.Context) (map[string][]byte, error) {
				return map[string][]byte{"datatug-project.json": []byte(tc.body), "queries/internal-id.query.sql": []byte("SELECT 1")}, nil
			}
			at := time.Date(2026, 10, 23, 12, 34, 56, 0, time.UTC)
			files, err := command.cloneFiles(context.Background(), "destination-project", at)
			if err != nil {
				t.Fatal(err)
			}
			var before, after map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tc.body), &before); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(files["datatug/datatug-project.json"], &after); err != nil {
				t.Fatal(err)
			}
			if len(before) != len(after) {
				t.Fatalf("manifest keys changed: before=%v after=%v", before, after)
			}
			for key, raw := range before {
				if key == "id" || key == "title" || key == "access" || key == "created" {
					continue
				}
				if compact(raw) != compact(after[key]) {
					t.Fatalf("opaque field %s changed: %s -> %s", key, raw, after[key])
				}
			}
			for key, value := range map[string]string{"id": "destination-project", "title": command.Title, "access": "protected"} {
				var got string
				if json.Unmarshal(after[key], &got) != nil || got != value {
					t.Fatalf("identity field %s=%s, want %q", key, after[key], value)
				}
			}
			if compact(after["created"]) != `{"at":"2026-10-23T12:34:56Z"}` {
				t.Fatalf("created=%s", after["created"])
			}
			if len(files) != 2 || string(files["datatug/queries/internal-id.query.sql"]) != "SELECT 1" {
				t.Fatalf("clone changed query or destination folder: %v", files)
			}
		})
	}
}

func TestTemplateCloneProofRefusesBeforeCapacityReservation(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	command := githubCommand()
	command.Source.Binding.Folder = strings.Repeat("f", 128) + "/" + strings.Repeat("g", 127)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	if command.Validate() != nil {
		t.Fatal("valid maximum-length template destination fixture rejected")
	}
	if _, err := service.CreateGitHubProject(context.Background(), command, repo); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("oversized template proof: %v", err)
	}
	if paidQuota(t, db).Allocated != 0 || repo.commitCount != 0 {
		t.Fatal("oversized template proof reserved capacity or mutated repository")
	}
}

func TestTemplateCloneProofPropagatesInvalidTemplateInput(t *testing.T) {
	command := githubCommand()
	if files, err := command.cloneFiles(context.Background(), "", time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC)); !errors.Is(err, template4datatug.ErrInvalidTemplate) || files != nil {
		t.Fatalf("invalid template identity returned files=%v err=%v", files, err)
	}
}
