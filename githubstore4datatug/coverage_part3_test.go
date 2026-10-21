package githubstore4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
)

type failLoadStore struct {
	datatug.RevisionedQueriesStore
}

func (failLoadStore) LoadQueryRevision(_ context.Context, _ string, _ ...datatug.StoreOption) (*datatug.StoredQuery, error) {
	return nil, errors.New("simulated load error")
}

func TestQueryRead_And_Codec_MkdirFailures(t *testing.T) {
	ctx := context.Background()
	req := queryRequest()
	req.Query.ID = "q1"
	req.Query.Title = "Q1"

	// Temporary file as tmp dir to trigger os.Mkdir failure in PreviewQueryMutation and ReadQueryRevision
	tmpFile, err := os.CreateTemp("", "scratch-fail-")
	if err != nil {
		t.Fatal(err)
	}
	_ = tmpFile.Close()
	defer func() { _ = os.Remove(tmpFile.Name()) }()

	oldMkdir := mkdirTemp
	mkdirTemp = func(dir, pattern string) (string, error) {
		return tmpFile.Name(), nil
	}
	if _, err := PreviewQueryMutation(ctx, req, nil); err == nil {
		t.Error("expected mkdir error when tmp is a file in PreviewQueryMutation")
	}

	fake := newSnapshotFake(t)
	sqlBody := []byte("SELECT 1")
	oidBody := testGitBlobOID(sqlBody)
	fake.files[oidBody] = sqlBody
	goodDef := []byte(`{"id":"good","title":"Good","type":"SQL","createdAt":"2026-10-21T12:00:00Z"}`)
	oidGood := testGitBlobOID(goodDef)
	fake.files[oidGood] = goodDef
	snapGood := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/good.query.json": {Path: "queries/good.query.json", OID: oidGood, Size: int64(len(goodDef))},
		"queries/good.query.sql":  {Path: "queries/good.query.sql", OID: oidBody, Size: int64(len(sqlBody))},
	}}
	if _, err := snapGood.ReadQueryRevision(ctx, "", "good"); err == nil {
		t.Error("expected mkdir error when tmp is a file in ReadQueryRevision")
	}
	mkdirTemp = oldMkdir

	// LoadQueryRevision failure in ReadQueryRevision
	oldStore := newProjectStore
	newProjectStore = func(p, path string) any {
		return failLoadStore{filestore.NewProjectStore(p, path).(datatug.RevisionedQueriesStore)}
	}
	res, err := snapGood.ReadQueryRevision(ctx, "", "good")
	if err != nil || res.SaveSupported {
		t.Errorf("expected SaveSupported=false when LoadQueryRevision fails, got %v, %+v", err, res)
	}
	newProjectStore = oldStore
}

func TestAuthorizeRepo_Hooks(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)
	dummyProvider := &githubauth4datatug.Provider{}

	// Test AuthorizeCreateRepositoryWithScopes success
	oldCreateWithScopes := authorizeCreateClientWithScopes
	authorizeCreateClientWithScopes = func(_ context.Context, _ *githubauth4datatug.Provider, _ string, _ githubauth4datatug.RepositoryRef, _ githubauth4datatug.RepositoryOperation, _ []string) (scopedCreateClient, error) {
		return &scopedCreateFake{head: "head"}, nil
	}
	createRepo, err := AuthorizeCreateRepositoryWithScopes(ctx, dummyProvider, "u", 1, "o", "r", []string{"repo"})
	if err != nil || createRepo == nil {
		t.Fatalf("expected successful AuthorizeCreateRepositoryWithScopes, got %v", err)
	}
	authorizeCreateClientWithScopes = oldCreateWithScopes

	// Test AuthorizeProjectStatusRepository success
	oldCreate := authorizeCreateClient
	authorizeCreateClient = func(_ context.Context, _ *githubauth4datatug.Provider, _ string, _ githubauth4datatug.RepositoryRef, _ githubauth4datatug.RepositoryOperation) (scopedCreateClient, error) {
		return &scopedCreateFake{head: "head"}, nil
	}
	statusRepo, err := AuthorizeProjectStatusRepository(ctx, dummyProvider, "u", 1, "o", "r")
	if err != nil || statusRepo == nil {
		t.Fatalf("expected successful AuthorizeProjectStatusRepository, got %v", err)
	}
	authorizeCreateClient = oldCreate

	// Test AuthorizeQueryRepository success
	oldQuery := authorizeQueryClient
	authorizeQueryClient = func(_ context.Context, _ *githubauth4datatug.Provider, _ string, _ githubauth4datatug.RepositoryRef, _ githubauth4datatug.RepositoryOperation) (scopedQueryClient, error) {
		return &queryFake{snapshotFake: fake}, nil
	}
	queryRepo, err := AuthorizeQueryRepository(ctx, dummyProvider, "u", 1, "o", "r")
	if err != nil || queryRepo == nil {
		t.Fatalf("expected successful AuthorizeQueryRepository, got %v", err)
	}
	authorizeQueryClient = oldQuery
}

