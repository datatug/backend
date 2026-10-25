package githubstore4datatug

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
)

func testMakeArchiveWithHeader(t *testing.T, commit string, mutate func(*tar.Header, *[]byte)) []byte {
	t.Helper()
	var body bytes.Buffer
	gw := gzip.NewWriter(&body)
	tw := tar.NewWriter(gw)
	hdr := &tar.Header{
		Name:     "datatug-demo-project-" + commit + "/demo-project-1/datatug-project.json",
		Mode:     0644,
		Typeflag: tar.TypeReg,
		Size:     int64(len(`{"id":"demo","title":"Demo","access":"public"}`)),
	}
	content := []byte(`{"id":"demo","title":"Demo","access":"public"}`)
	if mutate != nil {
		mutate(hdr, &content)
	}
	if hdr.Typeflag != tar.TypeReg {
		hdr.Size = 0
		content = nil
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if len(content) > 0 {
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gw.Close()
	return body.Bytes()
}

func TestPublicProjectClone_AllBranches(t *testing.T) {
	ctx := context.Background()
	commit := "1111111111111111111111111111111111111111"
	validTree := "2222222222222222222222222222222222222222"

	// validPublicCloneOID checks
	if validPublicCloneOID("short") {
		t.Error("expected false for short oid")
	}
	if validPublicCloneOID(strings.Repeat("z", 40)) {
		t.Error("expected false for non-hex oid")
	}
	if !validPublicCloneOID(commit) {
		t.Error("expected true for valid oid")
	}

	// ClonePublicDemo validation of inputs
	if _, err := ClonePublicDemo(ctx, "invalid-commit", validTree); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for bad commit, got %v", err)
	}
	if _, err := ClonePublicDemo(ctx, commit, "invalid-tree"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for bad tree, got %v", err)
	}

	// cloneMemoryClient methods
	memClient := &cloneMemoryClient{files: map[string][]byte{"oid1": []byte("data1")}}
	if _, err := memClient.GetRef(ctx, "b"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot, got %v", err)
	}
	if _, err := memClient.GetCommit(ctx, "c"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot, got %v", err)
	}
	if _, err := memClient.GetTree(ctx, "t"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot, got %v", err)
	}
	if b, err := memClient.GetBlob(ctx, "oid1"); err != nil || string(b) != "data1" {
		t.Errorf("unexpected GetBlob: %s, %v", string(b), err)
	}

	// clonePublicDemoWithClient failures
	origClientHook := publicDemoClient
	defer func() { publicDemoClient = origClientHook }()

	// Client.Do failure
	errClient := &http.Client{Transport: cloneRoundTripper(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("network fail")
	})}
	if _, err := clonePublicDemoWithClient(ctx, errClient, commit, validTree); err == nil {
		t.Error("expected error on client.Do failure")
	}

	// Status != 200
	status404Client := &http.Client{Transport: cloneRoundTripper(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("not found"))}, nil
	})}
	if _, err := clonePublicDemoWithClient(ctx, status404Client, commit, validTree); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for 404, got %v", err)
	}

	// Body read error / oversized body (>8MB)
	oversizedBody := bytes.Repeat([]byte("a"), 9<<20)
	oversizedClient := &http.Client{Transport: cloneRoundTripper(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(oversizedBody))}, nil
	})}
	if _, err := clonePublicDemoWithClient(ctx, oversizedClient, commit, validTree); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for oversized archive, got %v", err)
	}

	// clonePublicDemoArchive edge branches
	// 1. Invalid gzip
	if _, err := clonePublicDemoArchive(ctx, []byte("not-gzip"), commit, validTree); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for bad gzip, got %v", err)
	}

	// 2. TypeDir entry in archive (should continue)
	dirArchive := testMakeArchiveWithHeader(t, commit, func(h *tar.Header, c *[]byte) {
		h.Name = "datatug-demo-project-" + commit + "/demo-project-1/somedir"
		h.Typeflag = tar.TypeDir
		*c = nil
		h.Size = 0
	})
	if _, err := clonePublicDemoArchive(ctx, dirArchive, commit, validTree); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for tree mismatch, got %v", err)
	}

	// 3. Entry without prefix
	noPrefixArchive := testMakeArchiveWithHeader(t, commit, func(h *tar.Header, c *[]byte) {
		h.Name = "other-folder/file.txt"
	})
	if _, err := clonePublicDemoArchive(ctx, noPrefixArchive, commit, validTree); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for no files matching prefix, got %v", err)
	}

	// 4. Non-regular typeflag (TypeSymlink)
	symlinkArchive := testMakeArchiveWithHeader(t, commit, func(h *tar.Header, c *[]byte) {
		h.Typeflag = tar.TypeSymlink
	})
	if _, err := clonePublicDemoArchive(ctx, symlinkArchive, commit, validTree); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for symlink, got %v", err)
	}

	// 5. Invalid mode (0777)
	badModeArchive := testMakeArchiveWithHeader(t, commit, func(h *tar.Header, c *[]byte) {
		h.Mode = 0777
	})
	if _, err := clonePublicDemoArchive(ctx, badModeArchive, commit, validTree); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for bad mode, got %v", err)
	}

	// 7. Bad name: empty, starts with /, starts with ../, contains \
	slashNameArchive := testMakeArchiveWithHeader(t, commit, func(h *tar.Header, c *[]byte) {
		h.Name = "datatug-demo-project-" + commit + "/demo-project-1//file.json"
	})
	if _, err := clonePublicDemoArchive(ctx, slashNameArchive, commit, validTree); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for name with //, got %v", err)
	}

	backslashArchive := testMakeArchiveWithHeader(t, commit, func(h *tar.Header, c *[]byte) {
		h.Name = "datatug-demo-project-" + commit + "/demo-project-1/file\\bad.json"
	})
	if _, err := clonePublicDemoArchive(ctx, backslashArchive, commit, validTree); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for backslash, got %v", err)
	}

	dotDotArchive := testMakeArchiveWithHeader(t, commit, func(h *tar.Header, c *[]byte) {
		h.Name = "datatug-demo-project-" + commit + "/demo-project-1/../escape.json"
	})
	if _, err := clonePublicDemoArchive(ctx, dotDotArchive, commit, validTree); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for ../, got %v", err)
	}

	// 8. Duplicate entry in tar
	var dupBuf bytes.Buffer
	gwDup := gzip.NewWriter(&dupBuf)
	twDup := tar.NewWriter(gwDup)
	entryName := "datatug-demo-project-" + commit + "/demo-project-1/file.json"
	_ = twDup.WriteHeader(&tar.Header{Name: entryName, Mode: 0644, Typeflag: tar.TypeReg, Size: 4})
	_, _ = twDup.Write([]byte("data"))
	_ = twDup.WriteHeader(&tar.Header{Name: entryName, Mode: 0644, Typeflag: tar.TypeReg, Size: 4})
	_, _ = twDup.Write([]byte("data"))
	_ = twDup.Close()
	_ = gwDup.Close()
	if _, err := clonePublicDemoArchive(ctx, dupBuf.Bytes(), commit, validTree); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for duplicate entry, got %v", err)
	}

	// 9. Valid full flow via ClonePublicDemo with publicDemoClient hook
	validDemoFiles := map[string][]byte{
		"datatug-project.json": []byte(`{"id":"demo","title":"Demo","access":"public"}`),
		"queries/q.query.sql":  []byte("SELECT 1"),
	}
	computedTree := cloneGitTree(validDemoFiles)
	var validTarBuf bytes.Buffer
	gwVal := gzip.NewWriter(&validTarBuf)
	twVal := tar.NewWriter(gwVal)
	for name, content := range validDemoFiles {
		_ = twVal.WriteHeader(&tar.Header{
			Name:     "datatug-demo-project-" + commit + "/demo-project-1/" + name,
			Mode:     0644,
			Typeflag: tar.TypeReg,
			Size:     int64(len(content)),
		})
		_, _ = twVal.Write(content)
	}
	_ = twVal.Close()
	_ = gwVal.Close()

	publicDemoClient = func() *http.Client {
		return &http.Client{Transport: cloneRoundTripper(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(validTarBuf.Bytes()))}, nil
		})}
	}
	filesGot, err := ClonePublicDemo(ctx, commit, computedTree)
	if err != nil || len(filesGot) != 2 {
		t.Errorf("unexpected error in ClonePublicDemo: %v, got %d files", err, len(filesGot))
	}
}

