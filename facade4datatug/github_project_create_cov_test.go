// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
)

func TestGitHubSetupFilesDigest_Coverage(t *testing.T) {
	if got := githubSetupFilesDigest(nil); got != "" {
		t.Fatalf("expected empty string for nil files, got %q", got)
	}
	if got := githubSetupFilesDigest(map[string][]byte{"a": {1}}); got == "" {
		t.Fatal("expected non-empty digest for non-empty files")
	}
}

func TestCreateGitHubProject_PreflightAndValidationBranches(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := githubRepo()
	command := githubCommand()
	ctx := context.Background()

	// 1. s == nil
	if _, err := (*SharedProjectService)(nil).CreateGitHubProject(ctx, command, repo); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("expected ErrGitHubProjectInvalid for nil service, got %v", err)
	}

	// 2. s.paid == nil && s.business == nil
	sNoPaid := *service
	sNoPaid.paid = nil
	sNoPaid.business = nil
	if _, err := sNoPaid.CreateGitHubProject(ctx, command, repo); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("expected ErrGitHubProjectInvalid when no paid and no business, got %v", err)
	}

	// 3. s.ownerLinks == nil
	sNoLinks := *service
	sNoLinks.ownerLinks = nil
	if _, err := sNoLinks.CreateGitHubProject(ctx, command, repo); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("expected ErrGitHubProjectInvalid when ownerLinks is nil, got %v", err)
	}

	// 4. repo is nil
	if _, err := service.CreateGitHubProject(ctx, command, nil); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("expected ErrGitHubProjectInvalid when repo is nil, got %v", err)
	}

	// 5. command.Validate() != nil
	badCmd := command
	badCmd.ActorID = ""
	if _, err := service.CreateGitHubProject(ctx, badCmd, repo); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("expected ErrGitHubProjectInvalid when command invalid, got %v", err)
	}

	// 6. Scope mismatches
	scopeTests := []struct {
		name   string
		mutate func(r *fakeGitHubCreateRepo)
	}{
		{"actor mismatch", func(r *fakeGitHubCreateRepo) { r.scope.ActorID = "other-actor" }},
		{"permission not write", func(r *fakeGitHubCreateRepo) { r.scope.Permission = "read" }},
		{"repoID mismatch", func(r *fakeGitHubCreateRepo) { r.scope.RepositoryID = 9999 }},
		{"owner mismatch", func(r *fakeGitHubCreateRepo) { r.scope.Owner = "other-owner" }},
		{"name mismatch", func(r *fakeGitHubCreateRepo) { r.scope.Name = "other-name" }},
	}
	for _, tc := range scopeTests {
		t.Run(tc.name, func(t *testing.T) {
			r := githubRepo()
			tc.mutate(r)
			if _, err := service.CreateGitHubProject(ctx, command, r); !errors.Is(err, ErrSharedProjectUnauthorized) {
				t.Fatalf("expected ErrSharedProjectUnauthorized, got %v", err)
			}
		})
	}

	// 7. readErr != nil && !record.IsNotFound(readErr) (lines 121-122)
	dbErr := errors.New("storage failure reading operation")
	getFaultDB := &ghGetFaultDB{DB: db, err: dbErr}
	sFault := *service
	sFault.db = getFaultDB
	if _, err := sFault.CreateGitHubProject(ctx, command, repo); !errors.Is(err, dbErr) {
		t.Fatalf("expected dbErr, got %v", err)
	}

	// 8. repo.CurrentHead error when operation is NotFound (lines 126-127)
	rHeadErr := &ghCustomRepo{fakeGitHubCreateRepo: githubRepo(), currentHeadErr: errors.New("head failure")}
	if _, err := service.CreateGitHubProject(ctx, command, rHeadErr); err == nil {
		t.Fatal("expected error on repo.CurrentHead failure")
	}

	// 9. prior.ActorID != command.ActorID || prior.OperationID != command.OperationID (line 136)
	opRecord, op := models4datatug.NewGitHubProjectCreateOperationRecord(command.ActorID, command.OperationID)
	b := command.Source.Binding
	*op = models4datatug.GitHubProjectCreateOperation{
		Version: 1, ActorID: "mismatched-actor", OperationID: command.OperationID, SpaceID: command.SpaceID,
		ProjectID: "proj-1", RequestDigest: "digest", Binding: b, ExpectedHead: command.Source.ExpectedHead,
		TemplateID: command.Source.TemplateID, TemplateCommit: command.Source.TemplateCommit,
		Status: models4datatug.GitHubProjectInitializing, CreatedAt: sharedTestTime,
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, opRecord)
	})
	if _, err := service.CreateGitHubProject(ctx, command, repo); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on mismatched prior actor, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, opRecord.Key())
	})

	// 10. s.activation != nil and ctx is not ContextWithUser (lines 154-155)
	_, actService, _ := activatingPaidCreateFixture(t, const4contactus.SpaceMemberRoleOwner)
	if _, err := actService.CreateGitHubProject(context.Background(), command, repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized when ctx is not ContextWithUser, got %v", err)
	}
}

