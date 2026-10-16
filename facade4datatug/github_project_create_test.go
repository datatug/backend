package facade4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
)

const (
	createBaseHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	createNewHead  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type fakeGitHubCreateRepo struct {
	scope              GitHubCreateRepositoryScope
	head               string
	committedMarker    string
	files              map[string][]byte
	commitCount        int
	responseLost       bool
	folderOccupied     bool
	failBeforeWrite    bool
	findError          error
	headAfterFirstRead string
	headReads          int
}

type paidCreateOwnerResult struct {
	fence PlanOwnerFence
	err   error
}

func (o paidCreateOwnerResult) VerifyPersonalOwner(ctx context.Context, tx dal.ReadTransaction, actor, payer string) error {
	return (paidCreateAuthority{}).VerifyPersonalOwner(ctx, tx, actor, payer)
}

func (o paidCreateOwnerResult) ReadOwner(context.Context, dal.ReadTransaction, string, string, string) (PlanOwnerFence, error) {
	return o.fence, o.err
}

func (f *fakeGitHubCreateRepo) Scope() GitHubCreateRepositoryScope { return f.scope }
func (f *fakeGitHubCreateRepo) CurrentHead(_ context.Context, _ string) (string, error) {
	f.headReads++
	if f.headAfterFirstRead != "" && f.headReads > 1 {
		return f.headAfterFirstRead, nil
	}
	return f.head, nil
}
func (f *fakeGitHubCreateRepo) EnsureFolderEmpty(_ context.Context, _, _ string) error {
	if f.folderOccupied {
		return ErrGitHubProjectConflict
	}
	return nil
}
func (f *fakeGitHubCreateRepo) CreateFilesCommit(_ context.Context, _, expectedHead, message string, files map[string][]byte) (string, error) {
	if f.head != expectedHead {
		return "", ErrGitHubProjectConflict
	}
	if f.failBeforeWrite {
		return "", errors.New("provider unavailable before write")
	}
	f.commitCount++
	f.head = createNewHead
	f.committedMarker = strings.TrimPrefix(message[strings.LastIndex(message, "DataTug-Operation: "):], "DataTug-Operation: ")
	f.files = files
	if f.responseLost {
		return "", errors.New("provider response lost")
	}
	return f.head, nil
}

func TestGitHubCreateUncertainOutcomeKeepsHiddenReservationForExactRetry(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := githubRepo()
	repo.failBeforeWrite = true
	command := githubCommand()
	if _, err := service.CreateGitHubProject(context.Background(), command, repo); !errors.Is(err, ErrGitHubOutcomeUncertain) {
		t.Fatalf("provider failure: %v", err)
	}
	if quota := paidQuota(t, db); quota.Allocated != 1 {
		t.Fatalf("uncertain outcome released reservation: %+v", quota)
	}
	opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := db.Get(context.Background(), opRecord); err != nil || op.Status != models4datatug.GitHubProjectInitializing {
		t.Fatalf("intent %+v: %v", op, err)
	}
	pr, project := models4datatug.NewSharedLinkedProjectRecord("space", op.ProjectID)
	if err := db.Get(context.Background(), pr); err != nil || project.Status != models4datatug.GitHubProjectInitializing {
		t.Fatalf("pending project %+v: %v", project, err)
	}
	indexRecord, _ := models4datatug.NewUserExtRecord("actor", "datatug")
	if err := db.Get(context.Background(), indexRecord); !record.IsNotFound(err) {
		t.Fatalf("pending project entered user index: %v", err)
	}
	repo.failBeforeWrite = false
	result, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil || result.SharedProjectID != op.ProjectID || repo.commitCount != 1 || paidQuota(t, db).Allocated != 1 {
		t.Fatalf("exact retry %+v: %v commits=%d", result, err, repo.commitCount)
	}
}
func (f *fakeGitHubCreateRepo) FindCommitByMarker(_ context.Context, _, expectedHead, marker string, files map[string][]byte) (string, error) {
	if f.findError != nil {
		return "", f.findError
	}
	if expectedHead == createBaseHead && f.committedMarker == marker && len(files) == len(f.files) {
		return createNewHead, nil
	}
	return "", nil
}

func TestGitHubCreateKeepsReservationWhenProviderCannotProveSelectedHead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*fakeGitHubCreateRepo)
	}{
		{"branch moved after preflight", func(r *fakeGitHubCreateRepo) { r.headAfterFirstRead = createNewHead }},
		{"commit history unavailable", func(r *fakeGitHubCreateRepo) { r.findError = errors.New("provider unavailable") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, service, _ := paidCreateFixture(t)
			repo := githubRepo()
			tc.mutate(repo)
			if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), repo); !errors.Is(err, ErrGitHubOutcomeUncertain) {
				t.Fatalf("uncertain provider state: %v", err)
			}
			if repo.commitCount != 0 || paidQuota(t, db).Allocated != 1 {
				t.Fatalf("unsafe outcome commits=%d quota=%d", repo.commitCount, paidQuota(t, db).Allocated)
			}
			opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
			if err := db.Get(context.Background(), opRecord); err != nil || op.Status != models4datatug.GitHubProjectInitializing {
				t.Fatalf("intent lost: %+v %v", op, err)
			}
		})
	}
}

