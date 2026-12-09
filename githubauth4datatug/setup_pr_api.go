package githubauth4datatug

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// GitHubPullRequest is a verified repository-scoped PR snapshot.
type GitHubPullRequest struct {
	Number           int64
	URL              string
	State            string
	Merged           bool
	MergeCommitSHA   string
	HeadBranch       string
	HeadSHA          string
	HeadRepositoryID int64
	BaseBranch       string
	BaseRepositoryID int64
	Body             string
}

func (r *AuthorizedGitHubRepository) CreateBranchRef(ctx context.Context, branch, oid string) error {
	if r == nil || r.permission != RepositoryWrite || !validBranchName(branch) || !validOID(oid) {
		return ErrGitHubPermissionDenied
	}
	return r.githubJSON(ctx, http.MethodPost, "/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": oid}, nil, http.StatusCreated)
}

func (r *AuthorizedGitHubRepository) CreatePullRequest(ctx context.Context, title, body, head, base string) (GitHubPullRequest, error) {
	if r == nil || r.permission != RepositoryWrite || strings.TrimSpace(title) == "" || len(title) > 200 || !validBranchName(head) || !validBranchName(base) || body == "" || len(body) > 16*1024 {
		return GitHubPullRequest{}, ErrGitHubPermissionDenied
	}
	var result githubPullRequestWire
	err := r.githubJSON(ctx, http.MethodPost, "/pulls", map[string]any{"title": title, "body": body, "head": head, "base": base, "draft": false}, &result, http.StatusCreated)
	if err != nil {
		return GitHubPullRequest{}, err
	}
	return r.validatePullRequest(result, head, base)
}

func (r *AuthorizedGitHubRepository) FindPullRequest(ctx context.Context, head, base string, marker string) (GitHubPullRequest, error) {
	if r == nil || !validBranchName(head) || !validBranchName(base) || marker == "" {
		return GitHubPullRequest{}, ErrGitHubRepositoryDenied
	}
	path := "/pulls?state=all&per_page=100&head=" + url.QueryEscape(r.repository.Owner+":"+head) + "&base=" + url.QueryEscape(base)
	var results []githubPullRequestWire
	if err := r.githubJSON(ctx, http.MethodGet, path, nil, &results, http.StatusOK); err != nil {
		return GitHubPullRequest{}, err
	}
	var found *GitHubPullRequest
	for _, item := range results {
		if !strings.Contains(item.Body, marker) {
			continue
		}
		pr, err := r.validatePullRequest(item, head, base)
		if err != nil {
			return GitHubPullRequest{}, err
		}
		if found != nil {
			return GitHubPullRequest{}, ErrGitHubRepositoryDenied
		}
		found = &pr
	}
	if found == nil {
		return GitHubPullRequest{}, nil
	}
	return *found, nil
}

func (r *AuthorizedGitHubRepository) GetPullRequest(ctx context.Context, number int64, head, base string) (GitHubPullRequest, error) {
	if r == nil || number <= 0 || !validBranchName(head) || !validBranchName(base) {
		return GitHubPullRequest{}, ErrGitHubRepositoryDenied
	}
	var result githubPullRequestWire
	if err := r.githubJSON(ctx, http.MethodGet, "/pulls/"+strconv.FormatInt(number, 10), nil, &result, http.StatusOK); err != nil {
		return GitHubPullRequest{}, err
	}
	if result.Number != number {
		return GitHubPullRequest{}, ErrGitHubRepositoryDenied
	}
	return r.validatePullRequest(result, head, base)
}

func (r *AuthorizedGitHubRepository) DeleteBranchIfHead(ctx context.Context, branch, expected string) error {
	if r == nil || r.permission != RepositoryWrite || !validBranchName(branch) || !validOID(expected) {
		return ErrGitHubPermissionDenied
	}
	ref, err := r.getRef(ctx, branch)
	if err != nil {
		return err
	}
	if ref.OID != expected {
		return ErrGitHubRepositoryDenied
	}
	return r.githubJSON(ctx, http.MethodDelete, "/git/refs/heads/"+branch, nil, nil, http.StatusNoContent)
}

type githubPullRequestWire struct {
	Number         int64  `json:"number"`
	HTMLURL        string `json:"html_url"`
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	MergeCommitSHA string `json:"merge_commit_sha"`
	Body           string `json:"body"`
	Head           struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			ID int64 `json:"id"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo *struct {
			ID int64 `json:"id"`
		} `json:"repo"`
	} `json:"base"`
}

func (r *AuthorizedGitHubRepository) validatePullRequest(w githubPullRequestWire, head, base string) (GitHubPullRequest, error) {
	if w.Number <= 0 || w.Head.Ref != head || w.Base.Ref != base || w.Head.SHA == "" || w.Head.Repo == nil || w.Base.Repo == nil || w.Head.Repo.ID != r.repository.ID || w.Base.Repo.ID != r.repository.ID || !validGitHubURL(w.HTMLURL, r.repository.Owner, r.repository.Name, w.Number) || (w.State != "open" && w.State != "closed") || (w.Merged && w.State != "closed") || (w.Merged && !validOID(w.MergeCommitSHA)) {
		return GitHubPullRequest{}, ErrGitHubRepositoryDenied
	}
	return GitHubPullRequest{Number: w.Number, URL: w.HTMLURL, State: w.State, Merged: w.Merged, MergeCommitSHA: w.MergeCommitSHA, HeadBranch: w.Head.Ref, HeadSHA: w.Head.SHA, HeadRepositoryID: w.Head.Repo.ID, BaseBranch: w.Base.Ref, BaseRepositoryID: w.Base.Repo.ID, Body: w.Body}, nil
}
func validGitHubURL(raw, owner, repo string, number int64) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, "github.com") && u.Path == "/"+owner+"/"+repo+"/pull/"+strconvI64(number) && u.RawQuery == "" && u.Fragment == "" && u.User == nil
}
func strconvI64(value int64) string { return strconv.FormatInt(value, 10) }
func (r *AuthorizedGitHubRepository) githubJSON(ctx context.Context, method, path string, input any, target any, wantStatus int) error {
	var body io.Reader
	if input != nil {
		raw, err := json.Marshal(input)
		if err != nil {
			return requestFailure("github_request", ErrGitHubRepositoryDenied, err, 0)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://api.github.com/repos/"+r.repository.Owner+"/"+r.repository.Name+path, body)
	if err != nil {
		return requestFailure("github_request", ErrGitHubRepositoryDenied, err, 0)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := doWithoutRedirects(r.client, req)
	if err != nil {
		return requestFailure("github_transport", ErrGitHubRepositoryDenied, err, 0)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != wantStatus {
		return requestFailure("github_status", ErrGitHubRepositoryDenied, nil, resp.StatusCode)
	}
	if target == nil {
		_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, maxGitHubResponseBytes))
		if err != nil {
			return requestFailure("github_decode", ErrGitHubRepositoryDenied, err, 0)
		}
		return nil
	}
	dec := jsontext.NewDecoder(io.LimitReader(resp.Body, maxGitHubResponseBytes+1))
	if err = json.UnmarshalDecode(dec, target); err != nil {
		return requestFailure("github_decode", ErrGitHubRepositoryDenied, err, 0)
	}
	if _, err = dec.ReadToken(); err != io.EOF {
		return requestFailure("github_trailing_data", ErrGitHubRepositoryDenied, err, 0)
	}
	return nil
}
