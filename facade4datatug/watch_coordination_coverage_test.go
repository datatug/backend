package facade4datatug

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/datatug/datatug-core/pkg/dto"
)

func watchCoordinationRead(t *testing.T, f watchAuthorityFixture) models4datatug.SharedLinkedProject {
	t.Helper()
	r, p := models4datatug.NewSharedLinkedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
	if err := f.s.db.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return *p
}

func watchCoordinationSet(t *testing.T, f watchAuthorityFixture, entries map[string]models4datatug.WatchCoordination) {
	t.Helper()
	r, _ := models4datatug.NewSharedLinkedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
	if err := f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, r.Key(), []update.Update{update.ByFieldName("coordinationByEnvironment", entries)})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWatchCoordinationTrustedEndpointAndScopeValidation(t *testing.T) {
	scope := WatchCloudScope{SpaceID: "space", ProjectID: "project", Environment: "training"}
	canonical := "https://api.sneat.cloud/v0/datatug/watch/space/project/training"
	if got := defaultWatchCoordinatorEndpoint(scope); got != canonical {
		t.Fatal("default endpoint drift", got)
	}
	s := &CloudWatchService{coordinatorEndpoint: defaultWatchCoordinatorEndpoint}
	for _, endpoint := range []string{canonical, "http://127.0.0.1:18000/v0/datatug/watch/space/project/training", "http://[::1]:18000/v0/datatug/watch/space/project/training"} {
		s.coordinatorEndpoint = func(WatchCloudScope) string { return endpoint }
		got, err := s.expectedCoordination(scope)
		if err != nil || got != (models4datatug.WatchCoordination{Endpoint: endpoint, Namespace: scope.SpaceID}) {
			t.Fatal("trusted scoped endpoint rejected", got, err)
		}
	}
	for _, endpoint := range []string{"%", "https:/missing-host", "https://secret@example.test/v0/datatug/watch/space/project/training", canonical + "?token=secret", canonical + "#fragment", "https:opaque", canonical + "/", "http://example.test/v0/datatug/watch/space/project/training", "ftp://example.test/v0/datatug/watch/space/project/training", "https://example.test/v0/datatug/watch/other/project/training"} {
		t.Run(endpoint, func(t *testing.T) {
			s.coordinatorEndpoint = func(WatchCloudScope) string { return endpoint }
			got, err := s.expectedCoordination(scope)
			requireWatchAuthorityError(t, err, watch.ErrInvalid)
			if got != (models4datatug.WatchCoordination{}) {
				t.Fatal("invalid authority leaked metadata", got)
			}
		})
	}
	for _, service := range []*CloudWatchService{nil, {}} {
		_, err := service.expectedCoordination(scope)
		requireWatchAuthorityError(t, err, watch.ErrInvalid)
	}
	s.coordinatorEndpoint = defaultWatchCoordinatorEndpoint
	_, err := s.expectedCoordination(WatchCloudScope{})
	requireWatchAuthorityError(t, err, watch.ErrInvalid)
	if ref, err := s.coordinationForScope(scope, nil); err != nil || ref != nil {
		t.Fatal("missing descriptor must permit setup", ref, err)
	}
	entry := models4datatug.WatchCoordination{Endpoint: canonical, Namespace: scope.SpaceID}
	ref, err := s.coordinationForScope(scope, map[string]models4datatug.WatchCoordination{"training": entry})
	if err != nil || ref == nil || ref.Endpoint != canonical || ref.Namespace != scope.SpaceID {
		t.Fatal("matching descriptor", ref, err)
	}
	entry.Namespace = "other-space"
	_, err = s.coordinationForScope(scope, map[string]models4datatug.WatchCoordination{"training": entry})
	requireWatchAuthorityError(t, err, watch.ErrConflict)
	s.coordinatorEndpoint = nil
	_, err = s.coordinationForScope(scope, map[string]models4datatug.WatchCoordination{"training": entry})
	requireWatchAuthorityError(t, err, watch.ErrInvalid)
}