func githubCommand() GitHubProjectCreateCommand {
	return GitHubProjectCreateCommand{
		ActorID: "actor", SpaceID: "space", OperationID: "op", Title: "Customer queries",
		Source: models4datatug.GitHubCreateSource{
			Binding: models4datatug.GitHubProjectBinding{
				RepositoryID: 123, Owner: "owner", Name: "repo", Folder: "datatug", Branch: "feature/work",
			},
			ExpectedHead: createBaseHead, TemplateID: template4datatug.DemoProjectID, TemplateCommit: template4datatug.DemoProjectCommit,
		},
	}
}

func githubRepo() *fakeGitHubCreateRepo {
	return &fakeGitHubCreateRepo{
		head:  createBaseHead,
		scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"},
	}
}

type fakeGitHubSetupPRRepo struct {
	*fakeGitHubCreateRepo
	state        string
	merged       bool
	headModified bool
	mergeSHA     string
	verifyErr    error
	repairErr    error
	repairHead   string
}

func (f *fakeGitHubSetupPRRepo) RequiresWorkflowMutation(context.Context, string, string) (bool, error) {
	return false, nil
}
func (f *fakeGitHubSetupPRRepo) CreateSetupPullRequest(_ context.Context, scope GitHubCreateRepositoryScope, base, expected, operationID, marker string, ci bool, files map[string][]byte) (models4datatug.GitHubProjectSetupPR, map[string][]byte, error) {
	branch := "datatug/setup-" + operationID
	setup := models4datatug.GitHubProjectSetupPR{Number: 17, URL: "https://github.com/owner/repo/pull/17", HeadBranch: branch, BaseBranch: base, Commit: createNewHead, RepositoryID: scope.RepositoryID}
	return setup, files, nil
}
func (f *fakeGitHubSetupPRRepo) ReadSetupPullRequest(context.Context, models4datatug.GitHubProjectSetupPR) (string, bool, string, error) {
	state := f.state
	if f.headModified {
		state += "_modified"
	}
	return state, f.merged, f.mergeSHA, nil
}
func (f *fakeGitHubSetupPRRepo) VerifySetupFiles(_ context.Context, _ string, files map[string][]byte) error {
	if f.verifyErr != nil {
		return f.verifyErr
	}
	if len(files) == 0 {
		return errors.New("missing files")
	}
	return nil
}
func (f *fakeGitHubSetupPRRepo) VerifySetupFilesOnBranch(_ context.Context, _, _ string, files map[string][]byte) (string, error) {
	if f.repairErr != nil {
		return "", f.repairErr
	}
	if len(files) == 0 || f.repairHead == "" {
		return "", ErrGitHubSetupFilesMismatch
	}
	return f.repairHead, nil
}

