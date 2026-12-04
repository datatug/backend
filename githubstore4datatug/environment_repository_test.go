package githubstore4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"strings"
	"testing"
)

func environmentRepoScope() dto.EnvironmentScope {
	folder, owner, repo, branch := "demo-project-1", "owner", "repo", "work"
	id := int64(123)
	return dto.EnvironmentScope{StoreID: "github.com", ProjectID: "repo@owner@demo-project-1", AuthorityID: "datatug-cloud:github/1", Folder: &folder, Owner: &owner, Repository: &repo, ResolvedBranch: &branch, RepositoryID: &id}
}
func TestEnvironmentProviderAtomicCreateAndProof(t *testing.T) {
	ctx := context.Background()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "create-environment", EnvironmentID: "qa", PayloadDigest: "payload", AcceptedAt: "2026-10-21T00:00:00Z", ReplayUntil: "2026-10-28T00:00:00Z", Status: "pending"}
	plan, accepted, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "QA", nil, result)
	if err != nil {
		t.Fatal(err)
	}
	// The environment file, the project file with its rebuilt environments
	// summary (datatug/datatug-cli#659) and the operation marker.
	if len(plan.Changes) != 3 || plan.Response.BranchHead != createCommittedHead || accepted.AfterStateDigest == "" {
		t.Fatalf("plan %+v", plan)
	}
	marker := facade4datatug.EnvironmentMarkerID(result.OperationID)
	commit, err := repo.CreateEnvironmentCommit(ctx, "work", createCommittedHead, marker, plan)
	if err != nil {
		t.Fatal(err)
	}
	found, cursor, err := repo.FindEnvironmentCommit(ctx, "work", createCommittedHead, marker, plan, "")
	if err != nil || found != commit || cursor != "" {
		t.Fatalf("proof %s %s %v", found, cursor, err)
	}
	after, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	if facade4datatug.EnvironmentStateDigest(after) != accepted.AfterStateDigest {
		t.Fatalf("canonical digest mismatch %+v", after)
	}
	for _, change := range plan.Changes {
		if strings.Contains(string(change.Content), `"actor"`) {
			t.Fatal("raw actor leaked in provider bytes")
		}
	}
	if fake.createCount != 1 {
		t.Fatal("proof repeated mutation")
	}
}
func TestEnvironmentProviderOrderPreservesUnrelatedProperties(t *testing.T) {
	ctx := context.Background()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	for i, entry := range fake.tree {
		if entry.Path == "demo-project-1/datatug-project.json" {
			var metadata map[string]json.RawMessage
			if json.Unmarshal(fake.files[entry.OID], &metadata) != nil {
				t.Fatal("manifest")
			}
			metadata["customProperty"] = json.RawMessage(`{"keep":true}`)
			b, _ := json.Marshal(metadata)
			oid := testGitBlobOID(b)
			fake.files[oid] = b
			fake.tree[i] = githubauth4datatug.GitHubTreeEntry{Path: entry.Path, OID: oid, Mode: "100644", Type: "blob", Size: int64(len(b))}
		}
	}
	repo := &queryRepository{client: fake}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "save-environment-order"}
	plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "", state.Order, result)
	if err != nil {
		t.Fatal(err)
	}
	var metadata map[string]json.RawMessage
	if json.Unmarshal(plan.Changes[0].Content, &metadata) != nil || string(metadata["customProperty"]) != "{\n    \"keep\": true\n  }" {
		var custom map[string]bool
		if json.Unmarshal(metadata["customProperty"], &custom) != nil || !custom["keep"] {
			t.Fatalf("custom lost %s", plan.Changes[0].Content)
		}
	}
}

type environmentHistoryFake struct {
	*queryFake
	head    string
	history map[string]githubauth4datatug.GitHubCommit
}

