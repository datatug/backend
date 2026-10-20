package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
)

type pendingSetupQueryDB struct {
	dal.DB
	records  []record.Record
	queryErr error
	readErr  error
}

func (d *pendingSetupQueryDB) ExecuteQueryToRecordsReader(_ context.Context, query dal.Query) (dal.RecordsReader, error) {
	if sq, ok := query.(dal.StructuredQuery); ok {
		_ = sq.IntoRecord()
	}
	if d.queryErr != nil {
		return nil, d.queryErr
	}
	return &pendingSetupRecordsReader{records: append([]record.Record(nil), d.records...), readErr: d.readErr}, nil
}

type pendingSetupRecordsReader struct {
	records []record.Record
	index   int
	readErr error
}

type githubSetupUpdateFaultDB struct {
	dal.DB
	err    error
	failAt int
}

type githubSetupCorruptReceiptDB struct {
	dal.DB
	key string
}

func (db githubSetupCorruptReceiptDB) Get(ctx context.Context, value record.Record) error {
	if err := db.DB.Get(ctx, value); err != nil {
		return err
	}
	if value.Key().String() == db.key {
		receipt, ok := value.Data().(*models4datatug.SharedProjectCreateReceipt)
		if !ok {
			return errors.New("unexpected receipt record type")
		}
		receipt.RequestDigest = "corrupted"
	}
	return nil
}

func (db githubSetupUpdateFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	failAt := db.failAt
	if failAt <= 0 {
		failAt = 1
	}
	calls := 0
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, githubSetupUpdateFaultTx{ReadwriteTransaction: tx, err: db.err, calls: &calls, failAt: failAt})
	}, options...)
}

type githubSetupUpdateFaultTx struct {
	dal.ReadwriteTransaction
	err    error
	calls  *int
	failAt int
}

func (tx githubSetupUpdateFaultTx) Update(ctx context.Context, key *record.Key, values []update.Update, preconditions ...dal.Precondition) error {
	*tx.calls++
	if *tx.calls == tx.failAt {
		return tx.err
	}
	return tx.ReadwriteTransaction.Update(ctx, key, values, preconditions...)
}

func (tx githubSetupUpdateFaultTx) Delete(ctx context.Context, key *record.Key) error {
	*tx.calls++
	if *tx.calls == tx.failAt {
		return tx.err
	}
	return tx.ReadwriteTransaction.Delete(ctx, key)
}

func (r *pendingSetupRecordsReader) Cursor() (string, error) { return "", nil }
func (r *pendingSetupRecordsReader) Close() error            { return nil }
func (r *pendingSetupRecordsReader) Next() (record.Record, error) {
	if r.readErr != nil {
		return nil, r.readErr
	}
	if r.index >= len(r.records) {
		return nil, dal.ErrNoMoreRecords
	}
	row := r.records[r.index]
	r.index++
	return row, nil
}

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

func TestGitHubProjectCreateCommandValidationRejectsEachUntrustedBindingField(t *testing.T) {
	mutations := map[string]func(*GitHubProjectCreateCommand){
		"missing actor":         func(c *GitHubProjectCreateCommand) { c.ActorID = "" },
		"missing space":         func(c *GitHubProjectCreateCommand) { c.SpaceID = "../space" },
		"invalid title":         func(c *GitHubProjectCreateCommand) { c.Title = " Owned " },
		"invalid repository":    func(c *GitHubProjectCreateCommand) { c.Source.Binding.Owner = "owner/name" },
		"invalid folder":        func(c *GitHubProjectCreateCommand) { c.Source.Binding.Folder = "../escape" },
		"missing branch":        func(c *GitHubProjectCreateCommand) { c.Source.Binding.Branch = "" },
		"invalid expected head": func(c *GitHubProjectCreateCommand) { c.Source.ExpectedHead = "not-a-git-oid" },
		"unknown template":      func(c *GitHubProjectCreateCommand) { c.Source.TemplateID = "untrusted-template" },
		"wrong template commit": func(c *GitHubProjectCreateCommand) { c.Source.TemplateCommit = "other-commit" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			command := githubCommand()
			mutate(&command)
			if err := command.Validate(); !errors.Is(err, ErrGitHubProjectInvalid) {
				t.Fatalf("invalid command accepted: %v", err)
			}
		})
	}
	if err := githubCommand().Validate(); err != nil {
		t.Fatalf("valid canonical create command rejected: %v", err)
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
	state              string
	merged             bool
	headModified       bool
	mergeSHA           string
	verifyErr          error
	repairErr          error
	repairHead         string
	setupCalls         int
	readCalls          int
	readErr            error
	advanceBaseOnSetup bool
}

