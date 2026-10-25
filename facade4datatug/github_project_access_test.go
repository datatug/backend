package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
)

func TestSharedProjectService_GitHubProjectAccess_ValidationAndErrors(t *testing.T) {
	ctx := context.Background()
	db, service, _ := paidCreateFixture(t)
	repo := githubRepo()
	command := githubCommand()
	result, err := service.CreateGitHubProject(ctx, command, repo)
	if err != nil {
		t.Fatal(err)
	}

	// 1. ResolveGitHubProject parameter validation
	var nilService *SharedProjectService
	if _, err := nilService.ResolveGitHubProject(ctx, "actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable for nil service, got %v", err)
	}
	if _, err := service.ResolveGitHubProject(ctx, "", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable for empty actorID, got %v", err)
	}
	if _, err := service.ResolveGitHubProject(ctx, "actor", 0, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable for repositoryID < 1, got %v", err)
	}
	svcNoDb := &SharedProjectService{}
	if _, err := svcNoDb.ResolveGitHubProject(ctx, "actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable for empty db, got %v", err)
	}

	// 2. AuthorizeGitHubProjectWrite unavailable guards
	svcNoNow := *service
	svcNoNow.now = nil
	if _, err := svcNoNow.AuthorizeGitHubProjectWrite(ctx, "actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable for nil now, got %v", err)
	}
	svcNoPaid := *service
	svcNoPaid.paid = nil
	svcNoPaid.business = nil
	if _, err := svcNoPaid.AuthorizeGitHubProjectWrite(ctx, "actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable for nil paid and business, got %v", err)
	}

	// 3. ResolveGitHubProject: locator read error (non NotFound)
	mockDB := mockTxDB{DB: db, getErr: errors.New("read error")}
	svcMock := *service
	svcMock.db = mockDB
	if _, err := svcMock.ResolveGitHubProject(ctx, "actor", 123, "owner", "repo", "datatug"); err == nil || !errors.Is(err, mockDB.getErr) {
		t.Fatalf("expected getErr, got %v", err)
	}

	// 4. ResolveGitHubProject: locator not ready
	locatorRecord, _ := models4datatug.NewGitHubProjectLocatorRecord(123, "datatug")
	paidUpdate(t, db, locatorRecord.Key(), "status", "pending")
	if _, err := service.ResolveGitHubProject(ctx, "actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for locator not ready, got %v", err)
	}
	paidUpdate(t, db, locatorRecord.Key(), "status", models4datatug.GitHubProjectReady)

	// 5. ResolveGitHubProject: project record missing
	projRecord, proj := models4datatug.NewSharedLinkedProjectRecord(result.SpaceID, result.SharedProjectID)
	projKey := projRecord.Key()
	// Read full record to restore later
	if err := db.Get(ctx, projRecord); err != nil {
		t.Fatal(err)
	}
	savedProj := *proj
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, projKey)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ResolveGitHubProject(ctx, "actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for missing project, got %v", err)
	}
	// Restore projectRecord
	*proj = savedProj
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, projRecord)
	}); err != nil {
		t.Fatal(err)
	}

	// 6. ResolveGitHubProject: mismatched owner/name/storage
	if _, err := service.ResolveGitHubProject(ctx, "actor", 123, "wrong-owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for wrong owner, got %v", err)
	}

	// 7. AuthorizeGitHubProjectWrite: project read error in 2nd tx (line 46)
	txCount1 := 0
	mockDBTx1 := mockTxDB{DB: db, roTxCount: &txCount1, nthROTxFailGet: map[int]int{2: 1}}
	svcTx1 := *service
	svcTx1.db = mockDBTx1
	if _, err := svcTx1.AuthorizeGitHubProjectWrite(ctx, "actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for project read error in write check, got %v", err)
	}

	// 8. AuthorizeGitHubProjectWrite: admission read error in 2nd tx (line 51)
	txCount2 := 0
	mockDBTx2 := mockTxDB{DB: db, roTxCount: &txCount2, nthROTxFailGet: map[int]int{2: 2}}
	svcTx2 := *service
	svcTx2.db = mockDBTx2
	if _, err := svcTx2.AuthorizeGitHubProjectWrite(ctx, "actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for admission read error in write check, got %v", err)
	}

	// 9. ResolveGitHubProject: verifyGitHubAdmissionSource error (line 99)
	mockDB7 := mockTxDB{DB: db, failNthGet: 7}
	svc7 := *service
	svc7.db = mockDB7
	if _, err := svc7.ResolveGitHubProject(ctx, "actor", 123, "owner", "repo", "datatug"); !errors.Is(err, ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("expected ErrProjectAIEligibilityUnavailable for 7th get error, got %v", err)
	}
}