func TestWatchCoordinationEnrollmentPreservesEnvironmentsAndProjectLifecycle(t *testing.T) {
	f := newWatchAuthorityMultiownerFixture(t)
	ctx := context.Background()
	other := f.scope
	other.Environment = "prod"
	if err := f.s.detective.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{
		{SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID, Name: "training", NativeSources: []string{models4datatug.ShippingSourceID}},
		{SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID, Name: "prod", NativeSources: []string{models4datatug.ShippingSourceID}},
	}}); err != nil {
		t.Fatal(err)
	}
	before := watchCoordinationRead(t, f)
	user, err := f.s.ForUser(ctx, "actor", f.scope)
	if err != nil || user.(*watchdaemon.Server).Coordination != nil {
		t.Fatal("unconfigured project must allow setup", user, err)
	}
	request := WatchEnrollmentRequest{OperationID: "coordination-first", SourceIDs: f.sourceIDs}
	first, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	if err != nil || first.Token == "" {
		t.Fatal(first, err)
	}
	training, err := f.s.expectedCoordination(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	user, err = f.s.ForUser(ctx, "bob", f.scope)
	if err != nil || *user.(*watchdaemon.Server).Coordination != (watchdaemon.CoordinatorReference{Endpoint: training.Endpoint, Namespace: training.Namespace}) {
		t.Fatal("identity descriptor is not canonical", err)
	}
	second, err := f.s.EnrollRunner(ctx, "bob", other, WatchEnrollmentRequest{OperationID: "coordination-second", SourceIDs: f.sourceIDs})
	if err != nil || second.Token == "" {
		t.Fatal(second, err)
	}
	prod, err := f.s.expectedCoordination(other)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]models4datatug.WatchCoordination{"training": training, "prod": prod}
	after := watchCoordinationRead(t, f)
	if !reflect.DeepEqual(after.CoordinationByEnvironment, want) || !reflect.DeepEqual(after.WithRelatedAndIDs, before.WithRelatedAndIDs) {
		t.Fatal("enrollment replaced project graph or another environment", after)
	}
	replay, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	if err != nil || replay.Token != "" || !reflect.DeepEqual(first.Enrollment, replay.Enrollment) {
		t.Fatal("lost-response replay changed enrollment", replay, err)
	}
	// Canonical environment mutation patches its metadata rather than replacing
	// the shared project. Both environment descriptors and linkage must survive.
	scope := dto.EnvironmentScope{StoreID: "firestore", SpaceID: &f.scope.SpaceID, ProjectID: f.scope.ProjectID}
	state, err := f.s.detective.project.ReadEnvironmentState(ctx, "actor", scope)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.s.detective.project.CreateEnvironment(ctx, "actor", dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111"}, Name: "QA"})
	if err != nil {
		t.Fatal(err)
	}
	if got := watchCoordinationRead(t, f); !reflect.DeepEqual(got.CoordinationByEnvironment, want) || !reflect.DeepEqual(got.WithRelatedAndIDs, before.WithRelatedAndIDs) {
		t.Fatal("environment mutation erased descriptor or linkage", got)
	}
	raw, err := f.s.detective.project.ReadSharedProjectSummary(ctx, "bob", f.scope.SpaceID, f.scope.ProjectID)
	var summary models4datatug.Project
	if err != nil || json.Unmarshal(raw, &summary) != nil || !reflect.DeepEqual(summary.CoordinationByEnvironment, want) {
		t.Fatal("summary dropped descriptor", string(raw), err)
	}
	encoded, err := json.Marshal(watchCoordinationRead(t, f))
	var roundtrip models4datatug.SharedLinkedProject
	if err != nil || json.Unmarshal(encoded, &roundtrip) != nil || !reflect.DeepEqual(roundtrip.CoordinationByEnvironment, want) || !reflect.DeepEqual(roundtrip.WithRelatedAndIDs, before.WithRelatedAndIDs) {
		t.Fatal("project serializer dropped descriptor or graph", err)
	}
}

func TestWatchCoordinationReplayRequiresCurrentManagerAndRepairsOnlyMissingMetadata(t *testing.T) {
	f := newWatchAuthorityMultiownerFixture(t)
	ctx := context.Background()
	request := WatchEnrollmentRequest{OperationID: "coordination-replay", SourceIDs: f.sourceIDs}
	first, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	if err != nil {
		t.Fatal(err)
	}
	canonical := watchCoordinationRead(t, f).CoordinationByEnvironment
	watchCoordinationSet(t, f, nil)
	_, _, err = f.s.ForRunner(ctx, first.Token, f.scope)
	requireWatchAuthorityError(t, err, watch.ErrConflict)
	_, err = f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: first.Enrollment.ID, ExpectedRevision: 1}, false)
	requireWatchAuthorityError(t, err, watch.ErrConflict)
	watchAuthoritySetActorRole(t, f, string(models4datatug.ProjectRoleContributor))
	denied, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	requireWatchAuthorityError(t, err, watch.ErrForbidden)
	if denied.Token != "" || len(watchCoordinationRead(t, f).CoordinationByEnvironment) != 0 {
		t.Fatal("replay restored metadata without current manager permission")
	}
	watchAuthoritySetActorRole(t, f, string(models4datatug.ProjectRoleOwner))
	replay, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	if err != nil || replay.Token != "" || !reflect.DeepEqual(replay.Enrollment, first.Enrollment) || !reflect.DeepEqual(watchCoordinationRead(t, f).CoordinationByEnvironment, canonical) {
		t.Fatal("authorized replay failed to restore canonical descriptor atomically", replay, err)
	}
	if _, _, err = f.s.ForRunner(ctx, first.Token, f.scope); err != nil {
		t.Fatal("repair changed valid owner token", err)
	}
	conflicting := map[string]models4datatug.WatchCoordination{f.scope.Environment: {Endpoint: "https://attacker.test/coordinator", Namespace: f.scope.SpaceID}}
	watchCoordinationSet(t, f, conflicting)
	_, err = f.s.ForUser(ctx, "actor", f.scope)
	requireWatchAuthorityError(t, err, watch.ErrConflict)
	_, _, err = f.s.ForRunner(ctx, first.Token, f.scope)
	requireWatchAuthorityError(t, err, watch.ErrConflict)
	_, err = f.s.EnrollRunner(ctx, "actor", f.scope, request)
	requireWatchAuthorityError(t, err, watch.ErrConflict)
	if !reflect.DeepEqual(watchCoordinationRead(t, f).CoordinationByEnvironment, conflicting) {
		t.Fatal("enrollment silently overwrote conflicting project authority")
	}
}

