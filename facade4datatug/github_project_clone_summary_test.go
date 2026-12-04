package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func clonedSummary(t *testing.T, manifest []byte) string {
	t.Helper()
	var file datatug.ProjectFile
	if err := json.Unmarshal(manifest, &file); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(file.Environments)
	return string(body)
}

// assertOnlySummaryChanged checks that after differs from before only in the
// "environments" member: every other member keeps its bytes.
func assertOnlySummaryChanged(t *testing.T, before, after []byte) {
	t.Helper()
	var b, a map[string]json.RawMessage
	if json.Unmarshal(before, &b) != nil || json.Unmarshal(after, &a) != nil {
		t.Fatal("manifest is not a JSON object")
	}
	delete(b, "environments")
	delete(a, "environments")
	if len(a) != len(b) {
		t.Fatalf("members changed: %d -> %d", len(b), len(a))
	}
	for key, value := range b {
		if !bytes.Equal(a[key], value) {
			t.Fatalf("member %q changed:\n%s\n->\n%s", key, value, a[key])
		}
	}
}

// datatug/datatug-cli#659: a GitHub project created from the demo template
// starts with a summary that matches its environments folder, even though the
// pinned template's own summary is in the wrong order and has no titles.
func TestGitHubTemplateCloneSyncsEnvironmentsSummary(t *testing.T) {
	command := githubCommand()
	_, service, _ := paidCreateFixture(t)
	files, err := command.cloneFiles(context.Background(), "destination", service.now())
	if err != nil {
		t.Fatal(err)
	}
	template, err := template4datatug.CloneDemoProject(command.Source.Binding.Folder, "destination", command.Title, service.now())
	if err != nil {
		t.Fatal(err)
	}
	manifest := command.Source.Binding.Folder + "/datatug-project.json"
	if got := clonedSummary(t, template[manifest]); got != `[{"id":"local"},{"id":"dev"},{"id":"prod"},{"id":"QA"},{"id":"UAT"}]` {
		t.Fatalf("pinned template summary changed (re-check this test after regenerating the template): %s", got)
	}
	if got := clonedSummary(t, files[manifest]); got != `[{"id":"local"},{"id":"dev"},{"id":"QA"},{"id":"UAT"},{"id":"prod"}]` {
		t.Fatalf("cloned summary %s", got)
	}
	assertOnlySummaryChanged(t, template[manifest], files[manifest])
	if len(files) != len(template) {
		t.Fatalf("files %d, template %d", len(files), len(template))
	}
	for name, content := range template {
		if name != manifest && !bytes.Equal(files[name], content) {
			t.Fatalf("%s changed", name)
		}
	}
}

// Cloning another project rebuilds its (drifted) summary from its environments.
func TestGitHubProjectCloneSyncsEnvironmentsSummary(t *testing.T) {
	command := cloneCommand()
	command.ReadSource = func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{
			"datatug-project.json":                       []byte(`{"id":"source-project","title":"Source","environments":[{"id":"prod"},{"id":"gone"},{"id":"dev"}]}`),
			"environments/README.md":                     []byte("not an environment"),
			"environments/dev/dev.env.json":              []byte(`{"id":"dev","title":"Dev"}`),
			"environments/dev/notes.json":                []byte(`{}`),
			"environments/prod/environment-summary.json": []byte(`{"id":"prod"}`),
			"environments/qa/qa.env.json":                []byte(`{"id":"qa","title":"QA env"}`),
			"environments/qa/environment-summary.json":   []byte(`{"id":"qa","title":"older"}`),
		}, nil
	}
	_, service, _ := paidCreateFixture(t)
	files, err := command.cloneFiles(context.Background(), "destination", service.now())
	if err != nil {
		t.Fatal(err)
	}
	if got := clonedSummary(t, files["datatug/datatug-project.json"]); got != `[{"id":"dev","title":"Dev"},{"id":"qa","title":"QA env"},{"id":"prod"}]` {
		t.Fatalf("cloned summary %s", got)
	}
}

func TestGitHubProjectCloneRefusesUnreadableEnvironments(t *testing.T) {
	for name, source := range map[string]map[string][]byte{
		"invalid environment": {"datatug-project.json": []byte(`{"id":"p"}`), "environments/dev/dev.env.json": []byte(`{bad`)},
		"foreign id":          {"datatug-project.json": []byte(`{"id":"p"}`), "environments/dev/dev.env.json": []byte(`{"id":"prod"}`)},
		"project file":        {"datatug-project.json": []byte(`{"id":"p","environmentOrder":"dev"}`), "environments/dev/dev.env.json": []byte(`{"id":"dev"}`)},
	} {
		t.Run(name, func(t *testing.T) {
			command := cloneCommand()
			command.ReadSource = func(context.Context) (map[string][]byte, error) { return source, nil }
			_, service, _ := paidCreateFixture(t)
			if files, err := command.cloneFiles(context.Background(), "destination", service.now()); !errors.Is(err, ErrGitHubProjectInvalid) || files != nil {
				t.Fatalf("admitted: %v", err)
			}
		})
	}
}

// Review of #163: an environment file may omit "id"; like core's file store,
// the clone takes it from the folder name.
func TestGitHubProjectCloneTakesEnvironmentIDFromFolder(t *testing.T) {
	command := cloneCommand()
	command.ReadSource = func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{
			"datatug-project.json":          []byte(`{"id":"source-project"}`),
			"environments/dev/dev.env.json": []byte(`{"title":"R&D"}`),
		}, nil
	}
	_, service, _ := paidCreateFixture(t)
	files, err := command.cloneFiles(context.Background(), "destination", service.now())
	if err != nil {
		t.Fatal(err)
	}
	if got := clonedSummary(t, files["datatug/datatug-project.json"]); got != `[{"id":"dev","title":"R\u0026D"}]` {
		t.Fatalf("cloned summary %s", got)
	}
	if string(files["datatug/environments/dev/dev.env.json"]) != `{"title":"R&D"}` {
		t.Fatal("environment file changed")
	}
}

// Review of datatug/datatug-core#476: an oversized project file is refused
// before core's in-place edit runs on it.
func TestGitHubProjectCloneRefusesOversizedProjectFile(t *testing.T) {
	command := cloneCommand()
	command.ReadSource = func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{
			"datatug-project.json":          []byte(`{"id":"source-project","x":"` + strings.Repeat("a", datatug.MaxProjectFileJSONSize) + `"}`),
			"environments/dev/dev.env.json": []byte(`{"id":"dev"}`),
		}, nil
	}
	_, service, _ := paidCreateFixture(t)
	if _, err := command.cloneFiles(context.Background(), "destination", service.now()); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("oversized project file: %v", err)
	}
}