func TestCreateGitHubProject_SetupPRBranches(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	prRepo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	command := githubCommand()
	ctx := context.Background()

	validClone := &models4datatug.GitHubProjectCloneSource{
		Kind: "github-project", RepositoryID: 999, Owner: "o", Name: "n", Folder: "datatug", Branch: "b", Commit: createBaseHead, Tree: createBaseHead,
	}

	// 1. command.ReadSource fails during preflight (lines 170-172)
	cmdReadErr := command
	cmdReadErr.Source.Project = validClone
	cmdReadErr.Source.TemplateID = "github-project"
	cmdReadErr.Source.TemplateCommit = createBaseHead
	cmdReadErr.ReadSource = func(context.Context) (map[string][]byte, error) {
		return nil, errors.New("source read error")
	}
	if _, err := service.CreateGitHubProject(ctx, cmdReadErr, prRepo); err == nil {
		t.Fatal("expected error when ReadSource fails during preflight")
	}

	// 2. cloneFiles fails during preflight (lines 185-187)
	cmdClonePreflight := command
	cmdClonePreflight.OperationID = "op-clone-pre"
	cmdClonePreflight.Source.Binding.Folder = "folder-clone-pre"
	cmdClonePreflight.Source.Project = validClone
	cmdClonePreflight.Source.TemplateID = "github-project"
	cmdClonePreflight.Source.TemplateCommit = createBaseHead
	cmdClonePreflight.ReadSource = func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{"other.txt": []byte("hi")}, nil
	}
	if _, err := service.CreateGitHubProject(ctx, cmdClonePreflight, prRepo); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("expected ErrGitHubProjectInvalid on missing datatug-project.json in preflight, got %v", err)
	}

	// 3. size > MaxGitHubCloneBytes (lines 194-195)
	cmdBig := command
	cmdBig.OperationID = "op-big"
	cmdBig.Source.Binding.Folder = "folder-big"
	cmdBig.Source.Project = validClone
	cmdBig.Source.TemplateID = "github-project"
	cmdBig.Source.TemplateCommit = createBaseHead
	cmdBig.ReadSource = func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{
			"datatug-project.json": []byte(`{"id":"p","title":"t","access":"protected"}`),
			"huge.txt":             make([]byte, 601*1024),
		}, nil
	}
	if _, err := service.CreateGitHubProject(ctx, cmdBig, prRepo); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("expected ErrGitHubProjectInvalid for huge preflight, got %v", err)
	}

	// 4. CreateSetupPullRequest error (lines 214-215)
	cmdPR := command
	cmdPR.OperationID = "op-pr-err"
	cmdPR.Source.Binding.Folder = "folder-pr-err"
	rPRErr := &ghCustomPRRepo{fakeGitHubSetupPRRepo: &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}, createPRErr: errors.New("PR create failed")}
	if _, err := service.CreateGitHubProject(ctx, cmdPR, rPRErr); !errors.Is(err, ErrGitHubOutcomeUncertain) {
		t.Fatalf("expected ErrGitHubOutcomeUncertain, got %v", err)
	}

	// 5. setupPR invalid or repositoryID mismatch (lines 217-218)
	cmdPRBad := command
	cmdPRBad.OperationID = "op-pr-bad"
	cmdPRBad.Source.Binding.Folder = "folder-pr-bad"
	rPRBad := &ghCustomPRRepo{fakeGitHubSetupPRRepo: &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}, badSetupPR: true}
	if _, err := service.CreateGitHubProject(ctx, cmdPRBad, rPRBad); !errors.Is(err, ErrGitHubOutcomeUncertain) {
		t.Fatalf("expected ErrGitHubOutcomeUncertain, got %v", err)
	}

	// 6. markGitHubCreatePending error (lines 220-221)
	cmdPRMark := command
	cmdPRMark.OperationID = "op-pr-mark"
	cmdPRMark.Source.Binding.Folder = "folder-pr-mark"
	faultDB := ghMarkFaultDB{DB: db, err: errors.New("mark update fault")}
	sFault := *service
	sFault.db = faultDB
	if _, err := sFault.CreateGitHubProject(ctx, cmdPRMark, prRepo); !errors.Is(err, ErrGitHubOutcomeUncertain) {
		t.Fatalf("expected ErrGitHubOutcomeUncertain when mark fails, got %v", err)
	}
}

func TestCreateGitHubProject_CommitBranches(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	command := githubCommand()
	ctx := context.Background()

	validClone := &models4datatug.GitHubProjectCloneSource{
		Kind: "github-project", RepositoryID: 999, Owner: "o", Name: "n", Folder: "datatug", Branch: "b", Commit: createBaseHead, Tree: createBaseHead,
	}
	cmdCloneErr := command
	cmdCloneErr.OperationID = "op-clone-std-err"
	cmdCloneErr.Source.Binding.Folder = "folder-clone-std-err"
	cmdCloneErr.Source.Project = validClone
	cmdCloneErr.Source.TemplateID = "github-project"
	cmdCloneErr.Source.TemplateCommit = createBaseHead
	cmdCloneErr.ReadSource = func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{"other.txt": []byte("hi")}, nil
	}
	if _, err := service.CreateGitHubProject(ctx, cmdCloneErr, githubRepo()); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("expected ErrGitHubProjectInvalid when cloneFiles fails after reservation, got %v", err)
	}

	// 2. repo.FindCommitByMarker returns error (lines 226-227)
	cmd1 := command
	cmd1.OperationID = "op-find-err"
	cmd1.Source.Binding.Folder = "folder-find-err"
	rFindErr := &ghCustomRepo{fakeGitHubCreateRepo: githubRepo(), findErr: errors.New("find marker error")}
	if _, err := service.CreateGitHubProject(ctx, cmd1, rFindErr); !errors.Is(err, ErrGitHubOutcomeUncertain) {
		t.Fatalf("expected ErrGitHubOutcomeUncertain, got %v", err)
	}

	// 3. committedHead invalid or equal to ExpectedHead (lines 244-245)
	cmd2 := command
	cmd2.OperationID = "op-bad-head"
	cmd2.Source.Binding.Folder = "folder-bad-head"
	rBadHead := &ghCustomRepo{fakeGitHubCreateRepo: githubRepo(), createFilesCommitHead: cmd2.Source.ExpectedHead}
	if _, err := service.CreateGitHubProject(ctx, cmd2, rBadHead); !errors.Is(err, ErrGitHubOutcomeUncertain) {
		t.Fatalf("expected ErrGitHubOutcomeUncertain, got %v", err)
	}

	// 4. finishGitHubCreate fails (lines 247-248)
	cmd3 := command
	cmd3.OperationID = "op-finish-err"
	cmd3.Source.Binding.Folder = "folder-finish-err"
	finishErr := errors.New("finish update failure")
	sFault := *service
	sFault.db = ghFinishFaultDB{DB: db, err: finishErr}
	if _, err := sFault.CreateGitHubProject(ctx, cmd3, githubRepo()); !errors.Is(err, finishErr) {
		t.Fatalf("expected finishErr, got %v", err)
	}
}