func TestQueryRepository_DetailedEdges(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)
	testFake := &queryRepoTestFake{
		snapshotFake: fake,
		ref:          githubauth4datatug.GitHubRef{Name: "main", OID: createCommittedHead},
	}
	repo := &queryRepository{client: testFake}

	// Scope on valid repo
	scope := repo.Scope()
	if scope.RepositoryID != 123 {
		t.Errorf("expected scope repository 123, got %+v", scope)
	}

	// PrepareQuerySave: folder with non-empty path
	req := queryRequest()
	req.Branch = "work"
	req.ExpectedBranchHead = createCommittedHead
	req.Query.FolderPath = "analytics"
	req.Query.ID = "my-query"
	// Project ID mismatch: "wrong-id" vs demo-project-1
	if _, err := repo.PrepareQuerySave(ctx, "demo-project-1", "wrong-id", "work", req); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for project id mismatch, got %v", err)
	}

	// validateBrowserSqliteConnection catalog format mismatch
	badCatalog := []byte(`{"format":"invalid"}`)
	oidBadCat := testGitBlobOID(badCatalog)
	fake.files[oidBadCat] = badCatalog
	snapBadCat := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"connections/demo-db.json": {Path: "connections/demo-db.json", OID: oidBadCat, Size: int64(len(badCatalog))},
	}}
	if err := validateBrowserSqliteConnection(ctx, snapBadCat, datatug.QueryDef{Type: "SQL", ConnectionID: "chinook-sqlite"}); !errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		t.Error("expected error for catalog format mismatch")
	}

	// validateBrowserSqliteConnection with connection id mismatch
	catWithOther := []byte(`{"format":"` + datatug.ConnectionCatalogFormat + `","connections":[{"id":"other"}]}`)
	oidOtherCat := testGitBlobOID(catWithOther)
	fake.files[oidOtherCat] = catWithOther
	snapOtherCat := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"connections/demo-db.json": {Path: "connections/demo-db.json", OID: oidOtherCat, Size: int64(len(catWithOther))},
	}}
	if err := validateBrowserSqliteConnection(ctx, snapOtherCat, datatug.QueryDef{Type: "SQL", ConnectionID: "chinook-sqlite"}); !errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		t.Error("expected error when connection not matched in catalog")
	}

	// verifyQueryCommit failure cases
	plan := &facade4datatug.GitHubQuerySavePlan{Changes: []facade4datatug.GitHubQueryFileChange{
		{Path: "demo-project-1/queries/q.query.sql", Content: []byte("SELECT 1")},
	}}
	// nil plan
	if err := repo.verifyQueryCommit(ctx, githubauth4datatug.GitHubCommit{}, nil); !errors.Is(err, ErrGitHubQueryCommitProof) {
		t.Error("expected ErrGitHubQueryCommitProof for nil plan")
	}
	// tree error
	if err := repo.verifyQueryCommit(ctx, githubauth4datatug.GitHubCommit{TreeOID: "missing-tree"}, plan); !errors.Is(err, ErrGitHubQueryCommitProof) {
		t.Error("expected ErrGitHubQueryCommitProof for missing tree")
	}
	// entry missing in tree
	commit := githubauth4datatug.GitHubCommit{OID: createCommittedHead, TreeOID: createTreeOID, ParentOIDs: []string{createCommittedHead}, Message: "Save DataTug query; DataTug-Operation: marker"}
	if err := repo.verifyQueryCommit(ctx, commit, plan); !errors.Is(err, ErrGitHubQueryCommitProof) {
		t.Error("expected error for entry missing in tree")
	}
	// FindQueryCommit with marker matching commit but verifyQueryCommit failing
	childOID := "child123456789012345678901234567890123456"
	testFake.commit = githubauth4datatug.GitHubCommit{OID: childOID, TreeOID: createTreeOID, ParentOIDs: []string{createCommittedHead}, Message: "Save DataTug query; DataTug-Operation: marker"}
	testFake.ref = githubauth4datatug.GitHubRef{Name: "main", OID: childOID}
	if _, err := repo.FindQueryCommit(ctx, "main", createCommittedHead, "marker", plan); !errors.Is(err, ErrGitHubQueryCommitProof) {
		t.Error("expected ErrGitHubQueryCommitProof when verifyQueryCommit fails in FindQueryCommit")
	}
}