func TestWatchCoordinationEnrollmentFailuresRollbackDescriptorAndGrant(t *testing.T) {
	for _, replay := range []bool{false, true} {
		for _, boundary := range []struct{ kind, table string }{{"update", "projects"}, {"insert", "watchRunnerEnrollments"}} {
			if replay && boundary.kind == "insert" {
				continue // A replay does not insert a new grant.
			}
			t.Run(boundary.kind+"/replay="+map[bool]string{false: "false", true: "true"}[replay], func(t *testing.T) {
				f := newWatchAuthorityMultiownerFixture(t)
				ctx := context.Background()
				request := WatchEnrollmentRequest{OperationID: "coordination-rollback", SourceIDs: f.sourceIDs}
				var first WatchEnrollmentResult
				var err error
				if replay {
					first, err = f.s.EnrollRunner(ctx, "actor", f.scope, request)
					if err != nil {
						t.Fatal(err)
					}
					watchCoordinationSet(t, f, nil)
				}
				raw := f.s.db
				fault := &watchAuthorityFault{kind: boundary.kind, table: boundary.table, at: 1}
				f.s.db = watchAuthorityFaultDB{raw, fault}
				failed, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
				requireWatchAuthorityError(t, err, errWatchAuthority)
				if !fault.triggered || failed.Token != "" {
					t.Fatal("failure was not exercised or leaked credential", failed)
				}
				f.s.db = raw
				if len(watchCoordinationRead(t, f).CoordinationByEnvironment) != 0 {
					t.Fatal("failed transaction committed project descriptor")
				}
				page, err := f.s.ListEnrollments(ctx, "actor", f.scope, "")
				if err != nil || len(page.Enrollments) != map[bool]int{false: 0, true: 1}[replay] {
					t.Fatal("partial or lost grant", page, err)
				}
				retry, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
				if err != nil || len(watchCoordinationRead(t, f).CoordinationByEnvironment) != 1 || replay && (!reflect.DeepEqual(retry.Enrollment, first.Enrollment) || retry.Token != "") || !replay && retry.Token == "" {
					t.Fatal("retry did not commit exactly one descriptor and grant", retry, err)
				}
			})
		}
	}
}

func TestWatchCoordinationTransactionReadAndConfigurationErrorsPropagate(t *testing.T) {
	f := newWatchAuthorityMultiownerFixture(t)
	ctx := context.Background()
	for _, helper := range []string{"prepare", "require"} {
		err := f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			fault := &watchAuthorityFault{kind: "get", table: "projects", at: 1}
			reader := watchAuthorityFaultRead{tx, fault}
			if helper == "prepare" {
				_, _, err := f.s.prepareEnrollmentCoordination(ctx, reader, f.scope)
				return err
			}
			return f.s.requireEnrollmentCoordination(ctx, reader, f.scope)
		})
		requireWatchAuthorityError(t, err, errWatchAuthority)
	}
	f.s.coordinatorEndpoint = func(WatchCloudScope) string { return "http://external.test/" }
	err := f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, _, err := f.s.prepareEnrollmentCoordination(ctx, tx, f.scope)
		return err
	})
	requireWatchAuthorityError(t, err, watch.ErrInvalid)
	watchCoordinationSet(t, f, map[string]models4datatug.WatchCoordination{f.scope.Environment: {Endpoint: "https://other.test/", Namespace: f.scope.SpaceID}})
	err = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, _, err := f.s.prepareEnrollmentCoordination(ctx, tx, f.scope)
		return err
	})
	requireWatchAuthorityError(t, err, watch.ErrInvalid)
	f.s.coordinatorEndpoint = defaultWatchCoordinatorEndpoint
	err = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f.s.requireEnrollmentCoordination(ctx, tx, f.scope)
	})
	requireWatchAuthorityError(t, err, watch.ErrConflict)
}
