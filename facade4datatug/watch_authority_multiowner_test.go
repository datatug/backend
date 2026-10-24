package facade4datatug

import (
	"context"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
)

func newWatchAuthorityMultiownerFixture(t *testing.T) watchAuthorityFixture {
	t.Helper()
	ctx := context.Background()
	db, project := sharedProjectQueryServiceFixture(t)
	ref, e := project.Create(ctx, sharedCommand())
	if e != nil {
		t.Fatal(e)
	}
	detective, e := NewDetectiveService(project, nil)
	if e != nil {
		t.Fatal(e)
	}
	binding := HostedProjectEnvironmentBinding{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Name: "training", NativeSources: []string{models4datatug.ShippingSourceID}}
	if e = detective.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}); e != nil {
		t.Fatal(e)
	}
	if e = detective.ConfigureShippingSQL(); e != nil {
		t.Fatal(e)
	}
	action := models4datatug.ShippingAction{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "watch-multiowner-init", Action: "initialize"}
	if _, e = detective.ShippingAction(ctx, "actor", action); e != nil {
		t.Fatal(e)
	}
	if _, e = detective.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: action.SourceID, Environment: "training", OperationID: "watch-multiowner-publish", Enabled: true}); e != nil {
		t.Fatal(e)
	}
	shippingSaveTestQuery(t, detective, action, shippingSQLDefinition("SELECT a.assignment_id AS n FROM requests r JOIN attempts t ON t.request_id=r.request_id JOIN assignments a ON a.attempt_id=t.attempt_id WHERE r.order_id=@order_id"))
	check := shippingSaveTestCheck(t, detective, action, "watch-multiowner-check", "shipping/receipt")
	bob := contactFixtureRef(ref.SpaceID, "watch-bob")
	seedProjectContact(t, db, bob, "bob", true)
	linkActivityContact(t, db, projectFixtureRef(ref.SpaceID, ref.ProjectID), bob, string(models4datatug.ProjectRoleOwner))
	s, e := NewCloudWatchService(CloudWatchOptions{DB: watchAuthorityDB{db}, Detective: detective, Now: func() time.Time { return sharedTestTime }, Identity: func(_ context.Context, _ dal.ReadTransaction, user string) (watch.RecipientAuthority, error) {
		return watch.RecipientAuthority{AccountID: "personal-1", Email: user + "@example.test"}, nil
	}, ProjectUIBase: func(WatchCloudScope) string { return "https://datatug.app/space/space/store/firestore/project/project" }, Enqueue: func(context.Context, string, time.Duration) error { return nil }})
	if e != nil {
		t.Fatal(e)
	}
	scope := WatchCloudScope{ref.SpaceID, ref.ProjectID, "training"}
	sources, e := s.Sources(ctx, "bob", scope)
	if e != nil {
		t.Fatal(e)
	}
	ids := []string{}
	for _, source := range sources {
		ids = append(ids, source.ID)
	}
	d := watch.Definition{Scope: scope.Scope(), ID: "alice-personal", Title: "Alice private watch context", Visibility: "personal", Owner: "actor", CheckID: check.ID, CheckVersion: "1", Schedule: watch.Schedule{IntervalSeconds: 5}, Trigger: "becomes_true", Mode: "continuous", InitialObservation: "baseline"}
	return watchAuthorityFixture{s, scope, d, ids}
}
func TestWatchAuthorityPersonalClaimsBelongToEnrollmentOwner(t *testing.T) {
	f := newWatchAuthorityMultiownerFixture(t)
	at := sharedTestTime
	f.s.now = func() time.Time { return at }
	ctx := context.Background()
	handler, e := f.s.ForUser(ctx, "actor", f.scope)
	if e != nil {
		t.Fatal(e)
	}
	ownerStore := handler.(*watchdaemon.Server).Store.(*watch.Store)
	owner := watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}
	d, e := ownerStore.PutDefinition(ctx, owner, f.definition, "personal", 0)
	if e != nil {
		t.Fatal(e)
	}
	bob, e := f.s.EnrollRunner(ctx, "bob", f.scope, WatchEnrollmentRequest{OperationID: "bob-runner", SourceIDs: f.sourceIDs})
	if e != nil {
		t.Fatal(e)
	}
	server, identity, e := f.s.ForRunner(ctx, bob.Token, f.scope)
	if e != nil {
		t.Fatal(e)
	}
	runnerStore := server.Store.(*watch.Store)
	if e = runnerStore.RegisterRunner(ctx, identity); e != nil {
		t.Fatal(e)
	}
	if e = ownerStore.Reconcile(ctx); e != nil {
		t.Fatal(e)
	}
	claim, e := runnerStore.ClaimDue(ctx, identity)
	if e != nil || claim != nil {
		t.Fatal("Bob received Alice personal Watch", claim, e)
	}
	at = at.Add(6 * time.Second)
	d.Visibility = "shared"
	d, e = ownerStore.PutDefinition(ctx, owner, d, "share", d.Version)
	if e != nil {
		t.Fatal(e)
	}
	if e = ownerStore.Reconcile(ctx); e != nil {
		t.Fatal(e)
	}
	claim, e = runnerStore.ClaimDue(ctx, identity)
	if e != nil || claim == nil || claim.Definition.Owner != "actor" || claim.Definition.Visibility != "shared" {
		t.Fatal("explicitly shared Watch unavailable across owners", claim, e)
	}
}
func TestWatchAuthorityRotationIsOwnerOnlyAndManagerMayRevoke(t *testing.T) {
	f := newWatchAuthorityMultiownerFixture(t)
	ctx := context.Background()
	alice, e := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "alice-runner", SourceIDs: f.sourceIDs})
	if e != nil {
		t.Fatal(e)
	}
	denied, e := f.s.ChangeEnrollment(ctx, "bob", f.scope, WatchEnrollmentMutation{ID: alice.Enrollment.ID, ExpectedRevision: 1}, false)
	requireWatchAuthorityError(t, e, watch.ErrForbidden)
	if denied.Token != "" {
		t.Fatal("manager received owner's rotated secret")
	}
	if _, _, e = f.s.ForRunner(ctx, alice.Token, f.scope); e != nil {
		t.Fatal("denied rotation changed valid owner token", e)
	}
	rotated, e := f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: alice.Enrollment.ID, ExpectedRevision: 1}, false)
	if e != nil || rotated.Token == "" || rotated.Enrollment.OwnerID != "actor" {
		t.Fatal(rotated, e)
	}
	revoked, e := f.s.ChangeEnrollment(ctx, "bob", f.scope, WatchEnrollmentMutation{ID: alice.Enrollment.ID, ExpectedRevision: 2}, true)
	if e != nil || !revoked.Enrollment.Revoked || revoked.Token != "" || revoked.Enrollment.OwnerID != "actor" {
		t.Fatal("manager revoke failed or transferred ownership", revoked, e)
	}
	if _, _, e = f.s.ForRunner(ctx, rotated.Token, f.scope); e != watch.ErrForbidden {
		t.Fatal("revoked owner token remains active", e)
	}
}