// fakeGitHubStatusOnlyRepo intentionally omits GitHubSetupRepairRepository so
// the needs-review path without a trusted repair capability stays covered.
type fakeGitHubStatusOnlyRepo struct{ base *fakeGitHubSetupPRRepo }

func (r fakeGitHubStatusOnlyRepo) Scope() GitHubCreateRepositoryScope {
	return r.base.Scope()
}
func (r fakeGitHubStatusOnlyRepo) CurrentHead(ctx context.Context, branch string) (string, error) {
	return r.base.CurrentHead(ctx, branch)
}
func (r fakeGitHubStatusOnlyRepo) EnsureFolderEmpty(ctx context.Context, head, folder string) error {
	return r.base.EnsureFolderEmpty(ctx, head, folder)
}
func (r fakeGitHubStatusOnlyRepo) CreateFilesCommit(ctx context.Context, branch, head, message string, files map[string][]byte) (string, error) {
	return r.base.CreateFilesCommit(ctx, branch, head, message, files)
}
func (r fakeGitHubStatusOnlyRepo) FindCommitByMarker(ctx context.Context, branch, head, marker string, files map[string][]byte) (string, error) {
	return r.base.FindCommitByMarker(ctx, branch, head, marker, files)
}
func (r fakeGitHubStatusOnlyRepo) RequiresWorkflowMutation(ctx context.Context, branch, head, folder string) (bool, error) {
	return r.base.RequiresWorkflowMutation(ctx, branch, head, folder)
}
func (r fakeGitHubStatusOnlyRepo) CreateSetupPullRequest(ctx context.Context, scope GitHubCreateRepositoryScope, branch, head, operationID, marker string, ci bool, files map[string][]byte) (models4datatug.GitHubProjectSetupPR, map[string][]byte, error) {
	return r.base.CreateSetupPullRequest(ctx, scope, branch, head, operationID, marker, ci, files)
}
func (r fakeGitHubStatusOnlyRepo) ReadSetupPullRequest(ctx context.Context, setup models4datatug.GitHubProjectSetupPR) (string, bool, string, error) {
	return r.base.ReadSetupPullRequest(ctx, setup)
}
func (r fakeGitHubStatusOnlyRepo) VerifySetupFiles(ctx context.Context, head string, files map[string][]byte) error {
	return r.base.VerifySetupFiles(ctx, head, files)
}