func TestReserveGitHubCreate_ReplayAndConflictBranches(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	command := githubCommand()
	ctx := context.Background()

	// 1. s.ids returns invalid identifier (lines 291-292)
	sBadID := *service
	sBadID.ids = fakeIDGenerator{next: "../invalid-id"}
	repo := githubRepo()
	cmd1 := command
	cmd1.OperationID = "op-bad-id"
	cmd1.Source.Binding.Folder = "folder-bad-id"
	if _, err := sBadID.CreateGitHubProject(ctx, cmd1, repo); err == nil {
		t.Fatal("expected error on invalid generated ID")
	}

	// 2. paidAt is zero or before observedAt (lines 298-299)
	calls := 0
	sBadTime := *service
	sBadTime.now = func() time.Time {
		calls++
		if calls > 1 {
			return time.Time{}
		}
		return sharedTestTime
	}
	cmd2 := command
	cmd2.OperationID = "op-bad-time"
	cmd2.Source.Binding.Folder = "folder-bad-time"
	if _, err := sBadTime.CreateGitHubProject(ctx, cmd2, repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for zero time, got %v", err)
	}

	// 3. queryOperationRecord already exists (lines 320-321)
	cmd3 := command
	cmd3.OperationID = "op-query-conflict"
	cmd3.Source.Binding.Folder = "folder-query-conflict"
	qRec, qData := models4datatug.NewGitHubQueryOperationRecord(cmd3.ActorID, cmd3.OperationID)
	*qData = models4datatug.GitHubQueryOperation{
		Version: 1, ActorID: cmd3.ActorID, OperationID: cmd3.OperationID, RequestDigest: "digest",
		RepositoryID: 123, Folder: "f", Branch: "b", ExpectedHead: "head", QueryPath: "p",
		CreatedAt: sharedTestTime,
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, qRec)
	})
	if _, err := service.CreateGitHubProject(ctx, cmd3, repo); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict when query operation exists, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, qRec.Key())
	})

	// 4. locator already exists (lines 373-374)
	cmd4 := command
	cmd4.OperationID = "op-loc-conflict"
	cmd4.Source.Binding.Folder = "existing-folder"
	locRec, locData := models4datatug.NewGitHubProjectLocatorRecord(cmd4.Source.Binding.RepositoryID, cmd4.Source.Binding.Folder)
	*locData = models4datatug.GitHubProjectLocator{
		Version: 1, RepositoryID: cmd4.Source.Binding.RepositoryID, Folder: cmd4.Source.Binding.Folder,
		SpaceID: "other-space", ProjectID: "other-proj", Status: models4datatug.GitHubProjectReady,
		CreatedAt: sharedTestTime,
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, locRec)
	})
	if _, err := service.CreateGitHubProject(ctx, cmd4, repo); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict when locator exists, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, locRec.Key())
	})

	// 5. receipt already exists (lines 379-380)
	cmd5 := command
	cmd5.OperationID = "op-rec-conflict"
	cmd5.Source.Binding.Folder = "folder-rec-conflict"
	recRec, recData := models4datatug.NewSharedProjectCreateReceiptRecord(cmd5.SpaceID, cmd5.OperationID)
	digest5 := models4datatug.SharedProjectCreateDigest(cmd5.ActorID, cmd5.SpaceID, cmd5.OperationID, cmd5.Title)
	*recData = models4datatug.SharedProjectCreateReceipt{
		Version: 1, ActorID: cmd5.ActorID, SpaceID: cmd5.SpaceID, CommandID: cmd5.OperationID,
		Title: cmd5.Title, ProjectID: "proj-1", RequestDigest: digest5, CreatedAt: sharedTestTime,
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, recRec)
	})
	if _, err := service.CreateGitHubProject(ctx, cmd5, repo); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict when receipt exists, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, recRec.Key())
	})

	// 6. Business mode in reserveGitHubCreate (lines 309-313, 333-350, 388-390, 420-423, 436-438)
	access := validPaymentusBusinessAccess(sharedTestTime)
	access.Scope.SpaceID, access.PayerSpaceID = "space", "space"
	reader := &businessCurrentServiceReader{access: access}
	bizVerifier, err := NewBusinessProjectAccessVerifier(reader, BusinessProjectAccessPolicy{GrantVersion: "business-v1", Mode: contract4paymentus.ModeLive}, func() time.Time { return sharedTestTime })
	if err != nil {
		t.Fatal(err)
	}
	serviceBiz := *service
	serviceBiz.business = bizVerifier

	cmdBiz := command
	cmdBiz.OperationID = "op-biz-create"
	cmdBiz.Source.Binding.Folder = "folder-biz-create"
	cmdBiz.BillingIntent = BillingIntentSpaceBusiness
	repoBiz := githubRepo()
	resBiz, err := serviceBiz.CreateGitHubProject(ctx, cmdBiz, repoBiz)
	if err != nil {
		t.Fatalf("expected business github project create success, got %v", err)
	}
	// Replay in business mode (lines 333-350)
	resBiz2, err := serviceBiz.CreateGitHubProject(ctx, cmdBiz, repoBiz)
	if err != nil || resBiz2.SharedProjectID != resBiz.SharedProjectID {
		t.Fatalf("expected business github project replay success, got %v", err)
	}

	// 6b. Business replay with missing admission record (lines 339-340)
	admRec, _ := models4datatug.NewProjectAdmissionRecord(cmdBiz.SpaceID, resBiz.SharedProjectID)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, admRec.Key())
	})
	if _, err := serviceBiz.CreateGitHubProject(ctx, cmdBiz, repoBiz); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("expected ErrSharedProjectConflict when business admission missing on replay, got %v", err)
	}
}

func TestReserveGitHubCreate_ReplayMismatches(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	command := githubCommand()
	command.OperationID = "op-replay-mismatches"
	command.Source.Binding.Folder = "folder-replay-mismatches"
	repo := githubRepo()
	ctx := context.Background()

	res, err := service.CreateGitHubProject(ctx, command, repo)
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}

	// 1. op.Match mismatch (line 327)
	cmdMismatch := command
	cmdMismatch.Title = "Other Title"
	if _, err := service.CreateGitHubProject(ctx, cmdMismatch, repo); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on title mismatch, got %v", err)
	}

	// 2. receipt mismatch (line 349)
	rr, _ := models4datatug.NewSharedProjectCreateReceiptRecord(command.SpaceID, command.OperationID)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, rr.Key(), []update.Update{update.ByFieldPath([]string{"title"}, "tampered")})
	})
	if _, err := service.CreateGitHubProject(ctx, command, repo); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on receipt mismatch, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, rr.Key(), []update.Update{update.ByFieldPath([]string{"title"}, command.Title)})
	})

	// 3. project mismatch (line 353)
	pr, _ := models4datatug.NewSharedLinkedProjectRecord(command.SpaceID, res.SharedProjectID)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, pr.Key(), []update.Update{update.ByFieldPath([]string{"access"}, "public")})
	})
	if _, err := service.CreateGitHubProject(ctx, command, repo); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on project mismatch, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, pr.Key(), []update.Update{update.ByFieldPath([]string{"access"}, models4datatug.AccessProtected)})
	})

	// 4. locator mismatch (line 357)
	lr, _ := models4datatug.NewGitHubProjectLocatorRecord(command.Source.Binding.RepositoryID, command.Source.Binding.Folder)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, lr.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectInitializing)})
	})
	if _, err := service.CreateGitHubProject(ctx, command, repo); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on locator mismatch, got %v", err)
	}

	// 5. admission verifyReplay error (line 331)
	ar, _ := models4datatug.NewProjectAdmissionRecord(command.SpaceID, res.SharedProjectID)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, ar.Key(), []update.Update{update.ByFieldPath([]string{"product"}, "tampered")})
	})
	if _, err := service.CreateGitHubProject(ctx, command, repo); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("expected ErrSharedProjectConflict on admission replay mismatch, got %v", err)
	}
}

