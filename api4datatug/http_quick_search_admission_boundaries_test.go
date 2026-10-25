package api4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/datatug/backend/githubauth4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestQuickSearchGitHubExactObjectAdmission(t *testing.T) {
	scope := qs.Scope{Storage: "github.com", RepositoryID: 91, Project: "datatug", Branch: "main"}
	access := qs.Access{Scope: scope, Audience: "private", GitHubOwner: "owner", GitHubName: "repo"}
	for _, tc := range []struct {
		kind, id, folder string
		body             string
	}{
		{"query", "Customers", "reports", `{"title":"Customers","tags":["CRM"]}`},
		{"query", "Customers", "~", `{"title":"Customers","tags":["CRM"]}`},
		{"query", "Customers", "", `{"title":"Customers","tags":["CRM"]}`},
		{"dashboard", "Customers", "", `{"title":"Customers"}`},
		{"entity", "Customers", "", `{"title":"Customers"}`},
		{"environment", "Customers", "", `{"title":"Customers"}`},
		{"server", "Customers", "", `{"title":"Customers"}`},
		{"check", "customers", "", `{"id":"customers","title":"Customers","steps":[{"id":"read","kind":"query","queryId":"customers"}]}`},
	} {
		t.Run(tc.kind+tc.folder, func(t *testing.T) {
			ref := qs.Reference{ObjectID: tc.id}
			id := tc.id
			if tc.kind == "query" {
				ref.Folder = tc.folder
				if ref.Folder == "" {
					ref.Folder = "~"
				}
				if ref.Folder != "~" {
					id = ref.Folder + "/" + id
				}
			}
			if tc.kind == "environment" {
				ref.EnvironmentID = tc.id
			}
			d, e := qs.NamedDocumentJSON(tc.kind, id, []byte(tc.body), ref)
			if e != nil {
				t.Fatal(e)
			}
			reads := 0
			ctx := context.WithValue(context.Background(), quickSearchCacheKey{}, &quickSearchRequestCache{readers: map[string]func(string) ([]byte, error){scope.Key(): func(string) ([]byte, error) { reads++; return []byte(tc.body), nil }}})
			a := quickSearchAuthority{}
			if e = a.admitGitHub(ctx, "actor", access, d); e != nil {
				t.Fatal(e)
			}
			d.Name = "forged"
			if a.admitGitHub(ctx, "actor", access, d) == nil {
				t.Fatal("forged metadata admitted")
			}
			d.Reference.ObjectID = "../escape"
			if a.admitGitHub(ctx, "actor", access, d) == nil {
				t.Fatal("path admitted")
			}
			if tc.kind == "query" {
				d.Reference.ObjectID = "Customers"
				d.Reference.Folder = ""
				_ = a.admitGitHub(ctx, "actor", access, d)
				d.Reference.Folder = "../escape"
				if a.admitGitHub(ctx, "actor", access, d) == nil {
					t.Fatal("folder admitted")
				}
			}
			if reads == 0 {
				t.Fatal("source not checked")
			}
		})
	}
	for _, body := range []string{`{`, `{"tags":[]}`, `{"tags":{"Customers":{}}}`} {
		ctx := context.WithValue(context.Background(), quickSearchCacheKey{}, &quickSearchRequestCache{readers: map[string]func(string) ([]byte, error){scope.Key(): func(string) ([]byte, error) { return []byte(body), nil }}})
		d := qs.NamedDocument("tag", "Customers", "Customers", []string{"Customers"}, qs.Reference{ObjectID: "Customers"})
		if got := (quickSearchAuthority{}).admitGitHub(ctx, "actor", access, d) == nil; got != strings.Contains(body, `"Customers"`) {
			t.Fatalf("tag %s %v", body, got)
		}
	}
	for _, kind := range []string{"tag", "query", "dashboard", "unsupported"} {
		ctx := context.WithValue(context.Background(), quickSearchCacheKey{}, &quickSearchRequestCache{readers: map[string]func(string) ([]byte, error){scope.Key(): func(string) ([]byte, error) { return nil, errors.New("missing") }}})
		d := qs.NamedDocument(kind, "missing", "missing", nil, qs.Reference{ObjectID: "missing"})
		if (quickSearchAuthority{}).admitGitHub(ctx, "actor", access, d) == nil {
			t.Fatal("missing admitted")
		}
	}
	// Empty query folder canonicalizes to ~; malformed serving assets cannot index.
	ctx := context.WithValue(context.Background(), quickSearchCacheKey{}, &quickSearchRequestCache{readers: map[string]func(string) ([]byte, error){scope.Key(): func(string) ([]byte, error) { return []byte(`{`), nil }}})
	if (quickSearchAuthority{}).admitGitHub(ctx, "actor", access, qs.NamedDocument("dashboard", "x", "x", nil, qs.Reference{ObjectID: "x"})) == nil {
		t.Fatal("invalid asset admitted")
	}
}
func TestQuickSearchGitHubFreshSourceAndRequestCache(t *testing.T) {
	reads := map[string]int{}
	repoID := int64(91)
	client := &http.Client{Transport: quickSearchRoundTrip(func(r *http.Request) (*http.Response, error) {
		reads[r.URL.Path]++
		body := `{"id":91,"name":"repo","owner":{"id":5,"login":"owner"},"private":false,"visibility":"public","default_branch":"main"}`
		code := 200
		if !strings.HasPrefix(r.URL.Path, "/repos/") {
			content := `{"id":"project"}`
			if strings.HasSuffix(r.URL.Path, "Customers.board.json") {
				code = 404
			}
			if strings.HasSuffix(r.URL.Path, "board.json") {
				content = `{"title":"Customers"}`
			}
			raw, _ := json.Marshal(map[string]any{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content)), "size": len(content)})
			body = string(raw)
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	a := quickSearchAuthority{public: qs.NewPublicGitHubVerifier(client)}
	access := qs.Access{Scope: qs.Scope{Storage: "github.com", RepositoryID: repoID, Project: "datatug", Branch: "main"}, Audience: "public", GitHubOwner: "owner", GitHubName: "repo"}
	d := qs.NamedDocument("dashboard", "Customers", "Customers", nil, qs.Reference{ObjectID: "Customers"})
	ctx := context.WithValue(context.Background(), quickSearchCacheKey{}, &quickSearchRequestCache{readers: map[string]func(string) ([]byte, error){}})
	for range 2 {
		if e := a.admitGitHub(ctx, "", access, d); e != nil {
			t.Fatal(e)
		}
	}
	for path, count := range reads {
		if count != 1 {
			t.Fatalf("request cache %s: %d", path, count)
		}
	}
	access.Scope.RepositoryID = 92
	if a.admitGitHub(context.Background(), "", access, d) == nil {
		t.Fatal("reassigned repo admitted")
	}
	options, provider, service := routeOptions(t, githubauth4datatug.RepositoryRead)
	a.github = options
	access.Audience = "private"
	access.Scope.RepositoryID = 91
	// A registered private snapshot is opened and its current manifest is checked before any asset.
	if a.admitGitHub(context.Background(), "firebase-actor", access, d) == nil {
		t.Fatal("absent private board admitted")
	}
	for _, entry := range provider.repo.tree {
		if strings.HasSuffix(entry.Path, "datatug-project.json") {
			provider.repo.blobs[entry.OID] = []byte(`{"id":"wrong"}`)
		}
	}
	if a.admitGitHub(context.Background(), "firebase-actor", access, d) == nil {
		t.Fatal("changed manifest admitted")
	}
	provider.repo.refErr = errors.New("unavailable")
	if a.admitGitHub(context.Background(), "firebase-actor", access, d) == nil {
		t.Fatal("unavailable snapshot admitted")
	}
	provider.repo.refErr = nil
	service.readErr = errors.New("revoked")
	if a.admitGitHub(context.Background(), "firebase-actor", access, d) == nil {
		t.Fatal("revoked registration admitted")
	}
}