func TestProjectClone_DetailedEdges(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)

	// PrivateCloneFiles with len <= 32
	snapSmall := &ProjectSnapshot{client: fake, tree: createTreeOID, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"datatug-project.json": {Path: "datatug-project.json", OID: fake.tree[0].OID, Size: fake.tree[0].Size},
	}}
	// Manifest with empty ID
	emptyIDManifest := []byte(`{"id":"","title":"T","access":"public"}`)
	oidEmpty := testGitBlobOID(emptyIDManifest)
	fake.files[oidEmpty] = emptyIDManifest
	snapSmall.files["datatug-project.json"] = githubauth4datatug.GitHubTreeEntry{Path: "datatug-project.json", OID: oidEmpty, Size: int64(len(emptyIDManifest))}
	if _, err := snapSmall.PrivateCloneFiles(ctx, createTreeOID); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for empty ID manifest, got %v", err)
	}

	// Name with length > 1024 or slash count > 32
	longName := strings.Repeat("a", 1025)
	snapLongName := &ProjectSnapshot{client: fake, tree: createTreeOID, files: map[string]githubauth4datatug.GitHubTreeEntry{
		longName: {Path: longName, OID: "oid", Size: 10},
	}}
	if _, err := snapLongName.CloneFiles(ctx, createTreeOID); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected ErrInvalidProjectSnapshot for name > 1024")
	}

	// Total project bytes > 450KB
	bigContent := bytes.Repeat([]byte("a"), 460*1024)
	oidBig := testGitBlobOID(bigContent)
	fake.files[oidBig] = bigContent
	snapBig := &ProjectSnapshot{client: fake, tree: createTreeOID, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"datatug-project.json": fake.tree[0],
		"data/huge.json":       {Path: "data/huge.json", OID: oidBig, Size: int64(len(bigContent))},
	}}
	if _, err := snapBig.CloneFiles(ctx, createTreeOID); err == nil || !strings.Contains(err.Error(), "invalid GitHub project snapshot") {
		t.Errorf("expected error for project size > 450KB, got %v", err)
	}
}

