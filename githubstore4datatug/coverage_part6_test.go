package githubstore4datatug

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func TestProjectAssets_NamePatternErrors(t *testing.T) {
	// Pattern with length != 1
	bodyTooMany := []byte(`{"id":"e1","title":"E1","fields":[{"id":"f1","type":"string","namePattern":{"regexp":".*","extra":"bad"}}]}`)
	if _, _, err := decodeEntityDocument(bodyTooMany, "e1"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for namePattern with multiple keys")
	}

	bodyEmpty := []byte(`{"id":"e1","title":"E1","fields":[{"id":"f1","type":"string","namePattern":{}}]}`)
	if _, _, err := decodeEntityDocument(bodyEmpty, "e1"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for empty namePattern")
	}

	bodyInvalidJSON := []byte(`{"id":"e1","title":"E1","fields":[{"id":"f1","type":"string","namePattern":123}]}`)
	if _, _, err := decodeEntityDocument(bodyInvalidJSON, "e1"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for invalid namePattern json")
	}
}

type mockDirEntry struct {
	name  string
	isDir bool
	mode  fs.FileMode
}

func (m mockDirEntry) Name() string               { return m.name }
func (m mockDirEntry) IsDir() bool                { return m.isDir }
func (m mockDirEntry) Type() fs.FileMode          { return m.mode }
func (m mockDirEntry) Info() (fs.FileInfo, error) { return nil, nil }

type mockRootFS struct {
	mkdirAllErr  error
	writeFileErr error
	openErr      error
	readDirErr   error
	closeErr     error
	readFileErr  error
	entries      []os.DirEntry
	readContent  []byte
}

func (m *mockRootFS) Close() error { return nil }
func (m *mockRootFS) MkdirAll(string, os.FileMode) error {
	return m.mkdirAllErr
}
func (m *mockRootFS) WriteFile(string, []byte, os.FileMode) error {
	return m.writeFileErr
}
func (m *mockRootFS) Open(string) (dirEntryReader, error) {
	if m.openErr != nil {
		return nil, m.openErr
	}
	return &mockDirReader{entries: m.entries, readDirErr: m.readDirErr, closeErr: m.closeErr}, nil
}
func (m *mockRootFS) ReadFile(string) ([]byte, error) {
	if m.readFileErr != nil {
		return nil, m.readFileErr
	}
	return m.readContent, nil
}

type mockDirReader struct {
	entries    []os.DirEntry
	readDirErr error
	closeErr   error
}

func (r *mockDirReader) ReadDir(int) ([]os.DirEntry, error) {
	return r.entries, r.readDirErr
}
func (r *mockDirReader) Close() error {
	return r.closeErr
}

