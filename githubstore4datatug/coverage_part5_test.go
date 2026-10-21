package githubstore4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
)

func TestOpenRoot_HookFailures(t *testing.T) {
	ctx := context.Background()
	req := queryRequest()
	req.Query.ID = "q1"
	req.Query.Title = "Q1"

	oldOpenRoot := openScratchRoot
	openScratchRoot = func(string) (rootFS, error) {
		return nil, errors.New("simulated openRoot error")
	}

	if _, err := PreviewQueryMutation(ctx, req, nil); err == nil {
		t.Error("expected openRoot error in PreviewQueryMutation")
	}

	fake := newSnapshotFake(t)
	sqlBody := []byte("SELECT 1")
	oidBody := testGitBlobOID(sqlBody)
	fake.files[oidBody] = sqlBody
	goodDef := []byte(`{"id":"good","title":"Good","type":"SQL","createdAt":"2026-10-01T00:00:00Z"}`)
	oidGood := testGitBlobOID(goodDef)
	fake.files[oidGood] = goodDef
	snapGood := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/good.query.json": {Path: "queries/good.query.json", OID: oidGood, Size: int64(len(goodDef))},
		"queries/good.query.sql":  {Path: "queries/good.query.sql", OID: oidBody, Size: int64(len(sqlBody))},
	}}
	if _, err := snapGood.ReadQueryRevision(ctx, "", "good"); err == nil {
		t.Error("expected openRoot error in ReadQueryRevision")
	}
	openScratchRoot = oldOpenRoot
}

func TestProjectSetupPR_AdditionalBranches(t *testing.T) {
	ctx := context.Background()
	fakePR := newSetupPRFake()
	repo := &createRepository{client: fakePR}
	head := fakePR.refs["main"]
	scope := repo.Scope()

	// Permission != write
	scopeReadOnly := scope
	scopeReadOnly.Permission = "read"
	validFiles := map[string][]byte{
		"demo-project-1/datatug-project.json": []byte(`{"id":"demo"}`),
	}
	if _, _, err := repo.CreateSetupPullRequest(ctx, scopeReadOnly, "main", head, "op1", "marker", false, validFiles); !errors.Is(err, ErrGitHubCreateProof) {
		t.Error("expected ErrGitHubCreateProof for non-write scope")
	}

	// readFileAtHead error for workflow
	savedCommit := fakePR.commits[head]
	delete(fakePR.commits, head)
	if _, _, err := repo.CreateSetupPullRequest(ctx, scope, "main", head, "op1", "marker", true, validFiles); err == nil {
		t.Error("expected error when reading workflow at missing commit")
	}
	// readFileAtHead error for README
	if _, _, err := repo.CreateSetupPullRequest(ctx, scope, "main", head, "op1", "marker", false, validFiles); err == nil {
		t.Error("expected error when reading README at missing commit")
	}
	// RequiresWorkflowMutation error when readFileAtHead fails
	if _, err := repo.RequiresWorkflowMutation(ctx, "main", head, "demo-project-1"); err == nil {
		t.Error("expected error in RequiresWorkflowMutation when commit read fails")
	}
	fakePR.commits[head] = savedCommit

	// CreateSetupPullRequest: branch exists but refHead != expectedHead
	diffBranch := "datatug/setup-diffhead"
	fakePR.refs[diffBranch] = "other-head-oid"
	conflictMarker := "conflict-marker-1"
	markerBranch := setupBranchName(conflictMarker)
	fakePR.refs[markerBranch] = strings.Repeat("9", 40)
	if _, _, err := repo.CreateSetupPullRequest(ctx, scope, "main", head, "op1", conflictMarker, false, validFiles); !errors.Is(err, facade4datatug.ErrGitHubProjectConflict) {
		t.Errorf("expected ErrGitHubProjectConflict for refHead != expectedHead, got %v", err)
	}

	filesToVerify := map[string][]byte{
		"README.md":                           []byte("datatug-readme-entry:entry"),
		"demo-project-1/datatug-project.json": validFiles["demo-project-1/datatug-project.json"],
	}

	// VerifySetupFiles: GetTree error
	fakePR.commits[head] = githubauth4datatug.GitHubCommit{OID: head, TreeOID: "missing-tree"}
	if err := repo.VerifySetupFiles(ctx, head, filesToVerify); !errors.Is(err, facade4datatug.ErrGitHubSetupVerificationUnavailable) {
		t.Errorf("expected ErrGitHubSetupVerificationUnavailable on GetTree failure, got %v", err)
	}

	// VerifySetupFiles: GetBlob error
	manifestBytes := validFiles["demo-project-1/datatug-project.json"]
	manifestOID := testGitBlobOID(manifestBytes)
	treeEntry := githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/datatug-project.json", Type: "blob", Mode: "100644", Size: int64(len(manifestBytes)), OID: manifestOID}
	readmeEntry := githubauth4datatug.GitHubTreeEntry{Path: "README.md", Type: "blob", Mode: "100644", Size: 10, OID: "readme-oid"}
	fakePR.blobs["readme-oid"] = []byte("## DataTug projects\ndatatug-readme-entry:entry")
	fakePR.trees["custom-tree"] = []githubauth4datatug.GitHubTreeEntry{treeEntry, readmeEntry}
	fakePR.commits[head] = githubauth4datatug.GitHubCommit{OID: head, TreeOID: "custom-tree"}
	// Only the shared README needs a body read; copied files use exact Git object proof.
	delete(fakePR.blobs, "readme-oid")
	if err := repo.VerifySetupFiles(ctx, head, filesToVerify); !errors.Is(err, facade4datatug.ErrGitHubSetupVerificationUnavailable) {
		t.Errorf("expected ErrGitHubSetupVerificationUnavailable on GetBlob failure, got %v", err)
	}

	// VerifySetupFiles: managed README entry mismatch
	fakePR.blobs["readme-oid"] = []byte("## DataTug projects\nunrelated text")
	if err := repo.VerifySetupFiles(ctx, head, filesToVerify); !errors.Is(err, facade4datatug.ErrGitHubSetupFilesMismatch) {
		t.Errorf("expected ErrGitHubSetupFilesMismatch on content mismatch, got %v", err)
	}

	// VerifySetupFilesOnBranch: CurrentHead error
	if _, err := repo.VerifySetupFilesOnBranch(ctx, "nonexistent-branch", head, filesToVerify); !errors.Is(err, facade4datatug.ErrGitHubSetupVerificationUnavailable) {
		t.Errorf("expected ErrGitHubSetupVerificationUnavailable on CurrentHead failure, got %v", err)
	}

	// VerifySetupFilesOnBranch: GetCommit error in queue
	cBadParent := strings.Repeat("8", 40)
	fakePR.commits[cBadParent] = githubauth4datatug.GitHubCommit{OID: cBadParent, ParentOIDs: []string{"missing-parent"}}
	fakePR.refs["bad-ancestry"] = cBadParent
	if _, err := repo.VerifySetupFilesOnBranch(ctx, "bad-ancestry", head, filesToVerify); !errors.Is(err, facade4datatug.ErrGitHubSetupVerificationUnavailable) {
		t.Errorf("expected ErrGitHubSetupVerificationUnavailable on commit lookup failure, got %v", err)
	}

	// VerifySetupFilesOnBranch: commit.OID != oid
	cCorrupt := strings.Repeat("7", 40)
	fakePR.commits[cCorrupt] = githubauth4datatug.GitHubCommit{OID: "different-oid", ParentOIDs: []string{}}
	fakePR.refs["corrupt-commit"] = cCorrupt
	if _, err := repo.VerifySetupFilesOnBranch(ctx, "corrupt-commit", head, filesToVerify); !errors.Is(err, facade4datatug.ErrGitHubSetupVerificationUnavailable) {
		t.Errorf("expected ErrGitHubSetupVerificationUnavailable on commit OID mismatch, got %v", err)
	}
}

