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
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
)

const querySavedHead = "cccccccccccccccccccccccccccccccccccccccc"

func querySaveFixture(t *testing.T) (dal.DB, *SharedProjectService, PaidSharedProjectOptions) {
	t.Helper()
	db, _, options := paidCreateFixture(t)
	options.EnableQueryEditCandidates = true
	service, err := NewPaidSharedProjectService(db, &sharedCounterIDs{}, &sharedAuthority{}, func() time.Time { return sharedTestTime }, options)
	if err != nil {
		t.Fatal(err)
	}
	return db, service, options
}

type fakeGitHubQueryRepo struct {
	scope            GitHubCreateRepositoryScope
	head             string
	marker           string
	commits          int
	loseResponse     bool
	findError        error
	commitError      error
	invalidPlan      bool
	metadataOnly     bool
	prepareError     error
	headError        error
	createdCommit    string
	currentHeadCalls int
	failHeadAtCall   int
	headAtCall2      string
	onPrepare        func()
	creationRevision bool
}

type queryFinalizeFaultDB struct {
	dal.DB
	transactions int
}

func (db *queryFinalizeFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, opts ...dal.TransactionOption) error {
	db.transactions++
	if db.transactions == 2 {
		return errors.New("finalization storage outage")
	}
	return db.DB.RunReadwriteTransaction(ctx, f, opts...)
}

func (r *fakeGitHubQueryRepo) Scope() GitHubCreateRepositoryScope { return r.scope }
func (r *fakeGitHubQueryRepo) PrepareQuerySave(ctx context.Context, folder, projectID, branch string, request dto.SaveQueryRequest) (*GitHubQuerySavePlan, error) {
	if r.prepareError != nil {
		return nil, r.prepareError
	}
	if r.invalidPlan {
		return &GitHubQuerySavePlan{}, nil
	}
	if folder != "datatug" || projectID == "" || branch != "feature/work" {
		return nil, ErrGitHubQueryInvalid
	}
	if r.onPrepare != nil {
		r.onPrepare()
		r.onPrepare = nil
	}
	changes := []GitHubQueryFileChange{{Path: "datatug/queries/customers.query.json", Content: []byte(`{"id":"customers"}`)}}
	if !r.metadataOnly {
		changes = append(changes, GitHubQueryFileChange{Path: "datatug/queries/customers.query.tugql", Content: []byte(request.Query.Text)})
	}
	revision := "query-revision"
	if r.creationRevision {
		request.Query.CreatedAt = datatug.QueryCreationTime(ctx).Format(time.RFC3339Nano)
		revision = models4datatug.SharedProjectQueryRevision(request.Query)
	}
	return &GitHubQuerySavePlan{Changes: changes, Response: dto.SaveQueryResponse{Query: request.Query, Revision: revision}, BodyChanged: !r.metadataOnly}, nil
}
func (r *fakeGitHubQueryRepo) CurrentHead(_ context.Context, _ string) (string, error) {
	r.currentHeadCalls++
	if r.failHeadAtCall > 0 && r.currentHeadCalls == r.failHeadAtCall {
		return "", errors.New("current head fail")
	}
	if r.headAtCall2 != "" && r.currentHeadCalls == 2 {
		return r.headAtCall2, nil
	}
	if r.headError != nil {
		return "", r.headError
	}
	return r.head, nil
}
func (r *fakeGitHubQueryRepo) CreateQueryCommit(_ context.Context, _, expectedHead, message string, _ *GitHubQuerySavePlan) (string, error) {
	if r.commitError != nil {
		return "", r.commitError
	}
	if r.head != expectedHead {
		return "", ErrGitHubQueryConflict
	}
	r.commits++
	r.head = querySavedHead
	r.marker = strings.TrimPrefix(message[strings.LastIndex(message, "DataTug-Operation: "):], "DataTug-Operation: ")
	if r.loseResponse {
		return "", errors.New("lost response")
	}
	if r.createdCommit != "" {
		return r.createdCommit, nil
	}
	return querySavedHead, nil
}
func (r *fakeGitHubQueryRepo) FindQueryCommit(_ context.Context, _, expectedHead, marker string, _ *GitHubQuerySavePlan) (string, error) {
	if r.findError != nil {
		return "", r.findError
	}
	if expectedHead == createNewHead && marker == r.marker && r.commits == 1 {
		return querySavedHead, nil
	}
	return "", nil
}

