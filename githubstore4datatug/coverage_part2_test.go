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
	"github.com/datatug/datatug-core/pkg/dto"
)

func TestPublicProjectClone_Remaining(t *testing.T) {
	ctx := context.Background()
	// Invalid request in clonePublicDemoWithClient
	_, err := clonePublicDemoWithClient(ctx, http.DefaultClient, "invalid\x7fcommit", "tree")
	if err == nil {
		t.Error("expected error for control character in commit")
	}

	// Archive with tar.TypeDir
	commit := "abcde12345abcde12345abcde12345abcde12345"
	var body bytes.Buffer
	gw := gzip.NewWriter(&body)
	tw := tar.NewWriter(gw)
	_ = tw.WriteHeader(&tar.Header{
		Name:     "datatug-demo-project-" + commit + "/demo-project-1/queries/",
		Typeflag: tar.TypeDir,
		Mode:     0755,
	})
	manifest := []byte(`{"id":"demo","title":"Demo","access":"public"}`)
	_ = tw.WriteHeader(&tar.Header{
		Name:     "datatug-demo-project-" + commit + "/demo-project-1/datatug-project.json",
		Typeflag: tar.TypeReg,
		Mode:     0644,
		Size:     int64(len(manifest)),
	})
	_, _ = tw.Write(manifest)
	_ = tw.Close()
	_ = gw.Close()

	tree := cloneGitTree(map[string][]byte{"datatug-project.json": manifest})
	files, err := clonePublicDemoArchive(ctx, body.Bytes(), commit, tree)
	if err != nil || len(files) == 0 {
		t.Fatalf("expected successful archive parse with directory entry, got %v", err)
	}

	// Memory client methods
	mem := &cloneMemoryClient{}
	if _, err := mem.GetRef(ctx, "main"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot from GetRef, got %v", err)
	}
	if _, err := mem.GetCommit(ctx, "c"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot from GetCommit, got %v", err)
	}
	if _, err := mem.GetTree(ctx, "t"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot from GetTree, got %v", err)
	}
}

type emptyTreeCommitClient struct {
	*snapshotFake
}

func (c *emptyTreeCommitClient) GetCommit(_ context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
	return githubauth4datatug.GitHubCommit{OID: oid, TreeOID: ""}, nil
}