func (f *fakeGitHubSetupPRRepo) RequiresWorkflowMutation(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (f *fakeGitHubSetupPRRepo) CreateSetupPullRequest(_ context.Context, scope GitHubCreateRepositoryScope, base, expected, operationID, marker string, ci bool, files map[string][]byte) (models4datatug.GitHubProjectSetupPR, map[string][]byte, error) {
	f.setupCalls++
	if f.advanceBaseOnSetup {
		f.advanceBaseOnSetup = false
		f.head = strings.Repeat("c", 40)
	}
	branch := "datatug/setup-" + operationID
	setup := models4datatug.GitHubProjectSetupPR{Number: 17, URL: "https://github.com/owner/repo/pull/17", HeadBranch: branch, BaseBranch: base, Commit: createNewHead, RepositoryID: scope.RepositoryID}
	return setup, files, nil
}
func (f *fakeGitHubSetupPRRepo) ReadSetupPullRequest(context.Context, models4datatug.GitHubProjectSetupPR) (string, bool, string, error) {
	f.readCalls++
	if f.readErr != nil {
		return "", false, "", f.readErr
	}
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

func TestMergedModifiedSetupWithoutRepairCapabilityNeedsReview(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	base := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "closed"}
	repo := fakeGitHubStatusOnlyRepo{base: base}
	command := githubCommand()
	command.Source.CIEnabled = false
	if _, err := service.CreateGitHubProject(context.Background(), command, repo); err != nil {
		t.Fatal(err)
	}
	base.merged, base.mergeSHA, base.verifyErr = true, createNewHead, ErrGitHubSetupFilesMismatch
	status, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != models4datatug.GitHubProjectNeedsReview || status.ProjectID != "" || status.SetupPR == nil {
		t.Fatalf("merged setup without repair capability status=%+v err=%v", status, err)
	}
	if paidQuota(t, db).Allocated != 1 {
		t.Fatal("unverified merged setup released its paid reservation")
	}
}

func TestMergedOperationWithCorruptPersistedSetupDigestNeedsReview(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "closed", merged: true, mergeSHA: createNewHead}
	command := githubCommand()
	command.Source.CIEnabled = false
	created, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil {
		t.Fatal(err)
	}
	opRecord, operation := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := db.Get(context.Background(), opRecord); err != nil {
		t.Fatal(err)
	}
	operation.SetupDigest = "corrupted-digest"
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, opRecord)
	}); err != nil {
		t.Fatal(err)
	}
	status, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != models4datatug.GitHubProjectNeedsReview || status.ProjectID != "" || created.Project == "" {
		t.Fatalf("corrupted setup proof status=%+v err=%v", status, err)
	}
	quota := paidQuota(t, db)
	if quota.Allocated != 1 {
		t.Fatalf("corrupt setup digest activated or released the pending project: %+v", quota)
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

func TestMergedStatusFailsClosedWhenAdmissionReceiptIsCorrupt(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	command := githubCommand()
	command.Source.CIEnabled = false
	if _, err := service.CreateGitHubProject(context.Background(), command, repo); err != nil {
		t.Fatal(err)
	}
	receiptRecord, _ := models4datatug.NewSharedProjectCreateReceiptRecord("space", "op")
	service.db = githubSetupCorruptReceiptDB{DB: db, key: receiptRecord.Key().String()}
	repo.merged, repo.mergeSHA = true, createNewHead
	if _, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo); !errors.Is(err, ErrGitHubOutcomeUncertain) {
		t.Fatalf("corrupt receipt error=%v", err)
	}
	service.db = db
	opRecord, operation := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := db.Get(context.Background(), opRecord); err != nil || operation.Status != models4datatug.GitHubProjectPendingMerge || paidQuota(t, db).Allocated != 1 {
		t.Fatalf("corrupt receipt altered pending admission: op=%+v err=%v quota=%+v", operation, err, paidQuota(t, db))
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
	repo.repairErr = errors.New("repair branch temporarily unavailable")
	if _, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo); !errors.Is(err, ErrGitHubOutcomeUncertain) {
		t.Fatalf("transient repair read was terminalized: %v", err)
	}
	repo.repairErr, repo.repairHead = nil, strings.Repeat("f", 40)
	status, err = service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != GitHubProjectCreateMergedReady || status.ProjectID != created.SharedProjectID {
		t.Fatalf("repaired base status=%+v err=%v", status, err)
	}
	opRecord, operation := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := service.db.Get(context.Background(), opRecord); err != nil || operation.CommittedHead != repo.repairHead {
		t.Fatalf("repaired descendant head was not activated: op=%+v err=%v", operation, err)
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
	pendingStatus, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || pendingStatus.Status != models4datatug.GitHubProjectPendingMerge || pendingStatus.ProjectID != "" || pendingStatus.SetupPR == nil || pendingStatus.SetupPR.Number != result.SetupPR.Number {
		t.Fatalf("open setup PR status=%+v err=%v", pendingStatus, err)
	}
	opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := db.Get(context.Background(), opRecord); err != nil || op.Validate() != nil {
		t.Fatalf("stored pending operation invalid: %+v get=%v validate=%v", op, err, op.Validate())
	}
	if paidQuota(t, db).Allocated != 1 {
		t.Fatal("pending PR did not retain its reservation")
	}
	if err := db.Get(context.Background(), opRecord); err != nil {
		t.Fatal(err)
	}
	listDB := &pendingSetupQueryDB{DB: db, records: []record.Record{opRecord}}
	service.db = listDB
	pending, err := service.ListPendingGitHubProjectSetups(context.Background(), "actor")
	if err != nil || len(pending.Setups) != 1 || pending.Truncated || pending.Setups[0].OperationID != "op" || pending.Setups[0].Status != models4datatug.GitHubProjectPendingMerge || pending.Setups[0].Title != "Customer queries" || pending.Setups[0].ExpectedHead != createBaseHead || pending.Setups[0].SetupPR == nil {
		t.Fatalf("actor pending setup listing=%+v err=%v", pending, err)
	}
	listDB.records = make([]record.Record, maxPendingGitHubProjectSetups+1)
	for i := range listDB.records {
		listDB.records[i] = opRecord
	}
	pending, err = service.ListPendingGitHubProjectSetups(context.Background(), "actor")
	if err != nil || len(pending.Setups) != maxPendingGitHubProjectSetups || !pending.Truncated {
		t.Fatalf("bounded pending listing=%+v err=%v", pending, err)
	}
	foreignOperation := op
	foreignOperation.ActorID = "other-actor"
	listDB.records = []record.Record{record.NewRecordWithData(opRecord.Key(), &foreignOperation)}
	if _, err := service.ListPendingGitHubProjectSetups(context.Background(), "actor"); !errors.Is(err, ErrGitHubOutcomeUncertain) {
		t.Fatalf("cross-actor stored operation was not rejected: %v", err)
	}
	listDB.records = nil
	foreign, err := service.ListPendingGitHubProjectSetups(context.Background(), "other-actor")
	if err != nil || len(foreign.Setups) != 0 {
		t.Fatalf("foreign actor saw pending setup: %+v err=%v", foreign, err)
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
	readsAfterMerge := repo.readCalls
	status, err = service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != GitHubProjectCreateMergedReady || status.ProjectID != result.SharedProjectID || repo.readCalls != readsAfterMerge {
		t.Fatalf("ready replay=%+v err=%v PR reads=%d want=%d", status, err, repo.readCalls, readsAfterMerge)
	}
	listDB.records = nil
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord("space", result.SharedProjectID)
	if err := db.Get(context.Background(), projectRecord); err != nil || project.Status != models4datatug.GitHubProjectReady {
		t.Fatalf("ready project %+v: %v", project, err)
	}
	pending, err = service.ListPendingGitHubProjectSetups(context.Background(), "actor")
	if err != nil || len(pending.Setups) != 0 {
		t.Fatalf("activated operation remained in pending discovery: %+v err=%v", pending, err)
	}
}

func TestListPendingGitHubProjectSetupsFailsClosedOnInvalidInputAndStorageErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := (*SharedProjectService)(nil).ListPendingGitHubProjectSetups(ctx, "actor"); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("nil service error=%v", err)
	}
	_, service, _ := paidCreateFixture(t)
	if _, err := service.ListPendingGitHubProjectSetups(ctx, ""); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("empty actor error=%v", err)
	}
	service.db = &pendingSetupQueryDB{DB: service.db, queryErr: errors.New("query failed")}
	if _, err := service.ListPendingGitHubProjectSetups(ctx, "actor"); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("query error=%v", err)
	}
	service.db = &pendingSetupQueryDB{DB: service.db.(*pendingSetupQueryDB).DB, readErr: errors.New("read failed")}
	if _, err := service.ListPendingGitHubProjectSetups(ctx, "actor"); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("reader error=%v", err)
	}
}