func TestGitHubQuerySaveRefusesUnprovableOutcomeWithoutDuplicateCommit(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mutate    func(*fakeGitHubQueryRepo)
		want      error
		persisted bool
	}{
		{"invalid immutable plan", func(r *fakeGitHubQueryRepo) { r.invalidPlan = true }, ErrGitHubQueryInvalid, false},
		{"provider observation unavailable", func(r *fakeGitHubQueryRepo) { r.findError = errors.New("provider unavailable") }, ErrGitHubQueryOutcomeUncertain, true},
		{"commit rejected with no exact marker", func(r *fakeGitHubQueryRepo) { r.commitError = errors.New("provider rejected commit") }, ErrGitHubQueryOutcomeUncertain, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, service, _ := querySaveFixture(t)
			if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), githubRepo()); err != nil {
				t.Fatal(err)
			}
			repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, head: createNewHead}
			tc.mutate(repo)
			if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", querySaveRequest(), repo); !errors.Is(err, tc.want) {
				t.Fatalf("unprovable result: %v", err)
			}
			if repo.commits != 0 {
				t.Fatal("unprovable operation mutated remote twice")
			}
			opRecord, _ := models4datatug.NewGitHubQueryOperationRecord("actor", "save-1")
			err := db.Get(context.Background(), opRecord)
			if (err == nil) != tc.persisted {
				t.Fatalf("intent custody persisted=%t err=%v", tc.persisted, err)
			}
			candidateRecord, candidate := models4datatug.NewQueryEditCandidateRecord("space", "actor", "save-1")
			err = db.Get(context.Background(), candidateRecord)
			if (err == nil) != tc.persisted {
				t.Fatalf("unclassified edit candidate persisted=%t err=%v", tc.persisted, err)
			}
			if tc.persisted && (candidate.Validate() != nil || !candidate.AcceptedAtUTC.Equal(dal.NormalizeTime(sharedTestTime))) {
				t.Fatalf("invalid server-stamped candidate: %+v", candidate)
			}
		})
	}
}

func querySaveRequest() dto.SaveQueryRequest {
	return dto.SaveQueryRequest{ProjectRef: dto.ProjectRef{StoreID: models4datatug.GithubStoreID, ProjectID: "repo@owner@datatug"}, Branch: "feature/work", ExpectedBranchHead: createNewHead, OperationID: "save-1", IfNoneMatch: true, Query: datatug.QueryDefWithFolderPath{FolderPath: "~", QueryDef: datatug.QueryDef{ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: "customers", Title: "Customers"}}, Type: "TugQL", Text: "SELECT CustomerId FROM chinook.Customer"}}}
}

func TestGitHubQueryEditCandidateSourceIsOffByDefault(t *testing.T) {
	db, service, options := paidCreateFixture(t)
	if options.EnableQueryEditCandidates || service.recordQueryEditCandidates {
		t.Fatal("query edit candidate source unexpectedly armed")
	}
	if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}
	repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, head: createNewHead}
	if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", querySaveRequest(), repo); err != nil {
		t.Fatal(err)
	}
	candidateRecord, _ := models4datatug.NewQueryEditCandidateRecord("space", "actor", "save-1")
	if err := db.Get(context.Background(), candidateRecord); !record.IsNotFound(err) {
		t.Fatalf("default-off source wrote candidate: %v", err)
	}
	opRecord, op := models4datatug.NewGitHubQueryOperationRecord("actor", "save-1")
	if err := db.Get(context.Background(), opRecord); err != nil || op.Version != 1 {
		t.Fatalf("default-off save changed operation version: %+v %v", op, err)
	}
}

