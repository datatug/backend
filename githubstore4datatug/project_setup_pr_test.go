package githubstore4datatug

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
)

type setupPRFake struct {
	refs                                    map[string]string
	commits                                 map[string]githubauth4datatug.GitHubCommit
	trees                                   map[string][]githubauth4datatug.GitHubTreeEntry
	blobs                                   map[string][]byte
	files                                   map[string][]byte
	prs                                     map[int64]githubauth4datatug.GitHubPullRequest
	next                                    int
	loseBranch, loseCommit, losePR          bool
	createBranchErr, findPRErr, createPRErr error
	findPRResult                            *githubauth4datatug.GitHubPullRequest
}

func newSetupPRFake() *setupPRFake {
	f := &setupPRFake{refs: map[string]string{"main": strings.Repeat("a", 40)}, commits: map[string]githubauth4datatug.GitHubCommit{}, trees: map[string][]githubauth4datatug.GitHubTreeEntry{}, blobs: map[string][]byte{}, files: map[string][]byte{"README.md": []byte("Existing introduction.\n")}, prs: map[int64]githubauth4datatug.GitHubPullRequest{}}
	f.addCommit("main", strings.Repeat("a", 40), "base", nil)
	return f
}
func (f *setupPRFake) Scope() githubauth4datatug.RepositoryScope {
	return githubauth4datatug.RepositoryScope{FirebaseUID: "actor", Repository: githubauth4datatug.GitHubRepository{ID: 91, Owner: "owner", Name: "repo"}, Permission: githubauth4datatug.RepositoryWrite}
}
func (f *setupPRFake) GetRef(_ context.Context, b string) (githubauth4datatug.GitHubRef, error) {
	oid, ok := f.refs[b]
	if !ok {
		return githubauth4datatug.GitHubRef{}, errors.New("missing ref")
	}
	return githubauth4datatug.GitHubRef{Name: b, OID: oid}, nil
}
func (f *setupPRFake) GetCommit(_ context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
	c, ok := f.commits[oid]
	if !ok {
		return githubauth4datatug.GitHubCommit{}, errors.New("missing commit")
	}
	return c, nil
}
func (f *setupPRFake) GetTree(_ context.Context, oid string) ([]githubauth4datatug.GitHubTreeEntry, error) {
	v, ok := f.trees[oid]
	if !ok {
		return nil, errors.New("missing tree")
	}
	return v, nil
}
func (f *setupPRFake) GetBlob(_ context.Context, oid string) ([]byte, error) {
	v, ok := f.blobs[oid]
	if !ok {
		return nil, errors.New("missing blob")
	}
	return append([]byte(nil), v...), nil
}
func (f *setupPRFake) CreateCommitOnBranch(_ context.Context, branch, expected, message string, changes []githubauth4datatug.GitHubFileChange) (githubauth4datatug.GitHubCommit, error) {
	if f.refs[branch] != expected {
		return githubauth4datatug.GitHubCommit{}, errors.New("head changed")
	}
	for _, c := range changes {
		if c.Delete {
			delete(f.files, c.Path)
		} else {
			f.files[c.Path] = append([]byte(nil), c.Content...)
		}
	}
	oid := strings.Repeat("b", 39) + "c"
	f.addCommit(branch, oid, message, []string{expected})
	commit := f.commits[oid]
	if f.loseCommit {
		f.loseCommit = false
		return githubauth4datatug.GitHubCommit{}, errors.New("response lost")
	}
	return commit, nil
}
func (f *setupPRFake) addCommit(branch, oid, message string, parents []string) {
	f.next++
	treeOID := fmt.Sprintf("%040x", f.next)
	entries := make([]githubauth4datatug.GitHubTreeEntry, 0, len(f.files))
	for path, b := range f.files {
		h := sha1.Sum(append([]byte(fmt.Sprintf("blob %d\x00", len(b))), b...))
		blob := hex.EncodeToString(h[:])
		f.blobs[blob] = append([]byte(nil), b...)
		entries = append(entries, githubauth4datatug.GitHubTreeEntry{Path: path, Type: "blob", OID: blob, Mode: "100644", Size: int64(len(b))})
	}
	f.trees[treeOID] = entries
	f.commits[oid] = githubauth4datatug.GitHubCommit{OID: oid, TreeOID: treeOID, Message: message, ParentOIDs: parents}
	f.refs[branch] = oid
}
func (f *setupPRFake) CreateBranchRef(_ context.Context, branch, oid string) error {
	if f.createBranchErr != nil {
		return f.createBranchErr
	}
	if _, ok := f.refs[branch]; ok {
		return errors.New("already exists")
	}
	f.refs[branch] = oid
	if f.loseBranch {
		f.loseBranch = false
		return errors.New("response lost")
	}
	return nil
}
func (f *setupPRFake) CreatePullRequest(_ context.Context, title, body, head, base string) (githubauth4datatug.GitHubPullRequest, error) {
	if f.createPRErr != nil {
		return githubauth4datatug.GitHubPullRequest{}, f.createPRErr
	}
	f.next++
	p := githubauth4datatug.GitHubPullRequest{Number: int64(f.next), URL: fmt.Sprintf("https://github.com/owner/repo/pull/%d", f.next), State: "open", HeadBranch: head, HeadSHA: f.refs[head], HeadRepositoryID: 91, BaseBranch: base, BaseRepositoryID: 91, Body: body}
	f.prs[p.Number] = p
	if f.losePR {
		f.losePR = false
		return githubauth4datatug.GitHubPullRequest{}, errors.New("response lost")
	}
	return p, nil
}
func (f *setupPRFake) FindPullRequest(_ context.Context, head, base, marker string) (githubauth4datatug.GitHubPullRequest, error) {
	if f.findPRErr != nil {
		return githubauth4datatug.GitHubPullRequest{}, f.findPRErr
	}
	if f.findPRResult != nil {
		return *f.findPRResult, nil
	}
	for _, p := range f.prs {
		if p.HeadBranch == head && p.BaseBranch == base && strings.Contains(p.Body, marker) {
			return p, nil
		}
	}
	return githubauth4datatug.GitHubPullRequest{}, nil
}
func (f *setupPRFake) GetPullRequest(_ context.Context, n int64, head, base string) (githubauth4datatug.GitHubPullRequest, error) {
	p, ok := f.prs[n]
	if !ok || p.HeadBranch != head || p.BaseBranch != base {
		return githubauth4datatug.GitHubPullRequest{}, errors.New("missing PR")
	}
	return p, nil
}

