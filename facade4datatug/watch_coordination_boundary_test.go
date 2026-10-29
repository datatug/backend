package facade4datatug

import (
	"context"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

func TestWatchQueuedScopeRechecksOwningPaidEnvironmentAndSourceContracts(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	scope := WatchCloudScope{SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project, Environment: "prod"}
	binding := HostedProjectEnvironmentBinding{SpaceID: scope.SpaceID, ProjectID: scope.ProjectID, Name: scope.Environment, Sources: []HostedProjectSourceBinding{{Origin: "https://source.example/ovdb", Database: "physical", Collection: "customers"}}}
	for _, mode := range []string{"valid", "nil service", "invalid scope", "metadata read", "environment scan", "demo admission read", "provider failure", "provider capacity", "foreign project", "invalid source", "duplicate environment", "unknown native source", "valid native source", "missing environment"} {
		t.Run(mode, func(t *testing.T) {
			if err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, real dal.ReadTransaction) error {
				var tx dal.ReadTransaction = real
				b := binding
				b.Sources = append([]HostedProjectSourceBinding(nil), binding.Sources...)
				bindings := []HostedProjectEnvironmentBinding{b}
				selected := scope
				s := &CloudWatchService{detective: &DetectiveService{paidEnvironments: paidEnvironmentFixture{bindings: bindings}}}
				switch mode {
				case "nil service":
					s = nil
				case "invalid scope":
					selected.Environment = "../outside"
				case "metadata read":
					tx = hostedInventoryFaultTx{ReadTransaction: real, collection: "projects", get: true}
				case "environment scan":
					tx = lifecycleBoundaryReadTx{ReadTransaction: real, collection: "environments", openErr: errUsageReader}
				case "demo admission read":
					tx = hostedInventoryFaultTx{ReadTransaction: real, collection: m.DetectiveDemoCollection, get: true}
				case "provider failure":
					s.detective.paidEnvironments = mockHostedProjectEnvironmentProvider{fn: func(context.Context, dal.ReadTransaction, string, string) ([]HostedProjectEnvironmentBinding, error) {
						return nil, errUsageReader
					}}
				case "provider capacity":
					bindings = make([]HostedProjectEnvironmentBinding, 101)
				case "foreign project":
					bindings[0].ProjectID = "foreign"
				case "invalid source":
					bindings[0].Sources[0].Origin = "http://not-admitted.invalid"
				case "duplicate environment":
					bindings = append(bindings, b)
				case "unknown native source":
					bindings[0].NativeSources = []string{"unknown"}
				case "valid native source":
					bindings[0].Sources = nil
					bindings[0].NativeSources = []string{m.ShippingSourceID}
				case "missing environment":
					bindings[0].Name = "different"
				}
				if s != nil && mode != "provider failure" {
					s.detective.paidEnvironments = paidEnvironmentFixture{bindings: bindings}
				}
				err := s.requireCurrentWatchEnvironment(ctx, tx, selected)
				if mode == "valid" || mode == "valid native source" {
					if err != nil {
						t.Fatal("owning server environment denied", err)
					}
				} else if err == nil {
					t.Fatal("queued metadata bypassed current source/environment admission", mode)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWatchEnrollmentCoordinationReadFailuresAndMissingCanonicalBinding(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	if err := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		if err := f.s.requireEnrollmentCoordination(ctx, tx, f.scope); err == nil {
			t.Fatal("missing canonical binding accepted")
		}
		fault := hostedInventoryFaultTx{ReadTransaction: tx, collection: "projects", get: true}
		if err := f.s.requireEnrollmentCoordination(ctx, fault, f.scope); err == nil {
			t.Fatal("coordination read failure ignored")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWatchCoordinationReplayRepairRollsBackFailedSharedFence(t *testing.T) {
	f := newWatchAuthorityMultiownerFixture(t)
	ctx := context.Background()
	request := WatchEnrollmentRequest{OperationID: "repair-fence", SourceIDs: f.sourceIDs}
	first, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	if err != nil {
		t.Fatal(err)
	}
	watchCoordinationSet(t, f, nil)
	base := f.s.db
	f.s.db = sharedQueryWriteFaultDB{DB: base, setErrCollection: projectLifecycleCollection}
	if _, err = f.s.EnrollRunner(ctx, "actor", f.scope, request); err == nil {
		t.Fatal("repair acknowledged without shared generation")
	}
	f.s.db = base
	if len(watchCoordinationRead(t, f).CoordinationByEnvironment) != 0 {
		t.Fatal("failed repair persisted coordination")
	}
	replay, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	if err != nil || replay.Enrollment.ID != first.Enrollment.ID {
		t.Fatal("same enrollment repair could not recover", replay, err)
	}
}
