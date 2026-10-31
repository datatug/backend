package githubstore4datatug

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/template4datatug"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestPublicDemoArchiveTreeProof(t *testing.T) {
	files := map[string][]byte{"datatug-project.json": []byte(`{"id":"source","title":"Demo","access":"public"}`), "queries/q.query.sql": []byte("SELECT 1")}
	commit := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tree := cloneGitTree(files)
	var body bytes.Buffer
	gzipWriter := gzip.NewWriter(&body)
	writer := tar.NewWriter(gzipWriter)
	for name, content := range files {
		if err := writer.WriteHeader(&tar.Header{Name: "datatug-demo-project-" + commit + "/demo-project-1/" + name, Mode: 0644, Typeflag: tar.TypeReg, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	calls := 0
	client := &http.Client{Transport: cloneRoundTripper(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.URL.Host != "codeload.github.com" || request.Header.Get("Authorization") != "" {
			t.Fatal("public archive request escaped fixed unauthenticated host")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body.Bytes()))}, nil
	})}
	if _, err := clonePublicDemoWithClient(context.Background(), client, commit, tree); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("archive request count=%d", calls)
	}
	got, err := clonePublicDemoArchive(context.Background(), body.Bytes(), commit, tree)
	if err != nil || len(got) != 2 {
		t.Fatalf("archive files=%d err=%v", len(got), err)
	}
	if _, err = clonePublicDemoArchive(context.Background(), body.Bytes(), commit, commit); err == nil {
		t.Fatal("wrong tree accepted")
	}
	if _, err = clonePublicDemoArchive(context.Background(), body.Bytes()[:body.Len()-5], commit, tree); err == nil {
		t.Fatal("truncated gzip accepted")
	}
}

type cloneRoundTripper func(*http.Request) (*http.Response, error)

func (f cloneRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPublicDemoCanonicalArchive(t *testing.T) {
	filename := os.Getenv("DATATUG_CLONE_TEST_ARCHIVE")
	if filename == "" {
		t.Skip("set DATATUG_CLONE_TEST_ARCHIVE to test canonical immutable download")
	}
	archive, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	files, err := clonePublicDemoArchive(context.Background(), archive, template4datatug.CloudDemoProjectCommit, template4datatug.CloudDemoProjectTree)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != template4datatug.CloudDemoProjectFileCount || !bytes.Contains(files["datatug-project.json"], []byte(`"version": "0.1.0"`)) {
		t.Fatal("canonical source content version or file count changed")
	}
	if !bytes.Contains(files["datatug-meaning-uses.json"], []byte("?ref="+template4datatug.CloudDemoProjectCommit)) {
		t.Fatal("public reader did not normalize meaning-use URIs to the immutable source commit")
	}
	t.Logf("canonical archive: compressed=%d files=%d", len(archive), len(files))
}

func TestPinnedDemoProjectTreeMatchesEveryEmbeddedFile(t *testing.T) {
	prefixed, err := template4datatug.CloudDemoProjectFiles("demo-project-1")
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte, len(prefixed))
	for name, body := range prefixed {
		files[strings.TrimPrefix(name, "demo-project-1/")] = body
	}
	if cloneGitTree(files) != template4datatug.CloudDemoProjectTree {
		t.Fatal("embedded source bytes do not match the pinned project-folder Git tree")
	}
	snapshot := meaningCloneSnapshot(files)
	snapshot.Head, snapshot.Folder = template4datatug.CloudDemoProjectCommit, template4datatug.DemoProjectID
	cloned, err := snapshot.CloneFiles(context.Background(), template4datatug.CloudDemoProjectTree)
	if err != nil || len(cloned) != template4datatug.CloudDemoProjectFileCount {
		t.Fatalf("canonical Cloud source not exportable: files=%d err=%v", len(cloned), err)
	}
	if !bytes.Contains(cloned[cloneMeaningUsesFile], []byte("?ref="+template4datatug.CloudDemoProjectCommit)) {
		t.Fatal("canonical Cloud meaning-use dependency was not pinned")
	}
	entry := snapshot.files["challenges/delete-duplicates/fixtures/no-duplicates.db"]
	entry.OID = strings.Repeat("b", 40)
	snapshot.files["challenges/delete-duplicates/fixtures/no-duplicates.db"] = entry
	if result, err := snapshot.CloneFiles(context.Background(), snapshot.tree); err == nil || result != nil {
		t.Fatal("modified Cloud fixture received the exact-template exception")
	}
}

func TestPublicCloneErrorsKeepTransportStatusAndArchiveCauses(t *testing.T) {
	fault := errors.New("private read fault")
	for _, tc := range []struct {
		name   string
		status int
		body   io.ReadCloser
		want   error
	}{
		{"HTTPstatus", 429, io.NopCloser(strings.NewReader("private-provider-body")), ErrInvalidProjectSnapshot},
		{"bodyread", 200, publicCloneFaultReader{fault}, fault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: cloneRoundTripper(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.status, Body: tc.body}, nil
			})}
			_, err := clonePublicDemoWithClient(context.Background(), client, strings.Repeat("a", 40), strings.Repeat("b", 40))
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrInvalidProjectSnapshot) {
				t.Fatalf("cause lost: %v", err)
			}
			var detail *githubauth4datatug.RequestFailure
			if !errors.As(err, &detail) {
				t.Fatal("source stage missing")
			}
			if tc.status == 429 && (detail.Status != 429 || detail.Stage != "public_source_http") {
				t.Fatal(detail)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		raw   []byte
		want  error
		stage string
	}{
		{"gzipheader", []byte("not a gzip archive at all"), gzip.ErrHeader, "public_source_gzip"},
		{"tarheader", bytes.Repeat([]byte{'x'}, 512), tar.ErrHeader, "public_source_archive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.raw
			if tc.name == "tarheader" {
				var b bytes.Buffer
				w := gzip.NewWriter(&b)
				_, _ = w.Write(raw)
				_ = w.Close()
				raw = b.Bytes()
			}
			_, err := clonePublicDemoArchive(context.Background(), raw, strings.Repeat("a", 40), strings.Repeat("b", 40))
			var detail *githubauth4datatug.RequestFailure
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrInvalidProjectSnapshot) || !errors.As(err, &detail) || detail.Stage != tc.stage {
				t.Fatalf("archive cause lost: %v", err)
			}
		})
	}
}

type publicCloneFaultReader struct{ err error }

func (r publicCloneFaultReader) Read([]byte) (int, error) { return 0, r.err }
func (publicCloneFaultReader) Close() error               { return nil }