func TestCreateSetupPullRequestUsesOwnBranchAndRecoversLostResponses(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		loseBranch, loseCommit, losePR bool
		ci                             bool
	}{{"first create", false, false, false, true}, {"lost branch response", true, false, false, true}, {"lost commit response", false, true, false, true}, {"lost PR response", false, false, true, true}, {"CI disabled", false, false, false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSetupPRFake()
			f.loseBranch = tc.loseBranch
			f.loseCommit = tc.loseCommit
			f.losePR = tc.losePR
			repo := &createRepository{client: f}
			scope := facade4datatug.GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 91, Owner: "owner", Name: "repo", Permission: "write"}
			template := map[string][]byte{"demo/datatug-project.json": []byte("{}\n")}
			pr, files, err := repo.CreateSetupPullRequest(context.Background(), scope, "main", strings.Repeat("a", 40), "op-1", "marker-1", tc.ci, template)
			if err != nil {
				t.Fatalf("CreateSetupPullRequest: %v", err)
			}
			if pr.Number == 0 || pr.HeadBranch == "main" || pr.BaseBranch != "main" || pr.Commit == strings.Repeat("a", 40) {
				t.Fatalf("unexpected PR: %+v", pr)
			}
			if !tc.ci && strings.Contains(f.prs[pr.Number].Body, "workflow") {
				t.Fatalf("CI-off PR claims to add a workflow: %q", f.prs[pr.Number].Body)
			}
			if string(f.files["README.md"]) != "Existing introduction.\n\n\n## DataTug projects\n\nProjects configured with [DataTug](https://datatug.app).\n\n- [demo](demo/) <!-- datatug:setup:marker-1 -->\n" {
				t.Fatalf("README changed unexpectedly: %q", f.files["README.md"])
			}
			workflow := files[setupWorkflowPath("demo")]
			if tc.ci && (!strings.Contains(string(workflow), "actions/checkout@11bd71901bbe5b1630ceea73d27597364c9af683") || !strings.Contains(string(workflow), "datatug/datatug-action@06e8462c8c2534d91badbcce548869c06f752cd8")) {
				t.Fatalf("workflow not pinned or checked out: %s", workflow)
			}
			if !tc.ci && len(workflow) > 0 {
				t.Fatal("CI-off unexpectedly generated workflow")
			}
			if err := repo.VerifySetupFiles(context.Background(), pr.Commit, files); err != nil {
				t.Fatalf("verify setup files: %v", err)
			}
		})
	}
}