func TestMergedModifiedSetupFilesBecomeNeedsReview(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "closed"}
	command := githubCommand()
	command.Source.CIEnabled = false
	created, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil {
		t.Fatal(err)
	}
	repo.merged, repo.mergeSHA, repo.verifyErr = true, createNewHead, ErrGitHubSetupFilesMismatch
	status, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != models4datatug.GitHubProjectNeedsReview || status.ProjectID != "" {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := db.Get(context.Background(), opRecord); err != nil || op.Status != models4datatug.GitHubProjectNeedsReview {
		t.Fatalf("needs-review state not persisted: %+v %v", op, err)
	}
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord("space", created.SharedProjectID)
	if err := db.Get(context.Background(), projectRecord); err != nil || project.Status != models4datatug.GitHubProjectPendingMerge {
		t.Fatalf("modified project became active: %+v %v", project, err)
	}
}

func TestTransientMergedSetupVerificationCanRetry(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "closed"}
	command := githubCommand()
	command.Source.CIEnabled = false
	created, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil {
		t.Fatal(err)
	}
	repo.merged, repo.mergeSHA, repo.verifyErr = true, createNewHead, ErrGitHubSetupVerificationUnavailable
	if _, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo); !errors.Is(err, ErrGitHubOutcomeUncertain) {
		t.Fatalf("transient proof failure=%v", err)
	}
	opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := db.Get(context.Background(), opRecord); err != nil || op.Status != models4datatug.GitHubProjectPendingMerge {
		t.Fatalf("transient error terminalized operation: %+v %v", op, err)
	}
	repo.verifyErr = nil
	status, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != GitHubProjectCreateMergedReady || status.ProjectID != created.SharedProjectID {
		t.Fatalf("retry status=%+v err=%v", status, err)
	}
}

func TestNeedsReviewCanRecoverAfterOwnedFilesAreRepairedOnBase(t *testing.T) {
	_, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "closed", repairErr: ErrGitHubSetupFilesMismatch}
	command := githubCommand()
	command.Source.CIEnabled = false
	created, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil {
		t.Fatal(err)
	}
	repo.merged, repo.mergeSHA, repo.verifyErr = true, createNewHead, ErrGitHubSetupFilesMismatch
	status, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != models4datatug.GitHubProjectNeedsReview {
		t.Fatalf("initial bad merge status=%+v err=%v", status, err)
	}
	repo.verifyErr = nil
	repo.repairErr, repo.repairHead = nil, strings.Repeat("f", 40)
	status, err = service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != GitHubProjectCreateMergedReady || status.ProjectID != created.SharedProjectID {
		t.Fatalf("repaired base status=%+v err=%v", status, err)
	}
}

func TestGitHubSetupPRWaitsForVerifiedMergeBeforeReady(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	command := githubCommand()
	command.Source.CIEnabled = false
	result, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil || result.Status != models4datatug.GitHubProjectPendingMerge || result.SetupPR == nil {
		t.Fatalf("create result %+v: %v", result, err)
	}
	opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := db.Get(context.Background(), opRecord); err != nil || op.Validate() != nil {
		t.Fatalf("stored pending operation invalid: %+v get=%v validate=%v", op, err, op.Validate())
	}
	if paidQuota(t, db).Allocated != 1 {
		t.Fatal("pending PR did not retain its reservation")
	}
	indexRecord, _ := models4datatug.NewUserExtRecord("actor", "datatug")
	if err := db.Get(context.Background(), indexRecord); !record.IsNotFound(err) {
		t.Fatalf("pending project entered index: %v", err)
	}
	repo.state = "closed"
	repo.merged = true
	repo.mergeSHA = createNewHead
	status, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != GitHubProjectCreateMergedReady || status.ProjectID == "" {
		t.Fatalf("merged status %+v: %v", status, err)
	}
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord("space", result.SharedProjectID)
	if err := db.Get(context.Background(), projectRecord); err != nil || project.Status != models4datatug.GitHubProjectReady {
		t.Fatalf("ready project %+v: %v", project, err)
	}
}