func TestPreviewQueryMutation_ScratchErrors(t *testing.T) {
	ctx := context.Background()
	req := queryRequest()
	req.Query.ID = "q1"
	req.Query.Title = "Q1"
	req.Query.Text = "SELECT 1"

	// 1. Validation failure: empty ID
	badReq := queryRequest()
	badReq.Query.ID = ""
	if _, err := PreviewQueryMutation(ctx, badReq, nil); err == nil {
		t.Error("expected error on empty query ID")
	}

	// 2. Total > maxQueryPreviewBytes
	bigSnapshot := map[string][]byte{
		"queries/q1.query.json": make([]byte, (maxQueryPreviewBytes/2)+1),
		"queries/q1.query.sql":  make([]byte, (maxQueryPreviewBytes/2)+1),
	}
	if _, err := PreviewQueryMutation(ctx, req, bigSnapshot); !errors.Is(err, ErrInvalidQuerySnapshot) {
		t.Error("expected ErrInvalidQuerySnapshot when total > maxQueryPreviewBytes")
	}

	// 3. Multi-doc trailing JSON
	multiDoc := map[string][]byte{
		"queries/q1.query.json": []byte(`{"id":"q1","title":"Q1"}{"trailing":true}`),
	}
	if _, err := PreviewQueryMutation(ctx, req, multiDoc); !errors.Is(err, ErrUnsupportedExistingQuery) {
		t.Error("expected ErrUnsupportedExistingQuery on multi-doc JSON")
	}

	if _, err := openScratchRoot("/nonexistent/scratch/dir"); err == nil {
		t.Error("expected error for nonexistent dir in openScratchRoot")
	}

	oldOpen := openScratchRoot
	defer func() { openScratchRoot = oldOpen }()

	// 4. MkdirAll error
	openScratchRoot = func(string) (rootFS, error) {
		return &mockRootFS{mkdirAllErr: errors.New("mkdirAll error")}, nil
	}
	if _, err := PreviewQueryMutation(ctx, req, nil); err == nil {
		t.Error("expected mkdirAll error")
	}

	// 5. WriteFile error
	openScratchRoot = func(string) (rootFS, error) {
		return &mockRootFS{writeFileErr: errors.New("writeFile error")}, nil
	}
	snap := map[string][]byte{"queries/q1.query.sql": []byte("SELECT 1")}
	if _, err := PreviewQueryMutation(ctx, req, snap); err == nil {
		t.Error("expected writeFile error")
	}

	// 6. Open error
	openScratchRoot = func(string) (rootFS, error) {
		return &mockRootFS{openErr: errors.New("open error")}, nil
	}
	if _, err := PreviewQueryMutation(ctx, req, nil); err == nil {
		t.Error("expected open error")
	}

	// 7. ReadDir error
	openScratchRoot = func(string) (rootFS, error) {
		return &mockRootFS{readDirErr: errors.New("readDir error")}, nil
	}
	if _, err := PreviewQueryMutation(ctx, req, nil); err == nil {
		t.Error("expected readDir error")
	}

	// 8. Non-regular entry in ReadDir
	openScratchRoot = func(string) (rootFS, error) {
		return &mockRootFS{
			entries: []os.DirEntry{
				mockDirEntry{name: "q1.query.subdir", isDir: true, mode: fs.ModeDir},
			},
		}, nil
	}
	if _, err := PreviewQueryMutation(ctx, req, nil); !errors.Is(err, ErrInvalidQuerySnapshot) {
		t.Error("expected ErrInvalidQuerySnapshot on non-regular file entry")
	}

	// 9. ReadFile error
	openScratchRoot = func(string) (rootFS, error) {
		return &mockRootFS{
			entries: []os.DirEntry{
				mockDirEntry{name: "q1.query.sql", isDir: false, mode: 0644},
			},
			readFileErr: errors.New("readFile error"),
		}, nil
	}
	if _, err := PreviewQueryMutation(ctx, req, nil); !errors.Is(err, ErrInvalidQuerySnapshot) {
		t.Error("expected ErrInvalidQuerySnapshot on ReadFile error")
	}
}

func TestQueryRead_RemainingErrors(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)

	// ReadQueryRevision where fields == nil (definition is "null")
	nullDef := []byte("null")
	oidNull := testGitBlobOID(nullDef)
	fake.files[oidNull] = nullDef
	sqlBody := []byte("SELECT 1")
	oidBody := testGitBlobOID(sqlBody)
	fake.files[oidBody] = sqlBody

	snapNull := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/qnull.query.json": {Path: "queries/qnull.query.json", OID: oidNull, Size: int64(len(nullDef))},
		"queries/qnull.query.sql":  {Path: "queries/qnull.query.sql", OID: oidBody, Size: int64(len(sqlBody))},
	}}
	if _, err := snapNull.ReadQueryRevision(ctx, "", "qnull"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected ErrInvalidProjectSnapshot when definition is null")
	}

	oldOpen := openScratchRoot
	defer func() { openScratchRoot = oldOpen }()

	goodDef := []byte(`{"id":"good","title":"Good","type":"SQL","createdAt":"2026-10-01T00:00:00Z"}`)
	oidGood := testGitBlobOID(goodDef)
	fake.files[oidGood] = goodDef
	snapGood := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/good.query.json": {Path: "queries/good.query.json", OID: oidGood, Size: int64(len(goodDef))},
		"queries/good.query.sql":  {Path: "queries/good.query.sql", OID: oidBody, Size: int64(len(sqlBody))},
	}}

	// MkdirAll error in ReadQueryRevision
	openScratchRoot = func(string) (rootFS, error) {
		return &mockRootFS{mkdirAllErr: errors.New("mkdirAll error")}, nil
	}
	if _, err := snapGood.ReadQueryRevision(ctx, "", "good"); err == nil {
		t.Error("expected error on MkdirAll failure in ReadQueryRevision")
	}

	// WriteFile error in ReadQueryRevision
	openScratchRoot = func(string) (rootFS, error) {
		return &mockRootFS{writeFileErr: errors.New("writeFile error")}, nil
	}
	if _, err := snapGood.ReadQueryRevision(ctx, "", "good"); err == nil {
		t.Error("expected error on WriteFile failure in ReadQueryRevision")
	}
}

