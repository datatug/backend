package githubstore4datatug

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
)

type setupPRClient interface {
	CreateBranchRef(context.Context, string, string) error
	CreatePullRequest(context.Context, string, string, string, string) (githubauth4datatug.GitHubPullRequest, error)
	FindPullRequest(context.Context, string, string, string) (githubauth4datatug.GitHubPullRequest, error)
	GetPullRequest(context.Context, int64, string, string) (githubauth4datatug.GitHubPullRequest, error)
}
type blobReadClient interface {
	GetBlob(context.Context, string) ([]byte, error)
}

var _ facade4datatug.GitHubSetupPullRequestRepository = (*createRepository)(nil)
var _ facade4datatug.GitHubSetupRepairRepository = (*createRepository)(nil)

func (r *createRepository) RequiresWorkflowMutation(ctx context.Context, base, expectedHead, folder string) (bool, error) {
	if template4datatug.ValidateFolder(folder) != nil || strings.Contains(base, "${{") || !validProjectOID(expectedHead) {
		return false, facade4datatug.ErrGitHubProjectInvalid
	}
	path := setupWorkflowPath(folder)
	actual, err := r.readFileAtHead(ctx, expectedHead, path)
	if err != nil {
		return false, err
	}
	want := []byte(setupWorkflow(folder, base))
	if len(actual) == 0 {
		return true, nil
	}
	if string(actual) != string(want) {
		return false, facade4datatug.ErrGitHubProjectConflict
	}
	return false, nil
}