func setupBranchName(marker string) string {
	branchHash := sha256.Sum256([]byte("datatug-setup/1\x00" + marker))
	return "datatug/setup-" + hex.EncodeToString(branchHash[:12])
}

func TestQueryRepository_RemainingCases(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)
	testFake := &queryRepoTestFake{
		snapshotFake: fake,
		ref:          githubauth4datatug.GitHubRef{Name: "main", OID: createCommittedHead},
	}
	repo := &queryRepository{client: testFake}

	// PrepareQuerySave: legacy .sql.json exists
	req := queryRequest()
	req.Branch = "work"
	req.ExpectedBranchHead = createCommittedHead
	req.Query.FolderPath = ""
	req.Query.ID = "legacy"
	addSnapshotFile(t, fake, "queries/legacy.sql.json", `{"id":"legacy"}`)
	if _, err := repo.PrepareQuerySave(ctx, "demo-project-1", "datatug-demo-project", "work", req); !errors.Is(err, ErrUnsupportedExistingQuery) {
		t.Errorf("expected ErrUnsupportedExistingQuery for legacy query, got %v", err)
	}

	// FindQueryCommit: GetCommit error in queue
	cBad := strings.Repeat("6", 40)
	testFake.ref = githubauth4datatug.GitHubRef{Name: "main", OID: cBad}
	if _, err := repo.FindQueryCommit(ctx, "main", createCommittedHead, "marker", nil); !errors.Is(err, ErrGitHubQueryCommitProof) {
		t.Errorf("expected ErrGitHubQueryCommitProof when GetCommit fails in FindQueryCommit, got %v", err)
	}
}

func TestProjectAssets_EntitiesMissingBlob(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)

	// maxProjectAssets = 1 with 2 entities -> len(paths) > maxProjectAssets
	oldAssets := maxProjectAssets
	maxProjectAssets = 1
	snapTwoEntities := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"entities/e1/e1.entity.json": {Path: "entities/e1/e1.entity.json", OID: "oid1", Size: 10},
		"entities/e2/e2.entity.json": {Path: "entities/e2/e2.entity.json", OID: "oid2", Size: 10},
	}}
	if _, err := snapTwoEntities.Entities(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error when entity count exceeds maxProjectAssets")
	}
	maxProjectAssets = oldAssets

	// Missing blob for entity
	snapMissingEntity := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"entities/e1/e1.entity.json": {Path: "entities/e1/e1.entity.json", OID: "missing-oid", Size: 10},
	}}
	if _, err := snapMissingEntity.Entities(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error when reading entity candidate blob fails")
	}
	if _, err := snapMissingEntity.Entity(ctx, "e1"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error when reading entity pair blob fails")
	}
}

func TestProjectSnapshot_QueryFilesReadFailure(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)

	// ReadFile error in AllQueries
	snapReadFail := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/q.query.json": {Path: "queries/q.query.json", OID: "missing-oid", Size: 10},
	}}
	if _, err := snapReadFail.AllQueries(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error when ReadFile fails in AllQueries")
	}

	// ReadFile error in QueryFiles
	if _, _, err := snapReadFail.QueryFiles(ctx, "", "q"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error when ReadFile fails in QueryFiles")
	}
}