func TestCreateSetupPullRequestFailsClosedOnBranchAndPullRequestProviderGaps(t *testing.T) {
	scope := facade4datatug.GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 91, Owner: "owner", Name: "repo", Permission: "write"}
	files := map[string][]byte{"demo/datatug-project.json": []byte("{}\n")}
	for _, tc := range []struct {
		name   string
		mutate func(*setupPRFake)
		want   error
	}{
		{name: "branch create fails without proof", mutate: func(f *setupPRFake) { f.createBranchErr = errors.New("branch create rejected") }, want: ErrGitHubCreateProof},
		{name: "pull request listing fails", mutate: func(f *setupPRFake) { f.findPRErr = errors.New("PR lookup unavailable") }, want: errors.New("PR lookup unavailable")},
		{name: "PR create and recovery both fail", mutate: func(f *setupPRFake) { f.createPRErr = errors.New("create rejected") }, want: ErrGitHubCreateProof},
		{name: "found PR belongs to another repository", mutate: func(f *setupPRFake) {
			f.findPRResult = &githubauth4datatug.GitHubPullRequest{Number: 22, URL: "https://github.com/owner/repo/pull/22", State: "open", HeadBranch: "datatug/foreign", HeadSHA: strings.Repeat("b", 40), HeadRepositoryID: 92, BaseBranch: "main", BaseRepositoryID: 91}
		}, want: ErrGitHubCreateProof},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newSetupPRFake()
			tc.mutate(fake)
			repository := &createRepository{client: fake}
			_, _, err := repository.CreateSetupPullRequest(context.Background(), scope, "main", strings.Repeat("a", 40), "failure-op", "failure-marker", false, files)
			if err == nil || errors.Is(tc.want, ErrGitHubCreateProof) && !errors.Is(err, tc.want) {
				t.Fatalf("provider failure was accepted or misclassified: %v", err)
			}
			if fake.refs["main"] != strings.Repeat("a", 40) {
				t.Fatal("setup failure mutated the selected base branch")
			}
		})
	}
}

func TestCreateSetupPullRequestAcceptsAndProvesEntirePinnedTemplate(t *testing.T) {
	for _, ciEnabled := range []bool{false, true} {
		name := "CI disabled"
		if ciEnabled {
			name = "CI enabled"
		}
		t.Run(name, func(t *testing.T) {
			files, err := template4datatug.CloneDemoProject("demo", "project-id", "Demo", time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC))
			if err != nil || len(files) != template4datatug.DemoProjectFileCount {
				t.Fatalf("CloneDemoProject() files=%d err=%v; want pinned %d-file project", len(files), err, template4datatug.DemoProjectFileCount)
			}
			fake := newSetupPRFake()
			repository := &createRepository{client: fake}
			scope := facade4datatug.GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 91, Owner: "owner", Name: "repo", Permission: "write"}
			setup, proof, err := repository.CreateSetupPullRequest(context.Background(), scope, "main", strings.Repeat("a", 40), "full-template", "full-template-marker", ciEnabled, files)
			if err != nil {
				t.Fatalf("CreateSetupPullRequest(full template, ci=%t): %v", ciEnabled, err)
			}
			if len(proof) != len(files)+1+btoi(ciEnabled) {
				t.Fatalf("proof files=%d, template=%d, ci=%t", len(proof), len(files), ciEnabled)
			}
			if err := repository.VerifySetupFiles(context.Background(), setup.Commit, proof); err != nil {
				t.Fatalf("VerifySetupFiles(full template, ci=%t): %v", ciEnabled, err)
			}
		})
	}
}