func (r *createRepository) CreateSetupPullRequest(ctx context.Context, scope facade4datatug.GitHubCreateRepositoryScope, base, expectedHead, operationID, marker string, ciEnabled bool, projectFiles map[string][]byte) (models4datatug.GitHubProjectSetupPR, map[string][]byte, error) {
	var empty models4datatug.GitHubProjectSetupPR
	api, ok := r.client.(setupPRClient)
	if !ok {
		return empty, nil, ErrGitHubCreateProof
	}
	if scope.RepositoryID != r.Scope().RepositoryID || scope.ActorID != r.Scope().ActorID || scope.Permission != "write" || !validProjectBranch(base) || strings.Contains(base, "${{") || !validProjectOID(expectedHead) || operationID == "" || marker == "" {
		return empty, nil, ErrGitHubCreateProof
	}
	var err error
	files := cloneProjectFiles(projectFiles)
	folder := projectFolderFromFiles(files)
	if folder == "" {
		return empty, nil, ErrGitHubCreateProof
	}
	var workflowProof []byte
	if ciEnabled {
		path := setupWorkflowPath(folder)
		want := []byte(setupWorkflow(folder, base))
		actual, readErr := r.readFileAtHead(ctx, expectedHead, path)
		if readErr != nil {
			return empty, nil, readErr
		}
		if len(actual) == 0 {
			files[path] = want
		} else if string(actual) != string(want) {
			return empty, nil, facade4datatug.ErrGitHubProjectConflict
		}
		workflowProof = want
	}
	readme, err := r.readFileAtHead(ctx, expectedHead, "README.md")
	if err != nil {
		return empty, nil, err
	}
	if !strings.Contains(string(readme), "<!-- datatug:setup:"+marker+" -->") {
		section := ""
		if !strings.Contains(string(readme), "## DataTug projects") {
			section = "\n\n## DataTug projects\n\nProjects configured with [DataTug](https://datatug.app).\n"
		}
		readme = append(readme, []byte(section+fmt.Sprintf("\n- [%s](%s/) <!-- datatug:setup:%s -->\n", folder, folder, marker))...)
	}
	files["README.md"] = readme
	// The facade preflights template proof bytes before reservation. Keep the
	// adapter-side bound too so alternate callers cannot persist oversized proof.
	var proofBytes int
	for path, data := range files {
		if path != "README.md" {
			proofBytes += len(data)
		}
	}
	serializedProof, marshalErr := json.Marshal(files)
	if marshalErr != nil || len(serializedProof) > facade4datatug.MaxGitHubSetupProofBytes || proofBytes > facade4datatug.MaxGitHubCloneBytes {
		return empty, nil, facade4datatug.ErrGitHubProjectConflict
	}
	branchHash := sha256.Sum256([]byte("datatug-setup/1\x00" + marker))
	branch := "datatug/setup-" + hex.EncodeToString(branchHash[:12])
	commitMessage := "Create DataTug project; DataTug-Operation: " + marker
	commit, findErr := r.FindCommitByMarker(ctx, branch, expectedHead, marker, files)
	if findErr != nil {
		commit = ""
	}
	if commit == "" {
		refHead, refErr := r.CurrentHead(ctx, branch)
		if refErr != nil {
			// Admission already checked the selected branch before reserving quota.
			// Continue this operation from its frozen expectedHead even if the base
			// advanced afterward; the PR will surface any normal merge conflict.
			// The setup branch is deterministic and never writes to the base branch.
			if err := api.CreateBranchRef(ctx, branch, expectedHead); err != nil {
				branchCreateErr := err
				// The create may have succeeded while its response was lost. Recover
				// the still-empty branch at the expected head, or our exact commit.
				branchHead, branchErr := r.CurrentHead(ctx, branch)
				if branchErr == nil && branchHead == expectedHead {
					commit, err = r.CreateFilesCommit(ctx, branch, expectedHead, commitMessage, files)
					if err != nil {
						var recoverErr error
						commit, recoverErr = r.FindCommitByMarker(ctx, branch, expectedHead, marker, files)
						err = errors.Join(err, recoverErr)
					}
					if commit == "" {
						return empty, nil, createProofCause("setup_recovery", errors.Join(err, findErr, branchCreateErr, branchErr, refErr))
					}
				} else {
					commit, findErr = r.FindCommitByMarker(ctx, branch, expectedHead, marker, files)
					if findErr != nil || commit == "" {
						return empty, nil, createProofCause("setup_recovery", errors.Join(err, findErr, branchCreateErr, branchErr, refErr))
					}
				}
			} else {
				commit, err = r.CreateFilesCommit(ctx, branch, expectedHead, commitMessage, files)
				if err != nil {
					var recoverErr error
					commit, recoverErr = r.FindCommitByMarker(ctx, branch, expectedHead, marker, files)
					err = errors.Join(err, recoverErr)
				}
				if commit == "" {
					return empty, nil, createProofCause("setup_recovery", errors.Join(err, findErr, refErr))
				}
			}
		} else {
			if refHead != expectedHead {
				return empty, nil, facade4datatug.ErrGitHubProjectConflict
			}
			// The operation may have stopped after creating its deterministic
			// empty branch but before submitting the first commit. Its exact
			// expected base proves ownership; safely continue on that branch.
			commit, err = r.CreateFilesCommit(ctx, branch, expectedHead, commitMessage, files)
			if err != nil {
				var recoverErr error
				commit, recoverErr = r.FindCommitByMarker(ctx, branch, expectedHead, marker, files)
				err = errors.Join(err, recoverErr)
			}
			if commit == "" {
				return empty, nil, createProofCause("setup_recovery", errors.Join(err, findErr, refErr))
			}
		}
	}
	pr, err := api.FindPullRequest(ctx, branch, base, marker)
	if err != nil {
		return empty, nil, err
	}
	if pr.Number == 0 {
		what := "project files"
		if ciEnabled {
			what += " and verification workflow"
		}
		body := "DataTug project setup. This pull request adds the " + what + ".\n\nDataTug-Setup: " + marker
		pr, err = api.CreatePullRequest(ctx, "Set up DataTug project", body, branch, base)
		if err != nil {
			createErr := err
			pr, err = api.FindPullRequest(ctx, branch, base, marker)
			if err != nil || pr.Number == 0 {
				return empty, nil, createProofCause("setup_recovery", errors.Join(createErr, err))
			}
		}
	}
	if pr.HeadSHA != commit || pr.HeadBranch != branch || pr.BaseBranch != base || pr.HeadRepositoryID != scope.RepositoryID || pr.BaseRepositoryID != scope.RepositoryID {
		return empty, nil, ErrGitHubCreateProof
	}
	setup := models4datatug.GitHubProjectSetupPR{Number: pr.Number, URL: pr.URL, HeadBranch: branch, BaseBranch: base, Commit: commit, RepositoryID: scope.RepositoryID}
	proof := cloneProjectFiles(files)
	proof["README.md"] = []byte("datatug-readme-entry:" + readmeSetupEntry(folder, marker))
	if ciEnabled {
		proof[setupWorkflowPath(folder)] = workflowProof
	}
	return setup, proof, nil
}