func (f *environmentHistoryFake) GetRef(_ context.Context, branch string) (githubauth4datatug.GitHubRef, error) {
	return githubauth4datatug.GitHubRef{Name: branch, OID: f.head}, nil
}
func (f *environmentHistoryFake) GetCommit(ctx context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
	if c, ok := f.history[oid]; ok {
		return c, nil
	}
	return f.queryFake.GetCommit(ctx, oid)
}
func TestEnvironmentProviderProofResumesBeyond64Commits(t *testing.T) {
	ctx := context.Background()
	base := &queryFake{snapshotFake: newSnapshotFake(t)}
	repo := &queryRepository{client: base}
	scope := environmentRepoScope()
	state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
	if err != nil {
		t.Fatal(err)
	}
	result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "create-environment", EnvironmentID: "uat"}
	plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "UAT", nil, result)
	if err != nil {
		t.Fatal(err)
	}
	marker := facade4datatug.EnvironmentMarkerID(result.OperationID)
	commit, err := repo.CreateEnvironmentCommit(ctx, "work", createCommittedHead, marker, plan)
	if err != nil {
		t.Fatal(err)
	}
	history := &environmentHistoryFake{queryFake: base, head: commit, history: map[string]githubauth4datatug.GitHubCommit{}}
	for i := 0; i < 140; i++ {
		oid := fmt.Sprintf("%040x", i+1)
		history.history[oid] = githubauth4datatug.GitHubCommit{OID: oid, ParentOIDs: []string{history.head}, Message: "Unrelated commit"}
		history.head = oid
	}
	repo.client = history
	cursor := ""
	found := ""
	for batch := 0; batch < 4 && found == ""; batch++ {
		found, cursor, err = repo.FindEnvironmentCommit(ctx, "work", createCommittedHead, marker, plan, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if found == "" && cursor == "" {
			t.Fatal("lost traversal frontier")
		}
	}
	if found != commit || cursor != "" || base.createCount != 1 {
		t.Fatalf("resumed proof %s %s effects %d", found, cursor, base.createCount)
	}
}

func TestEnvironmentProviderCreateMembershipCapacity(t *testing.T) {
	for _, count := range []int{99, 100} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			ctx := context.Background()
			fake := &queryFake{snapshotFake: newSnapshotFake(t)}
			// Replace fixture membership with exactly the boundary under test.
			tree := fake.tree[:0]
			for _, e := range fake.tree {
				if !strings.Contains(e.Path, "/environments/") {
					tree = append(tree, e)
				}
			}
			fake.tree = tree
			for i := 0; i < count; i++ {
				id := fmt.Sprintf("env-%03d", i)
				b := []byte(fmt.Sprintf(`{"id":%q,"title":%q}`, id, id))
				oid := testGitBlobOID(b)
				fake.files[oid] = b
				fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/environments/" + id + "/" + id + ".env.json", Type: "blob", OID: oid, Mode: "100644", Size: int64(len(b))})
			}
			repo := &queryRepository{client: fake}
			scope := environmentRepoScope()
			state, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
			if err != nil {
				t.Fatal(err)
			}
			result := dto.EnvironmentOperationResult{OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111", Kind: "create-environment", EnvironmentID: "new-env"}
			plan, _, err := repo.PrepareEnvironment(ctx, "actor", scope, state.Revision, result.Kind, "New environment", nil, result)
			if count == 100 {
				if !errors.Is(err, facade4datatug.ErrEnvironmentInvalid) || plan != nil || fake.createCount != 0 {
					t.Fatalf("capacity accepted: plan=%v err=%v commits=%d", plan, err, fake.createCount)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if _, err = repo.CreateEnvironmentCommit(ctx, "work", createCommittedHead, facade4datatug.EnvironmentMarkerID(result.OperationID), plan); err != nil {
					t.Fatal(err)
				}
				after, err := repo.ReadEnvironmentState(ctx, "actor", scope, "")
				if err != nil || len(after.Environments) != 100 || fake.createCount != 1 {
					t.Fatalf("boundary after=%+v err=%v", after, err)
				}
			}
		})
	}
}
