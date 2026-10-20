package githubstore4datatug

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/datatug/backend/githubauth4datatug"
)

type customStoreFake struct {
	scope        githubauth4datatug.RepositoryScope
	getRef       func(ctx context.Context, branch string) (githubauth4datatug.GitHubRef, error)
	getCommit    func(ctx context.Context, oid string) (githubauth4datatug.GitHubCommit, error)
	getTree      func(ctx context.Context, oid string) ([]githubauth4datatug.GitHubTreeEntry, error)
	getBlob      func(ctx context.Context, oid string) ([]byte, error)
	createCommit func(ctx context.Context, branch, head, message string, changes []githubauth4datatug.GitHubFileChange) (githubauth4datatug.GitHubCommit, error)
}

func (f *customStoreFake) Scope() githubauth4datatug.RepositoryScope {
	return f.scope
}
func (f *customStoreFake) GetRef(ctx context.Context, branch string) (githubauth4datatug.GitHubRef, error) {
	if f.getRef != nil {
		return f.getRef(ctx, branch)
	}
	return githubauth4datatug.GitHubRef{Name: branch, OID: strings.Repeat("a", 40)}, nil
}
func (f *customStoreFake) GetCommit(ctx context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
	if f.getCommit != nil {
		return f.getCommit(ctx, oid)
	}
	return githubauth4datatug.GitHubCommit{OID: oid, TreeOID: strings.Repeat("b", 40)}, nil
}
func (f *customStoreFake) GetTree(ctx context.Context, oid string) ([]githubauth4datatug.GitHubTreeEntry, error) {
	if f.getTree != nil {
		return f.getTree(ctx, oid)
	}
	return nil, nil
}
func (f *customStoreFake) GetBlob(ctx context.Context, oid string) ([]byte, error) {
	if f.getBlob != nil {
		return f.getBlob(ctx, oid)
	}
	return nil, nil
}
func (f *customStoreFake) CreateCommitOnBranch(ctx context.Context, branch, head, message string, changes []githubauth4datatug.GitHubFileChange) (githubauth4datatug.GitHubCommit, error) {
	if f.createCommit != nil {
		return f.createCommit(ctx, branch, head, message, changes)
	}
	return githubauth4datatug.GitHubCommit{OID: strings.Repeat("c", 40), TreeOID: strings.Repeat("d", 40)}, nil
}

func TestEnsureFolderEmpty_OIDMismatch(t *testing.T) {
	ctx := context.Background()
	fake := &customStoreFake{
		getCommit: func(_ context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
			return githubauth4datatug.GitHubCommit{OID: strings.Repeat("9", 40)}, nil
		},
	}
	repo := &createRepository{client: fake}
	err := repo.EnsureFolderEmpty(ctx, strings.Repeat("a", 40), "test-folder")
	if !errors.Is(err, ErrGitHubCreateProof) {
		t.Fatalf("expected ErrGitHubCreateProof, got %v", err)
	}
}

func TestCreateFilesCommit_ConfirmCommitError(t *testing.T) {
	ctx := context.Background()
	fake := &customStoreFake{
		createCommit: func(_ context.Context, branch, head, message string, changes []githubauth4datatug.GitHubFileChange) (githubauth4datatug.GitHubCommit, error) {
			return githubauth4datatug.GitHubCommit{OID: strings.Repeat("c", 40)}, nil
		},
		getCommit: func(_ context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
			return githubauth4datatug.GitHubCommit{}, errors.New("cannot fetch confirmed commit")
		},
	}
	repo := &createRepository{client: fake}
	files := map[string][]byte{"file.txt": []byte("content")}
	_, err := repo.CreateFilesCommit(ctx, "main", strings.Repeat("a", 40), "msg", files)
	if err == nil {
		t.Fatal("expected error from CreateFilesCommit")
	}
}

