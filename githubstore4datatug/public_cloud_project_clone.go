package githubstore4datatug

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/datatug/backend/githubauth4datatug"
)

const canonicalDemoAPI = "https://api.github.com/repos/datatug/datatug-demo-project"

// ClonePublicDemoForCloud verifies current canonical repository/mainline
// authority before exporting a pinned public demo. Unlike GitHub setup copies,
// Cloud's bounded snapshot can retain training fixtures above the generic limit.
// The selected commit may be an older mainline ancestor; provenance stays pinned
// to that actual commit and the version declared in its immutable manifest.
func ClonePublicDemoForCloud(ctx context.Context, commit, tree string) (map[string][]byte, error) {
	if !validPublicCloneOID(commit) || !validPublicCloneOID(tree) {
		return nil, ErrInvalidProjectSnapshot
	}
	client := publicDemoClient()
	commit, tree = strings.ToLower(commit), strings.ToLower(tree)
	if err := verifyCanonicalDemoMainline(ctx, client, commit); err != nil {
		return nil, err
	}
	return clonePublicDemoWithPolicy(ctx, client, commit, tree, true)
}

func verifyCanonicalDemoMainline(ctx context.Context, client *http.Client, commit string) error {
	var repo struct {
		ID            int64  `json:"id"`
		Name          string `json:"name"`
		FullName      string `json:"full_name"`
		Private       *bool  `json:"private"`
		Fork          *bool  `json:"fork"`
		DefaultBranch string `json:"default_branch"`
		Owner         struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	if err := readCanonicalDemoProof(ctx, client, "", &repo); err != nil {
		return err
	}
	if repo.ID != 330379815 || repo.Name != "datatug-demo-project" || !strings.EqualFold(repo.FullName, "datatug/datatug-demo-project") || !strings.EqualFold(repo.Owner.Login, "datatug") || repo.Private == nil || *repo.Private || repo.Fork == nil || *repo.Fork || !validCanonicalDemoBranch(repo.DefaultBranch) {
		return ErrInvalidProjectSnapshot
	}
	var comparison struct {
		Status   string `json:"status"`
		AheadBy  *int   `json:"ahead_by"`
		BehindBy *int   `json:"behind_by"`
		Base     struct {
			SHA string `json:"sha"`
		} `json:"base_commit"`
		MergeBase struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	// GitHub documents that changed-file patches appear only on page one.
	// Page two retains comparison metadata with at most one commit, including
	// for an identical head, without fetching an old draft's accumulated patches.
	// https://docs.github.com/en/rest/commits/commits#compare-two-commits
	endpoint := "/compare/" + commit + "..." + url.PathEscape(repo.DefaultBranch) + "?per_page=1&page=2"
	if err := readCanonicalDemoProof(ctx, client, endpoint, &comparison); err != nil {
		return err
	}
	mainlineStatus := comparison.AheadBy != nil && ((comparison.Status == "identical" && *comparison.AheadBy == 0) || (comparison.Status == "ahead" && *comparison.AheadBy > 0))
	if comparison.Base.SHA != commit || comparison.MergeBase.SHA != commit || comparison.AheadBy == nil || comparison.BehindBy == nil || *comparison.BehindBy != 0 || !mainlineStatus {
		return ErrInvalidProjectSnapshot
	}
	return nil
}

func readCanonicalDemoProof(ctx context.Context, client *http.Client, endpoint string, target any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, canonicalDemoAPI+endpoint, nil)
	if err != nil {
		return publicCloneCause("public_cloud_proof_request", err)
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "DataTug-demo-cloud-copy")
	response, err := client.Do(request)
	if err != nil {
		return publicCloneCause("public_cloud_proof_transport", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return &githubauth4datatug.RequestFailure{Stage: "public_cloud_proof_http", Status: response.StatusCode, Cause: ErrInvalidProjectSnapshot}
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil {
		return publicCloneCause("public_cloud_proof_body", err)
	}
	if len(body) > 1<<20 || json.Unmarshal(body, target) != nil {
		return ErrInvalidProjectSnapshot
	}
	return nil
}

func validCanonicalDemoBranch(branch string) bool {
	if !validProjectBranch(branch) || branch == "@" || strings.Contains(branch, "..") || strings.Contains(branch, "@{") || strings.Contains(branch, "//") || strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") {
		return false
	}
	for _, part := range strings.Split(branch, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	for _, r := range branch {
		if r < 0x21 || r == 0x7f {
			return false
		}
	}
	return true
}