func TestProjectSnapshot_Remaining(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)

	// OpenProjectSnapshotAtHead validation checks
	if _, err := OpenProjectSnapshotAtHead(ctx, nil, "f", "b", "h"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for nil client")
	}
	if _, err := OpenProjectSnapshotAtHead(ctx, fake, "", "b", "h"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for empty folder")
	}
	if _, err := OpenProjectSnapshotAtHead(ctx, fake, "f", "", "h"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for empty branch")
	}
	if _, err := OpenProjectSnapshotAtHead(ctx, fake, "f", "b", ""); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for empty head")
	}
	// Commit TreeOID == ""
	emptyTree := &emptyTreeCommitClient{snapshotFake: fake}
	if _, err := OpenProjectSnapshotAtHead(ctx, emptyTree, "demo-project-1", "work", createCommittedHead); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for empty TreeOID")
	}

	// Tree with invalid path entry or duplicate
	fakeDup := newSnapshotFake(t)
	fakeDup.tree = append(fakeDup.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/dup.sql", Type: "blob", Mode: "100644", Size: 5, OID: testGitBlobOID([]byte("12345"))})
	fakeDup.tree = append(fakeDup.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/dup.sql", Type: "blob", Mode: "100644", Size: 5, OID: testGitBlobOID([]byte("12345"))})
	if _, err := OpenProjectSnapshotAtHead(ctx, fakeDup, "demo-project-1", "work", createCommittedHead); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for duplicate tree entry")
	}

	// Tree with bad size or bad OID
	fakeBadSize := newSnapshotFake(t)
	fakeBadSize.tree = append(fakeBadSize.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/bad.sql", Type: "blob", Mode: "100644", Size: -1, OID: testGitBlobOID([]byte("12345"))})
	if _, err := OpenProjectSnapshotAtHead(ctx, fakeBadSize, "demo-project-1", "work", createCommittedHead); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for negative size")
	}
	fakeBadOID := newSnapshotFake(t)
	fakeBadOID.tree = append(fakeBadOID.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/bad.sql", Type: "blob", Mode: "100644", Size: 5, OID: "short"})
	if _, err := OpenProjectSnapshotAtHead(ctx, fakeBadOID, "demo-project-1", "work", createCommittedHead); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for bad OID length")
	}

	// AllQueries tests
	snapshot, err := OpenProjectSnapshot(ctx, fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}

	// AllQueries with maxListedQueryBytes exceeded
	oldMax := maxListedQueryBytes
	maxListedQueryBytes = 10
	if _, err := snapshot.AllQueries(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for exceeded query listing bytes, got %v", err)
	}
	maxListedQueryBytes = oldMax

	// AllQueries with null item
	nullQuery := []byte("null")
	oidNull := testGitBlobOID(nullQuery)
	fake.files[oidNull] = nullQuery
	snapNull := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/null.query.json": {Path: "queries/null.query.json", OID: oidNull, Size: int64(len(nullQuery))},
	}}
	if _, err := snapNull.AllQueries(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for null item, got %v", err)
	}

	// AllQueries with empty id: filename queries/.query.json
	emptyID := []byte(`{"title":"Empty","createdAt":"2026-10-01T00:00:00Z"}`)
	oidEmpty := testGitBlobOID(emptyID)
	fake.files[oidEmpty] = emptyID
	snapEmpty := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/.query.json": {Path: "queries/.query.json", OID: oidEmpty, Size: int64(len(emptyID))},
	}}
	if _, err := snapEmpty.AllQueries(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for empty id, got %v", err)
	}

	// AllQueries with nested folder and .sql.json without type
	sqlDef := []byte(`{"title":"SQL Query","createdAt":"2026-10-01T00:00:00Z"}`)
	oidSQL := testGitBlobOID(sqlDef)
	fake.files[oidSQL] = sqlDef
	snapNested := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/nested/sub/my.sql.json": {Path: "queries/nested/sub/my.sql.json", OID: oidSQL, Size: int64(len(sqlDef))},
	}}
	folder, err := snapNested.AllQueries(ctx)
	if err != nil || len(folder.Folders) == 0 {
		t.Fatalf("expected folder tree from AllQueries, got %v, %+v", err, folder)
	}

	// QueryFiles invalid id or folder
	if _, _, err := snapshot.QueryFiles(ctx, "", "bad/id"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for id with /")
	}
	if _, _, err := snapshot.QueryFiles(ctx, "", "bad\\id"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for id with \\")
	}
	if _, _, err := snapshot.QueryFiles(ctx, "bad@folder", "id"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for invalid folder")
	}

	// QueryFiles missing
	if _, _, err := snapshot.QueryFiles(ctx, "", "nonexistent"); !errors.Is(err, ErrProjectFileMissing) {
		t.Errorf("expected ErrProjectFileMissing, got %v", err)
	}

	// QueryFiles with unsupported type
	badTypeDef := []byte(`{"type":"PYTHON","createdAt":"2026-10-01T00:00:00Z"}`)
	oidBadType := testGitBlobOID(badTypeDef)
	fake.files[oidBadType] = badTypeDef
	snapBadType := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/bad.query.json": {Path: "queries/bad.query.json", OID: oidBadType, Size: int64(len(badTypeDef))},
	}}
	if _, _, err := snapBadType.QueryFiles(ctx, "", "bad"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for bad query type, got %v", err)
	}

	// QueryFiles with .sql.json without type
	sqlBody := []byte("SELECT 42")
	oidBody := testGitBlobOID(sqlBody)
	fake.files[oidBody] = sqlBody
	snapSQL := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/good.sql.json": {Path: "queries/good.sql.json", OID: oidSQL, Size: int64(len(sqlDef))},
		"queries/good.sql":      {Path: "queries/good.sql", OID: oidBody, Size: int64(len(sqlBody))},
	}}
	pair, kind, err := snapSQL.QueryFiles(ctx, "~", "good")
	if err != nil || kind != "SQL" || len(pair) != 2 {
		t.Fatalf("expected successful QueryFiles for .sql.json, got %v, kind=%s", err, kind)
	}
}

