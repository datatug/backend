package facade4datatug

import (
	"fmt"
	"testing"
	"time"

	m "github.com/datatug/backend/models4datatug"
)

func TestNativeProducedCheckpointRefusesMissingFenceAndInvalidClockWithoutRedispatch(t *testing.T) {
	for _, mode := range []string{"read", "acceptance update", "clock"} {
		t.Run(mode, func(t *testing.T) {
			f, execution := newSessionNativeExecutionFixture(t)
			f.executor.before = func() {
				switch mode {
				case "read":
					f.detective.project.db = sharedQueryWriteFaultDB{DB: f.db, collection: projectLifecycleCollection, err: errUsageReader}
				case "acceptance update":
					f.detective.project.db = sharedQueryWriteFaultDB{DB: f.db, setErrCollection: m.DetectiveRunAcceptancesCollection}
				case "clock":
					f.detective.now = func() time.Time { return time.Time{} }
				}
			}
			if _, err := f.detective.Action(f.ctx, "actor", execution.action()); err == nil {
				t.Fatal("uncommitted native checkpoint acknowledged", mode)
			}
			wantedCalls := len(execution.pin.Definition.Queries)
			if mode == "clock" {
				wantedCalls = 1
			}
			r, acceptance := m.NewDetectiveRunAcceptanceRecord(f.scope.SpaceID, f.scope.ProjectID, "actor", execution.fence.Identity.NativeOperationID)
			if err := f.db.Get(f.ctx, r); err != nil || acceptance.Completed || acceptance.ProducedRun != "" || f.executor.count() != wantedCalls {
				t.Fatal("failed checkpoint lost accepted outcome or reexecuted", acceptance.Completed, acceptance.ProducedRun, f.executor.count(), err)
			}
		})
	}
}

func TestSessionEvidenceAndRedactionWritersRefuseFenceAndAcceptanceUpdateFailures(t *testing.T) {
	t.Run("handoff fence read", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		f.detective.project.db = sharedQueryWriteFaultDB{DB: f.db, collection: projectLifecycleCollection, err: errUsageReader}
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err == nil {
			t.Fatal("handoff evidence acknowledged missing project fence")
		}
		f.detective.project.db = f.db
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err != nil {
			t.Fatal("same pending handoff did not recover", err)
		}
	})
	for _, mode := range []string{"pin already removed", "fence read", "acceptance update"} {
		t.Run(mode, func(t *testing.T) {
			f, execution := newSessionNativeExecutionFixture(t)
			if _, err := f.detective.Action(f.ctx, "actor", execution.action()); err != nil {
				t.Fatal(err)
			}
			if mode == "fence read" {
				f.detective.project.db = sharedQueryWriteFaultDB{DB: f.db, collection: projectLifecycleCollection, err: errUsageReader}
			}
			if mode == "acceptance update" {
				f.detective.project.db = sharedQueryWriteFaultDB{DB: f.db, setErrCollection: m.DetectiveRunAcceptancesCollection}
			}
			_, err := f.bridge.RedactAcceptedPins(f.ctx, "actor", f.scope, f.request.OpID, "delete-pin-boundary", "", 1)
			if mode != "pin already removed" && err == nil {
				t.Fatal("native redaction acknowledged failed shared write", mode)
			}
			f.detective.project.db = f.db
			if _, err = f.bridge.RedactAcceptedPins(f.ctx, "actor", f.scope, f.request.OpID, "delete-pin-boundary", "", 1); err != nil {
				t.Fatal("redaction continuation did not recover", err)
			}
			if mode == "pin already removed" {
				if _, err = f.bridge.RedactAcceptedPins(f.ctx, "actor", f.scope, f.request.OpID, "delete-pin-boundary", "", 1); err != nil {
					t.Fatal("identity-only redaction replay failed", err)
				}
			}
		})
	}
}

func TestNativeRunAcceptanceAndFinalizationRefuseEachSharedFenceRead(t *testing.T) {
	f, execution := newSessionNativeExecutionFixture(t)
	probe := &lifecycleControlFaultDB{DB: f.db}
	f.detective.project.db = probe
	if _, e := f.detective.Action(f.ctx, "actor", execution.action()); e != nil {
		t.Fatal("baseline native run", e)
	}
	for at := 1; at <= probe.reads; at++ {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			f, execution := newSessionNativeExecutionFixture(t)
			fault := &lifecycleControlFaultDB{DB: f.db, readAt: at}
			f.detective.project.db = fault
			if _, e := f.detective.Action(f.ctx, "actor", execution.action()); e == nil || fault.reads != at {
				t.Fatal("native run ignored shared fence read failure", at, fault.reads, e)
			}
			r, acceptance := m.NewDetectiveRunAcceptanceRecord(f.scope.SpaceID, f.scope.ProjectID, "actor", execution.fence.Identity.NativeOperationID)
			err := f.db.Get(f.ctx, r)
			calls := f.executor.count()
			if calls > len(execution.pin.Definition.Queries) {
				t.Fatal("source was redispatched after unknown fence outcome", calls)
			}
			f.detective.project.db = f.db
			// Only an unstarted request or a durable produced checkpoint can recover
			// automatically. An executed source without a checkpoint stays unknown.
			if calls == 0 || err == nil && acceptance.ProducedRun != "" {
				if _, e := f.detective.Action(f.ctx, "actor", execution.action()); e != nil {
					t.Fatal("safe receipt/checkpoint recovery failed", e)
				}
				if calls > 0 && f.executor.count() != calls {
					t.Fatal("durable checkpoint recovery executed source again")
				}
			}
		})
	}
}