func TestListPendingGitHubProjectSetupsReportsBusinessIntentFromVerifiedReceipt(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	command := githubCommand()
	command.Source.CIEnabled = false
	if _, err := service.CreateGitHubProject(context.Background(), command, repo); err != nil {
		t.Fatal(err)
	}
	opRecord, operation := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := db.Get(context.Background(), opRecord); err != nil {
		t.Fatal(err)
	}
	receiptRecord, receipt := models4datatug.NewSharedProjectCreateReceiptRecord("space", "op")
	if err := db.Get(context.Background(), receiptRecord); err != nil {
		t.Fatal(err)
	}
	receipt.Product, receipt.PayerID = BusinessProjectProductID, "space"
	requestDigest := models4datatug.GitHubSharedProjectCreateDigest("actor", "space", "op", receipt.Title, "space", receipt.Mode, receipt.Product, *receipt.GitHub)
	receipt.RequestDigest, operation.RequestDigest = requestDigest, requestDigest
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := tx.Set(ctx, receiptRecord); err != nil {
			return err
		}
		return tx.Set(ctx, opRecord)
	}); err != nil {
		t.Fatal(err)
	}
	service.db = &pendingSetupQueryDB{DB: db, records: []record.Record{opRecord}}
	result, err := service.ListPendingGitHubProjectSetups(context.Background(), "actor")
	if err != nil || len(result.Setups) != 1 || result.Setups[0].BillingIntent != BillingIntentSpaceBusiness {
		t.Fatalf("Business pending intent=%+v error=%v", result, err)
	}
}