func TestProjectSnapshot_PrefixAndDuplicateFiles(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)

	// Tree entry without prefix
	otherOID := testGitBlobOID([]byte("other"))
	fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{
		Path: "outside/file.txt",
		Type: "blob",
		OID:  otherOID,
		Mode: "100644",
		Size: 5,
	})
	snap, err := OpenProjectSnapshotAtHead(ctx, fake, "demo-project-1", "main", createCommittedHead)
	if err != nil {
		t.Fatalf("unexpected error for tree with outside file: %v", err)
	}
	if _, ok := snap.files["file.txt"]; ok {
		t.Error("outside file should not be in snapshot.files")
	}

	// Duplicate relative file
	fake2 := newSnapshotFake(t)
	fake2.tree = append(fake2.tree, githubauth4datatug.GitHubTreeEntry{
		Path: "demo-project-1/datatug-project.json",
		Type: "blob",
		OID:  otherOID,
		Mode: "100644",
		Size: 5,
	})
	// But allFiles check triggers before relative duplicate unless allFiles has duplicate path
	// Which OpenProjectSnapshotAtHead checks at line 82: `if _, found := snapshot.allFiles[entry.Path]; found`
	if _, err := OpenProjectSnapshotAtHead(ctx, fake2, "demo-project-1", "main", createCommittedHead); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected ErrInvalidProjectSnapshot for duplicate tree entry")
	}
}

func TestPublicProjectClone_CorruptTarStream(t *testing.T) {
	ctx := context.Background()
	// Gzip containing garbage that fails tar.Next()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, _ = gw.Write([]byte("not a valid tar header at all, definitely garbage data"))
	_ = gw.Close()

	if _, err := clonePublicDemoArchive(ctx, buf.Bytes(), "commit", "tree"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected ErrInvalidProjectSnapshot for corrupted tar stream")
	}
}

func TestProjectCreateRepository_RemainingBranches(t *testing.T) {
	ctx := context.Background()

	// 1. verifyCommitFiles fails in CreateFilesCommit
	files := map[string][]byte{"datatug/datatug-project.json": []byte(`{"id":"p1"}`), "datatug/queries/q.query.json": []byte(`{"id":"q"}`)}
	fake := testCreateRepo(files, "msg")
	fake.tree = []githubauth4datatug.GitHubTreeEntry{} // empty tree -> verifyCommitFiles fails
	repo := &createRepository{client: fake}
	if _, err := repo.CreateFilesCommit(ctx, "main", createExpectedHead, "msg", files); !errors.Is(err, ErrGitHubCreateProof) {
		t.Errorf("expected ErrGitHubCreateProof when verifyCommitFiles fails, got %v", err)
	}

	// 2. FindCommitByMarker exceeds ancestry depth limit
	fake2 := newSetupPRFake()
	startOID := fmt.Sprintf("%040x", 1)
	fake2.refs["main"] = startOID
	for i := 1; i <= 70; i++ {
		cur := fmt.Sprintf("%040x", i)
		parent := fmt.Sprintf("%040x", i+1)
		fake2.commits[cur] = githubauth4datatug.GitHubCommit{
			OID:        cur,
			ParentOIDs: []string{parent},
			Message:    "ordinary commit",
		}
	}
	repo2 := &createRepository{client: fake2}
	if _, err := repo2.FindCommitByMarker(ctx, "main", createExpectedHead, "marker", files); !errors.Is(err, ErrGitHubCreateProof) {
		t.Errorf("expected ErrGitHubCreateProof when ancestry limit is exceeded, got %v", err)
	}
}

type failCommitPRFake struct {
	*setupPRFake
	failCommit bool
}

func (f *failCommitPRFake) CreateCommitOnBranch(ctx context.Context, branch, expected, message string, changes []githubauth4datatug.GitHubFileChange) (githubauth4datatug.GitHubCommit, error) {
	if f.failCommit {
		return githubauth4datatug.GitHubCommit{}, errors.New("simulated commit failure")
	}
	return f.setupPRFake.CreateCommitOnBranch(ctx, branch, expected, message, changes)
}

type failBranchRecoveryFake struct {
	*setupPRFake
	refCalls int
	branch   string
}

func (f *failBranchRecoveryFake) GetRef(ctx context.Context, b string) (githubauth4datatug.GitHubRef, error) {
	if b == f.branch {
		f.refCalls++
		if f.refCalls <= 2 {
			return githubauth4datatug.GitHubRef{}, errors.New("not found yet")
		}
		return githubauth4datatug.GitHubRef{Name: b, OID: createExpectedHead}, nil
	}
	return f.setupPRFake.GetRef(ctx, b)
}