func TestGitHubQuerySaveRecoversResponseLossAndBindsActorWideOperation(t *testing.T) {
	db, service, _ := querySaveFixture(t)
	created, err := service.CreateGitHubProject(context.Background(), githubCommand(), githubRepo())
	if err != nil || created.SharedProjectID == "" {
		t.Fatalf("create %+v %v", created, err)
	}
	ticks := 0
	service.now = func() time.Time { ticks++; return sharedTestTime.Add(time.Duration(ticks) * time.Millisecond) }
	repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, head: createNewHead, loseResponse: true}
	request := querySaveRequest()
	first, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", request, repo)
	if err != nil || first.BranchHead != querySavedHead || first.Revision != "query-revision" || repo.commits != 1 {
		t.Fatalf("save %+v err=%v commits=%d", first, err, repo.commits)
	}
	again, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", request, repo)
	if err != nil || again.BranchHead != first.BranchHead || repo.commits != 1 {
		t.Fatalf("replay %+v err=%v commits=%d", again, err, repo.commits)
	}
	request.Query.Text = "changed payload"
	if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", request, repo); !errors.Is(err, ErrGitHubQueryConflict) {
		t.Fatalf("same id changed payload: %v", err)
	}
	opRecord, operation := models4datatug.NewGitHubQueryOperationRecord("actor", "save-1")
	if err := db.Get(context.Background(), opRecord); err != nil || operation.CommittedHead != querySavedHead {
		t.Fatalf("receipt %+v err=%v", operation, err)
	}
	candidateRecord, candidate := models4datatug.NewQueryEditCandidateRecord("space", "actor", "save-1")
	if err := db.Get(context.Background(), candidateRecord); err != nil || candidate.Validate() != nil || candidate.SpaceID != "space" || candidate.ProjectID != created.SharedProjectID || !candidate.AcceptedAtUTC.Equal(operation.CreatedAt) {
		t.Fatalf("candidate %+v err=%v", candidate, err)
	}
}

func TestGitHubQueryCandidateSurvivesRemoteCommitBeforeFinalizationFailure(t *testing.T) {
	db, service, _ := querySaveFixture(t)
	if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}
	service.db = &queryFinalizeFaultDB{DB: db}
	repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, head: createNewHead}
	request := querySaveRequest()
	if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", request, repo); err == nil || repo.commits != 1 {
		t.Fatalf("finalization failure failed to retain one remote commit: err=%v commits=%d", err, repo.commits)
	}
	candidateRecord, candidate := models4datatug.NewQueryEditCandidateRecord("space", "actor", "save-1")
	if err := db.Get(context.Background(), candidateRecord); err != nil || candidate.Validate() != nil {
		t.Fatalf("accepted edit lost after remote commit: %+v %v", candidate, err)
	}
	opRecord, op := models4datatug.NewGitHubQueryOperationRecord("actor", "save-1")
	if err := db.Get(context.Background(), opRecord); err != nil || op.CommittedHead != "" {
		t.Fatalf("unfinalized operation not recoverable: %+v %v", op, err)
	}
	acceptedAt := candidate.AcceptedAtUTC
	if response, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", request, repo); err != nil || response.BranchHead != querySavedHead || repo.commits != 1 {
		t.Fatalf("retry duplicated or lost commit: %+v %v commits=%d", response, err, repo.commits)
	}
	if err := db.Get(context.Background(), candidateRecord); err != nil || !candidate.AcceptedAtUTC.Equal(acceptedAt) {
		t.Fatalf("retry shifted accepted time: %+v %v", candidate, err)
	}
}

func TestGitHubQuerySaveRejectsReadOnlyActorBeforeIntent(t *testing.T) {
	db, service, _ := querySaveFixture(t)
	if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}
	repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "read"}, head: createNewHead}
	if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", querySaveRequest(), repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("read-only actor: %v", err)
	}
	opRecord, _ := models4datatug.NewGitHubQueryOperationRecord("actor", "save-1")
	if err := db.Get(context.Background(), opRecord); err == nil {
		t.Fatal("read-only actor wrote intent")
	}
}

func TestGitHubQuerySaveStopsAfterPaidTermButRetainsPassiveRead(t *testing.T) {
	db, service, _ := querySaveFixture(t)
	if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}
	paidUpdate(t, db, models4datatug.NewCurrentPlanKey("personal-1"), "paidUntil", sharedTestTime)
	if _, err := service.ResolveGitHubProject(context.Background(), "actor", 123, "owner", "repo", "datatug"); err != nil {
		t.Fatalf("passive read denied after term: %v", err)
	}
	repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, head: createNewHead}
	if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", querySaveRequest(), repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("ended plan write: %v", err)
	}
	opRecord, _ := models4datatug.NewGitHubQueryOperationRecord("actor", "save-1")
	if err := db.Get(context.Background(), opRecord); err == nil {
		t.Fatal("ended plan wrote intent")
	}
}