func TestQueryCodec_Remaining(t *testing.T) {
	ctx := context.Background()

	// Canceled context
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	req := queryRequest()
	req.Query.ID = "q1"
	req.Query.Title = "Q1"
	if _, err := PreviewQueryMutation(canceled, req, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}

	// len(snapshot) > 3
	snap4 := map[string][]byte{"a": nil, "b": nil, "c": nil, "d": nil}
	if _, err := PreviewQueryMutation(ctx, req, snap4); !errors.Is(err, ErrInvalidQuerySnapshot) {
		t.Errorf("expected ErrInvalidQuerySnapshot for >3 files, got %v", err)
	}

	// File with wrong directory
	snapWrongDir := map[string][]byte{"other/q1.query.json": []byte(`{}`)}
	if _, err := PreviewQueryMutation(ctx, req, snapWrongDir); !errors.Is(err, ErrInvalidQuerySnapshot) {
		t.Errorf("expected ErrInvalidQuerySnapshot for wrong dir, got %v", err)
	}

	// Existing query with unsupported field
	snapUnsupportedField := map[string][]byte{
		"queries/q1.query.json": []byte(`{"id":"q1","title":"Q1","type":"SQL","unknownField":"val","createdAt":"2026-10-01T00:00:00Z"}`),
	}
	if _, err := PreviewQueryMutation(ctx, req, snapUnsupportedField); !errors.Is(err, ErrUnsupportedExistingQuery) {
		t.Errorf("expected ErrUnsupportedExistingQuery, got %v", err)
	}

	// Existing query with invalid JSON
	snapBadJSON := map[string][]byte{
		"queries/q1.query.json": []byte(`{"id":"q1",`),
	}
	if _, err := PreviewQueryMutation(ctx, req, snapBadJSON); !errors.Is(err, ErrUnsupportedExistingQuery) {
		t.Errorf("expected ErrUnsupportedExistingQuery for bad JSON, got %v", err)
	}

	// Existing query with trailing data (multi-doc)
	snapMultiDoc := map[string][]byte{
		"queries/q1.query.json": []byte(`{"id":"q1","title":"Q1","type":"SQL"}{"second":1,"createdAt":"2026-10-01T00:00:00Z"}`),
	}
	if _, err := PreviewQueryMutation(ctx, req, snapMultiDoc); !errors.Is(err, ErrUnsupportedExistingQuery) {
		t.Errorf("expected ErrUnsupportedExistingQuery for multi-doc JSON, got %v", err)
	}

	// mkdirTemp error
	oldMkdir := mkdirTemp
	mkdirTemp = func(dir, pattern string) (string, error) {
		return "", errors.New("simulated mkdir error")
	}
	if _, err := PreviewQueryMutation(ctx, req, nil); err == nil || !strings.Contains(err.Error(), "simulated mkdir error") {
		t.Errorf("expected simulated mkdir error, got %v", err)
	}
	mkdirTemp = oldMkdir

	// newProjectStore ok is false
	oldStore := newProjectStore
	newProjectStore = func(project, path string) any {
		return "not a RevisionedQueriesStore"
	}
	if _, err := PreviewQueryMutation(ctx, req, nil); err == nil || !strings.Contains(err.Error(), "core query store has no revisioned contract") {
		t.Errorf("expected revisioned contract error, got %v", err)
	}
	newProjectStore = oldStore

	created, err := PreviewQueryMutation(ctx, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	snapPrevious := map[string][]byte{}
	for _, ch := range created.Changes {
		snapPrevious[ch.Path] = ch.Content
	}
	reqExisting := req
	reqExisting.IfNoneMatch = false
	reqExisting.IfMatch = created.Response.Revision
	reqExisting.Query.Text = "SELECT 99"
	preview, err := PreviewQueryMutation(ctx, reqExisting, snapPrevious)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !preview.BodyChanged {
		t.Error("expected BodyChanged to be true")
	}
}

func TestQueryRead_Remaining(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)

	// ReadQueryRevision with invalid JSON
	badJSON := []byte(`{invalid`)
	oidBad := testGitBlobOID(badJSON)
	fake.files[oidBad] = badJSON
	snapBad := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/bad.query.json": {Path: "queries/bad.query.json", OID: oidBad, Size: int64(len(badJSON))},
		"queries/bad.query.sql":  {Path: "queries/bad.query.sql", OID: oidBad, Size: int64(len(badJSON))},
	}}
	if _, err := snapBad.ReadQueryRevision(ctx, "", "bad"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot, got %v", err)
	}

	// ReadQueryRevision with declared ID mismatch
	diffID := []byte(`{"id":"other","title":"Other","type":"SQL","createdAt":"2026-10-01T00:00:00Z"}`)
	oidDiff := testGitBlobOID(diffID)
	fake.files[oidDiff] = diffID
	sqlBody := []byte("SELECT 1")
	oidBody := testGitBlobOID(sqlBody)
	fake.files[oidBody] = sqlBody
	snapDiff := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/q1.query.json": {Path: "queries/q1.query.json", OID: oidDiff, Size: int64(len(diffID))},
		"queries/q1.query.sql":  {Path: "queries/q1.query.sql", OID: oidBody, Size: int64(len(sqlBody))},
	}}
	res, err := snapDiff.ReadQueryRevision(ctx, "", "q1")
	if err != nil || res.SaveSupported {
		t.Errorf("expected SaveSupported=false for declared ID mismatch, got %v, %+v", err, res)
	}

	// ReadQueryRevision with HTTP query type -> SaveSupported: true (HTTP queries are editable)
	httpDef := []byte(`{"id":"http1","title":"HTTP","type":"HTTP","createdAt":"2026-10-01T00:00:00Z"}`)
	oidHTTP := testGitBlobOID(httpDef)
	fake.files[oidHTTP] = httpDef
	snapHTTP := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/http1.query.json": {Path: "queries/http1.query.json", OID: oidHTTP, Size: int64(len(httpDef))},
		"queries/http1.query.http": {Path: "queries/http1.query.http", OID: oidxHTTPBody(fake, "GET /"), Size: 5},
	}}
	resHTTP, err := snapHTTP.ReadQueryRevision(ctx, "", "http1")
	if err != nil || !resHTTP.SaveSupported {
		t.Errorf("expected SaveSupported=true for HTTP query type, got %v, %+v", err, resHTTP)
	}

	// ReadQueryRevision with unknown fields -> SaveSupported: false
	unknownDef := []byte(`{"id":"unk","title":"Unk","type":"SQL","customExtra":true,"createdAt":"2026-10-01T00:00:00Z"}`)
	oidUnk := testGitBlobOID(unknownDef)
	fake.files[oidUnk] = unknownDef
	snapUnk := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/unk.query.json": {Path: "queries/unk.query.json", OID: oidUnk, Size: int64(len(unknownDef))},
		"queries/unk.query.sql":  {Path: "queries/unk.query.sql", OID: oidBody, Size: int64(len(sqlBody))},
	}}
	resUnk, err := snapUnk.ReadQueryRevision(ctx, "", "unk")
	if err != nil || resUnk.SaveSupported {
		t.Errorf("expected SaveSupported=false for unknown fields, got %v, %+v", err, resUnk)
	}

	// ReadQueryRevision with mkdirTemp error
	goodDef := []byte(`{"id":"good","title":"Good","type":"SQL","createdAt":"2026-10-01T00:00:00Z"}`)
	oidGood := testGitBlobOID(goodDef)
	fake.files[oidGood] = goodDef
	snapGood := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/sub/good.query.json": {Path: "queries/sub/good.query.json", OID: oidGood, Size: int64(len(goodDef))},
		"queries/sub/good.query.sql":  {Path: "queries/sub/good.query.sql", OID: oidBody, Size: int64(len(sqlBody))},
	}}
	oldMkdir := mkdirTemp
	mkdirTemp = func(dir, pattern string) (string, error) {
		return "", errors.New("simulated mkdir error")
	}
	if _, err := snapGood.ReadQueryRevision(ctx, "sub", "good"); err == nil {
		t.Error("expected error on mkdirTemp failure")
	}
	mkdirTemp = oldMkdir

	// ReadQueryRevision with newProjectStore returning non-RevisionedQueriesStore
	oldStore := newProjectStore
	newProjectStore = func(project, path string) any {
		return "invalid"
	}
	if _, err := snapGood.ReadQueryRevision(ctx, "sub", "good"); err == nil {
		t.Error("expected error on invalid project store")
	}
	newProjectStore = oldStore

	// Success path with folderPath != "~"
	resGood, err := snapGood.ReadQueryRevision(ctx, "sub", "good")
	if err != nil || !resGood.SaveSupported {
		t.Fatalf("expected SaveSupported=true for valid query, got %v, %+v", err, resGood)
	}
}