func (f *failBranchRecoveryFake) CreateCommitOnBranch(ctx context.Context, branch, expected, message string, changes []githubauth4datatug.GitHubFileChange) (githubauth4datatug.GitHubCommit, error) {
	return githubauth4datatug.GitHubCommit{}, errors.New("simulated commit failure")
}

func TestProjectSetupPR_RemainingRecoveryBranches(t *testing.T) {
	ctx := context.Background()
	scope := facade4datatug.GitHubCreateRepositoryScope{RepositoryID: 91, ActorID: "actor", Owner: "owner", Name: "repo", Permission: "write"}
	files := map[string][]byte{"demo-project-1/datatug-project.json": []byte(`{"id":"p1"}`)}

	// 1. Client does not implement setupPRClient
	repoNoSetup := &createRepository{client: &scopedCreateFake{}}
	if _, _, err := repoNoSetup.CreateSetupPullRequest(ctx, scope, "main", createExpectedHead, "op1", "marker", false, files); !errors.Is(err, ErrGitHubCreateProof) {
		t.Error("expected ErrGitHubCreateProof when client does not implement setupPRClient")
	}

	// 2. readFileAtHead: client.GetTree returns error
	fakePR := newSetupPRFake()
	cNoTree := strings.Repeat("9", 40)
	fakePR.commits[cNoTree] = githubauth4datatug.GitHubCommit{OID: cNoTree, TreeOID: "missing-tree"}
	repoPR := &createRepository{client: fakePR}
	if _, _, err := repoPR.CreateSetupPullRequest(ctx, scope, "main", cNoTree, "op1", "marker", false, files); !errors.Is(err, ErrGitHubCreateProof) {
		t.Error("expected ErrGitHubCreateProof when GetTree fails in readFileAtHead")
	}

	// 3. CreateBranchRef fails, branchHead == expectedHead, CreateFilesCommit fails, FindCommitByMarker returns empty
	marker := "fail-recovery-1"
	bName := setupBranchName(marker)
	fakePR2 := &failBranchRecoveryFake{setupPRFake: newSetupPRFake(), branch: bName}
	fakePR2.createBranchErr = errors.New("cannot create branch")
	repoPR2 := &createRepository{client: fakePR2}
	if _, _, err := repoPR2.CreateSetupPullRequest(ctx, scope, "main", strings.Repeat("a", 40), "op2", marker, false, files); !errors.Is(err, ErrGitHubCreateProof) {
		t.Errorf("expected ErrGitHubCreateProof on failed recovery after CreateBranchRef error, got %v", err)
	}

	// 4. CreateBranchRef succeeds, CreateFilesCommit fails, FindCommitByMarker returns empty
	fakePR3 := &failCommitPRFake{setupPRFake: newSetupPRFake(), failCommit: true}
	marker3 := "fail-recovery-2"
	repoPR3 := &createRepository{client: fakePR3}
	if _, _, err := repoPR3.CreateSetupPullRequest(ctx, scope, "main", strings.Repeat("a", 40), "op3", marker3, false, files); !errors.Is(err, ErrGitHubCreateProof) {
		t.Errorf("expected ErrGitHubCreateProof on failed commit after branch creation, got %v", err)
	}

	// 5. Branch already exists at expectedHead, CreateFilesCommit fails, FindCommitByMarker returns empty
	fakePR4 := &failCommitPRFake{setupPRFake: newSetupPRFake(), failCommit: true}
	marker4 := "fail-recovery-3"
	bName4 := setupBranchName(marker4)
	fakePR4.refs[bName4] = strings.Repeat("a", 40)
	repoPR4 := &createRepository{client: fakePR4}
	if _, _, err := repoPR4.CreateSetupPullRequest(ctx, scope, "main", strings.Repeat("a", 40), "op4", marker4, false, files); !errors.Is(err, ErrGitHubCreateProof) {
		t.Errorf("expected ErrGitHubCreateProof on existing branch when commit creation fails, got %v", err)
	}
}

type queryPart6Fake struct {
	*snapshotFake
	refErr  error
	refOID  string
	commits map[string]githubauth4datatug.GitHubCommit
	trees   map[string][]githubauth4datatug.GitHubTreeEntry
}