func TestVerifySetupFilesOnBranchRequiresMergedAncestryAndCurrentProof(t *testing.T) {
	fake := newSetupPRFake()
	repository := &createRepository{client: fake}
	scope := facade4datatug.GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 91, Owner: "owner", Name: "repo", Permission: "write"}
	setup, proof, err := repository.CreateSetupPullRequest(context.Background(), scope, "main", strings.Repeat("a", 40), "ancestry-op", "ancestry-marker", false, map[string][]byte{"demo/datatug-project.json": []byte("{}\n")})
	if err != nil {
		t.Fatal(err)
	}
	merged := strings.Repeat("d", 40)
	fake.addCommit("main", merged, "merge setup", []string{setup.Commit})
	if head, err := repository.VerifySetupFilesOnBranch(context.Background(), "main", merged, proof); err != nil || head != merged {
		t.Fatalf("verified merged setup head=%q err=%v", head, err)
	}
	if _, err := repository.VerifySetupFilesOnBranch(context.Background(), "main", strings.Repeat("e", 40), proof); !errors.Is(err, facade4datatug.ErrGitHubSetupFilesMismatch) {
		t.Fatalf("unrelated merge commit accepted: %v", err)
	}
	delete(fake.files, "demo/datatug-project.json")
	corrupt := strings.Repeat("f", 40)
	fake.addCommit("main", corrupt, "later edit removes manifest", []string{merged})
	if _, err := repository.VerifySetupFilesOnBranch(context.Background(), "main", merged, proof); !errors.Is(err, facade4datatug.ErrGitHubSetupFilesMismatch) {
		t.Fatalf("repaired ancestry with missing owned manifest accepted: %v", err)
	}
}

func TestRequiresWorkflowMutationPlansOnlyCompatibleManagedWorkflow(t *testing.T) {
	fake := newSetupPRFake()
	repository := &createRepository{client: fake}
	mutate, err := repository.RequiresWorkflowMutation(context.Background(), "main", strings.Repeat("a", 40), "demo")
	if err != nil || !mutate {
		t.Fatalf("missing managed workflow plan=(%t, %v), want mutation", mutate, err)
	}
	workflowPath := setupWorkflowPath("demo")
	fake.files[workflowPath] = []byte(setupWorkflow("demo", "main"))
	fake.addCommit("main", strings.Repeat("c", 40), "add compatible workflow", []string{strings.Repeat("a", 40)})
	mutate, err = repository.RequiresWorkflowMutation(context.Background(), "main", strings.Repeat("a", 40), "demo")
	if err != nil || !mutate {
		t.Fatalf("frozen pre-consent head lost its workflow plan after base advancement: mutate=%t err=%v", mutate, err)
	}
	mutate, err = repository.RequiresWorkflowMutation(context.Background(), "main", strings.Repeat("c", 40), "demo")
	if err != nil || mutate {
		t.Fatalf("compatible workflow plan=(%t, %v), want reuse", mutate, err)
	}
	fake.files[workflowPath] = []byte("name: unrelated workflow\n")
	fake.addCommit("main", strings.Repeat("d", 40), "replace managed workflow", []string{strings.Repeat("c", 40)})
	if mutate, err = repository.RequiresWorkflowMutation(context.Background(), "main", strings.Repeat("d", 40), "demo"); mutate || !errors.Is(err, facade4datatug.ErrGitHubProjectConflict) {
		t.Fatalf("unrelated workflow plan=(%t, %v), want conflict", mutate, err)
	}
	if _, err = repository.RequiresWorkflowMutation(context.Background(), "${{ github.ref }}", strings.Repeat("a", 40), "demo"); !errors.Is(err, facade4datatug.ErrGitHubProjectInvalid) {
		t.Fatalf("unsafe base branch error=%v", err)
	}
}