func TestMarkGitHubCreatePending_Coverage(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	command := githubCommand()
	ctx := context.Background()
	prRepo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}

	// Create pending PR project first
	cmd := command
	cmd.OperationID = "op-pending-cov"
	cmd.Source.Binding.Folder = "folder-pending-cov"
	res, err := service.CreateGitHubProject(ctx, cmd, prRepo)
	if err != nil {
		t.Fatalf("failed to create pending: %v", err)
	}
	binding := SharedProjectCreateBinding{
		ActorID: cmd.ActorID, SpaceID: cmd.SpaceID, CommandID: cmd.OperationID,
		RequestDigest: models4datatug.GitHubSharedProjectCreateDigest(cmd.ActorID, cmd.SpaceID, cmd.OperationID, cmd.Title, "personal-1", "live", "datatug", cmd.Source),
		PayerID:       "personal-1", Mode: "live", Product: "datatug",
	}

	setupPR := *res.SetupPR

	// 1. Idempotent replay: op.Status == PendingMerge && op.SetupPR == setupPR (lines 463-466)
	if err := service.markGitHubCreatePending(ctx, cmd, binding, res.SharedProjectID, setupPR, map[string][]byte{"file.txt": []byte("hi")}); err != nil {
		t.Fatalf("expected idempotent mark success, got %v", err)
	}

	// 2. setupDigest == "" (line 477)
	// Mutate op, project, locator to Initializing
	opRec, _ := models4datatug.NewGitHubProjectCreateOperationRecord(cmd.ActorID, cmd.OperationID)
	projRec, _ := models4datatug.NewSharedLinkedProjectRecord(cmd.SpaceID, res.SharedProjectID)
	locRec, _ := models4datatug.NewGitHubProjectLocatorRecord(cmd.Source.Binding.RepositoryID, cmd.Source.Binding.Folder)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_ = tx.Update(txCtx, opRec.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectInitializing)})
		_ = tx.Update(txCtx, projRec.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectInitializing)})
		return tx.Update(txCtx, locRec.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectInitializing)})
	})
	if err := service.markGitHubCreatePending(ctx, cmd, binding, res.SharedProjectID, setupPR, nil); err == nil {
		t.Fatal("expected error on empty setup files")
	}

	// 3. len(serialized) > MaxGitHubSetupOperationBytes (line 473)
	hugeFiles := map[string][]byte{"huge.txt": make([]byte, 800*1024)}
	if err := service.markGitHubCreatePending(ctx, cmd, binding, res.SharedProjectID, setupPR, hugeFiles); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("expected ErrGitHubProjectInvalid on huge setup files, got %v", err)
	}

	// 4. op mismatch during mark (line 452)
	badBinding := binding
	badBinding.RequestDigest = "mismatched-digest"
	if err := service.markGitHubCreatePending(ctx, cmd, badBinding, res.SharedProjectID, setupPR, map[string][]byte{"file.txt": []byte("hi")}); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on op mismatch, got %v", err)
	}

	// 5. project mismatch during mark (line 456)
	var savedProj models4datatug.SharedLinkedProject
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_ = tx.Get(txCtx, projRec)
		savedProj = *projRec.Data().(*models4datatug.SharedLinkedProject)
		return tx.Delete(txCtx, projRec.Key())
	})
	if err := service.markGitHubCreatePending(ctx, cmd, binding, res.SharedProjectID, setupPR, map[string][]byte{"file.txt": []byte("hi")}); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on project not found, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, p := models4datatug.NewSharedLinkedProjectRecord(cmd.SpaceID, res.SharedProjectID)
		*p = savedProj
		return tx.Set(txCtx, r)
	})

	// 6. locator mismatch during mark (line 460)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, locRec.Key())
	})
	if err := service.markGitHubCreatePending(ctx, cmd, binding, res.SharedProjectID, setupPR, map[string][]byte{"file.txt": []byte("hi")}); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on locator not found, got %v", err)
	}
}

func TestFinishGitHubCreate_Coverage(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	command := githubCommand()
	ctx := context.Background()

	// 1. op.Status == GitHubProjectReady with matching head (lines 516-520)
	cmd := command
	cmd.OperationID = "op-ready-match"
	cmd.Source.Binding.Folder = "folder-ready-match"
	repo := githubRepo()
	res, err := service.CreateGitHubProject(ctx, cmd, repo)
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	binding := SharedProjectCreateBinding{
		ActorID: cmd.ActorID, SpaceID: cmd.SpaceID, CommandID: cmd.OperationID,
		RequestDigest: models4datatug.GitHubSharedProjectCreateDigest(cmd.ActorID, cmd.SpaceID, cmd.OperationID, cmd.Title, "personal-1", "live", "datatug", cmd.Source),
		PayerID:       "personal-1", Mode: "live", Product: "datatug",
	}
	if err := service.finishGitHubCreate(ctx, cmd, binding, res.SharedProjectID, res.BranchHead); err != nil {
		t.Fatalf("expected finishGitHubCreate idempotent success, got %v", err)
	}

	// 2. op.Status == GitHubProjectReady with mismatched head (lines 517-519)
	if err := service.finishGitHubCreate(ctx, cmd, binding, res.SharedProjectID, "other-sha"); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict for mismatched ready head, got %v", err)
	}

	// 3. op mismatch finalizing (line 495)
	badBinding := binding
	badBinding.RequestDigest = "mismatched-digest"
	if err := service.finishGitHubCreate(ctx, cmd, badBinding, res.SharedProjectID, res.BranchHead); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on op mismatch, got %v", err)
	}

	// 4. project mismatch finalizing (line 499)
	projRec, _ := models4datatug.NewSharedLinkedProjectRecord(cmd.SpaceID, res.SharedProjectID)
	var savedFinishProj models4datatug.SharedLinkedProject
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_ = tx.Get(txCtx, projRec)
		savedFinishProj = *projRec.Data().(*models4datatug.SharedLinkedProject)
		return tx.Delete(txCtx, projRec.Key())
	})
	if err := service.finishGitHubCreate(ctx, cmd, binding, res.SharedProjectID, res.BranchHead); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on project delete, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, p := models4datatug.NewSharedLinkedProjectRecord(cmd.SpaceID, res.SharedProjectID)
		*p = savedFinishProj
		return tx.Set(txCtx, r)
	})

	// 5. locator mismatch finalizing (line 503)
	locRec, _ := models4datatug.NewGitHubProjectLocatorRecord(cmd.Source.Binding.RepositoryID, cmd.Source.Binding.Folder)
	var savedFinishLoc models4datatug.GitHubProjectLocator
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_ = tx.Get(txCtx, locRec)
		savedFinishLoc = *locRec.Data().(*models4datatug.GitHubProjectLocator)
		return tx.Delete(txCtx, locRec.Key())
	})
	if err := service.finishGitHubCreate(ctx, cmd, binding, res.SharedProjectID, res.BranchHead); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on locator delete, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, l := models4datatug.NewGitHubProjectLocatorRecord(cmd.Source.Binding.RepositoryID, cmd.Source.Binding.Folder)
		*l = savedFinishLoc
		return tx.Set(txCtx, r)
	})

	// 6. receipt mismatch finalizing (line 507)
	recRec, _ := models4datatug.NewSharedProjectCreateReceiptRecord(cmd.SpaceID, cmd.OperationID)
	var savedFinishRec models4datatug.SharedProjectCreateReceipt
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_ = tx.Get(txCtx, recRec)
		savedFinishRec = *recRec.Data().(*models4datatug.SharedProjectCreateReceipt)
		return tx.Delete(txCtx, recRec.Key())
	})
	if err := service.finishGitHubCreate(ctx, cmd, binding, res.SharedProjectID, res.BranchHead); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on receipt delete, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, rc := models4datatug.NewSharedProjectCreateReceiptRecord(cmd.SpaceID, cmd.OperationID)
		*rc = savedFinishRec
		return tx.Set(txCtx, r)
	})

	// 7. admission mismatch finalizing (line 511)
	admRec, _ := models4datatug.NewProjectAdmissionRecord(cmd.SpaceID, res.SharedProjectID)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, admRec.Key())
	})
	if err := service.finishGitHubCreate(ctx, cmd, binding, res.SharedProjectID, res.BranchHead); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on admission delete, got %v", err)
	}
}

