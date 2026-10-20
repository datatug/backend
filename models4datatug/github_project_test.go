package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

func TestGitHubSharedProjectDigestRemainsCompatibleWithLegacyCIOffReceipts(t *testing.T) {
	// This is the serialized v1 receipt source from before ciEnabled existed.
	// Keep the fixture literal so this assertion cannot mirror the new struct's
	// JSON encoding by recomputing expected data through production code.
	legacySource := []byte(`{"kind":"github-shared-project-create/1","actorID":"actor","spaceID":"space","commandID":"op","title":"Queries","payer":"payer","mode":"live","product":"datatug","source":{"binding":{"repositoryID":123,"owner":"owner","name":"repo","folder":"datatug","branch":"feature/work"},"expectedHead":"abc","templateID":"demo-project-1","templateCommit":"template-commit"}}`)
	digestBytes := sha256.Sum256(legacySource)
	legacyDigest := hex.EncodeToString(digestBytes[:])
	source := GitHubCreateSource{
		Binding:      GitHubProjectBinding{RepositoryID: 123, Owner: "owner", Name: "repo", Folder: "datatug", Branch: "feature/work"},
		ExpectedHead: "abc", TemplateID: "demo-project-1", TemplateCommit: "template-commit",
	}
	if got := GitHubSharedProjectCreateDigest("actor", "space", "op", "Queries", "payer", "live", "datatug", source); got != legacyDigest {
		t.Fatalf("CI-off digest changed for an existing serialized receipt: got %s, want %s", got, legacyDigest)
	}
	receipt := SharedProjectCreateReceipt{
		Version: 2, ActorID: "actor", SpaceID: "space", CommandID: "op", Title: "Queries", ProjectID: "project",
		PayerID: "payer", Mode: "live", Product: "datatug", GitHub: &source, RequestDigest: legacyDigest,
		CreatedAt: time.Date(2026, 10, 7, 14, 0, 0, 0, time.UTC),
	}
	if err := receipt.Validate(); err != nil {
		t.Fatalf("legacy CI-off receipt failed validation: %v", err)
	}
	if got := GitHubSharedProjectCreateDigest("actor", "space", "op", "Queries", "payer", "live", "datatug", GitHubCreateSource{Binding: source.Binding, ExpectedHead: source.ExpectedHead, TemplateID: source.TemplateID, TemplateCommit: source.TemplateCommit, CIEnabled: true}); got == legacyDigest {
		t.Fatal("CI-enabled digest was not distinguished from the legacy CI-off receipt")
	}
}

func TestGitHubLocatorIsUniqueByImmutableRepositoryAndFolder(t *testing.T) {
	a, _ := NewGitHubProjectLocatorRecord(123, "team/datatug")
	b, _ := NewGitHubProjectLocatorRecord(123, "team/datatug")
	c, _ := NewGitHubProjectLocatorRecord(124, "team/datatug")
	d, _ := NewGitHubProjectLocatorRecord(123, "team/other")
	if a.Key().String() != b.Key().String() || a.Key().String() == c.Key().String() || a.Key().String() == d.Key().String() {
		t.Fatal("locator key did not bind immutable repository and folder")
	}
}