func TestGitHubQuerySaveReportsObservedStaleBranchWithoutCommit(t *testing.T) {
	db, service, _ := querySaveFixture(t)
	if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}
	repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, head: querySavedHead}
	if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", querySaveRequest(), repo); !errors.Is(err, dto.ErrBranchHeadConflict) || repo.commits != 0 {
		t.Fatalf("stale branch err=%v commits=%d", err, repo.commits)
	}
	candidateRecord, _ := models4datatug.NewQueryEditCandidateRecord("space", "actor", "save-1")
	if err := db.Get(context.Background(), candidateRecord); !record.IsNotFound(err) {
		t.Fatalf("stale validation recorded an edit candidate: %v", err)
	}
}

func TestGitHubQuerySaveMetadataOnlyDoesNotRecordEditCandidate(t *testing.T) {
	db, service, _ := querySaveFixture(t)
	if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}
	repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, head: createNewHead, metadataOnly: true}
	if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", querySaveRequest(), repo); err != nil {
		t.Fatal(err)
	}
	candidateRecord, _ := models4datatug.NewQueryEditCandidateRecord("space", "actor", "save-1")
	if err := db.Get(context.Background(), candidateRecord); !record.IsNotFound(err) {
		t.Fatalf("metadata-only save recorded an edit candidate: %v", err)
	}
}

func TestGitHubQueryCandidateAndIntentRollBackTogether(t *testing.T) {
	db, service, _ := querySaveFixture(t)
	if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}
	service.db = sharedFaultDB{DB: db, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return &sharedFaultTx{ReadwriteTransaction: tx, failInsert: 2}
	}}
	repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, head: createNewHead}
	if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", querySaveRequest(), repo); err == nil || repo.commits != 0 {
		t.Fatalf("partial intent transaction escaped: err=%v commits=%d", err, repo.commits)
	}
	opRecord, _ := models4datatug.NewGitHubQueryOperationRecord("actor", "save-1")
	candidateRecord, _ := models4datatug.NewQueryEditCandidateRecord("space", "actor", "save-1")
	for _, r := range []record.Record{opRecord, candidateRecord} {
		if err := db.Get(context.Background(), r); !record.IsNotFound(err) {
			t.Fatalf("partial intent/candidate persisted: %v", err)
		}
	}
}

func TestGitHubQueryCandidateRechecksGrantInsideIntentTransaction(t *testing.T) {
	db, service, _ := querySaveFixture(t)
	if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}
	repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, head: createNewHead}
	repo.onPrepare = func() {
		contact, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef("space", "owner-contact"))
		paidUpdate(t, db, contact.Key(), "active", false)
	}
	if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", querySaveRequest(), repo); !errors.Is(err, ErrSharedProjectUnauthorized) || repo.commits != 0 {
		t.Fatalf("revoked grant accepted candidate: err=%v commits=%d", err, repo.commits)
	}
	candidateRecord, _ := models4datatug.NewQueryEditCandidateRecord("space", "actor", "save-1")
	if err := db.Get(context.Background(), candidateRecord); !record.IsNotFound(err) {
		t.Fatalf("revoked grant recorded candidate: %v", err)
	}
}

func TestGitHubQueryReceiptReplayRechecksCurrentContact(t *testing.T) {
	db, service, _ := querySaveFixture(t)
	if _, err := service.CreateGitHubProject(context.Background(), githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}
	repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, head: createNewHead}
	request := querySaveRequest()
	if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", request, repo); err != nil {
		t.Fatal(err)
	}
	contact, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef("space", "owner-contact"))
	paidUpdate(t, db, contact.Key(), "active", false)
	if _, err := service.SaveGitHubQuery(context.Background(), "actor", 123, "owner", "repo", "datatug", request, repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("revoked contact replay: %v", err)
	}
	if repo.commits != 1 {
		t.Fatalf("revoked actor caused extra commit: %d", repo.commits)
	}
}

