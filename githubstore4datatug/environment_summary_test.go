package githubstore4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

// planProjectFileSummary returns the "environments" summary of the project
// file the plan writes, and whether the plan writes the project file at all.
func planProjectFileSummary(t *testing.T, plan *facade4datatug.GitHubQuerySavePlan) ([]*datatug.ProjEnvBrief, bool) {
	t.Helper()
	for _, change := range plan.Changes {
		if change.Path == "demo-project-1/datatug-project.json" {
			var file datatug.ProjectFile
			if err := json.Unmarshal(change.Content, &file); err != nil {
				t.Fatalf("project file in plan: %v", err)
			}
			return file.Environments, true
		}
	}
	return nil, false
}

func summaryIDs(summary []*datatug.ProjEnvBrief) []string {
	ids := make([]string, len(summary))
	for i, brief := range summary {
		ids[i] = brief.ID
	}
	return ids
}

// datatug/datatug-cli#659: a hosted environment create commits the project
// file's rebuilt environments summary together with the environment file.
func TestEnvironmentProviderCreateCommitsProjectFileSummary(t *testing.T) {
	ctx := context.Background()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "create-environment", EnvironmentID: "staging"}
	plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "Staging", nil, result)
	if err != nil {
		t.Fatal(err)
	}
	summary, ok := planProjectFileSummary(t, plan)
	if !ok {
		t.Fatal("create-environment plan does not update the project file's environments summary")
	}
	want := append(append([]string{}, state.Order...), "staging")
	if got := summaryIDs(summary); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("summary ids %v, want the members of %v", got, want)
	}
	for _, brief := range summary {
		if brief.ID == "staging" && brief.Title != "Staging" {
			t.Fatalf("new environment brief %+v", brief)
		}
	}
	// The commit and its lost-response proof still agree on the whole plan.
	marker := facade4datatug.EnvironmentMarkerID(result.OperationID)
	commit, err := repo.CreateEnvironmentCommit(ctx, "work", createCommittedHead, marker, plan)
	if err != nil {
		t.Fatal(err)
	}
	if found, _, err := repo.FindEnvironmentCommit(ctx, "work", createCommittedHead, marker, plan, ""); err != nil || found != commit {
		t.Fatalf("proof %s %v", found, err)
	}
}

// memberNames lists the top-level member names of a JSON object in order.
func memberNames(t *testing.T, body []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	if _, err := dec.Token(); err != nil {
		t.Fatal(err)
	}
	var names []string
	for dec.More() {
		key, _ := dec.Token()
		names = append(names, key.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return names
}

// assertOnlyMembersChanged checks that after keeps every member of before,
// in place and byte for byte, except the named ones.
func assertOnlyMembersChanged(t *testing.T, before, after []byte, changed ...string) {
	t.Helper()
	var b, a map[string]json.RawMessage
	if json.Unmarshal(before, &b) != nil || json.Unmarshal(after, &a) != nil {
		t.Fatal("project file is not a JSON object")
	}
	for key, value := range b {
		if !slices.Contains(changed, key) && !bytes.Equal(a[key], value) {
			t.Fatalf("member %q changed:\n%s\n->\n%s", key, value, a[key])
		}
	}
	var kept []string
	for _, name := range memberNames(t, after) {
		if _, existed := b[name]; existed {
			kept = append(kept, name)
		}
	}
	if !slices.Equal(kept, memberNames(t, before)) {
		t.Fatalf("member order changed: %v -> %v", memberNames(t, before), memberNames(t, after))
	}
}

func demoProjectFile(t *testing.T, fake *queryFake) []byte {
	t.Helper()
	for _, entry := range fake.tree {
		if entry.Path == "demo-project-1/datatug-project.json" {
			return fake.files[entry.OID]
		}
	}
	t.Fatal("no project file")
	return nil
}

// datatug/datatug-cli#659: saving the order changes only environmentOrder and
// the summary, which follows that order; every other member keeps its bytes
// and position (the project file used to be re-serialized with sorted keys).
func TestEnvironmentProviderOrderCommitsMinimalProjectFileDiff(t *testing.T) {
	ctx := context.Background()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	before := demoProjectFile(t, fake)
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	order := slices.Clone(state.Order)
	slices.Reverse(order)
	result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "save-environment-order"}
	plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "", order, result)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 2 {
		t.Fatalf("plan %d changes", len(plan.Changes))
	}
	summary, ok := planProjectFileSummary(t, plan)
	if !ok || !slices.Equal(summaryIDs(summary), order) {
		t.Fatalf("summary %v, want %v", summaryIDs(summary), order)
	}
	after := plan.Changes[0].Content
	assertOnlyMembersChanged(t, before, after, "environments", "environmentOrder")
	// The appended order is laid out like the file's other members.
	encoded, _ := json.MarshalIndent(order, "  ", "  ")
	if !bytes.Contains(after, append([]byte("\n  \"environmentOrder\": "), encoded...)) {
		t.Fatalf("environmentOrder not in the file's layout:\n%s", after)
	}
}