func (f *queryPart6Fake) Scope() githubauth4datatug.RepositoryScope {
	return githubauth4datatug.RepositoryScope{FirebaseUID: "actor", Repository: githubauth4datatug.GitHubRepository{ID: 123, Owner: "owner", Name: "repo"}, Permission: githubauth4datatug.RepositoryWrite}
}

func (f *queryPart6Fake) GetRef(_ context.Context, branch string) (githubauth4datatug.GitHubRef, error) {
	if f.refErr != nil {
		return githubauth4datatug.GitHubRef{}, f.refErr
	}
	oid := f.refOID
	if oid == "" {
		oid = createCommittedHead
	}
	return githubauth4datatug.GitHubRef{Name: branch, OID: oid}, nil
}

func (f *queryPart6Fake) GetCommit(ctx context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
	if f.commits != nil {
		if c, ok := f.commits[oid]; ok {
			return c, nil
		}
	}
	return f.snapshotFake.GetCommit(ctx, oid)
}

func (f *queryPart6Fake) GetTree(ctx context.Context, oid string) ([]githubauth4datatug.GitHubTreeEntry, error) {
	if f.trees != nil {
		if t, ok := f.trees[oid]; ok {
			return t, nil
		}
	}
	return f.snapshotFake.GetTree(ctx, oid)
}

func (f *queryPart6Fake) CreateCommitOnBranch(_ context.Context, _, expectedHead, message string, _ []githubauth4datatug.GitHubFileChange) (githubauth4datatug.GitHubCommit, error) {
	return githubauth4datatug.GitHubCommit{OID: "new-commit-oid", TreeOID: createTreeOID, ParentOIDs: []string{expectedHead}, Message: message}, nil
}