func TestListPendingGitHubProjectSetupsIncludesInterruptedInitializationWithoutPR(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	command := githubCommand()
	command.Source.CIEnabled = false
	if _, err := service.CreateGitHubProject(context.Background(), command, repo); err != nil {
		t.Fatal(err)
	}
	opRecord, operation := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := db.Get(context.Background(), opRecord); err != nil {
		t.Fatal(err)
	}
	operation.Status = models4datatug.GitHubProjectInitializing
	operation.SetupPR = models4datatug.GitHubProjectSetupPR{}
	operation.SetupFiles = nil
	operation.SetupDigest = ""
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, opRecord)
	}); err != nil {
		t.Fatal(err)
	}
	service.db = &pendingSetupQueryDB{DB: db, records: []record.Record{opRecord}}
	result, err := service.ListPendingGitHubProjectSetups(context.Background(), "actor")
	if err != nil || len(result.Setups) != 1 || result.Setups[0].Status != models4datatug.GitHubProjectInitializing || result.Setups[0].SetupPR != nil {
		t.Fatalf("interrupted initialization listing=%+v error=%v", result, err)
	}
}

func TestGitHubProjectCreateStatusRejectsInvalidAndWrongRepositoryAuthority(t *testing.T) {
	ctx := context.Background()
	if _, err := (*SharedProjectService)(nil).GetGitHubProjectCreateStatus(ctx, "actor", "op", githubRepo()); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("nil service error=%v", err)
	}
	_, service, _ := paidCreateFixture(t)
	if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "", githubRepo()); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("empty operation error=%v", err)
	}
	if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "missing", githubRepo()); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("missing operation error=%v", err)
	}
	createdRepo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	created, err := service.CreateGitHubProject(ctx, githubCommand(), createdRepo)
	if err != nil {
		t.Fatal(err)
	}
	wrongRepo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	wrongRepo.scope.RepositoryID++
	if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op", wrongRepo); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("wrong repository status read error=%v", err)
	}
	wrongActor := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	wrongActor.scope.ActorID = "other-actor"
	if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op", wrongActor); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("wrong actor status read error=%v", err)
	}
	wrongPermission := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	wrongPermission.scope.Permission = "admin"
	if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op", wrongPermission); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("unsupported repository permission status read error=%v", err)
	}
	if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op", githubRepo()); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("repository without setup-PR status support error=%v", err)
	}
	createdRepo.readErr = errors.New("provider timeout")
	if _, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op", createdRepo); err == nil {
		t.Fatal("provider PR read error was hidden")
	}
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord("space", created.SharedProjectID)
	if err := service.db.Get(ctx, projectRecord); err != nil || project.Status != models4datatug.GitHubProjectPendingMerge {
		t.Fatalf("transient PR read error changed project activation: %+v %v", project, err)
	}
}