func oidxHTTPBody(fake *snapshotFake, body string) string {
	b := []byte(body)
	oid := testGitBlobOID(b)
	fake.files[oid] = b
	return oid
}

type queryRepoTestFake struct {
	*snapshotFake
	ref    githubauth4datatug.GitHubRef
	commit githubauth4datatug.GitHubCommit
}

func (f *queryRepoTestFake) Scope() githubauth4datatug.RepositoryScope {
	return githubauth4datatug.RepositoryScope{FirebaseUID: "actor", Repository: githubauth4datatug.GitHubRepository{ID: 123, Owner: "owner", Name: "repo"}, Permission: githubauth4datatug.RepositoryWrite}
}
func (f *queryRepoTestFake) GetRef(_ context.Context, _ string) (githubauth4datatug.GitHubRef, error) {
	return f.ref, nil
}
func (f *queryRepoTestFake) GetCommit(ctx context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
	if f.commit.OID != "" {
		return f.commit, nil
	}
	return f.snapshotFake.GetCommit(ctx, oid)
}
func (f *queryRepoTestFake) CreateCommitOnBranch(_ context.Context, _, _, _ string, _ []githubauth4datatug.GitHubFileChange) (githubauth4datatug.GitHubCommit, error) {
	return githubauth4datatug.GitHubCommit{OID: queryCommitOID}, nil
}

