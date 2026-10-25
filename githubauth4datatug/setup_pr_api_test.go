package githubauth4datatug

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestSetupPullRequestAPIUsesScopedRepositoryAndValidatesIdentity(t *testing.T) {
	const valid = `{"number":7,"html_url":"https://github.com/acme/demo/pull/7","state":"open","merged":false,"body":"marker-1","head":{"ref":"setup/op-1","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","repo":{"id":41}},"base":{"ref":"main","repo":{"id":41}}}`
	var seen []string
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Header.Get("Authorization") != "Bearer actor-token" || request.URL.Host != "api.github.com" || !strings.HasPrefix(request.URL.Path, "/repos/acme/demo/") {
			t.Fatalf("request escaped scoped repo or actor token: %s %s auth=%q", request.Method, request.URL, request.Header.Get("Authorization"))
		}
		seen = append(seen, request.Method+" "+request.URL.RequestURI())
		switch request.Method {
		case http.MethodPost:
			if request.URL.Path != "/repos/acme/demo/pulls" {
				t.Fatalf("create pull path = %s", request.URL.Path)
			}
			response := jsonResponse(valid)
			response.StatusCode = http.StatusCreated
			return response, nil
		case http.MethodGet:
			if strings.HasPrefix(request.URL.Path, "/repos/acme/demo/pulls/") {
				return jsonResponse(valid), nil
			}
			return jsonResponse("[" + valid + "]"), nil
		default:
			t.Fatalf("unexpected method %s", request.Method)
			return nil, nil
		}
	})
	repo := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 41, Owner: "acme", Name: "demo"}, permission: RepositoryWrite,
		client: &http.Client{Transport: bearerRoundTripper{base: transport, token: "actor-token"}},
	}
	created, err := repo.CreatePullRequest(context.Background(), "Set up", "operation marker-1", "setup/op-1", "main")
	if err != nil || created.Number != 7 || created.HeadRepositoryID != 41 || created.BaseRepositoryID != 41 {
		t.Fatalf("CreatePullRequest() = (%+v, %v)", created, err)
	}
	found, err := repo.FindPullRequest(context.Background(), "setup/op-1", "main", "marker-1")
	if err != nil || found.Number != 7 {
		t.Fatalf("FindPullRequest() = (%+v, %v)", found, err)
	}
	read, err := repo.GetPullRequest(context.Background(), 7, "setup/op-1", "main")
	if err != nil || read.URL != created.URL || len(seen) != 3 {
		t.Fatalf("GetPullRequest() = (%+v, %v), requests=%v", read, err, seen)
	}
	if _, err := repo.CreatePullRequest(context.Background(), "", "body", "setup/op-1", "main"); !errors.Is(err, ErrGitHubPermissionDenied) {
		t.Fatalf("invalid PR input error = %v", err)
	}
	if _, err := repo.GetPullRequest(context.Background(), 8, "setup/op-1", "main"); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Fatalf("mismatched PR number error = %v", err)
	}

	for label, response := range map[string]string{
		"foreign repository": strings.Replace(valid, `"base":{"ref":"main","repo":{"id":41}}`, `"base":{"ref":"main","repo":{"id":99}}`, 1),
		"unsafe URL":         strings.Replace(valid, "https://github.com/acme/demo/pull/7", "https://attacker.example/acme/demo/pull/7", 1),
		"trailing JSON":      valid + `{}`,
	} {
		t.Run(label, func(t *testing.T) {
			badRepo := *repo
			badRepo.client = &http.Client{Transport: bearerRoundTripper{base: roundTripFunc(func(*http.Request) (*http.Response, error) { return jsonResponse(response), nil }), token: "actor-token"}}
			if _, err := badRepo.GetPullRequest(context.Background(), 7, "setup/op-1", "main"); !errors.Is(err, ErrGitHubRepositoryDenied) {
				t.Fatalf("GetPullRequest() error = %v", err)
			}
		})
	}
}

func TestSetupBranchMutationRequiresWriteScopeAndExpectedHead(t *testing.T) {
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	var calls []string
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls = append(calls, request.Method+" "+request.URL.Path)
		if request.Header.Get("Authorization") != "Bearer actor-token" {
			t.Fatalf("branch mutation was not actor-scoped: %q", request.Header.Get("Authorization"))
		}
		if request.Method == http.MethodGet {
			return jsonResponse(`{"ref":"refs/heads/setup/op","object":{"sha":"` + head + `"}}`), nil
		}
		if request.Method == http.MethodPost {
			response := jsonResponse(`{}`)
			response.StatusCode = http.StatusCreated
			return response, nil
		}
		response := jsonResponse("")
		response.StatusCode = http.StatusNoContent
		return response, nil
	})
	repository := &AuthorizedGitHubRepository{
		repository: GitHubRepository{ID: 41, Owner: "acme", Name: "demo"}, permission: RepositoryWrite,
		client: &http.Client{Transport: bearerRoundTripper{base: transport, token: "actor-token"}},
	}
	if err := repository.CreateBranchRef(context.Background(), "setup/op", head); err != nil {
		t.Fatalf("CreateBranchRef() error: %v", err)
	}
	if err := repository.DeleteBranchIfHead(context.Background(), "setup/op", head); err != nil {
		t.Fatalf("DeleteBranchIfHead() error: %v", err)
	}
	if len(calls) != 3 || calls[0] != "POST /repos/acme/demo/git/refs" || calls[1] != "GET /repos/acme/demo/git/ref/heads/setup/op" || calls[2] != "DELETE /repos/acme/demo/git/refs/heads/setup/op" {
		t.Fatalf("branch API calls = %v", calls)
	}
	readOnly := *repository
	readOnly.permission = RepositoryRead
	if err := readOnly.CreateBranchRef(context.Background(), "setup/op", head); !errors.Is(err, ErrGitHubPermissionDenied) {
		t.Fatalf("read-only branch create error = %v", err)
	}
	if err := repository.DeleteBranchIfHead(context.Background(), "setup/op", strings.Repeat("b", 40)); !errors.Is(err, ErrGitHubRepositoryDenied) {
		t.Fatalf("changed branch head delete error = %v", err)
	}
}