func TestGitHubProjectCreateStatusReturnsReadyAndInterruptedStatesWithoutPRLookup(t *testing.T) {
	ctx := context.Background()
	_, service, _ := paidCreateFixture(t)
	repo := githubRepo() // Legacy direct-commit repository adapter has no PR-status port.
	created, err := service.CreateGitHubProject(ctx, githubCommand(), repo)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op", repo)
	if err != nil || ready.Status != GitHubProjectCreateMergedReady || ready.ProjectID != created.SharedProjectID || ready.SetupPR != nil {
		t.Fatalf("ready direct-commit replay=%+v err=%v", ready, err)
	}

	opRecord, operation := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
	if err := service.db.Get(ctx, opRecord); err != nil {
		t.Fatal(err)
	}
	operation.Status = models4datatug.GitHubProjectInitializing
	operation.CommittedHead = ""
	if err := service.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, opRecord)
	}); err != nil {
		t.Fatal(err)
	}
	interrupted, err := service.GetGitHubProjectCreateStatus(ctx, "actor", "op", repo)
	if err != nil || interrupted.Status != models4datatug.GitHubProjectInitializing || interrupted.SetupPR != nil {
		t.Fatalf("interrupted initialization status=%+v err=%v", interrupted, err)
	}
}

func TestGitHubSetupPRRetrySurvivesBaseAdvanceAfterReservation(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open", advanceBaseOnSetup: true}
	command := githubCommand()
	command.Source.CIEnabled = false
	first, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil || first.Status != models4datatug.GitHubProjectPendingMerge || paidQuota(t, db).Allocated != 1 {
		t.Fatalf("setup after admitted base advance result=%+v err=%v quota=%+v", first, err, paidQuota(t, db))
	}
	retry, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil || retry.SetupPR == nil || first.SetupPR == nil || retry.SetupPR.Number != first.SetupPR.Number || repo.setupCalls != 1 || paidQuota(t, db).Allocated != 1 {
		t.Fatalf("same-operation retry result=%+v err=%v calls=%d quota=%+v", retry, err, repo.setupCalls, paidQuota(t, db))
	}
}