func btoi(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestSetupWorkflowFolderGlobIsQuotedAndPermissionIsReadOnly(t *testing.T) {
	got := setupWorkflow("folder.with-dash/subdir", "main")
	if !strings.Contains(got, "\"folder.with-dash/subdir/**\"") || !strings.Contains(got, "permissions:\n  contents: read") || strings.Contains(got, "contents: write") {
		t.Fatalf("workflow unsafe or broad: %s", got)
	}
}

func TestSetupWorkflowRejectsExpressionInBaseBranch(t *testing.T) {
	f := newSetupPRFake()
	repo := &createRepository{client: f}
	_, err := repo.RequiresWorkflowMutation(context.Background(), "${{ github.ref }}", strings.Repeat("a", 40), "demo")
	if err == nil {
		t.Fatal("expression-bearing base branch accepted")
	}
	_ = models4datatug.GitHubProjectSetupPR{}
}

func TestVerifySetupFilesAllowsConcurrentUnrelatedREADMEChanges(t *testing.T) {
	f := newSetupPRFake()
	repo := &createRepository{client: f}
	scope := facade4datatug.GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 91, Owner: "owner", Name: "repo", Permission: "write"}
	pr, files, err := repo.CreateSetupPullRequest(context.Background(), scope, "main", strings.Repeat("a", 40), "op-1", "marker-1", true, map[string][]byte{"demo/datatug-project.json": []byte("{}\n")})
	if err != nil {
		t.Fatal(err)
	}
	f.files["README.md"] = append(f.files["README.md"], []byte("\nUnrelated contribution.\n")...)
	merge := strings.Repeat("c", 40)
	f.addCommit("merge", merge, "merge", []string{pr.Commit})
	if err := repo.VerifySetupFiles(context.Background(), merge, files); err != nil {
		t.Fatalf("unrelated README edit should not invalidate setup proof: %v", err)
	}
	f.files["README.md"] = []byte(strings.Replace(string(f.files["README.md"]), "[demo](demo/)", "[other](other/)", 1))
	badReadme := strings.Repeat("e", 40)
	f.addCommit("bad-readme", badReadme, "bad README", []string{merge})
	if err := repo.VerifySetupFiles(context.Background(), badReadme, files); !errors.Is(err, facade4datatug.ErrGitHubSetupFilesMismatch) {
		t.Fatalf("modified managed README entry passed proof: %v", err)
	}
	f.files["demo/datatug-project.json"] = []byte("tampered\n")
	tampered := strings.Repeat("d", 40)
	f.addCommit("tampered", tampered, "tampered", []string{merge})
	if err := repo.VerifySetupFiles(context.Background(), tampered, files); err == nil {
		t.Fatal("modified project manifest passed merge proof")
	}
}

func TestSetupProofDoesNotPersistLargeREADMEContents(t *testing.T) {
	f := newSetupPRFake()
	f.files["README.md"] = []byte("Introduction.\n" + strings.Repeat("unrelated documentation ", 60_000))
	repo := &createRepository{client: f}
	scope := facade4datatug.GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 91, Owner: "owner", Name: "repo", Permission: "write"}
	pr, proof, err := repo.CreateSetupPullRequest(context.Background(), scope, "main", strings.Repeat("a", 40), "op-1", "marker-large", false, map[string][]byte{"demo/datatug-project.json": []byte("{}\n")})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(proof["README.md"]), "unrelated documentation") || string(proof["README.md"]) != "datatug-readme-entry:- [demo](demo/) <!-- datatug:setup:marker-large -->" {
		t.Fatalf("README proof persisted source content: %d bytes", len(proof["README.md"]))
	}
	if err := repo.VerifySetupFiles(context.Background(), pr.Commit, proof); err != nil {
		t.Fatalf("verify setup proof: %v", err)
	}
}