type ghGetFaultDB struct {
	dal.DB
	err error
}

func (db *ghGetFaultDB) Get(ctx context.Context, r record.Record) error {
	if r != nil && r.Key() != nil && r.Key().Collection() == models4datatug.GitHubProjectCreateOperationsCollection {
		return db.err
	}
	return db.DB.Get(ctx, r)
}

type ghCustomRepo struct {
	*fakeGitHubCreateRepo
	currentHeadErr        error
	findErr               error
	createFilesCommitHead string
}

func (r *ghCustomRepo) CurrentHead(ctx context.Context, branch string) (string, error) {
	if r.currentHeadErr != nil {
		return "", r.currentHeadErr
	}
	return r.fakeGitHubCreateRepo.CurrentHead(ctx, branch)
}

func (r *ghCustomRepo) FindCommitByMarker(ctx context.Context, branch, head, marker string, files map[string][]byte) (string, error) {
	if r.findErr != nil {
		return "", r.findErr
	}
	return r.fakeGitHubCreateRepo.FindCommitByMarker(ctx, branch, head, marker, files)
}

func (r *ghCustomRepo) CreateFilesCommit(ctx context.Context, branch, head, message string, files map[string][]byte) (string, error) {
	if r.createFilesCommitHead != "" {
		return r.createFilesCommitHead, nil
	}
	return r.fakeGitHubCreateRepo.CreateFilesCommit(ctx, branch, head, message, files)
}

type ghCustomPRRepo struct {
	*fakeGitHubSetupPRRepo
	createPRErr error
	badSetupPR  bool
}

func (r *ghCustomPRRepo) CreateSetupPullRequest(ctx context.Context, scope GitHubCreateRepositoryScope, branch, head, operationID, marker string, ci bool, files map[string][]byte) (models4datatug.GitHubProjectSetupPR, map[string][]byte, error) {
	if r.createPRErr != nil {
		return models4datatug.GitHubProjectSetupPR{}, nil, r.createPRErr
	}
	pr, files, err := r.fakeGitHubSetupPRRepo.CreateSetupPullRequest(ctx, scope, branch, head, operationID, marker, ci, files)
	if r.badSetupPR {
		pr.RepositoryID = 999999
	}
	return pr, files, err
}

type ghMarkFaultDB struct {
	dal.DB
	err error
}

func (db ghMarkFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, ghMarkFaultTx{ReadwriteTransaction: tx, err: db.err})
	}, options...)
}

type ghMarkFaultTx struct {
	dal.ReadwriteTransaction
	err error
}

func (tx ghMarkFaultTx) Update(ctx context.Context, key *record.Key, values []update.Update, preconditions ...dal.Precondition) error {
	if key != nil && key.Collection() == models4datatug.GitHubProjectCreateOperationsCollection {
		return tx.err
	}
	return tx.ReadwriteTransaction.Update(ctx, key, values, preconditions...)
}

type ghFinishFaultDB struct {
	dal.DB
	err error
}

func (db ghFinishFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, ghFinishFaultTx{ReadwriteTransaction: tx, err: db.err})
	}, options...)
}

type ghFinishFaultTx struct {
	dal.ReadwriteTransaction
	err error
}

func (tx ghFinishFaultTx) Update(ctx context.Context, key *record.Key, values []update.Update, preconditions ...dal.Precondition) error {
	if key != nil && key.Collection() == models4datatug.GitHubProjectCreateOperationsCollection {
		return tx.err
	}
	return tx.ReadwriteTransaction.Update(ctx, key, values, preconditions...)
}

type ghHookDB struct {
	dal.DB
	onGet    func(key *record.Key) error
	onInsert func(key *record.Key) error
	onUpdate func(key *record.Key) error
}

func (db ghHookDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(txCtx, ghHookTx{ReadwriteTransaction: tx, hook: db})
	}, options...)
}

type ghHookTx struct {
	dal.ReadwriteTransaction
	hook ghHookDB
}

