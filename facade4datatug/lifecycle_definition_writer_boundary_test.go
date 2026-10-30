package facade4datatug

import (
	"context"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

type lifecycleControlFaultDB struct {
	dal.DB
	readAt, reads int
	setAt, sets   int
}
type lifecycleControlFaultTx struct {
	dal.ReadwriteTransaction
	owner *lifecycleControlFaultDB
}

func (db *lifecycleControlFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, lifecycleControlFaultTx{tx, db})
	}, options...)
}
func (tx lifecycleControlFaultTx) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == projectLifecycleCollection && r.Key().ID == "control" {
		tx.owner.reads++
		if tx.owner.reads == tx.owner.readAt {
			return errUsageReader
		}
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx lifecycleControlFaultTx) Set(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == projectLifecycleCollection && r.Key().ID == "control" {
		tx.owner.sets++
		if tx.owner.sets == tx.owner.setAt {
			return errUsageReader
		}
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}

func TestDefinitionWritersRollbackEveryLifecycleControlReadAndCommit(t *testing.T) {
	for _, kind := range []string{"board", "meaning", "query", "environment", "component", "mapping", "demo birth", "project birth"} {
		setup := func(t *testing.T) (*SharedProjectService, func() error) {
			ctx := context.Background()
			switch kind {
			case "board":
				s, r, space := assetFixture(t)
				return s.project, func() error { _, e := s.SaveProjectBoard(ctx, "actor", space, r); return e }
			case "component":
				s, a, _ := shippingPublishedFixture(t)
				r := componentRequest(a)
				return s.project, func() error { _, e := s.InstallShippingComponent(ctx, "actor", r); return e }
			case "mapping":
				service, _, request := nativeSemanticMappingFixture(t)
				return service.project, func() error { _, e := service.AddNativeSemanticMapping(ctx, "actor", request); return e }
			case "demo birth":
				_, project := newHostedLifecycleProject(t)
				detective, e := NewDetectiveService(project, nil)
				if e != nil {
					t.Fatal(e)
				}
				if e = detective.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); e != nil {
					t.Fatal(e)
				}
				services, e := NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{project.db}, Detective: detective})
				if e != nil {
					t.Fatal(e)
				}
				return services.Project, func() error {
					_, e := services.Detective.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "fence-demo-birth"})
					return e
				}
			case "project birth":
				_, project := newHostedLifecycleProject(t)
				services, e := NewHostedProjectLifecycleServices(HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{project.db}})
				if e != nil {
					t.Fatal(e)
				}
				return services.Project, func() error { _, e := services.Project.Create(ctx, sharedCommand()); return e }
			default:
				f := newLifecyclePersistenceFixture(t)
				switch kind {
				case "meaning":
					catalog, e := f.project.ReadProjectMeanings(ctx, "actor", f.scope.SpaceID, f.scope.Project)
					if e != nil {
						t.Fatal(e)
					}
					r := meaningWrite("fence-meaning", catalog.Revision, "person", "Person")
					return f.project, func() error {
						_, e := f.project.ChangeProjectMeanings(ctx, "actor", f.scope.SpaceID, f.scope.Project, r)
						return e
					}
				case "query":
					r := sharedQuerySaveRequest(f.scope.Project, "fence-query")
					r.Query.ID = "unrelated"
					r.Query.ConnectionID = ""
					return f.project, func() error { _, e := f.project.SaveSharedProjectQuery(ctx, "actor", f.scope.SpaceID, r); return e }
				case "environment":
					state, e := f.project.ReadEnvironmentState(ctx, "actor", dto.EnvironmentScope{StoreID: m.FirestoreStoreID, ProjectID: f.scope.Project, SpaceID: &f.scope.SpaceID})
					if e != nil {
						t.Fatal(e)
					}
					r := dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111"}, Name: "training"}
					return f.project, func() error { _, e := f.project.CreateEnvironment(ctx, "actor", r); return e }
				}
			}
			t.Fatal("unsupported fixture", kind)
			return nil, nil
		}
		t.Run(kind, func(t *testing.T) {
			project, call := setup(t)
			probe := &lifecycleControlFaultDB{DB: project.db}
			project.db = probe
			if e := call(); e != nil {
				t.Fatal("baseline owning operation", e)
			}
			if probe.reads == 0 {
				t.Fatal("owning operation did not read shared generation")
			}
			for at := 1; at <= probe.reads; at++ {
				t.Run("read-"+string(rune('0'+at)), func(t *testing.T) {
					project, call := setup(t)
					base := project.db
					fault := &lifecycleControlFaultDB{DB: base, readAt: at}
					project.db = fault
					if e := call(); e == nil || fault.reads != at {
						t.Fatal("lifecycle read failure acknowledged", at, fault.reads, e)
					}
					project.db = base
					if e := call(); e != nil {
						t.Fatal("same operation failed after rollback", e)
					}
				})
			}
			t.Run("commit", func(t *testing.T) {
				project, call := setup(t)
				base := project.db
				project.db = sharedQueryWriteFaultDB{DB: base, setErrCollection: projectLifecycleCollection}
				if e := call(); e == nil {
					t.Fatal("lifecycle commit failure acknowledged")
				}
				project.db = base
				if e := call(); e != nil {
					t.Fatal("same operation failed after commit rollback", e)
				}
			})
		})
	}
}

func TestWorkUnitPreparesOneReferenceFenceAndRejectsInvalidOwnerContext(t *testing.T) {
	var absent *workUnit
	if e := absent.prepareReferences(context.Background(), "actor"); e == nil {
		t.Fatal("nil Work unit accepted")
	}
	f := newWorkTestFixture(t)
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		unit := &workUnit{tx: tx, space: f.space, project: f.project}
		if e := unit.prepareReferences(ctx, "actor"); e == nil {
			t.Fatal("zero Work clock accepted")
		}
		unit.at = sharedTestTime
		if e := unit.prepareReferences(ctx, "actor"); e != nil {
			return e
		}
		if e := unit.prepareReferences(ctx, "actor"); e != nil {
			return e
		}
		return unit.flush(ctx)
	}); e != nil {
		t.Fatal(e)
	}
	for _, failure := range []string{"read", "commit"} {
		t.Run(failure, func(t *testing.T) {
			f := newWorkTestFixture(t)
			base := f.s.project.db
			fault := sharedQueryWriteFaultDB{DB: base}
			if failure == "read" {
				fault.collection = projectLifecycleCollection
				fault.err = errUsageReader
			} else {
				fault.setErrCollection = projectLifecycleCollection
			}
			f.s.project.db = fault
			request := m.WorkAction{OperationID: "fence-create", Action: "create", Draft: &m.WorkDraft{Type: "task", Title: "Fence guard", Priority: "normal"}}
			if _, e := f.request(request); e == nil {
				t.Fatal("Work acknowledged failed lifecycle fence")
			}
			f.s.project.db = base
			if _, e := f.request(request); e != nil {
				t.Fatal("Work operation did not recover after rollback", e)
			}
		})
	}
}