func TestVerifyGitHubQueryCandidateGrant_Direct(t *testing.T) {
	ctx := context.Background()
	db, service, _ := querySaveFixture(t)
	created, err := service.CreateGitHubProject(ctx, githubCommand(), githubRepo())
	if err != nil {
		t.Fatal(err)
	}
	access := GitHubProjectAccess{
		SharedProjectID: created.SharedProjectID,
		SpaceID:         "space",
		Binding: models4datatug.GitHubProjectBinding{
			RepositoryID: 123,
			Owner:        "owner",
			Name:         "repo",
			Folder:       "datatug",
		},
	}

	// 1. Missing ownerLinks / paid
	sNoLinks := &SharedProjectService{}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := sNoLinks.verifyGitHubQueryCandidateGrant(txCtx, tx, access, "actor", 123, "datatug", sharedTestTime); !errors.Is(err, ErrSharedProjectUnavailable) {
			t.Fatalf("expected ErrSharedProjectUnavailable on nil ownerLinks, got %v", err)
		}
		return nil
	})

	// 2. Locator not found
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := service.verifyGitHubQueryCandidateGrant(txCtx, tx, access, "actor", 9999, "unknown", sharedTestTime); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on missing locator, got %v", err)
		}
		return nil
	})

	// 3. Locator DB error
	faultDB := sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &sharedFaultTx{ReadwriteTransaction: tx, failGet: 1}
		},
	}
	_ = faultDB.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := service.verifyGitHubQueryCandidateGrant(txCtx, tx, access, "actor", 123, "datatug", sharedTestTime); err == nil {
			t.Fatal("expected error on locator DB error, got nil")
		}
		return nil
	})

	// 4. Locator status not ready
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		locRec, loc := models4datatug.NewGitHubProjectLocatorRecord(123, "datatug")
		if err := tx.Get(txCtx, locRec); err != nil {
			return err
		}
		loc.Status = "pending"
		return tx.Set(txCtx, locRec)
	})
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := service.verifyGitHubQueryCandidateGrant(txCtx, tx, access, "actor", 123, "datatug", sharedTestTime); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on pending locator, got %v", err)
		}
		return nil
	})

	// Restore locator status to ready
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		locRec, loc := models4datatug.NewGitHubProjectLocatorRecord(123, "datatug")
		if err := tx.Get(txCtx, locRec); err != nil {
			return err
		}
		loc.Status = models4datatug.GitHubProjectReady
		return tx.Set(txCtx, locRec)
	})

	// 5. Project not found in access
	accessMissingProj := access
	accessMissingProj.SharedProjectID = "missing-project"
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := service.verifyGitHubQueryCandidateGrant(txCtx, tx, accessMissingProj, "actor", 123, "datatug", sharedTestTime); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on missing project, got %v", err)
		}
		return nil
	})

	// 5b. Project record deleted from DB (locator matches access, projectRecord not found)
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		projRec, _ := models4datatug.NewSharedLinkedProjectRecord(access.SpaceID, access.SharedProjectID)
		return tx.Delete(txCtx, projRec.Key())
	})
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := service.verifyGitHubQueryCandidateGrant(txCtx, tx, access, "actor", 123, "datatug", sharedTestTime); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on deleted project, got %v", err)
		}
		return nil
	})

	// 6. Project DB error (locator read succeeds at #1, project read fails at #2)
	faultDB2 := sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &sharedFaultTx{ReadwriteTransaction: tx, failGet: 2}
		},
	}
	_ = faultDB2.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := service.verifyGitHubQueryCandidateGrant(txCtx, tx, access, "actor", 123, "datatug", sharedTestTime); err == nil {
			t.Fatal("expected error on project DB error, got nil")
		}
		return nil
	})

	// 7. Project status not ready
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		projRec, proj := models4datatug.NewSharedLinkedProjectRecord(access.SpaceID, access.SharedProjectID)
		if err := tx.Get(txCtx, projRec); err != nil {
			return err
		}
		proj.Status = "pending"
		return tx.Set(txCtx, projRec)
	})
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := service.verifyGitHubQueryCandidateGrant(txCtx, tx, access, "actor", 123, "datatug", sharedTestTime); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on pending project, got %v", err)
		}
		return nil
	})
}

