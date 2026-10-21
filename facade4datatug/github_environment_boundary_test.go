package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

type environmentTestRepository struct {
	scope         GitHubCreateRepositoryScope
	state         dto.EnvironmentState
	fault         string
	commits       int
	cursor, found string
	onPrepare     func()
}

func (r *environmentTestRepository) Scope() GitHubCreateRepositoryScope { return r.scope }
func (r *environmentTestRepository) VerifyEnvironmentProjectIdentity(context.Context, dto.EnvironmentScope, string, string) error {
	if r.fault == "identity" {
		return errors.New("identity mismatch")
	}
	return nil
}
func (r *environmentTestRepository) ReadEnvironmentState(context.Context, string, dto.EnvironmentScope, string) (*dto.EnvironmentState, error) {
	if r.fault == "read" {
		return nil, errors.New("read outage")
	}
	return &r.state, nil
}
func (r *environmentTestRepository) PrepareEnvironment(_ context.Context, _ string, _ dto.EnvironmentScope, _, _, _ string, _ []string, result dto.EnvironmentOperationResult) (*GitHubQuerySavePlan, *dto.EnvironmentOperationResult, error) {
	if r.fault == "prepare" {
		return nil, nil, errors.New("prepare outage")
	}
	if r.onPrepare != nil {
		r.onPrepare()
	}
	result.AfterStateDigest = "after"
	return &GitHubQuerySavePlan{Response: dto.SaveQueryResponse{BranchHead: createNewHead}, Changes: []GitHubQueryFileChange{{Path: "datatug/environment.json", Content: []byte(`{}`)}}}, &result, nil
}
func (r *environmentTestRepository) CreateEnvironmentCommit(context.Context, string, string, string, *GitHubQuerySavePlan) (string, error) {
	if r.fault == "commit" {
		return "", errors.New("commit outage")
	}
	r.commits++
	return querySavedHead, nil
}
func (r *environmentTestRepository) FindEnvironmentCommit(context.Context, string, string, string, *GitHubQuerySavePlan, string) (string, string, error) {
	if r.fault == "find" {
		return "", "", errors.New("history outage")
	}
	return r.found, r.cursor, nil
}
func environmentGitHubFixture(t *testing.T) (dal.DB, *SharedProjectService, *environmentTestRepository, dto.EnvironmentMutation) {
	t.Helper()
	db, s, _ := querySaveFixture(t)
	if _, err := s.CreateGitHubProject(context.Background(), githubCommand(), githubRepo()); err != nil {
		t.Fatal(err)
	}
	owner, name, folder, branch := "owner", "repo", "datatug", "feature/work"
	id := int64(123)
	scope := dto.EnvironmentScope{StoreID: "github.com", ProjectID: "repo@owner@datatug", AuthorityID: "datatug-cloud:github/1", Owner: &owner, Repository: &name, Folder: &folder, ResolvedBranch: &branch, RepositoryID: &id}
	r := &environmentTestRepository{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: owner, Name: name, Permission: "write"}, state: dto.EnvironmentState{Revision: "before", Environments: []dto.EnvironmentBrief{{ID: "prod", Title: "PROD"}}}}
	return db, s, r, dto.EnvironmentMutation{Scope: scope, IfRevision: "before", OperationID: EnvironmentScopeBinding("actor", scope) + ".11111111-1111-4111-8111-111111111111"}
}
func TestGitHubEnvironmentImmutableRetryAndStatus(t *testing.T) {
	ctx := context.Background()
	db, s, repo, request := environmentGitHubFixture(t)
	result, err := s.MutateGitHubEnvironment(ctx, "actor", request, "create-environment", "QA", nil, repo)
	if err != nil || result.EnvironmentID != "qa" || result.Status != "committed" || repo.commits != 1 {
		t.Fatalf("create %+v %v", result, err)
	}
	replay, err := s.MutateGitHubEnvironment(ctx, "actor", request, "create-environment", "QA", nil, repo)
	if err != nil || !reflect.DeepEqual(result, replay) || repo.commits != 1 {
		t.Fatalf("replay %+v %v", replay, err)
	}
	statusRequest := dto.EnvironmentOperationStatusRequest{Scope: request.Scope, OperationID: request.OperationID}
	status, err := s.GitHubEnvironmentOperationStatus(ctx, "actor", statusRequest)
	if err != nil || !reflect.DeepEqual(result, status) {
		t.Fatalf("status %+v %v", status, err)
	}
	status, err = s.ReconcileGitHubEnvironmentStatus(ctx, "actor", statusRequest, repo)
	if err != nil || status.Status != "committed" {
		t.Fatalf("reconcile %+v %v", status, err)
	}
	if _, err = s.MutateGitHubEnvironment(ctx, "actor", request, "create-environment", "Changed", nil, repo); !errors.Is(err, ErrEnvironmentOperationConflict) {
		t.Fatalf("changed intent %v", err)
	}
	r, op := models4datatug.NewEnvironmentOperationRecord("actor", request.OperationID)
	if err = db.Get(ctx, r); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"actor", "binding", "scope", "bad-time", "expired"} {
		original := *op
		switch kind {
		case "actor":
			op.ActorID = "other"
		case "binding":
			op.Binding = "other"
		case "scope":
			op.Scope.StoreID = "other"
		case "bad-time":
			op.Result.ReplayUntil = "bad"
		case "expired":
			op.Result.ReplayUntil = sharedTestTime.Add(-time.Hour).Format(time.RFC3339Nano)
		}
		if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
			t.Fatal(err)
		}
		got, e := s.GitHubEnvironmentOperationStatus(ctx, "actor", statusRequest)
		if kind == "expired" {
			if e != nil || got.Status != "expired" {
				t.Fatalf("expired %+v %v", got, e)
			}
		} else if e == nil {
			t.Fatalf("corrupt %s receipt admitted", kind)
		}
		if kind == "bad-time" || kind == "expired" {
			if _, e = s.MutateGitHubEnvironment(ctx, "actor", request, "create-environment", "QA", nil, repo); e == nil {
				t.Fatal("invalid retry accepted")
			}
		}
		*op = original
		if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
			t.Fatal(err)
		}
	}
}
func TestGitHubEnvironmentPreparationAndAdmissionFailures(t *testing.T) {
	for _, kind := range []string{"nil", "missing-scope", "foreign", "read-only", "operation", "unregistered", "read", "stale", "invalid-name", "duplicate", "prepare", "identity", "find", "commit", "cursor", "get-outage", "finalize"} {
		t.Run(kind, func(t *testing.T) {
			db, s, repo, request := environmentGitHubFixture(t)
			name := "QA"
			if kind == "nil" {
				if _, err := s.MutateGitHubEnvironment(context.Background(), "actor", request, "create-environment", name, nil, nil); err == nil {
					t.Fatal("nil repository admitted")
				}
				return
			}
			switch kind {
			case "nil":
				repo = nil
			case "missing-scope":
				request.Scope.Folder = nil
			case "foreign":
				repo.scope.ActorID = "other"
			case "read-only":
				repo.scope.Permission = "read"
			case "operation":
				request.OperationID = "wrong"
			case "unregistered":
				*request.Scope.Folder = "foreign"
			case "stale":
				request.IfRevision = "stale"
			case "invalid-name":
				name = ""
			case "duplicate":
				name = "PROD"
			case "cursor":
				repo.cursor = `["next"]`
			case "get-outage":
				s.db = &failNthGetDB{DB: db, failAt: 1}
			case "finalize":
				s.db = &queryFinalizeFaultDB{DB: db}
			default:
				repo.fault = kind
			}
			if got, err := s.MutateGitHubEnvironment(context.Background(), "actor", request, "create-environment", name, nil, repo); err == nil || got != nil {
				t.Fatalf("%s admitted %+v %v", kind, got, err)
			}
			if repo != nil && repo.commits > 1 {
				t.Fatal("duplicate write")
			}
		})
	}
}
func TestGitHubEnvironmentReaderReconcilesWithoutWriting(t *testing.T) {
	for _, mode := range []string{"found", "cursor", "outage", "foreign", "nil", "missing", "wrong-operation", "get-error", "expired"} {
		t.Run(mode, func(t *testing.T) {
			db, s, repo, request := environmentGitHubFixture(t)
			repo.cursor = `["next"]`
			if _, err := s.MutateGitHubEnvironment(context.Background(), "actor", request, "save-environment-order", "", []string{"prod"}, repo); !errors.Is(err, ErrEnvironmentUncertain) {
				t.Fatalf("pending %v", err)
			}
			repo.cursor = ""
			if mode == "nil" {
				if _, err := s.ReconcileGitHubEnvironmentStatus(context.Background(), "actor", dto.EnvironmentOperationStatusRequest{Scope: request.Scope, OperationID: request.OperationID}, nil); err == nil {
					t.Fatal("nil repository admitted")
				}
				return
			}
			repo.scope.Permission = "read"
			statusRequest := dto.EnvironmentOperationStatusRequest{Scope: request.Scope, OperationID: request.OperationID}
			switch mode {
			case "found":
				repo.found = querySavedHead
			case "cursor":
				repo.cursor = `["later"]`
			case "outage":
				repo.fault = "find"
			case "foreign":
				repo.scope.ActorID = "other"
			case "nil":
				repo = nil
			case "missing":
				statusRequest.Scope.RepositoryID = nil
			case "wrong-operation":
				statusRequest.OperationID = "wrong"
			case "get-error":
				s.db = &failNthGetDB{DB: db, failAt: 2}
			case "expired":
				s.now = func() time.Time { return sharedTestTime.Add(8 * 24 * time.Hour) }
			}
			got, err := s.ReconcileGitHubEnvironmentStatus(context.Background(), "actor", statusRequest, repo)
			switch mode {
			case "found":
				if err != nil || got.Status != "committed" {
					t.Fatalf("proof %+v %v", got, err)
				}
			case "cursor":
				if err != nil || got.Status != "pending" {
					t.Fatalf("frontier %+v %v", got, err)
				}
			case "outage":
				if err != nil || got.Status != "unresolved" {
					t.Fatalf("outage %+v %v", got, err)
				}
			case "expired":
				if err != nil || got.Status != "expired" {
					t.Fatalf("expired %+v %v", got, err)
				}
			default:
				if err == nil {
					t.Fatalf("invalid status %s accepted", mode)
				}
			}
			if repo != nil && repo.commits != 0 {
				t.Fatal("read status wrote provider")
			}
		})
	}
}

