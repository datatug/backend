package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"reflect"
	"testing"
)

var errEnvironmentStorageOutage = errors.New("environment storage outage")

type environmentFault struct {
	at, n int
	hit   bool
	write string
}

func (f *environmentFault) check() error {
	f.n++
	if f.at == f.n {
		f.hit = true
		return errEnvironmentStorageOutage
	}
	return nil
}

type environmentFaultRead struct {
	dal.ReadTransaction
	f *environmentFault
}

func (tx environmentFaultRead) Get(ctx context.Context, r record.Record) error {
	if err := tx.f.check(); err != nil {
		return err
	}
	return tx.ReadTransaction.Get(ctx, r)
}
func (tx environmentFaultRead) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if err := tx.f.check(); err != nil {
		return nil, err
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

type environmentFaultWrite struct {
	dal.ReadwriteTransaction
	f *environmentFault
}

func (tx environmentFaultWrite) Get(ctx context.Context, r record.Record) error {
	if err := tx.f.check(); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx environmentFaultWrite) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if err := tx.f.check(); err != nil {
		return nil, err
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}
func (tx environmentFaultWrite) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	if tx.f.write == "insert" {
		tx.f.hit = true
		return errEnvironmentStorageOutage
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, o...)
}
func (tx environmentFaultWrite) Set(ctx context.Context, r record.Record) error {
	if tx.f.write == "set" {
		tx.f.hit = true
		return errEnvironmentStorageOutage
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}
func (tx environmentFaultWrite) Update(ctx context.Context, k *record.Key, u []update.Update, o ...dal.Precondition) error {
	if tx.f.write == "update" {
		tx.f.hit = true
		return errEnvironmentStorageOutage
	}
	return tx.ReadwriteTransaction.Update(ctx, k, u, o...)
}
func environmentWrapDB(db dal.DB, f *environmentFault) dal.DB {
	return incidentFaultDB{DB: db, wrapRO: func(tx dal.ReadTransaction) dal.ReadTransaction { return environmentFaultRead{tx, f} }, wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction { return environmentFaultWrite{tx, f} }}
}
func TestEnvironmentHostedStorageFailuresRollBack(t *testing.T) {
	for _, operation := range []string{"read", "summary", "create", "order", "status"} {
		for failAt := 1; failAt <= 28; failAt++ {
			t.Run(fmt.Sprintf("%s/%d", operation, failAt), func(t *testing.T) {
				db, s, state := hostedEnvironmentFixture(t)
				ctx := context.Background()
				mutation := dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111"}
				if operation == "status" {
					if _, err := s.CreateEnvironment(ctx, "actor", dto.CreateEnvironmentRequest{EnvironmentMutation: mutation, Name: "QA"}); err != nil {
						t.Fatal(err)
					}
				}
				fault := &environmentFault{at: failAt}
				s.db = environmentWrapDB(db, fault)
				var err error
				var read *dto.EnvironmentState
				switch operation {
				case "read":
					read, err = s.ReadEnvironmentState(ctx, "actor", state.Scope)
				case "summary":
					_, err = s.ReadSharedProjectSummary(ctx, "actor", *state.Scope.SpaceID, state.Scope.ProjectID)
				case "create":
					_, err = s.CreateEnvironment(ctx, "actor", dto.CreateEnvironmentRequest{EnvironmentMutation: mutation, Name: "QA"})
				case "order":
					_, err = s.SaveEnvironmentOrder(ctx, "actor", dto.SaveEnvironmentOrderRequest{EnvironmentMutation: mutation, EnvironmentOrder: []string{}})
				case "status":
					_, err = s.EnvironmentOperationStatus(ctx, "actor", dto.EnvironmentOperationStatusRequest{Scope: state.Scope, OperationID: mutation.OperationID})
				}
				if fault.hit && err == nil && operation == "read" {
					if read == nil || read.Capabilities.CanCreateEnvironment || read.Capabilities.CanWriteOrder || !read.Capabilities.CanReadOrder || !reflect.DeepEqual(read.Environments, state.Environments) || !reflect.DeepEqual(read.Order, state.Order) {
						t.Fatalf("tolerated entitlement fault exposed unsafe state %+v", read)
					}
				}
				if fault.hit && err == nil && operation != "read" {
					t.Fatalf("outage hidden %v", err)
				}
				if fault.hit && (operation == "create" || operation == "order") {
					s.db = db
					after, e := s.ReadEnvironmentState(ctx, "actor", state.Scope)
					if e != nil || (after.Revision != state.Revision || !reflect.DeepEqual(after.Environments, state.Environments) || !reflect.DeepEqual(after.Order, state.Order) || !reflect.DeepEqual(after.SavedOrder, state.SavedOrder)) {
						t.Fatalf("partial metadata %+v %v", after, e)
					}
				}
			})
		}
	}
	for _, write := range []string{"insert", "set", "update"} {
		t.Run(write, func(t *testing.T) {
			db, s, state := hostedEnvironmentFixture(t)
			f := &environmentFault{write: write}
			s.db = environmentWrapDB(db, f)
			_, err := s.CreateEnvironment(context.Background(), "actor", dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111"}, Name: "QA"})
			if !f.hit || !errors.Is(err, errEnvironmentStorageOutage) {
				t.Fatal(err)
			}
		})
	}
}
func TestGitHubEnvironmentTransactionStorageFailures(t *testing.T) {
	for _, operation := range []string{"mutate", "status", "reconcile"} {
		for at := 1; at <= 40; at++ {
			t.Run(fmt.Sprintf("%s/%d", operation, at), func(t *testing.T) {
				db, s, repo, mutation := environmentGitHubFixture(t)
				ctx := context.Background()
				if operation != "mutate" {
					repo.cursor = `["next"]`
					if _, err := s.MutateGitHubEnvironment(ctx, "actor", mutation, "create-environment", "QA", nil, repo); !errors.Is(err, ErrEnvironmentUncertain) {
						t.Fatal(err)
					}
					repo.cursor = ""
					repo.found = querySavedHead
				}
				f := &environmentFault{at: at}
				s.db = environmentWrapDB(db, f)
				var err error
				switch operation {
				case "mutate":
					_, err = s.MutateGitHubEnvironment(ctx, "actor", mutation, "create-environment", "QA", nil, repo)
				case "status":
					_, err = s.GitHubEnvironmentOperationStatus(ctx, "actor", dto.EnvironmentOperationStatusRequest{Scope: mutation.Scope, OperationID: mutation.OperationID})
				case "reconcile":
					_, err = s.ReconcileGitHubEnvironmentStatus(ctx, "actor", dto.EnvironmentOperationStatusRequest{Scope: mutation.Scope, OperationID: mutation.OperationID}, repo)
				}
				if f.hit && err == nil {
					t.Fatal("storage fault became successful receipt")
				}
				if repo.commits > 1 {
					t.Fatal("duplicate effect")
				}
			})
		}
	}
}
func TestEnvironmentStateRejectsInvalidMembership(t *testing.T) {
	if _, err := BuildGitHubEnvironmentState("actor", dto.EnvironmentScope{}, "head", nil, []dto.EnvironmentBrief{{ID: string([]byte{255})}}, true); err == nil {
		t.Fatal("invalid membership admitted")
	}
	meta := &models4datatug.SharedEnvironmentMetadata{}
	if _, err := hostedEnvironmentState("actor", dto.EnvironmentScope{}, meta, []dto.EnvironmentBrief{{ID: "ok"}}, false); err != nil {
		t.Fatal(err)
	}
}