func TestQueryRepository_Remaining(t *testing.T) {
	ctx := context.Background()

	// AuthorizeQueryRepository with nil provider
	if _, err := AuthorizeQueryRepository(ctx, nil, "u", 1, "o", "r"); !errors.Is(err, githubauth4datatug.ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured, got %v", err)
	}

	// Scope on nil repo
	var nilRepo *queryRepository
	if scope := nilRepo.Scope(); scope.RepositoryID != 0 {
		t.Errorf("expected zero scope, got %+v", scope)
	}

	// CurrentHead with ref mismatch
	fake := newSnapshotFake(t)
	testFake := &queryRepoTestFake{
		snapshotFake: fake,
		ref:          githubauth4datatug.GitHubRef{Name: "other", OID: "oid"},
	}
	repo := &queryRepository{client: testFake}
	if _, err := repo.CurrentHead(ctx, "main"); !errors.Is(err, ErrGitHubQueryCommitProof) {
		t.Errorf("expected ErrGitHubQueryCommitProof on ref mismatch, got %v", err)
	}

	// PrepareQuerySave: branch mismatch or empty head
	req := dto.SaveQueryRequest{Branch: "main", ExpectedBranchHead: createCommittedHead}
	if _, err := repo.PrepareQuerySave(ctx, "demo", "proj", "work", req); !errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		t.Errorf("expected ErrGitHubQueryInvalid for branch mismatch, got %v", err)
	}
	req.Branch = "work"
	req.ExpectedBranchHead = ""
	if _, err := repo.PrepareQuerySave(ctx, "demo", "proj", "work", req); !errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		t.Errorf("expected ErrGitHubQueryInvalid for empty head, got %v", err)
	}

	// validateBrowserSqliteConnection branches
	snap := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{}}
	if err := validateBrowserSqliteConnection(ctx, snap, datatug.QueryDef{Type: "TugQL", ConnectionID: "chinook-sqlite"}); !errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		t.Error("expected error for non-SQL query in validateBrowserSqliteConnection")
	}
	if err := validateBrowserSqliteConnection(ctx, snap, datatug.QueryDef{Type: "SQL", ConnectionID: "wrong-conn"}); !errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		t.Error("expected error for non-chinook connection")
	}
	if err := validateBrowserSqliteConnection(ctx, snap, datatug.QueryDef{Type: "SQL", ConnectionID: "chinook-sqlite"}); !errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		t.Error("expected error for missing demo-db.json")
	}

	// CreateQueryCommit with nil/empty plan
	if _, err := repo.CreateQueryCommit(ctx, "main", "head", "msg", nil); !errors.Is(err, ErrGitHubQueryCommitProof) {
		t.Errorf("expected ErrGitHubQueryCommitProof for nil plan, got %v", err)
	}
	if _, err := repo.CreateQueryCommit(ctx, "main", "head", "msg", &facade4datatug.GitHubQuerySavePlan{}); !errors.Is(err, ErrGitHubQueryCommitProof) {
		t.Errorf("expected ErrGitHubQueryCommitProof for empty plan, got %v", err)
	}

	// FindQueryCommit
	testFake.ref = githubauth4datatug.GitHubRef{Name: "main", OID: createCommittedHead}
	testFake.commit = githubauth4datatug.GitHubCommit{OID: createCommittedHead, Message: "other message"}
	found, err := repo.FindQueryCommit(ctx, "main", "otherhead", "marker", nil)
	if err != nil || found != "" {
		t.Errorf("expected empty commit when marker not found, got %s, %v", found, err)
	}
}

