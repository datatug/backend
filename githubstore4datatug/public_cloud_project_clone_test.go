package githubstore4datatug

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/datatug/backend/template4datatug"
)

const cloudFutureCommit = "cccccccccccccccccccccccccccccccccccccccc"
const cloudRepoProof = `{"id":330379815,"name":"datatug-demo-project","full_name":"datatug/datatug-demo-project","owner":{"login":"datatug"},"private":false,"fork":false,"default_branch":"main"}`

func cloudCompareProof(commit, status string, ahead, behind int) string {
	body, _ := json.Marshal(map[string]any{"status": status, "ahead_by": ahead, "behind_by": behind, "base_commit": map[string]string{"sha": commit}, "merge_base_commit": map[string]string{"sha": commit}})
	return string(body)
}

func cloudPublicArchive(t *testing.T, files map[string][]byte, commit string) []byte {
	t.Helper()
	var body bytes.Buffer
	gz := gzip.NewWriter(&body)
	w := tar.NewWriter(gz)
	for name, content := range files {
		if err := w.WriteHeader(&tar.Header{Name: "datatug-demo-project-" + commit + "/demo-project-1/" + name, Mode: 0644, Typeflag: tar.TypeReg, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

func cloudCanonicalFiles(t *testing.T) map[string][]byte {
	t.Helper()
	files, err := template4datatug.CloudDemoProjectFiles(template4datatug.DemoProjectID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for name, body := range files {
		out[strings.TrimPrefix(name, template4datatug.DemoProjectID+"/")] = body
	}
	return out
}

func cloudTestHTTP(t *testing.T, repo, comparison string, archive []byte, mutate func(*http.Request, *http.Response) error) *int {
	t.Helper()
	old := publicDemoClient
	t.Cleanup(func() { publicDemoClient = old })
	archives := new(int)
	publicDemoClient = func() *http.Client {
		return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: cloneRoundTripper(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Fatal("public source inherited credentials")
			}
			response := &http.Response{StatusCode: 200}
			switch {
			case r.URL.String() == canonicalDemoAPI:
				response.Body = io.NopCloser(strings.NewReader(repo))
			case r.URL.Host == "api.github.com" && strings.HasPrefix(r.URL.Path, "/repos/datatug/datatug-demo-project/compare/"):
				if r.URL.Query().Get("page") != "2" || r.URL.Query().Get("per_page") != "1" {
					t.Fatal("proof fetched first-page file patches")
				}
				response.Body = io.NopCloser(strings.NewReader(comparison))
			case r.URL.String() == "https://codeload.github.com/datatug/datatug-demo-project/tar.gz/"+cloudFutureCommit:
				*archives++
				response.Body = io.NopCloser(bytes.NewReader(archive))
			default:
				t.Fatalf("source escaped fixed public hosts/repository: %s", r.URL)
			}
			if mutate != nil {
				if err := mutate(r, response); err != nil {
					return nil, err
				}
			}
			return response, nil
		})}
	}
	return archives
}

func TestPublicCloudCloneAcceptsFutureCanonicalCommitsAndHonestOlderPins(t *testing.T) {
	for _, changed := range []bool{false, true} {
		files := cloudCanonicalFiles(t)
		if changed {
			files["datatug-project.json"] = bytes.Replace(files["datatug-project.json"], []byte(`"version": "0.1.0"`), []byte(`"version": "0.2.0"`), 1)
			files["README.md"] = []byte("Changed canonical content\n")
		}
		tree := cloneGitTree(files)
		for _, status := range []string{"identical", "ahead"} {
			ahead := 0
			if status == "ahead" {
				ahead = 500
			}
			archives := cloudTestHTTP(t, cloudRepoProof, cloudCompareProof(cloudFutureCommit, status, ahead, 0), cloudPublicArchive(t, files, cloudFutureCommit), nil)
			result, err := ClonePublicDemoForCloud(context.Background(), cloudFutureCommit, tree)
			if err != nil || len(result) != len(files) || *archives != 1 || !bytes.Equal(result["datatug-project.json"], files["datatug-project.json"]) || !bytes.Equal(result["README.md"], files["README.md"]) {
				t.Fatalf("future=%v status=%s files=%d err=%v", changed, status, len(result), err)
			}
			if !bytes.Contains(result[cloneMeaningUsesFile], []byte("?ref="+cloudFutureCommit)) {
				t.Fatal("future copied dependency did not retain the selected commit")
			}
			generic := meaningCloneSnapshot(files)
			generic.Head, generic.Folder = cloudFutureCommit, template4datatug.DemoProjectID
			if result, err := generic.CloneFiles(context.Background(), tree); err == nil || result != nil {
				t.Fatal("Cloud allowance leaked into generic GitHub setup cloning")
			}
			if _, err := generic.PrivateCloneFiles(context.Background(), tree); !errors.Is(err, ErrCloneSourceTooLarge) {
				t.Fatal("Cloud allowance changed private clone limits", err)
			}
			if _, err := ClonePublicDemoForCloud(context.Background(), cloudFutureCommit, strings.Repeat("d", 40)); !errors.Is(err, ErrInvalidProjectSnapshot) {
				t.Fatal("future source subtree mismatch accepted", err)
			}
		}
	}
}

func TestPublicCloudMainlineProofRejectsMalformedOrOffMainSourceBeforeArchive(t *testing.T) {
	for _, tc := range []struct{ name, repo, compare string }{
		{"foreign id", strings.Replace(cloudRepoProof, "330379815", "123", 1), ""},
		{"foreign owner", strings.Replace(cloudRepoProof, `"login":"datatug"`, `"login":"fork-owner"`, 1), ""},
		{"foreign name", strings.Replace(cloudRepoProof, `"name":"datatug-demo-project"`, `"name":"other"`, 1), ""},
		{"foreign full name", strings.Replace(cloudRepoProof, `"full_name":"datatug/`, `"full_name":"other/`, 1), ""},
		{"private", strings.Replace(cloudRepoProof, `"private":false`, `"private":true`, 1), ""},
		{"missing privacy", strings.Replace(cloudRepoProof, `"private":false,`, "", 1), ""},
		{"fork", strings.Replace(cloudRepoProof, `"fork":false`, `"fork":true`, 1), ""},
		{"missing fork", strings.Replace(cloudRepoProof, `"fork":false,`, "", 1), ""},
		{"repo JSON", "{", ""},
		{"branch", strings.Replace(cloudRepoProof, `"main"`, `"../foreign"`, 1), ""},
		{"compare JSON", cloudRepoProof, "{"},
		{"behind", cloudRepoProof, cloudCompareProof(cloudFutureCommit, "behind", 0, 1)},
		{"diverged", cloudRepoProof, cloudCompareProof(cloudFutureCommit, "diverged", 3, 2)},
		{"wrong base", cloudRepoProof, strings.Replace(cloudCompareProof(cloudFutureCommit, "ahead", 3, 0), cloudFutureCommit, strings.Repeat("d", 40), 1)},
		{"fork-only merge base", cloudRepoProof, strings.ReplaceAll(cloudCompareProof(cloudFutureCommit, "ahead", 3, 0), `"merge_base_commit":{"sha":"`+cloudFutureCommit, `"merge_base_commit":{"sha":"`+strings.Repeat("d", 40))},
		{"missing counters", cloudRepoProof, `{"status":"identical","base_commit":{"sha":"` + cloudFutureCommit + `"},"merge_base_commit":{"sha":"` + cloudFutureCommit + `"}}`},
		{"inconsistent identical", cloudRepoProof, cloudCompareProof(cloudFutureCommit, "identical", 3, 0)},
		{"inconsistent ahead", cloudRepoProof, cloudCompareProof(cloudFutureCommit, "ahead", 0, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			archives := cloudTestHTTP(t, tc.repo, tc.compare, nil, nil)
			files, err := ClonePublicDemoForCloud(context.Background(), cloudFutureCommit, strings.Repeat("a", 40))
			if !errors.Is(err, ErrInvalidProjectSnapshot) || files != nil || *archives != 0 {
				t.Fatal("unproved source reached export", len(files), *archives, err)
			}
		})
	}
}

func TestPublicCloudProofTransportBoundsAndCancellation(t *testing.T) {
	fault := errors.New("proof IO unavailable")
	for _, stage := range []string{"repository", "compare"} {
		for _, mode := range []string{"status", "transport", "body", "oversize", "redirect"} {
			t.Run(stage+"/"+mode, func(t *testing.T) {
				archives := cloudTestHTTP(t, cloudRepoProof, cloudCompareProof(cloudFutureCommit, "identical", 0, 0), nil, func(r *http.Request, response *http.Response) error {
					if (r.URL.String() == canonicalDemoAPI) != (stage == "repository") {
						return nil
					}
					switch mode {
					case "status":
						response.StatusCode = 429
					case "transport":
						return fault
					case "body":
						response.Body = publicCloneFaultReader{fault}
					case "oversize":
						response.Body = io.NopCloser(strings.NewReader(strings.Repeat(" ", (1<<20)+1)))
					case "redirect":
						response.StatusCode = 302
						response.Header = http.Header{"Location": []string{"https://untrusted.example/proof"}}
					}
					return nil
				})
				if files, err := ClonePublicDemoForCloud(context.Background(), cloudFutureCommit, strings.Repeat("a", 40)); !errors.Is(err, ErrInvalidProjectSnapshot) || files != nil || *archives != 0 {
					t.Fatal("proof failure admitted archive", len(files), *archives, err)
				}
			})
		}
	}
	archives := cloudTestHTTP(t, cloudRepoProof, "", nil, nil)
	for _, pair := range [][2]string{{"main", strings.Repeat("a", 40)}, {cloudFutureCommit, "tree"}} {
		if _, err := ClonePublicDemoForCloud(context.Background(), pair[0], pair[1]); !errors.Is(err, ErrInvalidProjectSnapshot) {
			t.Fatal("invalid immutable source accepted", err)
		}
	}
	//nolint:staticcheck // SA1012: intentionally exercises missing request context.
	if _, err := ClonePublicDemoForCloud(nil, cloudFutureCommit, strings.Repeat("a", 40)); !errors.Is(err, ErrInvalidProjectSnapshot) || *archives != 0 {
		t.Fatal("missing context reached archive", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	archives = cloudTestHTTP(t, cloudRepoProof, cloudCompareProof(cloudFutureCommit, "identical", 0, 0), nil, func(r *http.Request, _ *http.Response) error { return r.Context().Err() })
	if _, err := ClonePublicDemoForCloud(ctx, cloudFutureCommit, strings.Repeat("a", 40)); !errors.Is(err, context.Canceled) || *archives != 0 {
		t.Fatal("cancelled source request accepted", err)
	}
}

func TestCanonicalDemoDefaultBranchIdentity(t *testing.T) {
	for _, branch := range []string{"main", "release/2027", "release/雪"} {
		if !validCanonicalDemoBranch(branch) {
			t.Fatal("valid canonical branch refused", branch)
		}
		proof := strings.Replace(cloudRepoProof, `"main"`, `"`+branch+`"`, 1)
		cloudTestHTTP(t, proof, cloudCompareProof(cloudFutureCommit, "identical", 0, 0), nil, func(r *http.Request, _ *http.Response) error {
			if r.URL.Host == "api.github.com" && strings.Contains(r.URL.Path, "/compare/") && !strings.Contains(r.URL.String(), "..."+url.PathEscape(branch)+"?") {
				t.Fatal("branch escaped canonical comparison", r.URL)
			}
			return nil
		})
		if err := verifyCanonicalDemoMainline(context.Background(), publicDemoClient(), cloudFutureCommit); err != nil {
			t.Fatal(err)
		}
	}
	for _, branch := range []string{"", "@", "..", "main@{1}", "a//b", "/main", "main/", ".hidden", "main.", "main.lock", "main\tbad", "main\x7f", "main?x"} {
		if validCanonicalDemoBranch(branch) {
			t.Fatal("malformed canonical branch accepted", branch)
		}
	}
}

func TestPublicCloudExportRetainsGenericSafetyPolicy(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{".github/workflows/run.yaml", "run: unsafe"},
		{"training/run.sh", "run unsafe"},
		{"challenges/.private/data.json", `{}`},
		{"connections/prod.json", `{"password":"literal"}`},
		{"training/input.jsonl", `{"token":"literal"}`},
		{"walkthroughs/evidence.txt", "postgres://user:password@host/db"},
	} {
		files := map[string][]byte{"datatug-project.json": []byte(`{"id":"demo","title":"Demo","access":"public"}`), tc.name: []byte(tc.body)}
		cloudTestHTTP(t, cloudRepoProof, cloudCompareProof(cloudFutureCommit, "identical", 0, 0), cloudPublicArchive(t, files, cloudFutureCommit), nil)
		if result, err := ClonePublicDemoForCloud(context.Background(), cloudFutureCommit, cloneGitTree(files)); !errors.Is(err, ErrInvalidProjectSnapshot) || result != nil {
			t.Fatal("unsafe public Cloud definition admitted", tc.name, err)
		}
	}
	files := map[string][]byte{"datatug-project.json": []byte(`{"id":"demo","title":"Demo","access":"public"}`)}
	for _, name := range []string{"fixtures/one.txt", "fixtures/two.txt", "fixtures/three.txt"} {
		files[name] = bytes.Repeat([]byte("x"), 3<<20)
	}
	cloudTestHTTP(t, cloudRepoProof, cloudCompareProof(cloudFutureCommit, "identical", 0, 0), cloudPublicArchive(t, files, cloudFutureCommit), nil)
	if result, err := ClonePublicDemoForCloud(context.Background(), cloudFutureCommit, cloneGitTree(files)); !errors.Is(err, ErrInvalidProjectSnapshot) || result != nil {
		t.Fatal("Cloud source exceeded the bounded export budget", err)
	}
}