// A create changes only the summary member of the project file.
func TestEnvironmentProviderCreateCommitsMinimalProjectFileDiff(t *testing.T) {
	ctx := context.Background()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	before := demoProjectFile(t, fake)
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "create-environment", EnvironmentID: "staging"}
	plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "Staging", nil, result)
	if err != nil {
		t.Fatal(err)
	}
	assertOnlyMembersChanged(t, before, plan.Changes[1].Content, "environments")
}

// A project file with members core cannot decode (a mistyped title, a future
// dataModels version) is carried opaquely: environment writes still work and
// change only the summary.
func TestEnvironmentProviderCreateCarriesOpaqueProjectFile(t *testing.T) {
	ctx := context.Background()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	before := []byte(`{"title":7,"dataModels":{"version":99,"future":true}}`)
	replaceEnvironmentFixtureFile(fake, "demo-project-1/datatug-project.json", before)
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "create-environment", EnvironmentID: "staging"}
	plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "Staging", nil, result)
	if err != nil {
		t.Fatal(err)
	}
	after := plan.Changes[1].Content
	if !bytes.HasPrefix(after, before[:len(before)-1]) || !strings.HasPrefix(string(after[len(before)-1:]), `,"environments":[`) {
		t.Fatalf("project file %s", after)
	}
}

// A project file whose summary is already in sync changes only environmentOrder.
func TestEnvironmentProviderOrderKeepsInSyncSummary(t *testing.T) {
	ctx := context.Background()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	order := slices.Clone(state.Order)
	slices.Reverse(order)
	summary := make([]map[string]string, len(order))
	for i, id := range order {
		summary[i] = map[string]string{"id": id}
	}
	body, _ := json.Marshal(map[string]any{"id": "datatug-demo-project", "environments": summary})
	replaceEnvironmentFixtureFile(fake, "demo-project-1/datatug-project.json", body)
	if state, err = repo.ReadEnvironmentState(ctx, "actor", scope, ""); err != nil {
		t.Fatal(err)
	}
	result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "save-environment-order"}
	plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "", order, result)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(order)
	want := string(body[:len(body)-1]) + `,"environmentOrder":` + string(encoded) + "}"
	if len(plan.Changes) != 2 || string(plan.Changes[0].Content) != want {
		t.Fatalf("plan %d changes, project file\n%s\nwant\n%s", len(plan.Changes), plan.Changes[0].Content, want)
	}
}

// Review of #163 (blocker): a null project file must never be committed as
// invalid JSON; it becomes an object holding the summary.
func TestEnvironmentProviderCreateOnNullProjectFileCommitsValidJSON(t *testing.T) {
	ctx := context.Background()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	replaceEnvironmentFixtureFile(fake, "demo-project-1/datatug-project.json", []byte(`null`))
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "create-environment", EnvironmentID: "staging"}
	plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "Staging", nil, result)
	if err != nil {
		t.Fatal(err)
	}
	summary, ok := planProjectFileSummary(t, plan)
	if !ok || !slices.Contains(summaryIDs(summary), "staging") {
		t.Fatalf("summary %v", summaryIDs(summary))
	}
	for _, change := range plan.Changes {
		if !json.Valid(change.Content) {
			t.Fatalf("%s is not valid JSON: %q", change.Path, change.Content)
		}
	}
}

// Review of #163: duplicate members converge (the decoder reads the last one),
// and CRLF files keep CRLF in the rewritten members.
func TestEnvironmentProviderOrderConvergesDuplicatesAndKeepsCRLF(t *testing.T) {
	ctx := context.Background()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	body := "{\r\n  \"environments\": [{\"id\": \"stale\"}],\r\n  \"environmentOrder\": [\"dev\"],\r\n  \"id\": \"p\",\r\n  \"Environments\": [{\"id\": \"stale2\"}],\r\n  \"EnvironmentOrder\": [\"local\"]\r\n}\r\n"
	replaceEnvironmentFixtureFile(fake, "demo-project-1/datatug-project.json", []byte(body))
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	order := slices.Clone(state.Order)
	slices.Reverse(order)
	result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "save-environment-order"}
	plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "", order, result)
	if err != nil {
		t.Fatal(err)
	}
	after := plan.Changes[0].Content
	var decoded struct {
		EnvironmentOrder []string `json:"environmentOrder"`
	}
	summary, _ := planProjectFileSummary(t, plan)
	if json.Unmarshal(after, &decoded) != nil || !slices.Equal(decoded.EnvironmentOrder, order) || !slices.Equal(summaryIDs(summary), order) {
		t.Fatalf("decoded order %v, summary %v, want %v:\n%s", decoded.EnvironmentOrder, summaryIDs(summary), order, after)
	}
	if bytes.Count(after, []byte("\n")) != bytes.Count(after, []byte("\r\n")) {
		t.Fatalf("mixed line endings:\n%q", after)
	}
}

// Review of datatug/datatug-core#476: core's in-place project-file edits
// require a bounded file. PrepareEnvironment reads it through the snapshot,
// which refuses any file over maxProjectReadFile.
func TestProjectSnapshotBoundsTheProjectFileForCoreEdits(t *testing.T) {
	if maxProjectReadFile > datatug.MaxProjectFileJSONSize {
		t.Fatalf("snapshot reads files of up to %d bytes; core edits project files of up to %d", maxProjectReadFile, datatug.MaxProjectFileJSONSize)
	}
}
