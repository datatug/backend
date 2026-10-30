package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestWatchEnrollmentRetainsOriginalDescriptorsAcrossRotationRevocationAndExpiry(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	request := WatchEnrollmentRequest{OperationID: "retained-source-grant", SourceIDs: f.sourceIDs}
	created, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	if err != nil {
		t.Fatal(err)
	}
	read := func(at time.Time) map[string]retainedWatchEnrollmentSource {
		t.Helper()
		var out map[string]retainedWatchEnrollmentSource
		err := f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			var err error
			out, err = readRetainedWatchEnrollments(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20}, at)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := read(f.s.now().UTC())
	source, ok := first[created.Enrollment.ID]
	if !ok || !source.Active || !source.Manifest.matches(created.Enrollment) || len(source.Manifest.Sources) != len(f.sourceIDs) {
		t.Fatal("grant lacks admitted immutable descriptors")
	}
	if _, err = f.s.EnrollRunner(ctx, "actor", f.scope, request); err != nil {
		t.Fatal(err)
	}
	rotated, err := f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: created.Enrollment.ID, ExpectedRevision: 1}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(f.s.now().UTC()); !reflect.DeepEqual(got, first) {
		t.Fatal("rotation replaced original source graph")
	}
	if got := read(rotated.Enrollment.ExpiresAt.Add(time.Second)); len(got) != 1 || got[created.Enrollment.ID].Active {
		t.Fatal("expired retained source was omitted or active")
	}
	if _, err = f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: created.Enrollment.ID, ExpectedRevision: 2}, true); err != nil {
		t.Fatal(err)
	}
	last := read(f.s.now().UTC())[created.Enrollment.ID]
	if last.Active || !reflect.DeepEqual(last.Manifest, source.Manifest) {
		t.Fatal("revocation lost source history")
	}
	key := models4datatug.NewDetectiveDocumentKey(f.scope.SpaceID, f.scope.ProjectID, watchEnrollmentSourceManifests, created.Enrollment.ID)
	if err = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, key) }); err != nil {
		t.Fatal(err)
	}
	err = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		out, err := readRetainedWatchEnrollments(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20}, f.s.now().UTC())
		if out != nil {
			t.Fatal("legacy grant returned partial coverage")
		}
		return err
	})
	if !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal("missing grant-time descriptors accepted")
	}
}
