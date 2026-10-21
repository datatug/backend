package quicksearch4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func githubResponseVerifier(body string, code int) *PublicGitHubVerifier {
	return NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return response(code, body), nil })})
}
func TestQuickSearchPublicVerifierFailureBoundaries(t *testing.T) {
	ctx := context.Background()
	v := NewPublicGitHubVerifier(nil)
	if v.client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("redirect allowed")
	}
	if e := v.get(ctx, "\n", &struct{}{}); e != ErrDenied {
		t.Fatal(e)
	}
	v = NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("network secret") })})
	if e := v.get(ctx, "/repos/owner/repo", &struct{}{}); e != ErrDenied {
		t.Fatal(e)
	}
	for _, test := range []struct {
		body string
		code int
	}{{"{}", 500}, {strings.Repeat("x", 1<<20+1), 200}, {"broken", 200}} {
		v = githubResponseVerifier(test.body, test.code)
		if e := v.get(ctx, "/repos/owner/repo", &struct{}{}); e != ErrDenied {
			t.Fatal(e)
		}
	}
	v = githubResponseVerifier(`{"id":9,"name":"repo","owner":{"login":"owner"},"private":false,"visibility":"public"}`, 200)
	if _, e := v.Resolve(ctx, "owner", "repo", "datatug", "HEAD"); e != ErrDenied {
		t.Fatal(e)
	}
	repoJSON := `{"id":9,"name":"repo","owner":{"login":"owner"},"private":false,"visibility":"public"}`
	v = NewPublicGitHubVerifier(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			return response(200, repoJSON), nil
		}
		return response(200, `{"type":"file","encoding":"base64","content":"e30=","size":2}`), nil
	})})
	if _, e := v.Resolve(ctx, "owner", "repo", "datatug", "main"); e != ErrDenied {
		t.Fatal("missing manifest id admitted", e)
	}
	if _, e := v.ReadFile(ctx, PublicRepository{}, "main", "file"); e != ErrDenied {
		t.Fatal(e)
	}
	for _, item := range []map[string]any{{"type": "dir"}, {"type": "file", "encoding": "base64", "size": 2, "content": "!!!"}, {"type": "file", "encoding": "base64", "size": 3, "content": "e30="}, {"type": "file", "encoding": "base64", "size": 4, "content": base64.StdEncoding.EncodeToString([]byte("oops"))}} {
		raw, _ := json.Marshal(item)
		v = githubResponseVerifier(string(raw), 200)
		if _, e := v.ReadFile(ctx, PublicRepository{RepositoryID: 9}, "main", "datatug/file.json"); e != ErrDenied {
			t.Fatal(item, e)
		}
	}
}