func TestClosedUnmergedSetupReleasesAllocationAndAllowsFreshOperation(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	command := githubCommand()
	command.Source.CIEnabled = false
	result, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil {
		t.Fatal(err)
	}
	repo.state = "closed"
	status, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != models4datatug.GitHubProjectClosedUnmerged {
		t.Fatalf("closed status %+v: %v", status, err)
	}
	if quota := paidQuota(t, db); quota.Allocated != 0 {
		t.Fatalf("closed PR kept quota allocated: %+v", quota)
	}
	projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord("space", result.SharedProjectID)
	if err := db.Get(context.Background(), projectRecord); !record.IsNotFound(err) {
		t.Fatalf("closed project record retained: %v", err)
	}
	locator, _ := models4datatug.NewGitHubProjectLocatorRecord(123, "datatug")
	if err := db.Get(context.Background(), locator); !record.IsNotFound(err) {
		t.Fatalf("closed locator retained: %v", err)
	}
	command.OperationID = "op2"
	command.Source.Binding.Folder = "datatug2"
	repo.state = "open"
	repo.head = createBaseHead
	second, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil || second.Status != models4datatug.GitHubProjectPendingMerge || paidQuota(t, db).Allocated != 1 {
		t.Fatalf("fresh operation %+v: %v quota=%+v", second, err, paidQuota(t, db))
	}
}

func TestEditedOpenSetupPRNeedsReviewThenClosedReleasesQuota(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	command := githubCommand()
	command.Source.CIEnabled = false
	if _, err := service.CreateGitHubProject(context.Background(), command, repo); err != nil {
		t.Fatal(err)
	}
	repo.headModified = true
	status, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != models4datatug.GitHubProjectNeedsReview {
		t.Fatalf("edited open status=%+v err=%v", status, err)
	}
	repo.state = "closed"
	status, err = service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != models4datatug.GitHubProjectClosedUnmerged || paidQuota(t, db).Allocated != 0 {
		t.Fatalf("edited closed status=%+v err=%v quota=%+v", status, err, paidQuota(t, db))
	}
}

func TestGitHubCreateReservesBeforeCommitAndReconcilesLostResponse(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := githubRepo()
	repo.responseLost = true
	command := githubCommand()
	result, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil {
		t.Fatal(err)
	}
	if result.ID != "repo@owner@datatug" || result.BranchHead != createNewHead || result.TemplateCommit != template4datatug.DemoProjectCommit || repo.commitCount != 1 || len(repo.files) != template4datatug.DemoProjectFileCount {
		t.Fatalf("unexpected result %+v commits=%d files=%d", result, repo.commitCount, len(repo.files))
	}
	if quota := paidQuota(t, db); quota.Allocated != 1 {
		t.Fatalf("quota %+v", quota)
	}
	pr, project := models4datatug.NewSharedLinkedProjectRecord("space", result.SharedProjectID)
	if err := db.Get(context.Background(), pr); err != nil || project.Status != models4datatug.GitHubProjectReady || project.Storage != models4datatug.GithubStoreID || project.GitHub.RepositoryID != 123 {
		t.Fatalf("project %+v: %v", project, err)
	}
	indexRecord, index := models4datatug.NewUserExtRecord("actor", "datatug")
	if err := db.Get(context.Background(), indexRecord); err != nil {
		t.Fatal(err)
	}
	brief := index.Stores[models4datatug.GithubStoreID].Projects[result.ID]
	if brief == nil || brief.ProjectAPI != "cloud" || brief.Branch != "feature/work" {
		t.Fatalf("index brief %+v", brief)
	}
	again, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil || again != result || repo.commitCount != 1 || paidQuota(t, db).Allocated != 1 {
		t.Fatalf("replay %+v %v commits=%d", again, err, repo.commitCount)
	}
	command.Title = "Different content"
	if _, err := service.CreateGitHubProject(context.Background(), command, repo); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("same operation changed payload: %v", err)
	}
}

