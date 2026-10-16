//go:build integration

package facade4datatug

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// The existing paidFirestore harness admits only owned loopback emulator/demo
// projects. These tests exercise the actual Firestore DALgo transaction engine
// and real embedded SQLite source, never an in-memory storage conformance proxy.
func hostedSessionFirestoreFixture(t *testing.T) hostedSessionFixture {
	t.Helper()
	db, _, _, ctx, native, ref := detectiveAIFirestoreFixture(t)
	return finishHostedSessionFixture(t, db, native, ctx, ref)
}

func TestHostedSessionDetectiveFirestoreConformance(t *testing.T) {
	t.Run("real-provider-native-link-reopen-without-query", func(t *testing.T) {
		f := hostedSessionFirestoreFixture(t)
		status, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
		if err != nil || !status.Status.Done || !status.Status.Produced || status.Status.EvidenceState != "delivered" {
			t.Fatalf("native=%+v err=%v", status, err)
		}
		calls := f.executor.count()
		// Every call reconstructs the owner and repository; no volatile dispatch
		// handle is consulted after the durable native receipt exists.
		for i := 0; i < 2; i++ {
			again, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, true)
			if err != nil || again != status || f.executor.count() != calls {
				t.Fatalf("reopen=%+v err=%v queries=%d", again, err, f.executor.count())
			}
		}
	})
	t.Run("concurrent-stop-during-source-fences-native-finalization", func(t *testing.T) {
		f := hostedSessionFirestoreFixture(t)
		entered, release := make(chan struct{}), make(chan struct{})
		var first sync.Once
		f.executor.before = func() {
			first.Do(func() {
				close(entered)
				<-release
			})
		}
		type result struct {
			status SessionDetectiveStatus
			err    error
		}
		completed := make(chan result, 1)
		go func() {
			status, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
			completed <- result{status, err}
		}()
		<-entered
		snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, "session")
		if err != nil {
			close(release)
			t.Fatal(err)
		}
		_, err = f.core.Execute(f.ctx, f.principal, sessioncontext.Command{OpID: "concurrent-stop", Action: "transitionSession", SessionID: "session", ExpectedVersion: snapshot.Session.Version, Transition: "stop"})
		close(release)
		out := <-completed
		if err != nil || out.err != nil || !out.status.Status.Produced || out.status.Status.FenceReason != "canceled" {
			t.Fatalf("stop=%v native=%+v err=%v", err, out.status, out.err)
		}
		owner, p, accepted, err := f.bridge.resolveOperation(f.ctx, "actor", f.scope, f.request.OpID)
		_ = owner
		_ = p
		if err != nil {
			t.Fatal(err)
		}
		observation, err := f.detective.lookupSessionNative(f.ctx, accepted.Identity)
		if err != nil || observation.CaseLinkStatus == "linked" || observation.CaseLinkStatus == "already-linked" {
			t.Fatalf("fenced native observation=%+v err=%v", observation, err)
		}
		calls := f.executor.count()
		if _, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, true); err != nil || f.executor.count() != calls {
			t.Fatalf("fenced recovery=%v queries=%d", err, f.executor.count())
		}
	})
	t.Run("produced-native-result-and-input-outbox-recover-without-source", func(t *testing.T) {
		for _, boundary := range []string{models4datatug.DetectiveCaseRunLinksCollection, sessionInputEvidenceCollection} {
			t.Run(boundary, func(t *testing.T) {
				f := hostedSessionFirestoreFixture(t)
				f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: boundary, write: true, err: errors.New("owned transaction failure")}
				_, _ = f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
				status, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, true)
				if err != nil || !status.Status.Produced {
					t.Fatalf("produced=%+v err=%v", status, err)
				}
				calls := f.executor.count()
				f.detective.project.db = f.db
				recovered, err := f.bridge.Status(f.ctx, "actor", f.scope, f.request.OpID, true)
				if err != nil || !recovered.Status.Done || recovered.Status.EvidenceState != "delivered" || f.executor.count() != calls {
					t.Fatalf("recovered=%+v err=%v queries=%d", recovered, err, f.executor.count())
				}
				// Current Case ownership is still read from this actual native authority.
				if err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
					_, err := f.detective.detectiveExecutionAccess(ctx, tx, "actor", f.scope.SpaceID, f.scope.ProjectID)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			})
		}
	})
}