func (tx ghHookTx) Get(ctx context.Context, r record.Record) error {
	if tx.hook.onGet != nil && r != nil && r.Key() != nil {
		if err := tx.hook.onGet(r.Key()); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx ghHookTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	if tx.hook.onInsert != nil && r != nil && r.Key() != nil {
		if err := tx.hook.onInsert(r.Key()); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, options...)
}

func (tx ghHookTx) Update(ctx context.Context, key *record.Key, values []update.Update, preconditions ...dal.Precondition) error {
	if tx.hook.onUpdate != nil && key != nil {
		if err := tx.hook.onUpdate(key); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Update(ctx, key, values, preconditions...)
}

func TestGitHubProjectCreate_RemainingBranches(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	command := githubCommand()
	repo := githubRepo()
	ctx := context.Background()

	// 1. applyExplicitCreateActivation failure on replay (line 360) and fresh create (line 425)
	_, sAct, userCtx := activatingPaidCreateFixture(t, const4contactus.SpaceMemberRoleOwner)
	cmdAct := command
	cmdAct.OperationID = "op-act-test"
	cmdAct.Source.Binding.Folder = "folder-act-test"
	if _, err := sAct.CreateGitHubProject(userCtx, cmdAct, repo); err != nil {
		t.Fatalf("successful create failed: %v", err)
	}
	// Replay with activator failure (line 360)
	sAct.activation.activator = &transactionalActivatorProbe{plan: errorActivationProbe{err: errors.New("act error")}}
	if _, err := sAct.CreateGitHubProject(userCtx, cmdAct, repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on replay activation fail, got %v", err)
	}
	// Fresh create with activator failure (line 425)
	_, sActFresh, userCtxFresh := activatingPaidCreateFixture(t, const4contactus.SpaceMemberRoleOwner)
	sActFresh.activation.activator = &transactionalActivatorProbe{plan: errorActivationProbe{err: errors.New("act error")}}
	cmdActNew := command
	cmdActNew.OperationID = "op-act-new"
	cmdActNew.Source.Binding.Folder = "folder-act-new"
	if _, err := sActFresh.CreateGitHubProject(userCtxFresh, cmdActNew, githubRepo()); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on new create activation fail, got %v", err)
	}

	// 2. locator tx.Get error (line 376)
	cmdLocErr := command
	cmdLocErr.OperationID = "op-loc-err"
	cmdLocErr.Source.Binding.Folder = "folder-loc-err"
	sLocErr := *service
	sLocErr.db = ghHookDB{DB: db, onGet: func(k *record.Key) error {
		if k.Collection() == "datatugGithubProjectLocators" {
			return errors.New("locator get err")
		}
		return nil
	}}
	if _, err := sLocErr.CreateGitHubProject(ctx, cmdLocErr, githubRepo()); err == nil {
		t.Fatal("expected error on locator get failure")
	}

	// 3. receipt tx.Get error (line 382)
	cmdRecErr := command
	cmdRecErr.OperationID = "op-rec-err"
	cmdRecErr.Source.Binding.Folder = "folder-rec-err"
	sRecErr := *service
	sRecErr.db = ghHookDB{DB: db, onGet: func(k *record.Key) error {
		if k.Collection() == "projectCreates" {
			return errors.New("receipt get err")
		}
		return nil
	}}
	if _, err := sRecErr.CreateGitHubProject(ctx, cmdRecErr, githubRepo()); err == nil {
		t.Fatal("expected error on receipt get failure")
	}

	// 4. admission.readNewAllocation error (line 386)
	cmdAdmErr := command
	cmdAdmErr.OperationID = "op-adm-err"
	cmdAdmErr.Source.Binding.Folder = "folder-adm-err"
	sAdmErr := *service
	sAdmErr.db = ghHookDB{DB: db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.ProjectAdmissionCollection {
			return errors.New("admission get err")
		}
		return nil
	}}
	if _, err := sAdmErr.CreateGitHubProject(ctx, cmdAdmErr, githubRepo()); err == nil {
		t.Fatal("expected error on admission get failure")
	}

	// 5. prepareProjectOwnerLink error (line 393) - owner contact not found
	sNoContact := *service
	sNoContact.db = ghHookDB{DB: db, onGet: func(k *record.Key) error {
		if k.Collection() == "contacts" {
			return errors.New("contact get err")
		}
		return nil
	}}
	cmdNoContact := command
	cmdNoContact.OperationID = "op-no-contact"
	cmdNoContact.Source.Binding.Folder = "folder-no-contact"
	if _, err := sNoContact.CreateGitHubProject(ctx, cmdNoContact, githubRepo()); err == nil {
		t.Fatal("expected error on contact read failure")
	}

	// 6. tx.Insert error on projectRecord (line 429)
	sInsErr := *service
	sInsErr.db = ghHookDB{DB: db, onInsert: func(k *record.Key) error {
		if k.Collection() == "projects" {
			return errors.New("project insert err")
		}
		return nil
	}}
	cmdInsErr := command
	cmdInsErr.OperationID = "op-ins-err"
	cmdInsErr.Source.Binding.Folder = "folder-ins-err"
	if _, err := sInsErr.CreateGitHubProject(ctx, cmdInsErr, githubRepo()); err == nil {
		t.Fatal("expected error on insert failure")
	}

	// 7. admission.writeAllocation error (line 434)
	sWriteAdmErr := *service
	sWriteAdmErr.db = ghHookDB{DB: db, onInsert: func(k *record.Key) error {
		if k.Collection() == models4datatug.ProjectAdmissionCollection {
			return errors.New("admission write err")
		}
		return nil
	}}
	cmdWriteAdmErr := command
	cmdWriteAdmErr.OperationID = "op-write-adm-err"
	cmdWriteAdmErr.Source.Binding.Folder = "folder-write-adm-err"
	if _, err := sWriteAdmErr.CreateGitHubProject(ctx, cmdWriteAdmErr, githubRepo()); err == nil {
		t.Fatal("expected error on write admission failure")
	}

	// 8. ownerPlan.writeContact error (line 440)
	sWriteContactErr := *service
	sWriteContactErr.db = ghHookDB{DB: db, onUpdate: func(k *record.Key) error {
		if k.Collection() == "contacts" {
			return errors.New("contact update err")
		}
		return nil
	}}
	cmdWriteContactErr := command
	cmdWriteContactErr.OperationID = "op-write-contact-err"
	cmdWriteContactErr.Source.Binding.Folder = "folder-write-contact-err"
	if _, err := sWriteContactErr.CreateGitHubProject(ctx, cmdWriteContactErr, githubRepo()); err == nil {
		t.Fatal("expected error on write contact failure")
	}

	// 9. Business mode: readNewBusinessProjectAllocation error (line 389), verifyBusinessProjectAccessAt error (line 421), writeBusinessProjectAdmission error (line 437)
	access := validPaymentusBusinessAccess(sharedTestTime)
	access.Scope.SpaceID, access.PayerSpaceID = "space", "space"
	reader := &businessCurrentServiceReader{access: access}
	bizVerifier, err := NewBusinessProjectAccessVerifier(reader, BusinessProjectAccessPolicy{GrantVersion: "business-v1", Mode: contract4paymentus.ModeLive}, func() time.Time { return sharedTestTime })
	if err != nil {
		t.Fatal(err)
	}
	serviceBiz := *service
	serviceBiz.business = bizVerifier

	// 9a. readNewBusinessProjectAllocation error (line 389)
	sBizReadErr := serviceBiz
	sBizReadErr.db = ghHookDB{DB: db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.ProjectAdmissionCollection {
			return errors.New("biz admission get err")
		}
		return nil
	}}
	cmdBizRead := command
	cmdBizRead.OperationID = "op-biz-read-err"
	cmdBizRead.Source.Binding.Folder = "folder-biz-read-err"
	cmdBizRead.BillingIntent = BillingIntentSpaceBusiness
	if _, err := sBizReadErr.CreateGitHubProject(ctx, cmdBizRead, githubRepo()); err == nil {
		t.Fatal("expected error on business read allocation failure")
	}

	// 9b. verifyBusinessProjectAccessAt error (line 421)
	sBizTimeErr := serviceBiz
	callsBizTime := 0
	sBizTimeErr.now = func() time.Time {
		callsBizTime++
		if callsBizTime > 1 {
			return sharedTestTime.Add(365 * 24 * time.Hour) // expired
		}
		return sharedTestTime
	}
	cmdBizTime := command
	cmdBizTime.OperationID = "op-biz-time-err"
	cmdBizTime.Source.Binding.Folder = "folder-biz-time-err"
	cmdBizTime.BillingIntent = BillingIntentSpaceBusiness
	if _, err := sBizTimeErr.CreateGitHubProject(ctx, cmdBizTime, githubRepo()); !errors.Is(err, ErrBusinessServiceEnded) {
		t.Fatalf("expected ErrBusinessServiceEnded on expired business time, got %v", err)
	}

	// 9c. writeBusinessProjectAdmission error (line 437)
	sBizWriteErr := serviceBiz
	sBizWriteErr.db = ghHookDB{DB: db, onInsert: func(k *record.Key) error {
		if k.Collection() == models4datatug.ProjectAdmissionCollection {
			return errors.New("biz admission insert err")
		}
		return nil
	}}
	cmdBizWrite := command
	cmdBizWrite.OperationID = "op-biz-write-err"
	cmdBizWrite.Source.Binding.Folder = "folder-biz-write-err"
	cmdBizWrite.BillingIntent = BillingIntentSpaceBusiness
	if _, err := sBizWriteErr.CreateGitHubProject(ctx, cmdBizWrite, githubRepo()); err == nil {
		t.Fatal("expected error on business write admission failure")
	}

	// 10. opRecord tx.Get error (line 317)
	sOpGetErr := *service
	sOpGetErr.db = ghHookDB{DB: db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.GitHubProjectCreateOperationsCollection {
			return errors.New("op get fault")
		}
		return nil
	}}
	cmdOpGet := command
	cmdOpGet.OperationID = "op-get-fault"
	cmdOpGet.Source.Binding.Folder = "folder-op-get-fault"
	if _, err := sOpGetErr.CreateGitHubProject(ctx, cmdOpGet, githubRepo()); err == nil {
		t.Fatal("expected error on op get failure")
	}

	// 11. queryOperationRecord tx.Get error (line 323)
	sQueryGetErr := *service
	sQueryGetErr.db = ghHookDB{DB: db, onGet: func(k *record.Key) error {
		if k.Collection() == "datatugGithubQueryOperations" {
			return errors.New("query op get fault")
		}
		return nil
	}}
	cmdQueryGet := command
	cmdQueryGet.OperationID = "op-query-get-fault"
	cmdQueryGet.Source.Binding.Folder = "folder-query-get-fault"
	if _, err := sQueryGetErr.CreateGitHubProject(ctx, cmdQueryGet, githubRepo()); err == nil {
		t.Fatal("expected error on query op get failure")
	}

	// Create a successful business project for replay tests
	cmdBizSuccess := command
	cmdBizSuccess.OperationID = "op-biz-success"
	cmdBizSuccess.Source.Binding.Folder = "folder-biz-success"
	cmdBizSuccess.BillingIntent = BillingIntentSpaceBusiness
	if _, err := serviceBiz.CreateGitHubProject(ctx, cmdBizSuccess, githubRepo()); err != nil {
		t.Fatalf("failed to create business project: %v", err)
	}

	// 12. opRecord.Exists() replay mismatch: ExpectedHead mismatch (line 327)
	digestBiz := models4datatug.GitHubSharedProjectCreateDigest(cmdBizSuccess.ActorID, cmdBizSuccess.SpaceID, cmdBizSuccess.OperationID, cmdBizSuccess.Title, cmdBizSuccess.SpaceID, "live", BusinessProjectProductID, cmdBizSuccess.Source)
	bizBinding := SharedProjectCreateBinding{
		ActorID: cmdBizSuccess.ActorID, SpaceID: cmdBizSuccess.SpaceID, CommandID: cmdBizSuccess.OperationID,
		RequestDigest: digestBiz, PayerID: cmdBizSuccess.SpaceID, Mode: "live", Product: BusinessProjectProductID,
	}
	prep, obsAt, _, err := serviceBiz.prepareCreateAuthority(ctx, bizBinding)
	if err != nil {
		t.Fatal(err)
	}
	cmdReplayMismatch := cmdBizSuccess
	cmdReplayMismatch.Source.ExpectedHead = "0123456789012345678901234567890123456789"
	if _, err := serviceBiz.reserveGitHubCreate(ctx, nil, cmdReplayMismatch, bizBinding, prep, obsAt); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on expected head replay mismatch in reserve, got %v", err)
	}

	// 13. business replay closure get error (line 340)
	admGets := 0
	sBizAdmClosure := serviceBiz
	sBizAdmClosure.db = ghHookDB{DB: db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.ProjectAdmissionCollection {
			admGets++
			if admGets == 2 {
				return errors.New("closure admission get fault")
			}
		}
		return nil
	}}
	if _, err := sBizAdmClosure.CreateGitHubProject(ctx, cmdBizSuccess, githubRepo()); err == nil {
		t.Fatal("expected error on closure admission get failure")
	}
}