func TestGitHubQueryOperationIDIsActorWideAndPrivateKeySafe(t *testing.T) {
	a, _ := NewGitHubQueryOperationRecord("actor", "retry-id")
	b, _ := NewGitHubQueryOperationRecord("actor", "retry-id")
	c, _ := NewGitHubQueryOperationRecord("actor", "another-id")
	d, _ := NewGitHubQueryOperationRecord("other-actor", "retry-id")
	if a.Key().String() != b.Key().String() || a.Key().String() == c.Key().String() || a.Key().String() == d.Key().String() {
		t.Fatal("query operation ID was not actor-wide")
	}
	malicious, _ := NewGitHubQueryOperationRecord("actor", "line\nsecret")
	if strings.Contains(malicious.Key().String(), "secret") || strings.Contains(malicious.Key().String(), "\n") {
		t.Fatal("attacker controlled operation ID escaped into storage key")
	}
	op := GitHubQueryOperation{Version: 1, ActorID: "actor", OperationID: "retry-id", RequestDigest: "digest", RepositoryID: 123, Folder: "datatug", Branch: "work", ExpectedHead: "head", QueryPath: "queries/q", CreatedAt: time.Now().UTC()}
	if err := op.Validate(); err != nil {
		t.Fatal(err)
	}
	op.RepositoryID = 0
	if err := op.Validate(); err == nil {
		t.Fatal("operation with no immutable repository accepted")
	}
	op.RepositoryID = 123
	op.CreatedAt = time.Time{}
	if err := op.Validate(); err == nil {
		t.Fatal("operation with no creation time accepted")
	}

	for name, mutate := range map[string]func(*GitHubQueryOperation){
		"version 0":      func(o *GitHubQueryOperation) { o.Version = 0 },
		"version 3":      func(o *GitHubQueryOperation) { o.Version = 3 },
		"actor empty":    func(o *GitHubQueryOperation) { o.ActorID = "" },
		"op empty":       func(o *GitHubQueryOperation) { o.OperationID = "" },
		"digest empty":   func(o *GitHubQueryOperation) { o.RequestDigest = "" },
		"folder empty":   func(o *GitHubQueryOperation) { o.Folder = "" },
		"branch empty":   func(o *GitHubQueryOperation) { o.Branch = "" },
		"head empty":     func(o *GitHubQueryOperation) { o.ExpectedHead = "" },
		"path empty":     func(o *GitHubQueryOperation) { o.QueryPath = "" },
		"non-UTC time":   func(o *GitHubQueryOperation) { o.CreatedAt = time.Now().In(time.FixedZone("EST", -5*3600)) },
		"v2 bad space":   func(o *GitHubQueryOperation) { o.Version = 2; o.SpaceID = "invalid space!"; o.ProjectID = "proj" },
		"v2 bad project": func(o *GitHubQueryOperation) { o.Version = 2; o.SpaceID = "space"; o.ProjectID = "invalid proj!" },
	} {
		t.Run(name, func(t *testing.T) {
			copy := GitHubQueryOperation{Version: 1, ActorID: "actor", OperationID: "retry-id", RequestDigest: "digest", RepositoryID: 123, Folder: "datatug", Branch: "work", ExpectedHead: "head", QueryPath: "queries/q", CreatedAt: time.Now().UTC()}
			mutate(&copy)
			if err := copy.Validate(); err == nil {
				t.Fatalf("expected error for %s, got nil", name)
			}
		})
	}

	v2Valid := GitHubQueryOperation{Version: 2, SpaceID: "space", ProjectID: "proj", ActorID: "actor", OperationID: "retry-id", RequestDigest: "digest", RepositoryID: 123, Folder: "datatug", Branch: "work", ExpectedHead: "head", QueryPath: "queries/q", CreatedAt: time.Now().UTC()}
	if err := v2Valid.Validate(); err != nil {
		t.Fatalf("valid v2 operation rejected: %v", err)
	}
}

func TestGitHubBindingAndLocatorRejectAmbiguousPaths(t *testing.T) {
	binding := GitHubProjectBinding{RepositoryID: 123, Owner: "owner", Name: "repo", Folder: "team/project", Branch: "feature/work"}
	if err := binding.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"../secret", "team//project", "team/@other", "team/.", "team/.."} {
		binding.Folder = folder
		if err := binding.Validate(); err == nil {
			t.Fatalf("ambiguous folder %q accepted", folder)
		}
	}
	binding.Folder = "team/project"
	binding.Branch = "work\nwrong"
	if err := binding.Validate(); err == nil {
		t.Fatal("branch with newline accepted")
	}
	locator := GitHubProjectLocator{Version: 1, RepositoryID: 123, Folder: "team/project", SpaceID: "space", ProjectID: "project", Status: GitHubProjectReady, CreatedAt: time.Now().UTC()}
	if err := locator.Validate(); err != nil {
		t.Fatal(err)
	}
	locator.Folder = "team/../other"
	if err := locator.Validate(); err == nil {
		t.Fatal("locator with ambiguous folder accepted")
	}
	locator.Folder = "team/project"
	locator.Status = "unknown"
	if err := locator.Validate(); err == nil {
		t.Fatal("unknown locator state accepted")
	}
	locator.Status = GitHubProjectReady
	locator.CreatedAt = time.Now().In(time.FixedZone("not UTC", 3600))
	if err := locator.Validate(); err == nil {
		t.Fatal("non-UTC locator timestamp accepted")
	}
}