func TestCreateSetupPullRequestResumesAfterEmptyBranchCreation(t *testing.T) {
	f := newSetupPRFake()
	marker := "marker-interrupted"
	branchSum := sha256.Sum256([]byte("datatug-setup/1\x00" + marker))
	branch := "datatug/setup-" + hex.EncodeToString(branchSum[:12])
	f.refs[branch] = strings.Repeat("a", 40) // Branch created; process stopped before commit.
	repo := &createRepository{client: f}
	scope := facade4datatug.GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 91, Owner: "owner", Name: "repo", Permission: "write"}
	pr, _, err := repo.CreateSetupPullRequest(context.Background(), scope, "main", strings.Repeat("a", 40), "op-interrupted", marker, false, map[string][]byte{"demo/datatug-project.json": []byte("{}\n")})
	if err != nil {
		t.Fatalf("resume empty owned branch: %v", err)
	}
	if pr.Number == 0 || f.refs[branch] == strings.Repeat("a", 40) {
		t.Fatalf("branch recovery did not create setup commit: %+v", pr)
	}
}

func TestCreateSetupPullRequestContinuesFrozenHeadAfterBaseAdvances(t *testing.T) {
	f := newSetupPRFake()
	oldHead := strings.Repeat("a", 40)
	newHead := strings.Repeat("d", 40)
	f.addCommit("main", newHead, "concurrent base change", []string{oldHead})
	repo := &createRepository{client: f}
	scope := facade4datatug.GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 91, Owner: "owner", Name: "repo", Permission: "write"}
	files := map[string][]byte{"demo/datatug-project.json": []byte("{}\n")}
	first, _, err := repo.CreateSetupPullRequest(context.Background(), scope, "main", oldHead, "op-base-advanced", "marker-base-advanced", false, files)
	if err != nil {
		t.Fatalf("create setup PR from admitted frozen head after base advanced: %v", err)
	}
	if len(f.prs) != 1 || first.Number == 0 {
		t.Fatalf("expected one setup PR, got result=%+v prs=%d", first, len(f.prs))
	}
	replayed, _, err := repo.CreateSetupPullRequest(context.Background(), scope, "main", oldHead, "op-base-advanced", "marker-base-advanced", false, files)
	if err != nil || replayed.Number != first.Number || len(f.prs) != 1 {
		t.Fatalf("same-operation retry did not recover the same PR: first=%+v replayed=%+v prs=%d err=%v", first, replayed, len(f.prs), err)
	}
}

func TestReadSetupPullRequestKeepsIdentityWhenHeadWasEdited(t *testing.T) {
	f := newSetupPRFake()
	repo := &createRepository{client: f}
	scope := facade4datatug.GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 91, Owner: "owner", Name: "repo", Permission: "write"}
	pr, _, err := repo.CreateSetupPullRequest(context.Background(), scope, "main", strings.Repeat("a", 40), "op-1", "marker-edit", false, map[string][]byte{"demo/datatug-project.json": []byte("{}\n")})
	if err != nil {
		t.Fatal(err)
	}
	changed := f.prs[pr.Number]
	changed.HeadSHA = strings.Repeat("e", 40)
	changed.State = "closed"
	f.prs[pr.Number] = changed
	state, merged, _, err := repo.ReadSetupPullRequest(context.Background(), pr)
	if err != nil || state != "closed_modified" || merged {
		t.Fatalf("edited closed PR was not authoritatively readable: state=%s merged=%v err=%v", state, merged, err)
	}
}

func TestSetupReadRejectsSymlinkREADME(t *testing.T) {
	f := newSetupPRFake()
	commit := f.commits[strings.Repeat("a", 40)]
	for i := range f.trees[commit.TreeOID] {
		if f.trees[commit.TreeOID][i].Path == "README.md" {
			f.trees[commit.TreeOID][i].Mode = "120000"
		}
	}
	repo := &createRepository{client: f}
	if _, err := repo.readFileAtHead(context.Background(), strings.Repeat("a", 40), "README.md"); !errors.Is(err, facade4datatug.ErrGitHubProjectConflict) {
		t.Fatalf("symlink README accepted: %v", err)
	}
}