func TestMarkGitHubCreatePending_RemainingBranches(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	command := githubCommand()
	ctx := context.Background()
	prRepo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}

	cmd := command
	cmd.OperationID = "op-pending-rem"
	cmd.Source.Binding.Folder = "folder-pending-rem"
	res, err := service.CreateGitHubProject(ctx, cmd, prRepo)
	if err != nil {
		t.Fatalf("failed to create pending: %v", err)
	}
	binding := SharedProjectCreateBinding{
		ActorID: cmd.ActorID, SpaceID: cmd.SpaceID, CommandID: cmd.OperationID,
		RequestDigest: models4datatug.GitHubSharedProjectCreateDigest(cmd.ActorID, cmd.SpaceID, cmd.OperationID, cmd.Title, "personal-1", "live", "datatug", cmd.Source),
		PayerID:       "personal-1", Mode: "live", Product: "datatug",
	}
	setupPR := *res.SetupPR

	// 1. op.Status == PendingMerge replay mismatch (line 464)
	locRec, _ := models4datatug.NewGitHubProjectLocatorRecord(cmd.Source.Binding.RepositoryID, cmd.Source.Binding.Folder)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, locRec.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectInitializing)})
	})
	if err := service.markGitHubCreatePending(ctx, cmd, binding, res.SharedProjectID, setupPR, map[string][]byte{"f": {1}}); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on pending replay locator mismatch, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, locRec.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectPendingMerge)})
	})

	// 2. op.Status == Initializing but setupPR.Validate() != nil (line 470)
	opRec, _ := models4datatug.NewGitHubProjectCreateOperationRecord(cmd.ActorID, cmd.OperationID)
	projRec, _ := models4datatug.NewSharedLinkedProjectRecord(cmd.SpaceID, res.SharedProjectID)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_ = tx.Update(txCtx, opRec.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectInitializing)})
		_ = tx.Update(txCtx, projRec.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectInitializing)})
		return tx.Update(txCtx, locRec.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectInitializing)})
	})
	if err := service.markGitHubCreatePending(ctx, cmd, binding, res.SharedProjectID, models4datatug.GitHubProjectSetupPR{}, map[string][]byte{"f": {1}}); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on invalid setupPR, got %v", err)
	}

	// 3. tx.Update fails on projectRecord (line 485)
	sHook := *service
	sHook.db = ghHookDB{DB: db, onUpdate: func(k *record.Key) error {
		if k.Collection() == "projects" {
			return errors.New("project update err")
		}
		return nil
	}}
	if err := sHook.markGitHubCreatePending(ctx, cmd, binding, res.SharedProjectID, setupPR, map[string][]byte{"f": {1}}); err == nil {
		t.Fatal("expected error on project update failure")
	}
}

