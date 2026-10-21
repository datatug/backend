package quicksearch4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type PublicGitHubVerifier struct{ client *http.Client }
type PublicRepository struct {
	RepositoryID int64
	Owner, Name  string
	Branch       string
}

var githubName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

func NewPublicGitHubVerifier(client *http.Client) *PublicGitHubVerifier {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &PublicGitHubVerifier{client: &c}
}
func (v *PublicGitHubVerifier) get(ctx context.Context, endpoint string, target any) error {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com"+endpoint, nil)
	if e != nil {
		return ErrDenied
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, e := v.client.Do(req)
	if e != nil {
		return ErrDenied
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		return ErrDenied
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if e != nil || len(b) > 1<<20 || json.Unmarshal(b, target) != nil {
		return ErrDenied
	}
	return nil
}
func (v *PublicGitHubVerifier) Resolve(ctx context.Context, owner, name, folder, branch string) (PublicRepository, error) {
	var result PublicRepository
	if v == nil || !githubName.MatchString(owner) || !githubName.MatchString(name) || !safeRelative(folder) || !validText(branch, 256, true) {
		return result, ErrInvalid
	}
	var repo struct {
		ID            int64  `json:"id"`
		Private       *bool  `json:"private"`
		Visibility    string `json:"visibility"`
		Name          string `json:"name"`
		DefaultBranch string `json:"default_branch"`
		Owner         struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	if v.get(ctx, "/repos/"+owner+"/"+name, &repo) != nil || repo.ID <= 0 || repo.Private == nil || *repo.Private || repo.Visibility != "public" || !strings.EqualFold(repo.Name, name) || !strings.EqualFold(repo.Owner.Login, owner) {
		return result, ErrDenied
	}
	if branch == "HEAD" {
		branch = repo.DefaultBranch
		if !validText(branch, 256, true) {
			return PublicRepository{}, ErrDenied
		}
	}
	result = PublicRepository{RepositoryID: repo.ID, Owner: repo.Owner.Login, Name: repo.Name, Branch: branch}
	body, e := v.ReadFile(ctx, result, branch, folder+"/datatug-project.json")
	var manifest struct {
		ID string `json:"id"`
	}
	if e != nil || json.Unmarshal(body, &manifest) != nil || manifest.ID == "" {
		return PublicRepository{}, ErrDenied
	}
	return result, nil
}
func safeRelative(p string) bool {
	return p != "" && path.Clean(p) == p && !strings.HasPrefix(p, "/") && !strings.Contains(p, "\\") && p != ".." && !strings.HasPrefix(p, "../")
}
func (v *PublicGitHubVerifier) ReadFile(ctx context.Context, repo PublicRepository, branch, file string) ([]byte, error) {
	if repo.RepositoryID <= 0 || !safeRelative(file) {
		return nil, ErrDenied
	}
	var item struct {
		Type     string `json:"type"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
		Size     int    `json:"size"`
	}
	endpoint := "/repositories/" + strconv.FormatInt(repo.RepositoryID, 10) + "/contents/"
	parts := strings.Split(file, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	endpoint += strings.Join(parts, "/") + "?ref=" + url.QueryEscape(branch)
	if v.get(ctx, endpoint, &item) != nil || item.Type != "file" || item.Encoding != "base64" || item.Size < 1 || item.Size > 256<<10 {
		return nil, ErrDenied
	}
	body, e := base64.StdEncoding.DecodeString(strings.ReplaceAll(item.Content, "\n", ""))
	if e != nil || len(body) != item.Size || !json.Valid(body) {
		return nil, ErrDenied
	}
	return body, nil
}