func TestGitHubSetupPRStaleHeadIsRejectedBeforeReservation(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	repo.head = strings.Repeat("c", 40)
	if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), repo); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("stale selected head error=%v", err)
	}
	if paidQuota(t, db).Allocated != 0 || repo.setupCalls != 0 {
		t.Fatalf("stale request reserved quota or wrote provider state: quota=%+v setup calls=%d", paidQuota(t, db), repo.setupCalls)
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
	readsAfterClose := repo.readCalls
	status, err = service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != models4datatug.GitHubProjectClosedUnmerged || repo.readCalls != readsAfterClose {
		t.Fatalf("closed replay=%+v err=%v PR reads=%d want=%d", status, err, repo.readCalls, readsAfterClose)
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

func TestClosedBusinessSetupRemovesPendingAdmissionWithoutProQuotaMutation(t *testing.T) {
	db, service, _ := newBusinessProjectFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	command := githubCommand()
	command.BillingIntent = BillingIntentSpaceBusiness
	command.Source.CIEnabled = false
	created, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil || created.Status != models4datatug.GitHubProjectPendingMerge {
		t.Fatalf("Business setup create=%+v err=%v", created, err)
	}
	repo.state = "closed"
	status, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != models4datatug.GitHubProjectClosedUnmerged {
		t.Fatalf("Business closed setup status=%+v err=%v", status, err)
	}
	projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord("space", created.SharedProjectID)
	if err := db.Get(context.Background(), projectRecord); !record.IsNotFound(err) {
		t.Fatalf("closed Business project remained visible: %v", err)
	}
	admissionRecord, _ := models4datatug.NewProjectAdmissionRecord("space", created.SharedProjectID)
	if err := db.Get(context.Background(), admissionRecord); !record.IsNotFound(err) {
		t.Fatalf("closed Business admission remained allocated: %v", err)
	}
	status, err = service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != models4datatug.GitHubProjectClosedUnmerged {
		t.Fatalf("Business cleanup replay=%+v err=%v", status, err)
	}
}

func TestClosedSetupCleanupTransactionFailureRollsBackAndCanRetry(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	command := githubCommand()
	command.Source.CIEnabled = false
	created, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil {
		t.Fatal(err)
	}
	repo.state = "closed"
	service.db = githubSetupUpdateFaultDB{DB: db, err: errors.New("transaction update failed")}
	if _, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo); err == nil {
		t.Fatal("closed cleanup transaction failure was hidden")
	}
	service.db = db
	if quota := paidQuota(t, db); quota.Allocated != 1 {
		t.Fatalf("failed cleanup partially released quota: %+v", quota)
	}
	projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord("space", created.SharedProjectID)
	if err := db.Get(context.Background(), projectRecord); err != nil {
		t.Fatalf("failed cleanup removed pending project: %v", err)
	}
	locator, _ := models4datatug.NewGitHubProjectLocatorRecord(123, "datatug")
	if err := db.Get(context.Background(), locator); err != nil {
		t.Fatalf("failed cleanup removed locator: %v", err)
	}
	status, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != models4datatug.GitHubProjectClosedUnmerged || paidQuota(t, db).Allocated != 0 {
		t.Fatalf("cleanup retry status=%+v error=%v quota=%+v", status, err, paidQuota(t, db))
	}
	status, err = service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
	if err != nil || status.Status != models4datatug.GitHubProjectClosedUnmerged || paidQuota(t, db).Allocated != 0 {
		t.Fatalf("idempotent cleanup status=%+v error=%v quota=%+v", status, err, paidQuota(t, db))
	}
}

func TestClosedSetupCleanupRollsBackEachFinalizationWriteAndRetries(t *testing.T) {
	for failAt := 2; failAt <= 6; failAt++ {
		t.Run(fmt.Sprintf("write-%d", failAt), func(t *testing.T) {
			db, service, _ := paidCreateFixture(t)
			repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
			command := githubCommand()
			command.Source.CIEnabled = false
			created, err := service.CreateGitHubProject(context.Background(), command, repo)
			if err != nil {
				t.Fatal(err)
			}
			repo.state = "closed"
			service.db = githubSetupUpdateFaultDB{DB: db, err: errors.New("injected transactional write failure"), failAt: failAt}
			if _, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo); err == nil {
				t.Fatalf("cleanup write %d failure was hidden", failAt)
			}
			service.db = db
			if quota := paidQuota(t, db); quota.Allocated != 1 {
				t.Fatalf("failed cleanup write %d partially released quota: %+v", failAt, quota)
			}
			projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord("space", created.SharedProjectID)
			if err := db.Get(context.Background(), projectRecord); err != nil {
				t.Fatalf("failed cleanup write %d removed pending project: %v", failAt, err)
			}
			status, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
			if err != nil || status.Status != models4datatug.GitHubProjectClosedUnmerged || paidQuota(t, db).Allocated != 0 {
				t.Fatalf("cleanup retry after write %d: status=%+v err=%v quota=%+v", failAt, status, err, paidQuota(t, db))
			}
		})
	}
}

