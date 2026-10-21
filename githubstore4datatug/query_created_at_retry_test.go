package githubstore4datatug_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	storetest "github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"strings"
)

type retryFixtureUnusedAuthority struct{}

func (retryFixtureUnusedAuthority) NewID(context.Context) (string, error) {
	return "unused", errors.New("save must not create project")
}
func (retryFixtureUnusedAuthority) PrepareSharedProjectCreate(context.Context, facade4datatug.SharedProjectCreateBinding) (facade4datatug.PreparedSharedProjectCreate, error) {
	return facade4datatug.PreparedSharedProjectCreate{}, errors.New("save must not create project")
}

type retryFinalizeDB struct {
	dal.DB
	writes int
	fail   bool
}

func (db *retryFinalizeDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	db.writes++
	if db.fail && db.writes == 2 {
		return errors.New("lost finalization response")
	}
	return db.DB.RunReadwriteTransaction(ctx, worker, options...)
}

// Use the real paid/contact admission, service and Core-backed GitHub query
// repository. Only GitHub transport and the finalization outage are fixtures.
func coreCreatedRetryFixture(t *testing.T) (*retryFinalizeDB, *facade4datatug.SharedProjectService, facade4datatug.GitHubQueryRepository, dto.SaveQueryRequest, func() int, func(func())) {
	t.Helper()
	ctx := context.Background()
	fixture := testsupport4datatug.NewProtectedProject(t)
	binding := models4datatug.GitHubProjectBinding{RepositoryID: 123, Owner: "owner", Name: "repo", Folder: "demo-project-1", Branch: "work"}
	err := fixture.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		pr, project := models4datatug.NewSharedLinkedProjectRecord(testsupport4datatug.SpaceID, fixture.ProjectID)
		if err := tx.Get(ctx, pr); err != nil {
			return err
		}
		ar, admission := models4datatug.NewProjectAdmissionRecord(testsupport4datatug.SpaceID, fixture.ProjectID)
		if err := tx.Get(ctx, ar); err != nil {
			return err
		}
		rr, receipt := models4datatug.NewSharedProjectCreateReceiptRecord(testsupport4datatug.SpaceID, admission.CommandID)
		if err := tx.Get(ctx, rr); err != nil {
			return err
		}
		project.Storage = models4datatug.GithubStoreID
		project.GitHub = &binding
		project.Status = models4datatug.GitHubProjectReady
		source := models4datatug.GitHubCreateSource{Binding: binding, ExpectedHead: strings.Repeat("a", 40), TemplateID: template4datatug.DemoProjectID, TemplateCommit: template4datatug.DemoProjectCommit}
		receipt.Version = 2
		receipt.GitHub = &source
		receipt.RequestDigest = models4datatug.GitHubSharedProjectCreateDigest(receipt.ActorID, receipt.SpaceID, receipt.CommandID, receipt.Title, receipt.PayerID, receipt.Mode, receipt.Product, source)
		admission.RequestDigest = receipt.RequestDigest
		if err := receipt.Validate(); err != nil {
			return err
		}
		lr, locator := models4datatug.NewGitHubProjectLocatorRecord(123, binding.Folder)
		*locator = models4datatug.GitHubProjectLocator{Version: 1, RepositoryID: 123, Folder: binding.Folder, SpaceID: testsupport4datatug.SpaceID, ProjectID: fixture.ProjectID, Status: models4datatug.GitHubProjectReady, CreatedAt: receipt.CreatedAt}
		for _, r := range []record.Record{pr, ar, rr, lr} {
			if err := tx.Set(ctx, r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	db := &retryFinalizeDB{DB: fixture.DB, fail: true}
	service, err := facade4datatug.NewBusinessSharedProjectService(db, retryFixtureUnusedAuthority{}, retryFixtureUnusedAuthority{}, time.Now, fixture.Business)
	if err != nil {
		t.Fatal(err)
	}
	repo, request, commits, before := storetest.NewCoreQueryRetryRepositoryForTest(t, fixture.ProjectID, testsupport4datatug.OwnerUID)
	return db, service, repo, request, commits, before
}

func TestCoreCreatedQueryRetryAfterLostFinalizationKeepsOriginalRevision(t *testing.T) {
	ctx := context.Background()
	db, service, repo, request, commits, _ := coreCreatedRetryFixture(t)
	first, err := service.SaveGitHubQuery(ctx, testsupport4datatug.OwnerUID, 123, "owner", "repo", "demo-project-1", request, repo)
	if err == nil || first != nil || commits() != 1 {
		t.Fatalf("expected committed provider result with lost finalization: %+v %v commits=%d", first, err, commits())
	}
	db.fail = false
	retry, err := service.SaveGitHubQuery(ctx, testsupport4datatug.OwnerUID, 123, "owner", "repo", "demo-project-1", request, repo)
	if err != nil || retry == nil || commits() != 1 {
		t.Fatalf("lost finalization retry: %+v %v commits=%d", retry, err, commits())
	}
}

func TestCoreCreatedQueryConcurrentFirstIntentRepreparesWinningClock(t *testing.T) {
	ctx := context.Background()
	db, service, repo, request, commits, before := coreCreatedRetryFixture(t)
	db.fail = false
	var winning *dto.SaveQueryResponse
	before(func() {
		var err error
		winning, err = service.SaveGitHubQuery(ctx, testsupport4datatug.OwnerUID, 123, "owner", "repo", "demo-project-1", request, repo)
		if err != nil {
			t.Fatal(err)
		}
	})
	result, err := service.SaveGitHubQuery(ctx, testsupport4datatug.OwnerUID, 123, "owner", "repo", "demo-project-1", request, repo)
	if err != nil || result == nil || winning == nil || result.Revision != winning.Revision || result.Query.CreatedAt != winning.Query.CreatedAt || commits() != 1 {
		t.Fatalf("first-intent race lost frozen clock: result=%+v winning=%+v err=%v commits=%d", result, winning, err, commits())
	}
}

func TestCoreCreatedQueryRetryRejectsChangedIdentityAndDate(t *testing.T) {
	ctx := context.Background()
	db, service, repo, request, commits, _ := coreCreatedRetryFixture(t)
	db.fail = false
	first, err := service.SaveGitHubQuery(ctx, testsupport4datatug.OwnerUID, 123, "owner", "repo", "demo-project-1", request, repo)
	if err != nil {
		t.Fatal(err)
	}
	forged := request
	forged.Query.CreatedAt = "2099-01-01T00:00:00Z"
	ignored, err := service.SaveGitHubQuery(ctx, testsupport4datatug.OwnerUID, 123, "owner", "repo", "demo-project-1", forged, repo)
	if err != nil || ignored == nil || ignored.Revision != first.Revision || ignored.Query.CreatedAt != first.Query.CreatedAt || commits() != 1 {
		t.Fatalf("ignored client date changed server result: %+v %v", ignored, err)
	}

	if _, err = service.SaveGitHubQuery(ctx, testsupport4datatug.MemberUID, 123, "owner", "repo", "demo-project-1", request, repo); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("wrong actor reused operation: %v", err)
	}
	opRecord, op := models4datatug.NewGitHubQueryOperationRecord(testsupport4datatug.OwnerUID, request.OperationID)
	if err = db.DB.Get(ctx, opRecord); err != nil {
		t.Fatal(err)
	}
	original := *op
	for _, kind := range []string{"dateless", "actor", "operation"} {
		*op = original
		switch kind {
		case "dateless":
			op.Result.Query.CreatedAt = ""
			// A prior Core operation without creation metadata has a different immutable revision.
			op.Result.Revision = strings.Repeat("0", 64)
		case "actor":
			op.ActorID = testsupport4datatug.MemberUID
		case "operation":
			op.OperationID = "other-operation"
		}
		if err = db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, opRecord) }); err != nil {
			t.Fatal(err)
		}
		if _, err = service.SaveGitHubQuery(ctx, testsupport4datatug.OwnerUID, 123, "owner", "repo", "demo-project-1", request, repo); err == nil {
			t.Fatalf("%s prior operation accepted: %v", kind, err)
		}
	}
	if commits() != 1 || first.Query.CreatedAt == "" {
		t.Fatal("refused retry changed committed query")
	}
}