func TestProjectEnvironments_AllBranches(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)
	manifest := []byte(`{"id":"project"}`)
	manifestOID := testGitBlobOID(manifest)
	fake.files[manifestOID] = manifest
	manifestEntry := githubauth4datatug.GitHubTreeEntry{Path: "datatug-project.json", OID: manifestOID, Size: int64(len(manifest))}

	// Snapshot with no environment files
	snapNoEnv := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{"datatug-project.json": manifestEntry}}
	if envs, err := snapNoEnv.Environments(ctx); err != nil || len(envs) != 0 {
		t.Errorf("expected empty environments, got %v %v", envs, err)
	}

	// Snapshot with > 100 environment files
	snapTooMany := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{"datatug-project.json": manifestEntry}}
	for i := 0; i < 105; i++ {
		id := fmt.Sprintf("env%d", i)
		name := fmt.Sprintf("environments/%s/%s.env.json", id, id)
		snapTooMany.files[name] = githubauth4datatug.GitHubTreeEntry{Path: name, OID: "oid"}
	}
	if _, err := snapTooMany.Environments(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for >100 envs, got %v", err)
	}

	// parts[2] == "environment-summary.json" path fallback
	contentEnv := []byte(`{"id":"dev","title":"Development"}`)
	oidEnv := testGitBlobOID(contentEnv)
	fake.files[oidEnv] = contentEnv

	snapSummary := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"datatug-project.json":                      manifestEntry,
		"environments/dev/environment-summary.json": {Path: "environments/dev/environment-summary.json", OID: oidEnv, Size: int64(len(contentEnv))},
	}}
	envs, err := snapSummary.Environments(ctx)
	if err != nil || len(envs) != 1 || envs[0].ID != "dev" {
		t.Errorf("unexpected error in Environments with summary file: %v, %v", err, envs)
	}

	// ReadFile failure
	snapReadFail := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"datatug-project.json":          manifestEntry,
		"environments/dev/dev.env.json": {Path: "environments/dev/dev.env.json", OID: "missing-oid", Size: 10},
	}}
	if _, err := snapReadFail.Environments(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot on ReadFile failure, got %v", err)
	}

	// Content > 256KB
	oversizedEnv := bytes.Repeat([]byte(" "), 257<<10)
	oidOver := testGitBlobOID(oversizedEnv)
	fake.files[oidOver] = oversizedEnv
	snapOversized := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"datatug-project.json":          manifestEntry,
		"environments/dev/dev.env.json": {Path: "environments/dev/dev.env.json", OID: oidOver, Size: int64(len(oversizedEnv))},
	}}
	if _, err := snapOversized.Environments(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for oversized env, got %v", err)
	}

	// ID mismatch in JSON
	badIDEnv := []byte(`{"id":"wrong","title":"Dev"}`)
	oidBadID := testGitBlobOID(badIDEnv)
	fake.files[oidBadID] = badIDEnv
	snapBadID := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{
		"datatug-project.json":          manifestEntry,
		"environments/dev/dev.env.json": {Path: "environments/dev/dev.env.json", OID: oidBadID, Size: int64(len(badIDEnv))},
	}}
	if _, err := snapBadID.Environments(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for id mismatch, got %v", err)
	}
}

