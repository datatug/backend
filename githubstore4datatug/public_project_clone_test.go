package githubstore4datatug

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"github.com/datatug/backend/githubauth4datatug"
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
	files, err := clonePublicDemoArchive(context.Background(), archive, "10363ed86ee8e40725e1ec8ee2a7dff0a269c17e", "ebb21a7642f71104eb195ad1cebe6d1717ba289d")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("canonical archive: compressed=%d files=%d", len(archive), len(files))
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
