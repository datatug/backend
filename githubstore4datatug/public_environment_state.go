package githubstore4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// PublicEnvironmentState uses only unauthenticated GitHub REST requests. The
// repository's explicit public visibility is verified before reading a tree.
func PublicEnvironmentState(ctx context.Context, scope dto.EnvironmentScope, owner, repo, folder string) (*dto.EnvironmentState, error) {
	return publicEnvironmentState(ctx, publicDemoClient(), scope, owner, repo, folder)
}
func publicEnvironmentState(ctx context.Context, client *http.Client, scope dto.EnvironmentScope, owner, repo, folder string) (*dto.EnvironmentState, error) {
	snapshot, resolved, err := openPublicProjectSnapshot(ctx, client, scope, owner, repo, folder)
	if err != nil {
		return nil, err
	}
	return snapshot.EnvironmentState(ctx, "", resolved, false)
}

// OpenPublicProjectSnapshot proves explicit public repository visibility before
// opening a pinned tree. It shares the existing unauthenticated bounded reader;
// it never reuses an actor credential or accepts a project-selected API origin.
func OpenPublicProjectSnapshot(ctx context.Context, scope dto.EnvironmentScope, owner, repo, folder string) (*ProjectSnapshot, dto.EnvironmentScope, error) {
	return openPublicProjectSnapshot(ctx, publicDemoClient(), scope, owner, repo, folder)
}

func openPublicProjectSnapshot(ctx context.Context, client *http.Client, scope dto.EnvironmentScope, owner, repo, folder string) (*ProjectSnapshot, dto.EnvironmentScope, error) {
	if owner == "" || repo == "" || strings.ContainsAny(owner+repo, "/\\?#") || template4datatug.ValidateFolder(folder) != nil {
		return nil, scope, ErrInvalidProjectSnapshot
	}
	reader := &publicEnvironmentReader{client: client, base: "https://api.github.com/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)}
	var identity struct {
		ID    int64 `json:"id"`
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
		Name          string `json:"name"`
		Private       *bool  `json:"private"`
		DefaultBranch string `json:"default_branch"`
	}
	if reader.get(ctx, "", &identity) != nil || identity.Private == nil || *identity.Private || identity.ID <= 0 || !strings.EqualFold(identity.Owner.Login, owner) || !strings.EqualFold(identity.Name, repo) {
		return nil, scope, githubauth4datatug.ErrGitHubRepositoryDenied
	}
	branch := identity.DefaultBranch
	if scope.Branch != nil {
		branch = *scope.Branch
	}
	if branch == "" || scope.SpaceID != nil {
		return nil, scope, ErrInvalidProjectSnapshot
	}
	scope.StoreID = "github.com"
	scope.AuthorityID = "datatug-cloud:github/1"
	scope.ResolvedBranch = &branch
	scope.RepositoryID = &identity.ID
	scope.Owner = &identity.Owner.Login
	scope.Repository = &identity.Name
	scope.Folder = &folder
	snapshot, err := OpenProjectSnapshot(ctx, reader, folder, branch)
	if err != nil {
		return nil, scope, err
	}
	return snapshot, scope, nil
}

type publicEnvironmentReader struct {
	client *http.Client
	base   string
}

func (r *publicEnvironmentReader) get(ctx context.Context, suffix string, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+suffix, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("User-Agent", "DataTug")
	response, err := r.client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 200 {
		return ErrInvalidProjectSnapshot
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxProjectReadFile+1))
	if err != nil || len(data) > maxProjectReadFile {
		return ErrInvalidProjectSnapshot
	}
	return json.Unmarshal(data, out)
}
func (r *publicEnvironmentReader) GetRef(ctx context.Context, branch string) (githubauth4datatug.GitHubRef, error) {
	var wire struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	err := r.get(ctx, "/git/ref/heads/"+url.PathEscape(branch), &wire)
	if err != nil || wire.Ref != "refs/heads/"+branch || wire.Object.Type != "commit" {
		return githubauth4datatug.GitHubRef{}, ErrInvalidProjectSnapshot
	}
	return githubauth4datatug.GitHubRef{Name: branch, OID: wire.Object.SHA}, nil
}
func (r *publicEnvironmentReader) GetCommit(ctx context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
	var wire struct {
		SHA     string `json:"sha"`
		Message string `json:"message"`
		Tree    struct {
			SHA string `json:"sha"`
		} `json:"tree"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if r.get(ctx, "/git/commits/"+url.PathEscape(oid), &wire) != nil || wire.SHA != oid {
		return githubauth4datatug.GitHubCommit{}, ErrInvalidProjectSnapshot
	}
	out := githubauth4datatug.GitHubCommit{OID: oid, TreeOID: wire.Tree.SHA, Message: wire.Message}
	for _, p := range wire.Parents {
		out.ParentOIDs = append(out.ParentOIDs, p.SHA)
	}
	return out, nil
}
func (r *publicEnvironmentReader) GetTree(ctx context.Context, oid string) ([]githubauth4datatug.GitHubTreeEntry, error) {
	var wire struct {
		SHA       string `json:"sha"`
		Truncated bool   `json:"truncated"`
		Tree      []struct {
			Path, Mode, Type, SHA string
			Size                  int64
		} `json:"tree"`
	}
	if r.get(ctx, "/git/trees/"+url.PathEscape(oid)+"?recursive=1", &wire) != nil || wire.Truncated || wire.SHA != oid {
		return nil, ErrInvalidProjectSnapshot
	}
	out := make([]githubauth4datatug.GitHubTreeEntry, len(wire.Tree))
	for i, e := range wire.Tree {
		out[i] = githubauth4datatug.GitHubTreeEntry{Path: e.Path, Mode: e.Mode, Type: e.Type, OID: e.SHA, Size: e.Size}
	}
	return out, nil
}
func (r *publicEnvironmentReader) GetBlob(ctx context.Context, oid string) ([]byte, error) {
	var wire struct {
		SHA, Encoding, Content string
		Size                   int64
	}
	if r.get(ctx, "/git/blobs/"+url.PathEscape(oid), &wire) != nil || wire.SHA != oid || wire.Encoding != "base64" || wire.Size > maxProjectReadFile {
		return nil, ErrInvalidProjectSnapshot
	}
	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(wire.Content, "\n", ""))
	if err != nil || int64(len(data)) != wire.Size || !gitBlobOIDMatches(oid, data) {
		return nil, fmt.Errorf("public environment blob: %w", ErrInvalidProjectSnapshot)
	}
	return data, nil
}