func TestProjectAssets_DetailedEdges(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)

	// Entities: total > maxProjectAssetListLen
	oldAssetListLen := maxProjectAssetListLen
	maxProjectAssetListLen = 5
	entityDef := []byte(`{"id":"e1","title":"E1"}`)
	oidEntity := testGitBlobOID(entityDef)
	fake.files[oidEntity] = entityDef
	snapEntity := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"entities/e1.entity.json": {Path: "entities/e1.entity.json", OID: oidEntity, Size: int64(len(entityDef))},
	}}
	if _, err := snapEntity.Entities(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for exceeded asset list length in Entities")
	}

	// SafeEnvironments: len(paths) > maxProjectAssets
	oldMaxAssets := maxProjectAssets
	maxProjectAssets = 1
	snapTwoEnvs := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"environments/e1/e1.env.json": {Path: "environments/e1/e1.env.json", OID: "oid1", Size: 10},
		"environments/e2/e2.env.json": {Path: "environments/e2/e2.env.json", OID: "oid2", Size: 10},
	}}
	if _, err := snapTwoEnvs.SafeEnvironments(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error when env count exceeds maxProjectAssets")
	}
	maxProjectAssets = oldMaxAssets
	maxProjectAssetListLen = oldAssetListLen

	// decodeEntityDocument where document is null
	if _, _, err := decodeEntityDocument([]byte("null"), "ent"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error when document is null in decodeEntityDocument")
	}
	// decodeEntityDocument where rawID is malformed json
	if _, _, err := decodeEntityDocument([]byte(`{"id": {invalid`), "ent"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error when rawID is malformed in decodeEntityDocument")
	}

	// validateWebEntityMetadata: len(fields) > 1000
	hugeFields := make([]map[string]json.RawMessage, 1001)
	for i := range hugeFields {
		hugeFields[i] = map[string]json.RawMessage{"name": json.RawMessage(`"f"`)}
	}
	rawFields, _ := json.Marshal(hugeFields)
	if err := validateWebEntityMetadata(map[string]json.RawMessage{"fields": rawFields}); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for >1000 fields")
	}
}

func TestProjectSetupPR_DetailedEdges(t *testing.T) {
	ctx := context.Background()
	fakePR := newSetupPRFake()
	repo := &createRepository{client: fakePR}

	// CreateSetupPullRequest: folder == ""
	scope := repo.Scope()
	if _, _, err := repo.CreateSetupPullRequest(ctx, scope, "main", createCommittedHead, "op1", "marker", false, map[string][]byte{"no-folder": nil}); !errors.Is(err, ErrGitHubCreateProof) {
		t.Error("expected ErrGitHubCreateProof when folder cannot be determined")
	}

	// ReadSetupPullRequest: URL mismatch or head branch mismatch
	setup := models4datatug.GitHubProjectSetupPR{Number: 1, RepositoryID: scope.RepositoryID, HeadBranch: "datatug/setup-123", BaseBranch: "main", Commit: createCommittedHead, URL: "http://other"}
	if _, _, _, err := repo.ReadSetupPullRequest(ctx, setup); !errors.Is(err, ErrGitHubCreateProof) {
		t.Error("expected ErrGitHubCreateProof on PR URL mismatch")
	}

	// VerifySetupFiles: GetCommit error or OID mismatch
	files := map[string][]byte{"README.md": []byte("datatug-readme-entry:entry"), "datatug-project.json": []byte(`{}`)}
	if err := repo.VerifySetupFiles(ctx, strings.Repeat("b", 40), files); !errors.Is(err, facade4datatug.ErrGitHubSetupVerificationUnavailable) {
		t.Errorf("expected ErrGitHubSetupVerificationUnavailable on commit lookup failure, got %v", err)
	}

	// VerifySetupFilesOnBranch: GetCommit error in queue
	if _, err := repo.VerifySetupFilesOnBranch(ctx, "main", strings.Repeat("b", 40), files); !errors.Is(err, facade4datatug.ErrGitHubSetupFilesMismatch) {
		t.Errorf("expected ErrGitHubSetupFilesMismatch when merged commit not in ancestry, got %v", err)
	}
}