func TestFindCommitByMarker_OIDMismatch(t *testing.T) {
	ctx := context.Background()
	fake := &customStoreFake{
		getRef: func(_ context.Context, branch string) (githubauth4datatug.GitHubRef, error) {
			return githubauth4datatug.GitHubRef{Name: branch, OID: strings.Repeat("1", 40)}, nil
		},
		getCommit: func(_ context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
			return githubauth4datatug.GitHubCommit{OID: strings.Repeat("9", 40)}, nil
		},
	}
	repo := &createRepository{client: fake}
	_, err := repo.FindCommitByMarker(ctx, "main", strings.Repeat("0", 40), "marker", map[string][]byte{"file.txt": []byte("hi")})
	if !errors.Is(err, ErrGitHubCreateProof) {
		t.Fatalf("expected ErrGitHubCreateProof, got %v", err)
	}
}

func TestReadFileAtHead_OIDMismatch(t *testing.T) {
	ctx := context.Background()
	fake := &customStoreFake{
		getCommit: func(_ context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
			return githubauth4datatug.GitHubCommit{OID: strings.Repeat("9", 40)}, nil
		},
	}
	repo := &createRepository{client: fake}
	_, err := repo.readFileAtHead(ctx, strings.Repeat("1", 40), "readme.md")
	if !errors.Is(err, ErrGitHubCreateProof) {
		t.Fatalf("expected ErrGitHubCreateProof, got %v", err)
	}
}

func TestOpenProjectSnapshot_GetRefError(t *testing.T) {
	ctx := context.Background()
	fake := &customStoreFake{
		getRef: func(_ context.Context, branch string) (githubauth4datatug.GitHubRef, error) {
			return githubauth4datatug.GitHubRef{}, errors.New("ref not found")
		},
	}
	_, err := OpenProjectSnapshot(ctx, fake, "valid-folder", "main")
	if err == nil {
		t.Fatal("expected error from OpenProjectSnapshot")
	}
}

func TestOpenProjectSnapshotAtHead_GetTreeError(t *testing.T) {
	ctx := context.Background()
	head := strings.Repeat("a", 40)
	treeOID := strings.Repeat("b", 40)
	fake := &customStoreFake{
		getCommit: func(_ context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
			return githubauth4datatug.GitHubCommit{OID: head, TreeOID: treeOID}, nil
		},
		getTree: func(_ context.Context, oid string) ([]githubauth4datatug.GitHubTreeEntry, error) {
			return nil, errors.New("tree read error")
		},
	}
	_, err := OpenProjectSnapshotAtHead(ctx, fake, "valid-folder", "main", head)
	if err == nil {
		t.Fatal("expected error from OpenProjectSnapshotAtHead")
	}
}

func TestClonePublicDemoArchive_TooLarge(t *testing.T) {
	ctx := context.Background()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	zeros := make([]byte, 1024*1024)
	for i := 0; i < 33; i++ {
		_, _ = gw.Write(zeros)
	}
	_ = gw.Close()

	commit := strings.Repeat("a", 40)
	tree := strings.Repeat("b", 40)
	_, err := clonePublicDemoArchive(ctx, buf.Bytes(), commit, tree)
	if !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf("expected ErrInvalidProjectSnapshot for >= 32MB expanded archive, got %v", err)
	}
}

func TestClonePublicDemoArchive_TooManyEntries(t *testing.T) {
	ctx := context.Background()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for i := 0; i <= 4097; i++ {
		_ = tw.WriteHeader(&tar.Header{
			Name:     fmt.Sprintf("entry%d", i),
			Typeflag: tar.TypeDir,
		})
	}
	_ = tw.Close()
	_ = gw.Close()

	commit := strings.Repeat("a", 40)
	tree := strings.Repeat("b", 40)
	_, err := clonePublicDemoArchive(ctx, buf.Bytes(), commit, tree)
	if !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf("expected ErrInvalidProjectSnapshot for > 4096 entries, got %v", err)
	}
}