func TestGitHubProjectSetupPRDescriptorRequiresValidIdentityAndCommit(t *testing.T) {
	setup := GitHubProjectSetupPR{Number: 12, RepositoryID: 123, URL: "https://github.com/owner/repo/pull/12", HeadBranch: "datatug/setup-op", BaseBranch: "main", Commit: strings.Repeat("a", 40)}
	if err := setup.Validate(); err != nil {
		t.Fatalf("valid setup PR descriptor rejected: %v", err)
	}
	for name, mutate := range map[string]func(*GitHubProjectSetupPR){
		"missing PR number":           func(p *GitHubProjectSetupPR) { p.Number = 0 },
		"missing repository identity": func(p *GitHubProjectSetupPR) { p.RepositoryID = 0 },
		"missing URL":                 func(p *GitHubProjectSetupPR) { p.URL = "" },
		"missing head":                func(p *GitHubProjectSetupPR) { p.HeadBranch = "" },
		"missing base":                func(p *GitHubProjectSetupPR) { p.BaseBranch = "" },
		"short commit":                func(p *GitHubProjectSetupPR) { p.Commit = strings.Repeat("a", 39) },
		"non-hex commit":              func(p *GitHubProjectSetupPR) { p.Commit = strings.Repeat("g", 40) },
	} {
		t.Run(name, func(t *testing.T) {
			invalid := setup
			mutate(&invalid)
			if err := invalid.Validate(); err == nil {
				t.Fatal("invalid setup PR descriptor accepted")
			}
		})
	}
}