func TestGitHubCreateRejectsUnwritableRepoBeforeQuota(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := githubRepo()
	repo.scope.Permission = "read"
	if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("read-only repository actor: %v", err)
	}
	if paidQuota(t, db).Allocated != 0 || repo.commitCount != 0 {
		t.Fatal("read-only actor changed quota or repository")
	}
	repo.scope.Permission = "write"
	repo.folderOccupied = true
	if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), repo); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("occupied folder: %v", err)
	}
	if paidQuota(t, db).Allocated != 0 {
		t.Fatal("occupied folder reserved quota")
	}
	opRecord, _ := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := db.Get(context.Background(), record.NewRecordWithData(opRecord.Key(), new(models4datatug.GitHubProjectCreateOperation))); !record.IsNotFound(err) {
		t.Fatalf("unpaid operation leaked: %v", err)
	}
}

func TestGitHubCreateClassifiesAbsentOwnerAsUnauthorizedBeforeReservation(t *testing.T) {
	ownerStoreErr := errors.New("owner store unavailable")
	for _, tc := range []struct {
		name          string
		owner         paidCreateOwnerResult
		overrideOwner bool
		prepare       func(t *testing.T, db dal.DB)
		want          error
	}{
		{name: "absent LIVE owner fence", owner: paidCreateOwnerResult{fence: PlanOwnerFence{Mode: "live", Family: "datatug", AccountID: "personal-1"}}, overrideOwner: true, want: ErrSharedProjectUnauthorized},
		{name: "partial contradictory owner fence", owner: paidCreateOwnerResult{fence: PlanOwnerFence{Mode: "live", Family: "datatug", AccountID: "personal-1", OwnerGeneration: 1, SubscriptionRevision: 1}}, overrideOwner: true, want: ErrPlanEffectUnproved},
		{name: "mismatched owner mode", owner: paidCreateOwnerResult{fence: PlanOwnerFence{Mode: "test", Family: "datatug", AccountID: "personal-1"}}, overrideOwner: true, want: ErrPlanEffectUnproved},
		{name: "mismatched owner family", owner: paidCreateOwnerResult{fence: PlanOwnerFence{Mode: "live", Family: "other", AccountID: "personal-1"}}, overrideOwner: true, want: ErrPlanEffectUnproved},
		{name: "mismatched owner account", owner: paidCreateOwnerResult{fence: PlanOwnerFence{Mode: "live", Family: "datatug", AccountID: "other-account"}}, overrideOwner: true, want: ErrPlanEffectUnproved},
		{name: "owner store failure", owner: paidCreateOwnerResult{err: ownerStoreErr}, overrideOwner: true, want: ownerStoreErr},
		{name: "missing plan application", prepare: func(t *testing.T, db dal.DB) {
			t.Helper()
			key := models4datatug.NewPlanApplicationKey("live", "datatug", "personal-1")
			if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, key) }); err != nil {
				t.Fatal(err)
			}
		}, want: ErrPlanEffectUnproved},
		{name: "mismatched paid limits", prepare: func(t *testing.T, db dal.DB) {
			t.Helper()
			if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				var plan models4datatug.PlanRecord
				r := record.NewRecordWithData(models4datatug.NewCurrentPlanKey("personal-1"), &plan)
				if err := tx.Get(ctx, r); err != nil {
					return err
				}
				wrongLimit := int64(6)
				plan.Limits.ProtectedProjects = &wrongLimit
				return tx.Set(ctx, r)
			}); err != nil {
				t.Fatal(err)
			}
		}, want: ErrPlanEffectUnproved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _, options := paidCreateFixture(t)
			if tc.prepare != nil {
				tc.prepare(t, db)
			}
			if tc.overrideOwner {
				options.Owner = tc.owner
			}
			service, err := NewPaidSharedProjectService(db, &sharedCounterIDs{}, &sharedAuthority{}, func() time.Time { return sharedTestTime }, options)
			if err != nil {
				t.Fatal(err)
			}
			repo := githubRepo()
			if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), repo); !errors.Is(err, tc.want) {
				t.Fatalf("create error %v, want %v", err, tc.want)
			}
			if repo.commitCount != 0 || paidQuota(t, db).Allocated != 0 {
				t.Fatalf("preflight failure committed=%d allocated=%d", repo.commitCount, paidQuota(t, db).Allocated)
			}
			opRecord, _ := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
			if err := db.Get(context.Background(), opRecord); !record.IsNotFound(err) {
				t.Fatalf("preflight failure left an operation reservation: %v", err)
			}
		})
	}
}

