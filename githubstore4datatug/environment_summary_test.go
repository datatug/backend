package githubstore4datatug

import (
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

// datatug/datatug-cli#659: saving the order rewrites the summary in that order.
func TestEnvironmentProviderOrderCommitsProjectFileSummary(t *testing.T) {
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
	result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "save-environment-order"}
	plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "", order, result)
	if err != nil {
		t.Fatal(err)
	}
	summary, ok := planProjectFileSummary(t, plan)
	if !ok || !slices.Equal(summaryIDs(summary), order) {
		t.Fatalf("summary %v, want %v", summaryIDs(summary), order)
	}
}

// A project file whose members do not decode as a project file is refused
// rather than committed with a summary that cannot be rebuilt.
func TestEnvironmentProviderCreateRefusesUndecodableProjectFile(t *testing.T) {
	ctx := context.Background()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	replaceEnvironmentFixtureFile(fake, "demo-project-1/datatug-project.json", []byte(`{"title":7}`))
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "create-environment", EnvironmentID: "staging"}
	if plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "Staging", nil, result); err == nil || plan != nil {
		t.Fatalf("undecodable project file admitted: %v", err)
	}
}

// A project file whose summary is already in sync is written as the order save
// builds it, once.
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
	if len(plan.Changes) != 2 || !strings.HasPrefix(string(plan.Changes[0].Content), "{\n  \"environmentOrder\"") {
		t.Fatalf("plan %d changes, project file %s", len(plan.Changes), plan.Changes[0].Content)
	}
	if got, _ := planProjectFileSummary(t, plan); !slices.Equal(summaryIDs(got), order) {
		t.Fatalf("summary %v, want %v", summaryIDs(got), order)
	}
}