func (r *createRepository) ReadSetupPullRequest(ctx context.Context, setup models4datatug.GitHubProjectSetupPR) (string, bool, string, error) {
	api, ok := r.client.(setupPRClient)
	if !ok || setup.Validate() != nil || setup.RepositoryID != r.Scope().RepositoryID {
		return "", false, "", ErrGitHubCreateProof
	}
	pr, err := api.GetPullRequest(ctx, setup.Number, setup.HeadBranch, setup.BaseBranch)
	if err != nil || pr.Number != setup.Number || pr.HeadSHA == "" || pr.HeadBranch != setup.HeadBranch || pr.BaseBranch != setup.BaseBranch || pr.HeadRepositoryID != setup.RepositoryID || pr.BaseRepositoryID != setup.RepositoryID || pr.URL != setup.URL {
		return "", false, "", ErrGitHubCreateProof
	}
	state := pr.State
	if pr.HeadSHA != setup.Commit {
		state += "_modified"
	}
	return state, pr.Merged, pr.MergeCommitSHA, nil
}

func (r *createRepository) VerifySetupFiles(ctx context.Context, commitOID string, files map[string][]byte) error {
	if !validProjectOID(commitOID) || len(files) < 2 {
		return ErrGitHubCreateProof
	}
	commit, err := r.client.GetCommit(ctx, commitOID)
	if err != nil {
		return facade4datatug.ErrGitHubSetupVerificationUnavailable
	}
	if commit.OID != commitOID {
		return facade4datatug.ErrGitHubSetupFilesMismatch
	}
	tree, err := r.client.GetTree(ctx, commit.TreeOID)
	if err != nil {
		return facade4datatug.ErrGitHubSetupVerificationUnavailable
	}
	entries := make(map[string]githubauth4datatug.GitHubTreeEntry, len(tree))
	for _, entry := range tree {
		entries[entry.Path] = entry
	}
	reader, ok := r.client.(blobReadClient)
	if !ok {
		return facade4datatug.ErrGitHubSetupVerificationUnavailable
	}
	for path, expected := range files {
		if err := ctx.Err(); err != nil {
			return errors.Join(facade4datatug.ErrGitHubSetupVerificationUnavailable, err)
		}
		entry, exists := entries[path]
		if !exists || entry.Type != "blob" || entry.Mode != "100644" || path != "README.md" && (entry.Size != int64(len(expected)) || !gitBlobOIDMatches(entry.OID, expected)) {
			return facade4datatug.ErrGitHubSetupFilesMismatch
		}
		if path != "README.md" {
			// The immutable commit's tree already proves the exact Git blob
			// object and size. Fetching each copied file repeats that proof.
			continue
		}
		actual, err := reader.GetBlob(ctx, entry.OID)
		if err != nil {
			return facade4datatug.ErrGitHubSetupVerificationUnavailable
		}
		// README is shared with other repository changes. Prove our managed
		// section and operation entry without requiring unrelated edits to
		// match the old whole-file bytes.
		entryProof := readmeSetupEntryProof(expected)
		if entryProof == "" || !bytes.Contains(actual, []byte(entryProof)) || !bytes.Contains(actual, []byte("## DataTug projects")) {
			return facade4datatug.ErrGitHubSetupFilesMismatch
		}
	}
	return nil
}

