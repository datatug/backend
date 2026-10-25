package githubstore4datatug

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type nonBlobReadClient struct {
	head    string
	treeOID string
	entries []githubauth4datatug.GitHubTreeEntry
}

func (c *nonBlobReadClient) Scope() githubauth4datatug.RepositoryScope {
	return githubauth4datatug.RepositoryScope{FirebaseUID: "actor", Repository: githubauth4datatug.GitHubRepository{ID: 91, Owner: "owner", Name: "repo"}, Permission: githubauth4datatug.RepositoryWrite}
}
func (c *nonBlobReadClient) GetRef(_ context.Context, branch string) (githubauth4datatug.GitHubRef, error) {
	return githubauth4datatug.GitHubRef{Name: branch, OID: c.head}, nil
}
func (c *nonBlobReadClient) GetCommit(_ context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
	return githubauth4datatug.GitHubCommit{OID: oid, TreeOID: c.treeOID}, nil
}
func (c *nonBlobReadClient) GetTree(_ context.Context, _ string) ([]githubauth4datatug.GitHubTreeEntry, error) {
	return c.entries, nil
}
func (c *nonBlobReadClient) CreateCommitOnBranch(context.Context, string, string, string, []githubauth4datatug.GitHubFileChange) (githubauth4datatug.GitHubCommit, error) {
	return githubauth4datatug.GitHubCommit{}, nil
}

func TestPublicDemoClient_CheckRedirect(t *testing.T) {
	client := publicDemoClient()
	if err := client.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("expected ErrUseLastResponse, got %v", err)
	}

	ctx := context.Background()
	// Corrupted archive header in clonePublicDemoArchive
	corrupted := bytes.Repeat([]byte{0x1f, 0x8b, 0x08, 0x00}, 10)
	if _, err := clonePublicDemoArchive(ctx, corrupted, strings.Repeat("a", 40), "tree"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for corrupted archive, got %v", err)
	}

	// Archive where content length != entry.Size
	commit := strings.Repeat("a", 40)
	var body bytes.Buffer
	gw := gzip.NewWriter(&body)
	tw := tar.NewWriter(gw)
	_ = tw.WriteHeader(&tar.Header{
		Name:     "datatug-demo-project-" + commit + "/demo-project-1/datatug-project.json",
		Typeflag: tar.TypeReg,
		Mode:     0644,
		Size:     100, // declared 100 bytes, but write only 10
	})
	_, _ = tw.Write([]byte("0123456789"))
	_ = tw.Close()
	_ = gw.Close()
	if _, err := clonePublicDemoArchive(ctx, body.Bytes(), commit, "tree"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for mismatched file size, got %v", err)
	}
}

func TestValidateBrowserSqliteConnection_FullCoverage(t *testing.T) {
	ctx := context.Background()

	// Valid matching connection
	fake := newSnapshotFake(t)
	snap, err := OpenProjectSnapshot(ctx, fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	query := datatug.QueryDef{Type: "SQL", ConnectionID: "chinook-sqlite"}
	if err := validateBrowserSqliteConnection(ctx, snap, query); err != nil {
		t.Fatalf("expected valid connection, got %v", err)
	}

	// Mismatched dataset
	mismatchedCatalog := []byte(`{
		"format": "datatug-connections-v1",
		"connections": [{
			"id": "chinook-sqlite",
			"dataset": "wrong-dataset"
		}]
	}`)
	oidBad := testGitBlobOID(mismatchedCatalog)
	fake.files[oidBad] = mismatchedCatalog
	snapBad := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"connections/demo-db.json": {Path: "connections/demo-db.json", OID: oidBad, Size: int64(len(mismatchedCatalog))},
	}}
	if err := validateBrowserSqliteConnection(ctx, snapBad, query); !errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		t.Errorf("expected ErrGitHubQueryInvalid for mismatched dataset, got %v", err)
	}

	// Count != 1 (duplicate chinook connection in catalog)
	dupCatalog := []byte(`{
		"format": "datatug-connections-v1",
		"connections": [
			{"id": "chinook-sqlite", "dataset": "chinook", "storage": "sqlite", "readiness": "public-api", "source": "https://demodb.dev/ovdb/v1/databases/chinook", "fixtureSha256": "7651ba378ac2fcd0dfc3c66fb101f7a7eed3ba39a612ec642b96e20702061f15", "browserFixture": {"url": "https://chinook.demodb.dev/data/chinook.sqlite", "bytes": 1007616}},
			{"id": "chinook-sqlite", "dataset": "chinook", "storage": "sqlite", "readiness": "public-api", "source": "https://demodb.dev/ovdb/v1/databases/chinook", "fixtureSha256": "7651ba378ac2fcd0dfc3c66fb101f7a7eed3ba39a612ec642b96e20702061f15", "browserFixture": {"url": "https://chinook.demodb.dev/data/chinook.sqlite", "bytes": 1007616}}
		]
	}`)
	oidDup := testGitBlobOID(dupCatalog)
	fake.files[oidDup] = dupCatalog
	snapDup := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"connections/demo-db.json": {Path: "connections/demo-db.json", OID: oidDup, Size: int64(len(dupCatalog))},
	}}
	if err := validateBrowserSqliteConnection(ctx, snapDup, query); !errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		t.Errorf("expected ErrGitHubQueryInvalid for duplicate connections, got %v", err)
	}
}