func TestSaveGitHubQuery_EdgeCases(t *testing.T) {
	ctx := context.Background()
	db, service, _ := querySaveFixture(t)
	if _, err := service.CreateGitHubProject(ctx, githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}

	repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, head: createNewHead}
	req := querySaveRequest()

	// 1. Invalid args
	var nilService *SharedProjectService
	if _, err := nilService.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", req, repo); !errors.Is(err, ErrGitHubQueryInvalid) {
		t.Fatalf("expected ErrGitHubQueryInvalid on nil service, got %v", err)
	}
	if _, err := service.SaveGitHubQuery(ctx, "", 123, "owner", "repo", "datatug", req, repo); !errors.Is(err, ErrGitHubQueryInvalid) {
		t.Fatalf("expected ErrGitHubQueryInvalid on empty actorID, got %v", err)
	}
	badReq := req
	badReq.StoreID = "other"
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", badReq, repo); !errors.Is(err, ErrGitHubQueryInvalid) {
		t.Fatalf("expected ErrGitHubQueryInvalid on bad store, got %v", err)
	}
	badReq = req
	badReq.ProjectID = "other"
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", badReq, repo); !errors.Is(err, ErrGitHubQueryInvalid) {
		t.Fatalf("expected ErrGitHubQueryInvalid on bad projectID, got %v", err)
	}
	badReq = req
	badReq.ExpectedBranchHead = "bad-oid"
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", badReq, repo); !errors.Is(err, ErrGitHubQueryInvalid) {
		t.Fatalf("expected ErrGitHubQueryInvalid on bad branch head, got %v", err)
	}
	badReq = req
	badReq.Branch = ""
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", badReq, repo); !errors.Is(err, ErrGitHubQueryInvalid) {
		t.Fatalf("expected ErrGitHubQueryInvalid on empty branch, got %v", err)
	}

	// 2. repo.PrepareQuerySave returns error
	failPrepareRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: createNewHead, prepareError: errors.New("prepare fail")}
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", req, failPrepareRepo); err == nil {
		t.Fatal("expected error on PrepareQuerySave failure, got nil")
	}

	// 3. request.Query.FolderPath != "~" (covers line 79)
	subfolderReq := querySaveRequest()
	subfolderReq.OperationID = "subfolder-op"
	subfolderReq.Query.FolderPath = "sub"
	subRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: createNewHead}
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", subfolderReq, subRepo); err != nil {
		t.Fatalf("SaveGitHubQuery with subfolder failed: %v", err)
	}

	// 4. db.Get(previousRecord) DB error (line 89)
	faultDB := sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &sharedFaultTx{ReadwriteTransaction: tx}
		},
	}
	serviceFault := *service
	serviceFault.db = queryFailingGetDB{DB: db, failKeyPrefix: "ext/datatug/githubQueryOperations"}
	if _, err := serviceFault.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", querySaveRequest(), repo); err == nil {
		t.Fatal("expected error on previousRecord get failure, got nil")
	}

	// 5. repo.CurrentHead returns error when checking previous operation (line 93)
	errHeadRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: createNewHead, headError: errors.New("current head fail")}
	freshReq := querySaveRequest()
	freshReq.OperationID = "fresh-head-err"
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", freshReq, errHeadRepo); !errors.Is(err, ErrGitHubQueryOutcomeUncertain) {
		t.Fatalf("expected ErrGitHubQueryOutcomeUncertain, got %v", err)
	}

	// 6. Project create operation exists with same operation ID -> ErrGitHubQueryConflict (line 132)
	conflictCreateReq := querySaveRequest()
	conflictCreateReq.OperationID = "conflict-create-op"
	createRec, createOp := models4datatug.NewGitHubProjectCreateOperationRecord("actor", "conflict-create-op")
	createOp.Version = 1
	createOp.ActorID = "actor"
	createOp.OperationID = "conflict-create-op"
	createOp.SpaceID = "space"
	createOp.ProjectID = "project"
	createOp.RequestDigest = "digest"
	createOp.ExpectedHead = "1111111111111111111111111111111111111111"
	createOp.TemplateID = "template"
	createOp.TemplateCommit = "commit"
	createOp.CreatedAt = sharedTestTime
	createOp.Binding = models4datatug.GitHubProjectBinding{
		RepositoryID: 123,
		Owner:        "owner",
		Name:         "repo",
		Folder:       "datatug",
		Branch:       "main",
	}
	createOp.Status = models4datatug.GitHubProjectInitializing
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(txCtx, createRec)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", conflictCreateReq, repo); !errors.Is(err, ErrGitHubQueryConflict) {
		t.Fatalf("expected ErrGitHubQueryConflict on existing create op, got %v", err)
	}

	// 7. Replay with candidateRecord corrupted / missing -> ErrGitHubQueryConflict (line 123)
	// Delete the candidateRecord from the subfolder-op save
	candRec, _ := models4datatug.NewQueryEditCandidateRecord("space", "actor", "subfolder-op")
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, candRec.Key())
	})
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", subfolderReq, subRepo); !errors.Is(err, ErrGitHubQueryConflict) {
		t.Fatalf("expected ErrGitHubQueryConflict on missing candidate during replay, got %v", err)
	}

	// 8. Commit returns invalid commit or same as ExpectedBranchHead -> ErrGitHubQueryOutcomeUncertain (line 189)
	badCommitReq := querySaveRequest()
	badCommitReq.OperationID = "bad-commit-op"
	badCommitRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: createNewHead, createdCommit: "not-a-valid-commit-oid"}
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", badCommitReq, badCommitRepo); !errors.Is(err, ErrGitHubQueryOutcomeUncertain) {
		t.Fatalf("expected ErrGitHubQueryOutcomeUncertain on invalid commit oid, got %v", err)
	}

	// 9. Commit returns same as ExpectedBranchHead -> ErrGitHubQueryOutcomeUncertain (line 189)
	sameHeadReq := querySaveRequest()
	sameHeadReq.OperationID = "same-head-op"
	sameHeadRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: createNewHead, createdCommit: createNewHead}
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", sameHeadReq, sameHeadRepo); !errors.Is(err, ErrGitHubQueryOutcomeUncertain) {
		t.Fatalf("expected ErrGitHubQueryOutcomeUncertain on same head, got %v", err)
	}

	// 10. Database fault during intent insert (line 150)
	insertFaultService := *service
	insertFaultService.db = sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &sharedFaultTx{ReadwriteTransaction: tx, failInsert: 1}
		},
	}
	faultInsertReq := querySaveRequest()
	faultInsertReq.OperationID = "fault-insert-op"
	if _, err := insertFaultService.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", faultInsertReq, repo); err == nil {
		t.Fatal("expected error on intent insert fault, got nil")
	}

	// 11. recheck Get fails with error when head changed (line 96)
	diffHeadReq := querySaveRequest()
	diffHeadReq.OperationID = "diff-head-recheck-fail"
	diffHeadRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: "other-branch-head-11111111111111111111111"}
	diffHeadService := *service
	diffHeadService.db = &failNthGetDB{DB: db, failAt: 2}
	if _, err := diffHeadService.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", diffHeadReq, diffHeadRepo); err == nil {
		t.Fatal("expected error on recheck failure, got nil")
	}

	// 12. business service candidate grant fails during transaction (line 106)
	_, bizService, bizReader := newBusinessProjectFixture(t)
	if _, err := bizService.CreateGitHubProject(ctx, githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}
	bizRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: createNewHead}
	bizRepo.onPrepare = func() {
		bizReader.access.State = contract4paymentus.ServiceCurrentFinancialRefunded
	}
	bizReq := querySaveRequest()
	bizReq.OperationID = "biz-revoke-in-tx"
	if _, err := bizService.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", bizReq, bizRepo); !errors.Is(err, ErrBusinessServiceEnded) {
		t.Fatalf("expected ErrBusinessServiceEnded on revoked business grant in tx, got %v", err)
	}

	// 13. tx.Get(opRecord) inside transaction fails (line 111)
	txFaultService := *service
	txFaultService.db = sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &sharedFaultTx{ReadwriteTransaction: tx, failGet: 1}
		},
	}
	txFaultReq := querySaveRequest()
	txFaultReq.OperationID = "tx-fault-op"
	if _, err := txFaultService.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", txFaultReq, repo); err == nil {
		t.Fatal("expected error on tx.Get(opRecord) fault, got nil")
	}

	// 14. tx.Get(createRecord) inside transaction fails (line 131)
	createFaultService := *service
	createFaultService.db = sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &sharedFaultTx{ReadwriteTransaction: tx, failGet: 2}
		},
	}
	createFaultReq := querySaveRequest()
	createFaultReq.OperationID = "create-fault-op"
	if _, err := createFaultService.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", createFaultReq, repo); err == nil {
		t.Fatal("expected error on tx.Get(createRecord) fault, got nil")
	}

	// 15. repo.CurrentHead error before creating commit (line 167)
	head2ErrRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: createNewHead, failHeadAtCall: 2}
	head2Req := querySaveRequest()
	head2Req.OperationID = "head2-err-op"
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", head2Req, head2ErrRepo); !errors.Is(err, ErrGitHubQueryOutcomeUncertain) {
		t.Fatalf("expected ErrGitHubQueryOutcomeUncertain on call 2 head error, got %v", err)
	}

	// 16. currentHead != request.ExpectedBranchHead before creating commit (line 170)
	head2DiffRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: createNewHead, headAtCall2: "other-branch-head-22222222222222222222222"}
	head2DiffReq := querySaveRequest()
	head2DiffReq.OperationID = "head2-diff-op"
	if _, err := service.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", head2DiffReq, head2DiffRepo); !errors.Is(err, dto.ErrBranchHeadConflict) {
		t.Fatalf("expected ErrBranchHeadConflict on call 2 head mismatch, got %v", err)
	}

	// 17. Finalization transaction error / mismatch (line 186)
	finMismatchService := *service
	finMismatchService.db = sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &finalizationCorruptTx{ReadwriteTransaction: tx, mode: "bad-digest"}
		},
	}
	finMismatchReq := querySaveRequest()
	finMismatchReq.OperationID = "fin-mismatch-op"
	finMismatchRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: createNewHead}
	if _, err := finMismatchService.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", finMismatchReq, finMismatchRepo); err == nil {
		t.Fatal("expected error on finalization mismatch, got nil")
	}

	// 18. Finalization transaction different committedHead (line 189)
	finDiffService := *service
	finDiffService.db = sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &finalizationCorruptTx{ReadwriteTransaction: tx, mode: "different-head"}
		},
	}
	finDiffReq := querySaveRequest()
	finDiffReq.OperationID = "fin-diff-op"
	finDiffRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: createNewHead}
	if _, err := finDiffService.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", finDiffReq, finDiffRepo); err == nil {
		t.Fatal("expected error on finalization diff committedHead, got nil")
	}

	// 19. Finalization transaction same committedHead (line 192)
	finSameService := *service
	finSameService.db = sharedFaultDB{
		DB: db,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &finalizationCorruptTx{ReadwriteTransaction: tx, mode: "same-head"}
		},
	}
	finSameReq := querySaveRequest()
	finSameReq.OperationID = "fin-same-op"
	finSameRepo := &fakeGitHubQueryRepo{scope: repo.scope, head: createNewHead}
	if res, err := finSameService.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", finSameReq, finSameRepo); err != nil || res.BranchHead != querySavedHead {
		t.Fatalf("expected success on same committedHead, got res=%v err=%v", res, err)
	}

	_ = faultDB
}