func TestReusedWorkflowRemainsPartOfMergeProofWithoutBeingRewritten(t *testing.T) {
	f := newSetupPRFake()
	folder := "demo"
	workflowPath := setupWorkflowPath(folder)
	f.files[workflowPath] = []byte(setupWorkflow(folder, "main"))
	base := strings.Repeat("f", 40)
	f.addCommit("main", base, "existing compatible workflow", []string{strings.Repeat("a", 40)})
	repo := &createRepository{client: f}
	scope := facade4datatug.GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 91, Owner: "owner", Name: "repo", Permission: "write"}
	pr, proof, err := repo.CreateSetupPullRequest(context.Background(), scope, "main", base, "op-1", "marker-reuse", true, map[string][]byte{"demo/datatug-project.json": []byte("{}\n")})
	if err != nil {
		t.Fatal(err)
	}
	if proof[workflowPath] == nil || !bytes.Equal(proof[workflowPath], f.files[workflowPath]) {
		t.Fatal("compatible workflow omitted from persisted proof")
	}
	if err := repo.VerifySetupFiles(context.Background(), pr.Commit, proof); err != nil {
		t.Fatalf("reused workflow proof: %v", err)
	}
	delete(f.files, workflowPath)
	changed := strings.Repeat("e", 40)
	f.addCommit("merge-with-workflow-removed", changed, "workflow removed before merge", []string{pr.Commit})
	if err := repo.VerifySetupFiles(context.Background(), changed, proof); !errors.Is(err, facade4datatug.ErrGitHubSetupFilesMismatch) {
		t.Fatalf("removed compatible workflow passed proof: %v", err)
	}
}

type setupPRRecoveryCauseFake struct {
	*setupPRFake
	lookups     int
	recoveryErr error
}

func (f *setupPRRecoveryCauseFake) FindPullRequest(context.Context, string, string, string) (githubauth4datatug.GitHubPullRequest, error) {
	f.lookups++
	if f.lookups == 1 {
		return githubauth4datatug.GitHubPullRequest{}, nil
	}
	return githubauth4datatug.GitHubPullRequest{}, f.recoveryErr
}
func TestSetupPullRequestFailureKeepsMutationAndRecoveryCauses(t *testing.T) {
	for _, recoveryErr := range []error{errors.New("private recovery failure"), nil} {
		t.Run(fmt.Sprint(recoveryErr == nil), func(t *testing.T) {
			mutation := &url.Error{Op: "Post", URL: "https://private.invalid/?token=private", Err: context.DeadlineExceeded}
			client := &setupPRRecoveryCauseFake{setupPRFake: newSetupPRFake(), recoveryErr: recoveryErr}
			client.createPRErr = mutation
			repo := &createRepository{client: client}
			scope := repo.Scope()
			_, _, err := repo.CreateSetupPullRequest(context.Background(), scope, "main", createExpectedHead, "operation", "marker", false, map[string][]byte{"datatug/datatug-project.json": []byte(`{"id":"demo","title":"Demo","access":"protected"}`)})
			if !errors.Is(err, ErrGitHubCreateProof) || !errors.Is(err, mutation) || (recoveryErr != nil && !errors.Is(err, recoveryErr)) {
				t.Fatalf("original/recovery cause discarded: %v", err)
			}
			var retained *url.Error
			if !errors.As(err, &retained) || retained != mutation {
				t.Fatal("typed mutation cause lost")
			}
			var stage *facade4datatug.GitHubProjectCreateStageError
			if !errors.As(err, &stage) || stage.Stage != "setup_recovery" || client.lookups != 2 {
				t.Fatalf("recovery stage/calls: %v calls=%d", err, client.lookups)
			}
			outward := facade4datatug.ClassifyGitHubProjectCreateError("setup_pull_request", facade4datatug.ErrGitHubOutcomeUncertain, err)
			if facade4datatug.GitHubProjectCreatePublicError(outward) != facade4datatug.ErrGitHubOutcomeUncertain || !errors.Is(outward, mutation) {
				t.Fatal("uncertain policy or mutation chain lost")
			}
		})
	}
}