func TestProjectSetupPR_BranchesCoverage(t *testing.T) {
	ctx := context.Background()
	fakePR := newSetupPRFake()
	repo := &createRepository{client: fakePR}
	head := fakePR.refs["main"]
	scope := repo.Scope()

	// RequiresWorkflowMutation with existing matching workflow
	workflowPath := setupWorkflowPath("demo-project-1")
	matchingWorkflow := []byte(setupWorkflow("demo-project-1", "main"))
	fakePR.files[workflowPath] = matchingWorkflow
	fakePR.addCommit("main", strings.Repeat("b", 40), "add workflow", []string{head})
	newHead := strings.Repeat("b", 40)
	fakePR.refs["main"] = newHead

	reqMut, err := repo.RequiresWorkflowMutation(ctx, "main", newHead, "demo-project-1")
	if err != nil || reqMut {
		t.Errorf("expected RequiresWorkflowMutation=false for matching workflow, got %v, %v", reqMut, err)
	}

	// RequiresWorkflowMutation with conflict
	fakePR.files[workflowPath] = []byte("different workflow content")
	fakePR.addCommit("main", strings.Repeat("c", 40), "conflict workflow", []string{newHead})
	conflictHead := strings.Repeat("c", 40)
	fakePR.refs["main"] = conflictHead
	if _, err := repo.RequiresWorkflowMutation(ctx, "main", conflictHead, "demo-project-1"); !errors.Is(err, facade4datatug.ErrGitHubProjectConflict) {
		t.Errorf("expected ErrGitHubProjectConflict for differing workflow, got %v", err)
	}

	// CreateSetupPullRequest with oversized proof (>600KB)
	hugeProjectFiles := map[string][]byte{
		"demo-project-1/datatug-project.json": []byte(`{"id":"p","title":"P","access":"public"}`),
		"demo-project-1/huge.json":            bytes.Repeat([]byte("x"), 601*1024),
	}
	if _, _, err := repo.CreateSetupPullRequest(ctx, scope, "main", head, "op1", "marker", false, hugeProjectFiles); !errors.Is(err, facade4datatug.ErrGitHubProjectConflict) {
		t.Errorf("expected ErrGitHubProjectConflict for proof > 600KB, got %v", err)
	}

	// CreateSetupPullRequest with workflow conflict when ciEnabled = true
	validProjectFiles := map[string][]byte{
		"demo-project-1/datatug-project.json": []byte(`{"id":"p","title":"P","access":"public"}`),
	}
	if _, _, err := repo.CreateSetupPullRequest(ctx, scope, "main", conflictHead, "op1", "marker", true, validProjectFiles); !errors.Is(err, facade4datatug.ErrGitHubProjectConflict) {
		t.Errorf("expected ErrGitHubProjectConflict for workflow conflict in CreateSetupPullRequest, got %v", err)
	}

	// ReadSetupPullRequest with head branch mismatch
	pr := fakePR.prs[1]
	pr.HeadBranch = "different-branch"
	fakePR.prs[1] = pr
	setup := models4datatug.GitHubProjectSetupPR{
		Number:       1,
		RepositoryID: scope.RepositoryID,
		HeadBranch:   "expected-head-branch",
		BaseBranch:   "main",
		Commit:       head,
		URL:          pr.URL,
	}
	if _, _, _, err := repo.ReadSetupPullRequest(ctx, setup); !errors.Is(err, ErrGitHubCreateProof) {
		t.Errorf("expected ErrGitHubCreateProof on HeadBranch mismatch, got %v", err)
	}

	// readFileAtHead with non-blob entry in tree
	tree := fakePR.trees[fakePR.commits[head].TreeOID]
	tree = append(tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/subfolder", Type: "tree", Mode: "040000"})
	fakePR.trees[fakePR.commits[head].TreeOID] = tree
	if _, err := repo.readFileAtHead(ctx, head, "demo-project-1/subfolder"); !errors.Is(err, facade4datatug.ErrGitHubProjectConflict) {
		t.Errorf("expected ErrGitHubProjectConflict for non-blob entry, got %v", err)
	}

	// readFileAtHead with client not implementing blobReadClient
	fakeNoBlob := &nonBlobReadClient{head: createCommittedHead, treeOID: createTreeOID, entries: []githubauth4datatug.GitHubTreeEntry{{Path: "demo-project-1/datatug-project.json", Type: "blob", Mode: "100644", Size: 10, OID: "oid"}}}
	repoNoBlob := &createRepository{client: fakeNoBlob}
	if _, err := repoNoBlob.readFileAtHead(ctx, createCommittedHead, "demo-project-1/datatug-project.json"); !errors.Is(err, ErrGitHubCreateProof) {
		t.Errorf("expected ErrGitHubCreateProof for non-blobReadClient, got %v", err)
	}
}

func TestVerifySetupFiles_FullBranches(t *testing.T) {
	ctx := context.Background()
	fakePR := newSetupPRFake()
	repo := &createRepository{client: fakePR}
	head := fakePR.refs["main"]

	files := map[string][]byte{
		"README.md":                           []byte("datatug-readme-entry:- [demo](demo/) <!-- datatug:setup:marker -->\n"),
		"demo-project-1/datatug-project.json": []byte(`{"id":"demo"}`),
	}

	// VerifySetupFiles commit OID mismatch
	fakePR.commits[head] = githubauth4datatug.GitHubCommit{OID: "mismatched-oid"}
	if err := repo.VerifySetupFiles(ctx, head, files); !errors.Is(err, facade4datatug.ErrGitHubSetupFilesMismatch) {
		t.Errorf("expected ErrGitHubSetupFilesMismatch, got %v", err)
	}

	// VerifySetupFiles with client not implementing blobReadClient
	fakePR.commits[head] = githubauth4datatug.GitHubCommit{OID: head, TreeOID: fakePR.commits[head].TreeOID}
	fakeNoBlob := &nonBlobReadClient{head: createCommittedHead, treeOID: createTreeOID, entries: []githubauth4datatug.GitHubTreeEntry{{Path: "demo-project-1/datatug-project.json", Type: "blob", Mode: "100644", Size: 10, OID: "oid"}}}
	repoNoBlob := &createRepository{client: fakeNoBlob}
	if err := repoNoBlob.VerifySetupFiles(ctx, createCommittedHead, files); !errors.Is(err, facade4datatug.ErrGitHubSetupVerificationUnavailable) {
		t.Errorf("expected ErrGitHubSetupVerificationUnavailable, got %v", err)
	}

	// VerifySetupFilesOnBranch with commit not matching head and seen commit loop
	// Create cycle in commit ancestry
	c1 := strings.Repeat("1", 40)
	c2 := strings.Repeat("2", 40)
	fakePR.commits[c1] = githubauth4datatug.GitHubCommit{OID: c1, ParentOIDs: []string{c2}}
	fakePR.commits[c2] = githubauth4datatug.GitHubCommit{OID: c2, ParentOIDs: []string{c1}}
	fakePR.refs["cyclic"] = c1
	if _, err := repo.VerifySetupFilesOnBranch(ctx, "cyclic", strings.Repeat("9", 40), files); !errors.Is(err, facade4datatug.ErrGitHubSetupFilesMismatch) {
		t.Errorf("expected ErrGitHubSetupFilesMismatch for cyclic ancestry, got %v", err)
	}
}

func TestProjectAssets_AdditionalBranches(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)

	// SafeEnvironments: read error on one environment
	snapReadErr := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"environments/e1/e1.env.json": {Path: "environments/e1/e1.env.json", OID: "missing-oid", Size: 10},
	}}
	if _, err := snapReadErr.SafeEnvironments(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot on ReadFile failure in SafeEnvironments, got %v", err)
	}

	// SafeEnvironments: total > maxProjectAssetListLen
	oldAssetListLen := maxProjectAssetListLen
	maxProjectAssetListLen = 5
	envDef := []byte(`{"id":"env1","title":"Env 1"}`)
	oidEnv := testGitBlobOID(envDef)
	fake.files[oidEnv] = envDef
	snapEnv := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"environments/env1/env1.env.json": {Path: "environments/env1/env1.env.json", OID: oidEnv, Size: int64(len(envDef))},
	}}
	if _, err := snapEnv.SafeEnvironments(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for exceeded asset list length in SafeEnvironments, got %v", err)
	}
	maxProjectAssetListLen = oldAssetListLen

	// validateWebEntityMetadata: checks > 100
	hugeChecks := make([]map[string]any, 101)
	for i := range hugeChecks {
		hugeChecks[i] = map[string]any{"type": "not_null"}
	}
	checksRaw, _ := json.Marshal(hugeChecks)
	fieldWithHugeChecks := map[string]json.RawMessage{"checks": checksRaw}
	fieldsRaw, _ := json.Marshal([]map[string]json.RawMessage{fieldWithHugeChecks})
	if err := validateWebEntityMetadata(map[string]json.RawMessage{"fields": fieldsRaw}); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected error for >100 checks, got %v", err)
	}

	// validateWebEntityMetadata: check with title > 200
	checkBadTitle := []map[string]any{{"type": "not_null", "title": strings.Repeat("t", 201)}}
	badTitleRaw, _ := json.Marshal(checkBadTitle)
	fieldsBadTitle, _ := json.Marshal([]map[string]json.RawMessage{{"checks": badTitleRaw}})
	if err := validateWebEntityMetadata(map[string]json.RawMessage{"fields": fieldsBadTitle}); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected error for check title > 200, got %v", err)
	}
}