func TestProjectCreateRepository_AllBranches(t *testing.T) {
	ctx := context.Background()

	// Authorize functions with nil provider
	if _, err := AuthorizeCreateRepositoryWithScopes(ctx, nil, "u", 1, "o", "r", nil); !errors.Is(err, githubauth4datatug.ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured, got %v", err)
	}
	if _, err := AuthorizeProjectStatusRepository(ctx, nil, "u", 1, "o", "r"); !errors.Is(err, githubauth4datatug.ErrGitHubAppNotConfigured) {
		t.Errorf("expected ErrGitHubAppNotConfigured, got %v", err)
	}

	// Scope on nil repo and nil client
	var nilRepo *createRepository
	if s := nilRepo.Scope(); s.ActorID != "" {
		t.Errorf("expected empty scope on nil repo, got %v", s)
	}
	repoNilClient := &createRepository{client: nil}
	if s := repoNilClient.Scope(); s.ActorID != "" {
		t.Errorf("expected empty scope on nil client, got %v", s)
	}

	// CreateFilesCommit branches:
	fakeClient := &scopedCreateFake{
		head: createCommittedHead,
		commit: githubauth4datatug.GitHubCommit{
			OID:        createCommittedHead,
			ParentOIDs: []string{createExpectedHead},
			Message:    "test commit",
		},
	}
	cr := &createRepository{client: fakeClient}

	// 1. files empty
	if _, err := cr.CreateFilesCommit(ctx, "main", createExpectedHead, "msg", nil); !errors.Is(err, ErrGitHubCreateProof) {
		t.Errorf("expected ErrGitHubCreateProof for empty files, got %v", err)
	}

	// 2. files > maxProjectTreeFiles + 2
	tooManyFiles := make(map[string][]byte)
	for i := 0; i < maxProjectTreeFiles+5; i++ {
		tooManyFiles[fmt.Sprintf("f%d.txt", i)] = []byte("data")
	}
	if _, err := cr.CreateFilesCommit(ctx, "main", createExpectedHead, "msg", tooManyFiles); !errors.Is(err, ErrGitHubCreateProof) {
		t.Errorf("expected ErrGitHubCreateProof for too many files, got %v", err)
	}

	// 3. CreateCommitOnBranch error
	fakeClient.createErr = errors.New("create error")
	if _, err := cr.CreateFilesCommit(ctx, "main", createExpectedHead, "msg", map[string][]byte{"f.txt": []byte("d")}); err == nil {
		t.Error("expected error when CreateCommitOnBranch fails")
	}
	fakeClient.createErr = nil

	// EnsureFolderEmpty branches
	// 1. GetCommit error
	fakeClient.head = "wrong-head"
	if err := cr.EnsureFolderEmpty(ctx, "wrong-head", "folder"); !errors.Is(err, ErrGitHubCreateProof) {
		t.Errorf("expected ErrGitHubCreateProof on GetCommit error, got %v", err)
	}
	fakeClient.head = createCommittedHead

	// 2. Conflict: entry.Path == folder or prefix
	fakeClient.commit.TreeOID = createTreeOID
	fakeClient.tree = []githubauth4datatug.GitHubTreeEntry{
		{Path: "demo-project", Type: "tree"},
	}
	if err := cr.EnsureFolderEmpty(ctx, createCommittedHead, "demo-project"); !errors.Is(err, facade4datatug.ErrGitHubProjectConflict) {
		t.Errorf("expected ErrGitHubProjectConflict for exact folder match, got %v", err)
	}
	fakeClient.tree = []githubauth4datatug.GitHubTreeEntry{
		{Path: "demo-project/sub", Type: "tree"},
	}
	if err := cr.EnsureFolderEmpty(ctx, createCommittedHead, "demo-project"); !errors.Is(err, facade4datatug.ErrGitHubProjectConflict) {
		t.Errorf("expected ErrGitHubProjectConflict for prefix folder match, got %v", err)
	}
	fakeClient.tree = []githubauth4datatug.GitHubTreeEntry{
		{Path: "demo", Type: "blob"},
	}
	if err := cr.EnsureFolderEmpty(ctx, createCommittedHead, "demo/sub"); !errors.Is(err, facade4datatug.ErrGitHubProjectConflict) {
		t.Errorf("expected ErrGitHubProjectConflict for file in folder prefix, got %v", err)
	}

	// FindCommitByMarker branches
	// 1. CurrentHead error (ref name mismatch)
	fakeClient.refName = "wrong-branch"
	if _, err := cr.FindCommitByMarker(ctx, "main", createExpectedHead, "marker", nil); !errors.Is(err, ErrGitHubCreateProof) {
		t.Errorf("expected ErrGitHubCreateProof on CurrentHead mismatch, got %v", err)
	}
	fakeClient.refName = ""
}