type environmentCorruptTx struct {
	dal.ReadwriteTransaction
	mode string
	gets *int
}

func (tx environmentCorruptTx) Get(ctx context.Context, r record.Record) error {
	if _, ok := r.Data().(*models4datatug.EnvironmentOperation); ok {
		*tx.gets++
		if tx.mode == "read" && *tx.gets == 2 {
			return errors.New("final receipt unavailable")
		}
	}
	err := tx.ReadwriteTransaction.Get(ctx, r)
	if err == nil {
		if op, ok := r.Data().(*models4datatug.EnvironmentOperation); ok {
			op.Binding = "corrupt"
		}
	}
	return err
}
func TestGitHubEnvironmentFinalReceiptFence(t *testing.T) {
	for _, mode := range []string{"binding", "read", "set", "reconcile"} {
		t.Run(mode, func(t *testing.T) {
			db, s, repo, mutation := environmentGitHubFixture(t)
			ctx := context.Background()
			if mode == "reconcile" {
				repo.cursor = `["next"]`
				if _, err := s.MutateGitHubEnvironment(ctx, "actor", mutation, "create-environment", "QA", nil, repo); !errors.Is(err, ErrEnvironmentUncertain) {
					t.Fatal(err)
				}
				repo.cursor = ""
				repo.found = querySavedHead
			}
			gets := 0
			s.db = incidentFaultDB{DB: db, wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
				if mode == "set" {
					return environmentFaultWrite{tx, &environmentFault{write: "set"}}
				}
				return environmentCorruptTx{tx, mode, &gets}
			}}
			var err error
			if mode == "reconcile" {
				_, err = s.ReconcileGitHubEnvironmentStatus(ctx, "actor", dto.EnvironmentOperationStatusRequest{Scope: mutation.Scope, OperationID: mutation.OperationID}, repo)
			} else {
				_, err = s.MutateGitHubEnvironment(ctx, "actor", mutation, "create-environment", "QA", nil, repo)
			}
			if err == nil {
				t.Fatal("changed/unavailable final receipt admitted")
			}
			if repo.commits > 1 {
				t.Fatal("receipt failure repeated provider mutation")
			}
		})
	}
	_, s, repo, mutation := environmentGitHubFixture(t)
	if _, err := s.GitHubEnvironmentOperationStatus(context.Background(), "actor", dto.EnvironmentOperationStatusRequest{}); !errors.Is(err, ErrEnvironmentInvalid) {
		t.Fatal(err)
	}
	mutation.OperationID = EnvironmentScopeBinding("actor", mutation.Scope) + ".22222222-2222-4222-8222-222222222222"
	if _, err := s.GitHubEnvironmentOperationStatus(context.Background(), "actor", dto.EnvironmentOperationStatusRequest{Scope: mutation.Scope, OperationID: mutation.OperationID}); err == nil {
		t.Fatal("missing receipt admitted")
	}
	if _, err := s.MutateGitHubEnvironment(context.Background(), "actor", mutation, "create-environment", "QA", nil, repo); err != nil {
		t.Fatal(err)
	}
}
