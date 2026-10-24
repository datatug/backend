package facade4datatug

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
)

func TestWatchBundleBusinessReplayChangesArtifactWithoutChangingSemanticSource(t *testing.T) {
	ctx := context.Background()
	service, action, _ := shippingPublishedFixture(t)
	query := shippingSQLDefinition("SELECT a.assignment_id AS n FROM requests r JOIN attempts t ON t.request_id=r.request_id JOIN assignments a ON a.attempt_id=t.attempt_id WHERE r.order_id=@order_id")
	shippingSaveTestQuery(t, service, action, query)
	check := shippingSaveTestCheck(t, service, action, "watch-assignment", "shipping/receipt")
	cloud := &CloudWatchService{detective: service}
	definition := watch.Definition{Scope: watch.Scope{Namespace: action.SpaceID, Project: action.ProjectID, Environment: "demo"}, Owner: "actor", CheckID: check.ID}
	load := func() WatchExecutionBundle {
		t.Helper()
		var bundle WatchExecutionBundle
		err := service.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			var err error
			bundle, err = cloud.bundleInTx(ctx, tx, definition)
			if err != nil {
				return err
			}
			return attachWatchArtifacts(ctx, tx, &bundle)
		})
		if err != nil {
			t.Fatal(err)
		}
		return bundle
	}
	before := load()
	if n := shippingTestSQL(t, before.Artifacts[action.SourceID], "SELECT count(*) FROM assignments WHERE assignment_id='assignment-11045'"); n != 0 {
		t.Fatal(n)
	}
	current, _, err := service.ReadShippingRevision(ctx, "actor", action.SpaceID, action.ProjectID, action.SourceID, nil)
	if err != nil {
		t.Fatal(err)
	}
	correction := action
	correction.Action, correction.OperationID, correction.Expected = "correct", "watch-correct", &current.ShippingPointer
	fixed, err := service.ShippingAction(ctx, "actor", correction)
	if err != nil {
		t.Fatal(err)
	}
	corrected := load()
	if corrected.SourceRevision != before.SourceRevision || corrected.BundleDigest == before.BundleDigest {
		t.Fatal("business correction changed semantics or did not change artifact digest")
	}
	if n := shippingTestSQL(t, corrected.Artifacts[action.SourceID], "SELECT count(*) FROM assignments WHERE assignment_id='assignment-11045'"); n != 0 {
		t.Fatal(n)
	}
	replay := correction
	replay.Action, replay.OperationID, replay.OrderID, replay.Expected = "replay", "watch-replay", 11045, &fixed.Current
	accepted, err := service.ShippingAction(ctx, "actor", replay)
	if err != nil {
		t.Fatal(err)
	}
	after := load()
	if after.SourceRevision != before.SourceRevision || after.BundleDigest == corrected.BundleDigest {
		t.Fatal("replay failed semantic/data separation")
	}
	if n := shippingTestSQL(t, after.Artifacts[action.SourceID], "SELECT count(*) FROM assignments WHERE assignment_id='assignment-11045'"); n != 1 {
		t.Fatal(n)
	}
	// The first immutable image remains independently executable after replay.
	if n := shippingTestSQL(t, before.Artifacts[action.SourceID], "SELECT count(*) FROM assignments WHERE assignment_id='assignment-11045'"); n != 0 {
		t.Fatal(n)
	}
	reset := action
	reset.Action, reset.OperationID, reset.Expected = "reset", "watch-reset", &accepted.Current
	if _, err = service.ShippingAction(ctx, "actor", reset); err != nil {
		t.Fatal(err)
	}
	if resetBundle := load(); resetBundle.SourceRevision == before.SourceRevision {
		t.Fatal("generation reset did not fence baseline")
	}
}

func TestWatchSemanticShippingIdentityPreservesOnlyDefinitionBoundaries(t *testing.T) {
	pin := &models4datatug.ShippingSourcePin{SourceID: "shipping-working-copy", Environment: "demo", BindingRevision: 1}
	pin.Revision.Generation = "g1"
	pin.Revision.FixtureCommit = "fixture"
	pin.Revision.FixtureSHA256 = "base"
	pin.Revision.SchemaSHA256 = "schema"
	before := *watchShippingIdentity(pin)
	pin.Revision.Revision = 2
	pin.Revision.Configuration = 18
	pin.Revision.BusinessClock = "later"
	pin.Revision.ActorID = "different"
	pin.Revision.SHA256 = "different-data"
	if before != *watchShippingIdentity(pin) {
		t.Fatal("mutable business evidence entered semantic identity")
	}
	for _, mutate := range []func(){func() { pin.BindingRevision++ }, func() { pin.Revision.Generation += "-reset" }, func() { pin.Revision.SchemaSHA256 += "-changed" }, func() { pin.Revision.FixtureCommit += "-changed" }} {
		old, _ := json.Marshal(watchShippingIdentity(pin))
		mutate()
		next, _ := json.Marshal(watchShippingIdentity(pin))
		if string(old) == string(next) {
			t.Fatal("source definition edit not fenced")
		}
	}
}
