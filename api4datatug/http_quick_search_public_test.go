package api4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/datatug/backend/githubauth4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"io"
	"net/http"
	"strings"
	"testing"
)

type quickSearchRoundTrip func(*http.Request) (*http.Response, error)

func (f quickSearchRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type quickSearchMemoryProvider struct {
	data  map[string][]qs.ProviderDocument
	calls int
}

func (p *quickSearchMemoryProvider) Replace(_ context.Context, key string, d []qs.ProviderDocument) error {
	p.calls++
	p.data[key] = d
	return nil
}
func (p *quickSearchMemoryProvider) Search(_ context.Context, key string, req qs.ProviderSearchRequest) ([]qs.ProviderDocument, error) {
	p.calls++
	out := []qs.ProviderDocument{}
	for _, d := range p.data[key] {
		if d.Generation == req.Generation {
			out = append(out, d)
		}
	}
	return out, nil
}
func (p *quickSearchMemoryProvider) Read(_ context.Context, key string) ([]qs.ProviderDocument, error) {
	p.calls++
	return p.data[key], nil
}
func (p *quickSearchMemoryProvider) Delete(_ context.Context, key string) error {
	p.calls++
	delete(p.data, key)
	return nil
}
func TestQuickSearchPublicConsentAnonymousSearchAndFreshRevocation(t *testing.T) {
	private := false
	manifest := `{"id":"project","tags":{"Customers":{}}}`
	columns := `{"columns":[{"name":"ID"}]}`
	client := &http.Client{Transport: quickSearchRoundTrip(func(r *http.Request) (*http.Response, error) {
		var body string
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			raw, _ := json.Marshal(map[string]any{"id": 9, "name": "repo", "owner": map[string]any{"id": 5, "login": "owner"}, "private": private, "visibility": "public", "default_branch": "main"})
			body = string(raw)
		} else {
			content := manifest
			if strings.HasSuffix(r.URL.Path, ".columns.json") {
				content = columns
			}
			raw, _ := json.Marshal(map[string]any{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content)), "size": len(content)})
			body = string(raw)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	github := &routeProvider{listedRepos: []githubauth4datatug.GitHubRepository{{ID: 9, Owner: "owner", Name: "repo", Permissions: githubauth4datatug.GitHubRepositoryPermissions{Admin: true}}}}
	authority := quickSearchAuthority{github: GitHubProjectRouteOptions{providerOverride: github}, public: qs.NewPublicGitHubVerifier(client)}
	provider := &quickSearchMemoryProvider{data: map[string][]qs.ProviderDocument{}}
	service, e := qs.NewService(qs.DALStore{DB: sneatcoretesting.NewMemoryDB()}, provider, authority)
	if e != nil {
		t.Fatal(e)
	}
	scope := qs.Scope{Storage: "github.com", Project: "repo@owner@datatug", Branch: "HEAD"}
	table := qs.SchemaDocument("chinook", "", "dbo", "Customers", "", "table", nil)
	tag := qs.NamedDocument("tag", "Customers", "Customers", []string{"Customers"}, qs.Reference{ObjectID: "Customers"})
	snapshot := qs.Snapshot{Consent: true, ConsentVersion: qs.ConsentVersion, Documents: []qs.Document{table, tag}, SourceCoverage: []qs.Coverage{{Kind: "table", Status: "complete", Count: 1}, {Kind: "tag", Status: "complete", Count: 1}}}
	ctx := context.Background()
	github.listedRepos[0].Permissions.Admin = false
	if _, e = service.Index(ctx, "firebase-actor", scope, snapshot, true); !errors.Is(e, qs.ErrDenied) || provider.calls != 0 {
		t.Fatal("nonadmin public management reached provider", e, provider.calls)
	}
	github.listedRepos[0].Permissions.Admin = true
	if _, e = service.Index(ctx, "firebase-actor", scope, snapshot, true); e != nil {
		t.Fatal(e)
	}
	result, e := service.Search(ctx, "", scope, qs.Query{Q: "Customers"})
	if e != nil || len(result.Items) != 2 {
		t.Fatal(result, e)
	}
	explicit := scope
	explicit.Branch = "main"
	if _, e = service.Search(ctx, "", explicit, qs.Query{Q: "Customers"}); e != nil {
		t.Fatal("HEAD partition differed from main", e)
	}
	before := provider.calls
	private = true
	if _, e = service.Search(ctx, "", scope, qs.Query{Q: "Customers"}); !errors.Is(e, qs.ErrDenied) || provider.calls != before {
		t.Fatal("revoked public metadata reached provider", e, provider.calls, before)
	}
}