type queryFailingGetDB struct {
	dal.DB
	failKeyPrefix string
}

func (db queryFailingGetDB) Get(ctx context.Context, r record.Record) error {
	if strings.HasPrefix(r.Key().String(), db.failKeyPrefix) {
		return errors.New("failing get error")
	}
	return db.DB.Get(ctx, r)
}

type failNthGetDB struct {
	dal.DB
	call   int
	failAt int
}

func (db *failNthGetDB) Get(ctx context.Context, r record.Record) error {
	db.call++
	if db.call == db.failAt {
		return errors.New("fail get")
	}
	return db.DB.Get(ctx, r)
}

type finalizationCorruptTx struct {
	dal.ReadwriteTransaction
	mode string
}

func (tx *finalizationCorruptTx) Get(ctx context.Context, r record.Record) error {
	err := tx.ReadwriteTransaction.Get(ctx, r)
	if err == nil {
		if op, ok := r.Data().(*models4datatug.GitHubQueryOperation); ok && op != nil {
			switch tx.mode {
			case "different-head":
				op.CommittedHead = "other-head-99999999999999999999999999999999"
			case "same-head":
				op.CommittedHead = querySavedHead
			case "bad-digest":
				op.RequestDigest = "corrupted-digest"
			}
		}
	}
	return err
}

func TestGitHubQueryConcurrentFirstPreviewReconcilesWinningCreation(t *testing.T) {
	_, s, _ := querySaveFixture(t)
	ctx := context.Background()
	if _, err := s.CreateGitHubProject(ctx, githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}
	ticks := 0
	s.now = func() time.Time { ticks++; return sharedTestTime.Add(time.Duration(ticks) * time.Millisecond) }
	scope := GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}
	winner := &fakeGitHubQueryRepo{scope: scope, head: createNewHead, creationRevision: true}
	loser := &fakeGitHubQueryRepo{scope: scope, head: createNewHead, creationRevision: true}
	var winning *dto.SaveQueryResponse
	loser.onPrepare = func() {
		var err error
		winning, err = s.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", querySaveRequest(), winner)
		if err != nil {
			t.Fatal(err)
		}
	}
	replay, err := s.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", querySaveRequest(), loser)
	if err != nil || winning == nil || replay == nil || replay.Revision != winning.Revision || replay.Query.CreatedAt != winning.Query.CreatedAt || winner.commits != 1 || loser.commits != 0 {
		t.Fatalf("concurrent duplicate winning=%+v replay=%+v err=%v commits=%d/%d", winning, replay, err, winner.commits, loser.commits)
	}
}