func TestFinishGitHubCreate_RemainingBranches(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	command := githubCommand()
	ctx := context.Background()

	cmd := command
	cmd.OperationID = "op-finish-rem"
	cmd.Source.Binding.Folder = "folder-finish-rem"
	res, err := service.CreateGitHubProject(ctx, cmd, githubRepo())
	if err != nil {
		t.Fatalf("failed to create project: %v", err)
	}
	binding := SharedProjectCreateBinding{
		ActorID: cmd.ActorID, SpaceID: cmd.SpaceID, CommandID: cmd.OperationID,
		RequestDigest: models4datatug.GitHubSharedProjectCreateDigest(cmd.ActorID, cmd.SpaceID, cmd.OperationID, cmd.Title, "personal-1", "live", "datatug", cmd.Source),
		PayerID:       "personal-1", Mode: "live", Product: "datatug",
	}

	// 1. readProjectIndex error (line 516)
	sIdxErr := *service
	sIdxErr.db = ghHookDB{DB: db, onGet: func(k *record.Key) error {
		if k.Collection() == models4datatug.UserExtCollection {
			return errors.New("user index get err")
		}
		return nil
	}}
	if err := sIdxErr.finishGitHubCreate(ctx, cmd, binding, res.SharedProjectID, res.BranchHead); err == nil {
		t.Fatal("expected error on index get failure")
	}

	// 2. !stateMatches (line 526)
	opRec, _ := models4datatug.NewGitHubProjectCreateOperationRecord(cmd.ActorID, cmd.OperationID)
	projRec, _ := models4datatug.NewSharedLinkedProjectRecord(cmd.SpaceID, res.SharedProjectID)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_ = tx.Update(txCtx, opRec.Key(), []update.Update{
			update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectInitializing),
			update.ByFieldPath([]string{"committedHead"}, ""),
		})
		return tx.Update(txCtx, projRec.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectPendingMerge)})
	})
	if err := service.finishGitHubCreate(ctx, cmd, binding, res.SharedProjectID, res.BranchHead); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("expected ErrGitHubProjectConflict on state mismatch, got %v", err)
	}
	// Restore project status to Initializing so we can test updates
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		locRec, _ := models4datatug.NewGitHubProjectLocatorRecord(cmd.Source.Binding.RepositoryID, cmd.Source.Binding.Folder)
		_ = tx.Update(txCtx, projRec.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectInitializing)})
		return tx.Update(txCtx, locRec.Key(), []update.Update{update.ByFieldPath([]string{"status"}, models4datatug.GitHubProjectInitializing)})
	})

	// 3. tx.Update error on opRecord (line 532)
	sOpUpErr := *service
	sOpUpErr.db = ghHookDB{DB: db, onUpdate: func(k *record.Key) error {
		if k.Collection() == models4datatug.GitHubProjectCreateOperationsCollection {
			return errors.New("op update err")
		}
		return nil
	}}
	if err := sOpUpErr.finishGitHubCreate(ctx, cmd, binding, res.SharedProjectID, res.BranchHead); err == nil {
		t.Fatal("expected error on op update failure")
	}

	// 4. tx.Update error on projectRecord (line 535)
	sProjUpErr := *service
	sProjUpErr.db = ghHookDB{DB: db, onUpdate: func(k *record.Key) error {
		if k.Collection() == "projects" {
			return errors.New("proj update err")
		}
		return nil
	}}
	if err := sProjUpErr.finishGitHubCreate(ctx, cmd, binding, res.SharedProjectID, res.BranchHead); err == nil {
		t.Fatal("expected error on project update failure")
	}

	// 5. tx.Update error on locatorRecord (line 538)
	sLocUpErr := *service
	sLocUpErr.db = ghHookDB{DB: db, onUpdate: func(k *record.Key) error {
		if k.Collection() == "datatugGithubProjectLocators" {
			return errors.New("locator update err")
		}
		return nil
	}}
	if err := sLocUpErr.finishGitHubCreate(ctx, cmd, binding, res.SharedProjectID, res.BranchHead); err == nil {
		t.Fatal("expected error on locator update failure")
	}
}