func TestProjectAssets_Remaining(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)

	// Board invalid id
	snap := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{}}
	if _, err := snap.Board(ctx, "invalid/id"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for invalid Board id")
	}

	// Entity invalid id
	if _, err := snap.Entity(ctx, ".."); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for invalid Entity id")
	}

	// canonicalJSON with invalid JSON
	if _, err := canonicalJSON([]byte("{invalid")); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for canonicalJSON with invalid json")
	}

	// decodeEntityDocument where id in JSON is not string
	badDoc := []byte(`{"id":12345}`)
	if _, _, err := decodeEntityDocument(badDoc, "ent"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error when id is not a string in decodeEntityDocument")
	}

	// validateWebEntityMetadata branches
	if err := validateWebEntityMetadata(map[string]json.RawMessage{
		"extends": json.RawMessage(`{"def":"` + strings.Repeat("x", 2049) + `"}`),
	}); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for oversized extends.def")
	}
	if err := validateWebEntityMetadata(map[string]json.RawMessage{
		"sourceOfRecord": json.RawMessage(`{"db":"db","objType":"view","objName":"tbl"}`),
	}); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for objType != table")
	}
	if err := validateWebEntityMetadata(map[string]json.RawMessage{
		"options": json.RawMessage(`{"sources":[{"contentType":"yaml","url":"http://x","source":"s"}]}`),
	}); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for unsupported contentType in sources")
	}
	if err := validateWebEntityMetadata(map[string]json.RawMessage{
		"fields": json.RawMessage(`[null]`),
	}); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for nil field in fields")
	}
	if err := validateWebEntityMetadata(map[string]json.RawMessage{
		"fields": json.RawMessage(`[{"checks":[{"type":"unknown"}]}]`),
	}); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for invalid check in field")
	}

	// Boards total > maxProjectAssetListLen
	oldAssetListLen := maxProjectAssetListLen
	maxProjectAssetListLen = 5
	boardDef := []byte(`{"id":"b1","title":"B1"}`)
	oidBoard := testGitBlobOID(boardDef)
	fake.files[oidBoard] = boardDef
	snapBoard := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"boards/b1.board.json": {Path: "boards/b1.board.json", OID: oidBoard, Size: int64(len(boardDef))},
	}}
	if _, err := snapBoard.Boards(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Error("expected error for exceeded asset list length in Boards")
	}
	maxProjectAssetListLen = oldAssetListLen
}