func TestGitHubOperationRejectsChangedScopeAndUnfinishedReadyState(t *testing.T) {
	a, _ := NewGitHubProjectCreateOperationRecord("actor", "op")
	b, _ := NewGitHubProjectCreateOperationRecord("actor", "op")
	c, _ := NewGitHubProjectCreateOperationRecord("actor", "another")
	if a.Key().String() != b.Key().String() || a.Key().String() == c.Key().String() {
		t.Fatal("operation key did not bind actor and operation ID")
	}
	op := GitHubProjectCreateOperation{
		Version: 1, ActorID: "actor", OperationID: "op", SpaceID: "space", ProjectID: "project",
		RequestDigest: "digest", Binding: GitHubProjectBinding{RepositoryID: 123, Owner: "owner", Name: "repo", Folder: "team/datatug", Branch: "feature/work"},
		ExpectedHead: "abc", TemplateID: "demo-project-1", TemplateCommit: "commit", Status: GitHubProjectInitializing,
		CreatedAt: time.Date(2026, 10, 7, 14, 0, 0, 0, time.UTC),
	}
	if err := op.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := op.Match("actor", "op", "other-space", "digest"); err == nil {
		t.Fatal("reused operation ID with a different Space was accepted")
	}
	if err := op.Match("actor", "op", "space", "different-body"); err == nil {
		t.Fatal("reused operation ID with a different payload was accepted")
	}
	if err := op.Match("other-actor", "op", "space", "digest"); err == nil {
		t.Fatal("operation ID was accepted for a different actor")
	}
	if err := op.Match("actor", "other-op", "space", "digest"); err == nil {
		t.Fatal("operation ID mismatch was accepted")
	}
	if err := op.Match("actor", "op", "space", "digest"); err != nil {
		t.Fatalf("matching operation rejected: %v", err)
	}
	op.Status = GitHubProjectReady
	if err := op.Validate(); err == nil {
		t.Fatal("ready operation without provider commit was accepted")
	}
	op.CommittedHead = "def"
	if err := op.Validate(); err != nil {
		t.Fatal(err)
	}
	invalid := op
	invalid.ActorID = ""
	if err := invalid.Validate(); err == nil {
		t.Fatal("operation without an actor was accepted")
	}
	invalid = op
	invalid.Status = "unknown"
	if err := invalid.Validate(); err == nil {
		t.Fatal("operation with an unknown state was accepted")
	}

	for name, mutate := range map[string]func(*GitHubProjectCreateOperation){
		"version 0":        func(o *GitHubProjectCreateOperation) { o.Version = 0 },
		"actor too long":   func(o *GitHubProjectCreateOperation) { o.ActorID = strings.Repeat("a", 129) },
		"op empty":         func(o *GitHubProjectCreateOperation) { o.OperationID = "" },
		"op too long":      func(o *GitHubProjectCreateOperation) { o.OperationID = strings.Repeat("o", 129) },
		"bad space":        func(o *GitHubProjectCreateOperation) { o.SpaceID = "invalid space!" },
		"bad project":      func(o *GitHubProjectCreateOperation) { o.ProjectID = "invalid proj!" },
		"digest empty":     func(o *GitHubProjectCreateOperation) { o.RequestDigest = "" },
		"head empty":       func(o *GitHubProjectCreateOperation) { o.ExpectedHead = "" },
		"tpl id empty":     func(o *GitHubProjectCreateOperation) { o.TemplateID = "" },
		"tpl commit empty": func(o *GitHubProjectCreateOperation) { o.TemplateCommit = "" },
		"zero created":     func(o *GitHubProjectCreateOperation) { o.CreatedAt = time.Time{} },
		"non-UTC created":  func(o *GitHubProjectCreateOperation) { o.CreatedAt = time.Now().In(time.FixedZone("EST", -5*3600)) },
		"bad binding":      func(o *GitHubProjectCreateOperation) { o.Binding.RepositoryID = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			copy := op
			mutate(&copy)
			if err := copy.Validate(); err == nil {
				t.Fatalf("expected error for %s, got nil", name)
			}
		})
	}

	validPR := GitHubProjectSetupPR{
		Number:       42,
		URL:          "https://github.com/owner/repo/pull/42",
		HeadBranch:   "datatug/setup",
		BaseBranch:   op.Binding.Branch,
		Commit:       strings.Repeat("a", 40),
		RepositoryID: op.Binding.RepositoryID,
	}

	prOp := op
	prOp.Status = GitHubProjectPendingMerge
	prOp.SetupPR = validPR
	prOp.SetupFiles = map[string][]byte{"datatug.yaml": []byte("project: test")}
	prOp.SetupDigest = "setup-digest"
	if err := prOp.Validate(); err != nil {
		t.Fatalf("valid pending merge operation rejected: %v", err)
	}

	for _, st := range []string{GitHubProjectClosedUnmerged, GitHubProjectNeedsReview, GitHubProjectReady} {
		stOp := prOp
		stOp.Status = st
		if err := stOp.Validate(); err != nil {
			t.Fatalf("valid %s operation rejected: %v", st, err)
		}
	}

	for name, mutate := range map[string]func(*GitHubProjectCreateOperation){
		"bad PR":             func(o *GitHubProjectCreateOperation) { o.SetupPR.Number = 0 },
		"PR repo mismatch":   func(o *GitHubProjectCreateOperation) { o.SetupPR.RepositoryID = 9999 },
		"PR branch mismatch": func(o *GitHubProjectCreateOperation) { o.SetupPR.BaseBranch = "other-branch" },
		"empty setup files":  func(o *GitHubProjectCreateOperation) { o.SetupFiles = nil },
		"empty setup digest": func(o *GitHubProjectCreateOperation) { o.SetupDigest = "" },
	} {
		t.Run("PR "+name, func(t *testing.T) {
			copy := prOp
			mutate(&copy)
			if err := copy.Validate(); err == nil {
				t.Fatalf("expected error for %s, got nil", name)
			}
		})
	}
}