func (r *createRepository) VerifySetupFilesOnBranch(ctx context.Context, branch, mergedCommit string, files map[string][]byte) (string, error) {
	if !validProjectOID(mergedCommit) {
		return "", facade4datatug.ErrGitHubSetupFilesMismatch
	}
	head, err := r.CurrentHead(ctx, branch)
	if err != nil {
		return "", facade4datatug.ErrGitHubSetupVerificationUnavailable
	}
	queue := []string{head}
	seen := map[string]bool{}
	found := false
	for len(queue) > 0 && len(seen) < 512 {
		oid := queue[0]
		queue = queue[1:]
		if seen[oid] {
			continue
		}
		seen[oid] = true
		if oid == mergedCommit {
			found = true
			break
		}
		commit, err := r.client.GetCommit(ctx, oid)
		if err != nil {
			return "", facade4datatug.ErrGitHubSetupVerificationUnavailable
		}
		if commit.OID != oid {
			return "", facade4datatug.ErrGitHubSetupVerificationUnavailable
		}
		queue = append(queue, commit.ParentOIDs...)
	}
	if !found {
		return "", facade4datatug.ErrGitHubSetupFilesMismatch
	}
	if err := r.VerifySetupFiles(ctx, head, files); err != nil {
		return "", err
	}
	return head, nil
}

func readmeSetupEntry(folder, marker string) string {
	return fmt.Sprintf("- [%s](%s/) <!-- datatug:setup:%s -->", folder, folder, marker)
}

func readmeSetupEntryProof(readme []byte) string {
	const proofPrefix = "datatug-readme-entry:"
	if strings.HasPrefix(string(readme), proofPrefix) {
		return strings.TrimPrefix(string(readme), proofPrefix)
	}
	return ""
}

func (r *createRepository) readFileAtHead(ctx context.Context, head, path string) ([]byte, error) {
	if !validProjectOID(head) || path == "" {
		return nil, ErrGitHubCreateProof
	}
	commit, err := r.client.GetCommit(ctx, head)
	if err != nil {
		return nil, createProofCause("setup_read_commit", err)
	}
	if commit.OID != head {
		return nil, ErrGitHubCreateProof
	}
	tree, err := r.client.GetTree(ctx, commit.TreeOID)
	if err != nil {
		return nil, createProofCause("setup_read_tree", err)
	}
	for _, entry := range tree {
		if entry.Path == path {
			if entry.Type != "blob" || entry.Mode != "100644" {
				return nil, facade4datatug.ErrGitHubProjectConflict
			}
			reader, ok := r.client.(blobReadClient)
			if !ok {
				return nil, ErrGitHubCreateProof
			}
			return reader.GetBlob(ctx, entry.OID)
		}
	}
	return []byte{}, nil
}

func setupWorkflow(folder, base string) string {
	qFolder, qBase, qGlob := yamlQuote(folder), yamlQuote(base), yamlQuote(folder+"/**")
	return "name: DataTug verification\n\non:\n  pull_request:\n    paths:\n      - " + qGlob + "\n      - .github/workflows/**\n  push:\n    branches: [" + qBase + "]\n    paths:\n      - " + qGlob + "\n      - .github/workflows/**\n  workflow_dispatch:\n\npermissions:\n  contents: read\n\njobs:\n  verify:\n    runs-on: ubuntu-latest\n    timeout-minutes: 10\n    steps:\n      - uses: actions/checkout@11bd71901bbe5b1630ceea73d27597364c9af683\n        with:\n          persist-credentials: false\n      - uses: datatug/datatug-action@06e8462c8c2534d91badbcce548869c06f752cd8\n        with:\n          dir: " + qFolder + "\n"
}

func setupWorkflowPath(folder string) string {
	sum := sha256.Sum256([]byte(folder))
	return ".github/workflows/datatug-" + hex.EncodeToString(sum[:6]) + ".yml"
}
func yamlQuote(s string) string { return fmt.Sprintf("%q", s) }
func projectFolderFromFiles(files map[string][]byte) string {
	for path := range files {
		if strings.HasSuffix(path, "/datatug-project.json") {
			return strings.TrimSuffix(path, "/datatug-project.json")
		}
	}
	return ""
}
func cloneProjectFiles(files map[string][]byte) map[string][]byte {
	result := make(map[string][]byte, len(files)+2)
	for path, value := range files {
		result[path] = append([]byte(nil), value...)
	}
	return result
}
func validProjectOID(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}
func validProjectBranch(s string) bool {
	return s != "" && len(s) < 256 && !strings.ContainsAny(s, " \r\n\x00~^:?*[\\")
}