func TestQueryRepository_DetailedCases(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)
	testFake := &queryPart6Fake{
		snapshotFake: fake,
		trees:        map[string][]githubauth4datatug.GitHubTreeEntry{},
	}
	repo := &queryRepository{client: testFake}

	req := queryRequest()
	req.Branch = "work"
	req.ExpectedBranchHead = createCommittedHead
	req.Query.FolderPath = "subfolder"
	req.Query.ID = "subq"
	req.Query.Title = "Sub Query"

	// 1. PrepareQuerySave with query in subfolder
	plan, err := repo.PrepareQuerySave(ctx, "demo-project-1", "datatug-demo-project", "work", req)
	if err != nil {
		t.Fatalf("unexpected error for subfolder query: %v", err)
	}
	if len(plan.Changes) == 0 {
		t.Error("expected plan changes for subfolder query")
	}

	// 2. PrepareQuerySave: OpenProjectSnapshotAtHead fails
	if _, err := repo.PrepareQuerySave(ctx, "demo-project-1", "datatug-demo-project", "work", dto.SaveQueryRequest{Branch: "work", ExpectedBranchHead: "invalid-head"}); err == nil {
		t.Error("expected error when OpenProjectSnapshotAtHead fails")
	}

	// 3. PrepareQuerySave: ProjectSummary fails
	fakeNoSummary := newSnapshotFake(t)
	testFakeNoSummary := &queryPart6Fake{snapshotFake: fakeNoSummary}
	repoNoSummary := &queryRepository{client: testFakeNoSummary}
	missingSummaryOID := strings.Repeat("0", 40)
	for i := range fakeNoSummary.tree {
		if strings.HasSuffix(fakeNoSummary.tree[i].Path, "datatug-project.json") {
			fakeNoSummary.tree[i].OID = missingSummaryOID
		}
	}
	if _, err := repoNoSummary.PrepareQuerySave(ctx, "demo-project-1", "datatug-demo-project", "work", req); err == nil {
		t.Error("expected error when ProjectSummary fails")
	}

	// 4. PrepareQuerySave: ReadFile fails on query file
	fakeBadQueryFile := newSnapshotFake(t)
	addSnapshotFile(t, fakeBadQueryFile, "queries/subfolder/subq.query.sql", "SELECT 1")
	missingFileOID := strings.Repeat("1", 40)
	for i := range fakeBadQueryFile.tree {
		if strings.Contains(fakeBadQueryFile.tree[i].Path, "subq.query.sql") {
			fakeBadQueryFile.tree[i].OID = missingFileOID
		}
	}
	testFakeBadFile := &queryPart6Fake{snapshotFake: fakeBadQueryFile}
	repoBadFile := &queryRepository{client: testFakeBadFile}
	if _, err := repoBadFile.PrepareQuerySave(ctx, "demo-project-1", "datatug-demo-project", "work", req); err == nil {
		t.Error("expected error when ReadFile fails on query file")
	}

	// 5. PrepareQuerySave: PreviewQueryMutation fails
	reqBadMutation := queryRequest()
	reqBadMutation.Branch = "work"
	reqBadMutation.ExpectedBranchHead = createCommittedHead
	reqBadMutation.Query.ID = "q-bad"
	// add a legacy file or incompatible snapshot
	addSnapshotFile(t, fake, "queries/q-bad.query.json", `{"id":"q-bad","type":"UNKNOWN_UNSUPPORTED"}`)
	if _, err := repo.PrepareQuerySave(ctx, "demo-project-1", "datatug-demo-project", "work", reqBadMutation); err == nil {
		t.Error("expected error when PreviewQueryMutation fails")
	}

	// CreateQueryCommit: verifyQueryCommit fails
	testFakeMismatch := &queryPart6Fake{
		snapshotFake: fake,
		trees: map[string][]githubauth4datatug.GitHubTreeEntry{
			createTreeOID: {},
		},
	}
	repoMismatch := &queryRepository{client: testFakeMismatch}
	if _, err := repoMismatch.CreateQueryCommit(ctx, "work", createCommittedHead, "msg", plan); !errors.Is(err, ErrGitHubQueryCommitProof) {
		t.Error("expected ErrGitHubQueryCommitProof when verifyQueryCommit fails in CreateQueryCommit")
	}

	// 6. FindQueryCommit: CurrentHead fails
	testFakeFailRef := &queryPart6Fake{
		snapshotFake: fake,
		refErr:       errors.New("current head error"),
	}
	repoFailRef := &queryRepository{client: testFakeFailRef}
	if _, err := repoFailRef.FindQueryCommit(ctx, "main", createCommittedHead, "marker", plan); err == nil {
		t.Error("expected error when CurrentHead fails in FindQueryCommit")
	}

	// 7. FindQueryCommit: depth limit reached (queue > 0)
	fakeChain := newSnapshotFake(t)
	startOID := fmt.Sprintf("%040x", 1)
	testFakeChain := &queryPart6Fake{
		snapshotFake: fakeChain,
		refOID:       startOID,
		commits:      map[string]githubauth4datatug.GitHubCommit{},
	}
	for i := 1; i <= 70; i++ {
		cur := fmt.Sprintf("%040x", i)
		parent := fmt.Sprintf("%040x", i+1)
		testFakeChain.commits[cur] = githubauth4datatug.GitHubCommit{
			OID:        cur,
			ParentOIDs: []string{parent},
			Message:    "non marker",
		}
	}
	repoChain := &queryRepository{client: testFakeChain}
	if _, err := repoChain.FindQueryCommit(ctx, "main", createCommittedHead, "marker", plan); !errors.Is(err, ErrGitHubQueryCommitProof) {
		t.Error("expected ErrGitHubQueryCommitProof when ancestry limit is exceeded")
	}

	// 8. verifyQueryCommit: tree has entry with Type == "tree", and entry mismatch on untouched file
	commitWithTreeEntry := githubauth4datatug.GitHubCommit{
		OID:        "commit-tree",
		ParentOIDs: []string{createCommittedHead},
		TreeOID:    "tree-with-dir",
		Message:    "msg",
	}
	testTree := []githubauth4datatug.GitHubTreeEntry{
		{Path: "demo-project-1/queries", Type: "tree", OID: "sub-tree"},
	}
	for _, change := range plan.Changes {
		testTree = append(testTree, githubauth4datatug.GitHubTreeEntry{
			Path: change.Path,
			Type: "blob",
			OID:  testGitBlobOID(change.Content),
			Mode: "100644",
			Size: int64(len(change.Content)),
		})
	}
	for name, file := range plan.ExpectedTree {
		testTree = append(testTree, githubauth4datatug.GitHubTreeEntry{
			Path: name,
			Type: "blob",
			OID:  file.OID,
			Mode: file.Mode,
			Size: file.Size,
		})
	}
	testTree[len(testTree)-1].OID = strings.Repeat("9", 40)
	testFake.trees["tree-with-dir"] = testTree
	if err := repo.verifyQueryCommit(ctx, commitWithTreeEntry, plan); !errors.Is(err, ErrGitHubQueryCommitProof) {
		t.Error("expected ErrGitHubQueryCommitProof for mismatched tree entry")
	}
}