func TestGitHubSharedReceiptBindsRepositoryBranchHeadAndTemplate(t *testing.T) {
	source := GitHubCreateSource{
		Binding:      GitHubProjectBinding{RepositoryID: 123, Owner: "owner", Name: "repo", Folder: "datatug", Branch: "feature/work"},
		ExpectedHead: "abc", TemplateID: "demo-project-1", TemplateCommit: "template-commit",
	}
	receipt := SharedProjectCreateReceipt{
		Version: 2, ActorID: "actor", SpaceID: "space", CommandID: "op", Title: "Queries", ProjectID: "project",
		PayerID: "payer", Mode: "live", Product: "datatug", GitHub: &source,
		CreatedAt:     time.Date(2026, 10, 7, 14, 0, 0, 0, time.UTC),
		RequestDigest: GitHubSharedProjectCreateDigest("actor", "space", "op", "Queries", "payer", "live", "datatug", source),
	}
	if err := receipt.Validate(); err != nil {
		t.Fatal(err)
	}
	receipt.GitHub.ExpectedHead = "other"
	if err := receipt.Validate(); err == nil {
		t.Fatal("receipt accepted a changed branch head")
	}
}

func TestGitHubSharedReceiptAllowsTestOnlyForBusinessV2(t *testing.T) {
	source := GitHubCreateSource{
		Binding:      GitHubProjectBinding{RepositoryID: 123, Owner: "owner", Name: "repo", Folder: "datatug", Branch: "feature/work"},
		ExpectedHead: "abc", TemplateID: "demo-project-1", TemplateCommit: "template-commit",
	}
	receipt := SharedProjectCreateReceipt{
		Version: 2, ActorID: "actor", SpaceID: "space", CommandID: "op", Title: "Queries", ProjectID: "project",
		PayerID: "space", Mode: "test", Product: "datatug-business-usage", GitHub: &source,
		CreatedAt: time.Date(2026, 10, 7, 14, 0, 0, 0, time.UTC),
	}
	receipt.RequestDigest = GitHubSharedProjectCreateDigest(receipt.ActorID, receipt.SpaceID, receipt.CommandID, receipt.Title, receipt.PayerID, receipt.Mode, receipt.Product, source)
	if err := receipt.Validate(); err != nil {
		t.Fatalf("TEST Business GitHub receipt rejected: %v", err)
	}

	// TEST remains unavailable to the Pro v1 product even when all other
	// receipt fields and the digest are internally consistent.
	receipt.Product, receipt.PayerID = "datatug", "payer"
	receipt.RequestDigest = GitHubSharedProjectCreateDigest(receipt.ActorID, receipt.SpaceID, receipt.CommandID, receipt.Title, receipt.PayerID, receipt.Mode, receipt.Product, source)
	if err := receipt.Validate(); err == nil {
		t.Fatal("TEST Pro GitHub receipt accepted")
	}

	receipt.Product, receipt.PayerID = "datatug-business-usage", "other-space"
	receipt.RequestDigest = GitHubSharedProjectCreateDigest(receipt.ActorID, receipt.SpaceID, receipt.CommandID, receipt.Title, receipt.PayerID, receipt.Mode, receipt.Product, source)
	if err := receipt.Validate(); err == nil {
		t.Fatal("cross-Space Business TEST GitHub receipt accepted")
	}
}

func TestNewGithubProjectIDMatchesClientReferenceContract(t *testing.T) {
	if got, want := NewGithubProjectID("acme", "warehouse", "teams/analytics"), "warehouse@acme@teams/analytics"; got != want {
		t.Fatalf("NewGithubProjectID() = %q, want %q", got, want)
	}
}