func TestProjectSetupPR_Remaining(t *testing.T) {
	ctx := context.Background()
	fakePR := newSetupPRFake()
	repo := &createRepository{client: fakePR}

	// RequiresWorkflowMutation with invalid params
	if _, err := repo.RequiresWorkflowMutation(ctx, "main", "invalidoid", "folder"); !errors.Is(err, facade4datatug.ErrGitHubProjectInvalid) {
		t.Error("expected ErrGitHubProjectInvalid")
	}
	if _, err := repo.RequiresWorkflowMutation(ctx, "main${{}}", createCommittedHead, "folder"); !errors.Is(err, facade4datatug.ErrGitHubProjectInvalid) {
		t.Error("expected ErrGitHubProjectInvalid for ${{ in branch")
	}

	// ReadSetupPullRequest with invalid setup
	if _, _, _, err := repo.ReadSetupPullRequest(ctx, models4datatug.GitHubProjectSetupPR{}); !errors.Is(err, ErrGitHubCreateProof) {
		t.Error("expected ErrGitHubCreateProof for empty setup")
	}

	// VerifySetupFiles with invalid commitOID or len(files) < 2
	if err := repo.VerifySetupFiles(ctx, "short", map[string][]byte{"a": nil, "b": nil}); !errors.Is(err, ErrGitHubCreateProof) {
		t.Error("expected ErrGitHubCreateProof for short commit OID")
	}
	if err := repo.VerifySetupFiles(ctx, createCommittedHead, map[string][]byte{"a": nil}); !errors.Is(err, ErrGitHubCreateProof) {
		t.Error("expected ErrGitHubCreateProof for fewer than 2 files")
	}

	// VerifySetupFilesOnBranch with invalid mergedCommit
	if _, err := repo.VerifySetupFilesOnBranch(ctx, "main", "bad", nil); !errors.Is(err, facade4datatug.ErrGitHubSetupFilesMismatch) {
		t.Error("expected ErrGitHubSetupFilesMismatch for invalid mergedCommit")
	}

	// readFileAtHead with invalid head or empty path
	if _, err := repo.readFileAtHead(ctx, "bad", "path"); !errors.Is(err, ErrGitHubCreateProof) {
		t.Error("expected ErrGitHubCreateProof for bad head")
	}
	if _, err := repo.readFileAtHead(ctx, createCommittedHead, ""); !errors.Is(err, ErrGitHubCreateProof) {
		t.Error("expected ErrGitHubCreateProof for empty path")
	}

	// helper functions: validProjectOID, validProjectBranch, projectFolderFromFiles, readmeSetupEntryProof
	if validProjectOID("short") {
		t.Error("expected false for short OID")
	}
	if validProjectOID(strings.Repeat("g", 40)) {
		t.Error("expected false for non-hex OID")
	}
	if validProjectBranch("") || validProjectBranch("bad~branch") || validProjectBranch(strings.Repeat("a", 257)) {
		t.Error("expected false for invalid branch names")
	}
	if projectFolderFromFiles(map[string][]byte{"a/b.txt": nil}) != "" {
		t.Error("expected empty string when no manifest file")
	}
	if readmeSetupEntryProof([]byte("not a proof")) != "" {
		t.Error("expected empty string for non-matching readme proof")
	}
}

func TestReadQueryRevision_HTTPBlockIsSupported(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)
	def := []byte(`{"id":"gh","title":"GH","type":"HTTP","http":{"method":"POST","headers":[{"name":"Accept","value":"application/json"}],"body":"{}"},"createdAt":"2026-10-01T00:00:00Z"}`)
	url := []byte("https://api.github.com/repos/x")
	oidDef, oidURL := testGitBlobOID(def), testGitBlobOID(url)
	fake.files[oidDef], fake.files[oidURL] = def, url
	snap := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/gh.query.json": {Path: "queries/gh.query.json", OID: oidDef, Size: int64(len(def))},
		"queries/gh.query.http": {Path: "queries/gh.query.http", OID: oidURL, Size: int64(len(url))},
	}}
	res, err := snap.ReadQueryRevision(ctx, "", "gh")
	if err != nil || !res.SaveSupported || !strings.Contains(string(res.Query), `"http":{"method":"POST"`) {
		t.Fatalf("http block must be readable and saveable: %v %+v %s", err, res, res.Query)
	}
}