func TestGitHubCreateRejectsStaleHeadAndImmutableRepositoryMismatchBeforeQuota(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*fakeGitHubCreateRepo)
		want   error
	}{
		{"stale selected branch", func(repo *fakeGitHubCreateRepo) { repo.head = createNewHead }, ErrGitHubProjectConflict},
		{"unrelated immutable repository", func(repo *fakeGitHubCreateRepo) { repo.scope.RepositoryID++ }, ErrSharedProjectUnauthorized},
		{"unrelated GitHub actor", func(repo *fakeGitHubCreateRepo) { repo.scope.ActorID = "other" }, ErrSharedProjectUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, service, _ := paidCreateFixture(t)
			repo := githubRepo()
			tc.mutate(repo)
			if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), repo); !errors.Is(err, tc.want) {
				t.Fatalf("untrusted create accepted: %v", err)
			}
			if repo.commitCount != 0 || paidQuota(t, db).Allocated != 0 {
				t.Fatal("preflight failure mutated paid quota or Git repository")
			}
		})
	}
}

func TestGitHubCreateReplayCannotBypassExpiredPaidAccess(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := githubRepo()
	command := githubCommand()
	if _, err := service.CreateGitHubProject(context.Background(), command, repo); err != nil {
		t.Fatal(err)
	}
	paidUpdate(t, db, models4datatug.NewCurrentPlanKey("personal-1"), "status", "ended")
	if _, err := service.CreateGitHubProject(context.Background(), command, repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("refunded payer replayed paid create: %v", err)
	}
	if repo.commitCount != 1 || paidQuota(t, db).Allocated != 1 {
		t.Fatal("refunded replay changed quota or Git repository")
	}
}

func TestGitHubProjectReadRequiresReadyLocatorAndCurrentLinkedContact(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := githubRepo()
	command := githubCommand()
	result, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil {
		t.Fatal(err)
	}
	access, err := service.ResolveGitHubProject(context.Background(), "actor", 123, "owner", "repo", "datatug")
	if err != nil || access.SharedProjectID != result.SharedProjectID || access.SpaceID != "space" || access.ActivityScope != nil {
		t.Fatalf("owner read %+v: %v", access, err)
	}
	ai, err := service.ReadGitHubProjectAIEligibility(context.Background(), "actor", 123, "owner", "repo", "datatug")
	if err != nil || !ai.AIAllowed || ai.Reason != "" {
		t.Fatalf("registered active GitHub project AI %+v: %v", ai, err)
	}
	if _, err := service.ReadGitHubProjectAIEligibility(context.Background(), "actor", 124, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("unrelated immutable repo AI eligibility accepted: %v", err)
	}
	paidUpdate(t, db, models4datatug.NewCurrentPlanKey("personal-1"), "paidUntil", sharedTestTime)
	service.now = func() time.Time { return sharedTestTime }
	ai, err = service.ReadGitHubProjectAIEligibility(context.Background(), "actor", 123, "owner", "repo", "datatug")
	if err != nil || ai.AIAllowed || ai.Reason != "plan_ended" {
		t.Fatalf("GitHub project AI ignored paid-through boundary: %+v, %v", ai, err)
	}
	if _, err := service.ResolveGitHubProject(context.Background(), "actor", 124, "owner", "repo", "datatug"); !errors.Is(err, ErrGitHubProjectNotRegistered) {
		t.Fatalf("unrelated immutable repo accepted: %v", err)
	}
	if _, err := service.ResolveGitHubProject(context.Background(), "other", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("unlinked actor accepted: %v", err)
	}
	contact, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef("space", "owner-contact"))
	paidUpdate(t, db, contact.Key(), "active", false)
	if _, err := service.ResolveGitHubProject(context.Background(), "actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("revoked contact accepted: %v", err)
	}
}