func TestMergedSetupActivationRollsBackEveryStatusWriteAndRetries(t *testing.T) {
	for failAt := 1; failAt <= 3; failAt++ {
		t.Run(fmt.Sprintf("write-%d", failAt), func(t *testing.T) {
			db, service, _ := paidCreateFixture(t)
			repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
			command := githubCommand()
			command.Source.CIEnabled = false
			created, err := service.CreateGitHubProject(context.Background(), command, repo)
			if err != nil || created.Status != models4datatug.GitHubProjectPendingMerge {
				t.Fatalf("pending setup=%+v err=%v", created, err)
			}
			repo.merged, repo.mergeSHA = true, createNewHead
			service.db = githubSetupUpdateFaultDB{DB: db, err: errors.New("injected activation update failure"), failAt: failAt}
			if _, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo); err == nil {
				t.Fatalf("activation update %d failure was hidden", failAt)
			}
			service.db = db
			if quota := paidQuota(t, db); quota.Allocated != 1 {
				t.Fatalf("failed activation update %d changed quota: %+v", failAt, quota)
			}
			for label, status := range map[string]func() string{
				"operation": func() string {
					item, value := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "op")
					if err := db.Get(context.Background(), item); err != nil {
						t.Fatalf("read operation: %v", err)
					}
					return value.Status
				},
				"project": func() string {
					item, value := models4datatug.NewSharedLinkedProjectRecord("space", created.SharedProjectID)
					if err := db.Get(context.Background(), item); err != nil {
						t.Fatalf("read project: %v", err)
					}
					return value.Status
				},
				"locator": func() string {
					item, value := models4datatug.NewGitHubProjectLocatorRecord(123, "datatug")
					if err := db.Get(context.Background(), item); err != nil {
						t.Fatalf("read locator: %v", err)
					}
					return value.Status
				},
			} {
				if got := status(); got != models4datatug.GitHubProjectPendingMerge {
					t.Fatalf("failed activation update %d partially marked %s ready: %q", failAt, label, got)
				}
			}
			ready, err := service.GetGitHubProjectCreateStatus(context.Background(), "actor", "op", repo)
			if err != nil || ready.Status != GitHubProjectCreateMergedReady || ready.ProjectID != created.SharedProjectID || paidQuota(t, db).Allocated != 1 {
				t.Fatalf("activation retry after write %d: status=%+v err=%v quota=%+v", failAt, ready, err, paidQuota(t, db))
			}
		})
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

func TestGitHubCreateStageErrorsKeepOriginalCausesAndPublicPolicy(t *testing.T) {
	cause := &githubCreateTypedCause{message: "private provider detail"}
	err := WrapGitHubProjectCreateError("reservation", ClassifyGitHubProjectCreateError("setup_record", ErrGitHubOutcomeUncertain, errors.Join(ErrGitHubProjectConflict, cause)))
	var got *githubCreateTypedCause
	if !errors.As(err, &got) || got != cause || !errors.Is(err, ErrGitHubProjectConflict) || !errors.Is(err, ErrGitHubOutcomeUncertain) {
		t.Fatal("original causal chain lost")
	}
	if GitHubProjectCreatePublicError(err) != ErrGitHubOutcomeUncertain {
		t.Fatal("underlying conflict overrode uncertain public policy")
	}
	if WrapGitHubProjectCreateError("unused", nil) != nil || GitHubProjectCreatePublicError(cause) != cause || GitHubProjectCreatePublicError(nil) != nil {
		t.Fatal("plain/nil error changed")
	}
	if !strings.Contains(err.Error(), cause.message) {
		t.Fatal("internal cause text discarded")
	}
	db, service, _ := paidCreateFixture(t)
	repo := githubRepo()
	repo.findError = cause
	_, failure := service.CreateGitHubProject(context.Background(), githubCommand(), repo)
	if !errors.As(failure, &got) || got != cause || !errors.Is(failure, ErrGitHubOutcomeUncertain) {
		t.Fatalf("actual commit lookup dropped cause: %v", failure)
	}
	var staged *GitHubProjectCreateStageError
	if !errors.As(failure, &staged) || staged.Stage != "commit_lookup" || GitHubProjectCreatePublicError(failure) != ErrGitHubOutcomeUncertain {
		t.Fatalf("wrong stage/policy: %v", failure)
	}
	if repo.commitCount != 0 || paidQuota(t, db).Allocated != 1 {
		t.Fatal("failure changed reservation semantics")
	}
}

type githubCreateTypedCause struct{ message string }

func (e *githubCreateTypedCause) Error() string { return e.message }