func TestProjectClone_AllBranches(t *testing.T) {
	ctx := context.Background()
	fake := newSnapshotFake(t)

	// PrivateCloneFiles on nil snapshot
	var nilSnap *ProjectSnapshot
	if _, err := nilSnap.PrivateCloneFiles(ctx, "tree"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for nil snapshot, got %v", err)
	}

	// PrivateCloneFiles with > 32 files
	snap33 := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{}}
	for i := 0; i < 33; i++ {
		snap33.files[fmt.Sprintf("file%d.json", i)] = githubauth4datatug.GitHubTreeEntry{Path: fmt.Sprintf("file%d.json", i)}
	}
	if _, err := snap33.PrivateCloneFiles(ctx, "tree"); !errors.Is(err, ErrCloneSourceTooLarge) {
		t.Errorf("expected ErrCloneSourceTooLarge for 33 files, got %v", err)
	}

	// CloneFiles on nil or empty tree or mismatch
	if _, err := nilSnap.CloneFiles(ctx, "tree"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for nil snapshot, got %v", err)
	}
	snap := &ProjectSnapshot{client: fake, tree: "tree123", files: map[string]githubauth4datatug.GitHubTreeEntry{}}
	if _, err := snap.CloneFiles(ctx, ""); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for empty tree, got %v", err)
	}
	if _, err := snap.CloneFiles(ctx, "different-tree"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for tree mismatch, got %v", err)
	}

	// Disallowed root (e.g. "source/code.go")
	snapBadRoot := &ProjectSnapshot{client: fake, tree: "tree123", files: map[string]githubauth4datatug.GitHubTreeEntry{
		"source/code.go": {Path: "source/code.go"},
	}}
	if _, err := snapBadRoot.CloneFiles(ctx, "tree123"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for disallowed root, got %v", err)
	}

	// Disallowed extension (e.g. "queries/q.bin")
	snapBadExt := &ProjectSnapshot{client: fake, tree: "tree123", files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/q.bin": {Path: "queries/q.bin"},
	}}
	if _, err := snapBadExt.CloneFiles(ctx, "tree123"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for disallowed extension, got %v", err)
	}

	// Disallowed dot file (e.g. "queries/.hidden")
	snapHidden := &ProjectSnapshot{client: fake, tree: "tree123", files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/.hidden": {Path: "queries/.hidden"},
	}}
	if _, err := snapHidden.CloneFiles(ctx, "tree123"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for hidden file, got %v", err)
	}

	// Backslash in path
	snapBackslash := &ProjectSnapshot{client: fake, tree: "tree123", files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/dir\\file.sql": {Path: "queries/dir\\file.sql"},
	}}
	if _, err := snapBackslash.CloneFiles(ctx, "tree123"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for backslash in path, got %v", err)
	}

	// Literal credential match
	credContent := []byte("ghp_fake")
	oidCred := testGitBlobOID(credContent)
	fake.files[oidCred] = credContent
	snapCred := &ProjectSnapshot{client: fake, tree: "tree123", files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/cred.sql": {Path: "queries/cred.sql", OID: oidCred},
	}}
	if _, err := snapCred.CloneFiles(ctx, "tree123"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for credential match, got %v", err)
	}

	// YAML with multiple documents
	yamlMulti := []byte("a: 1\n---\nb: 2\n")
	oidYamlMulti := testGitBlobOID(yamlMulti)
	fake.files[oidYamlMulti] = yamlMulti
	snapYamlMulti := &ProjectSnapshot{client: fake, tree: "tree123", files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/q.yaml": {Path: "queries/q.yaml", OID: oidYamlMulti},
	}}
	if _, err := snapYamlMulti.CloneFiles(ctx, "tree123"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for multi-doc YAML, got %v", err)
	}

	// YAML with secret key
	yamlSecret := []byte("password: mysecretpassword\n")
	oidYamlSecret := testGitBlobOID(yamlSecret)
	fake.files[oidYamlSecret] = yamlSecret
	snapYamlSecret := &ProjectSnapshot{client: fake, tree: "tree123", files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/q.yaml": {Path: "queries/q.yaml", OID: oidYamlSecret},
	}}
	if _, err := snapYamlSecret.CloneFiles(ctx, "tree123"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for YAML with secret, got %v", err)
	}

	// JSON with secret key
	jsonSecret := []byte(`{"apiKey":"secret123"}`)
	oidJSONSecret := testGitBlobOID(jsonSecret)
	fake.files[oidJSONSecret] = jsonSecret
	snapJSONSecret := &ProjectSnapshot{client: fake, tree: "tree123", files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/q.json": {Path: "queries/q.json", OID: oidJSONSecret},
	}}
	if _, err := snapJSONSecret.CloneFiles(ctx, "tree123"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for JSON with secret, got %v", err)
	}

	// JSONL with secret
	jsonlSecret := []byte("{\"line\":1}\n{\"privateKey\":\"secret\"}\n")
	oidJSONLSecret := testGitBlobOID(jsonlSecret)
	fake.files[oidJSONLSecret] = jsonlSecret
	snapJSONLSecret := &ProjectSnapshot{client: fake, tree: "tree123", files: map[string]githubauth4datatug.GitHubTreeEntry{
		"fixtures/data.jsonl": {Path: "fixtures/data.jsonl", OID: oidJSONLSecret},
	}}
	if _, err := snapJSONLSecret.CloneFiles(ctx, "tree123"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for JSONL with secret, got %v", err)
	}

	// Missing manifest (datatug-project.json)
	validFile := []byte("SELECT 1")
	oidVal := testGitBlobOID(validFile)
	fake.files[oidVal] = validFile
	snapNoManifest := &ProjectSnapshot{client: fake, tree: "tree123", files: map[string]githubauth4datatug.GitHubTreeEntry{
		"queries/q.sql": {Path: "queries/q.sql", OID: oidVal},
	}}
	if _, err := snapNoManifest.CloneFiles(ctx, "tree123"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Errorf("expected ErrInvalidProjectSnapshot for missing datatug-project.json, got %v", err)
	}
}
