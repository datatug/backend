package facade4datatug

import (
	"testing"

	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func TestWorkCoupledNativeBatchesRollbackWhenSessionAdmissionFenceReadFails(t *testing.T) {
	for _, kind := range []string{"create", "migration", "watch"} {
		t.Run(kind, func(t *testing.T) {
			var f *workTestFixture
			if kind == "watch" {
				f, _ = newWorkWatchFixture(t)
			} else {
				f = newWorkTestFixture(t)
			}
			var call func() error
			switch kind {
			case "create":
				r := m.WorkAction{OperationID: "coupled-create", Action: "create", Draft: &m.WorkDraft{Type: "task", Title: "Coupled native session", Priority: "normal"}}
				call = func() error { _, e := f.request(r); return e }
			case "watch":
				r := watchCreate(f, "case", "coupled-watch")
				call = func() error { _, e := f.s.WatchAction(f.ctx, "actor", r); return e }
			case "migration":
				workBoundsPut(t, f, m.DetectiveCasesCollection, "legacy", detective.Case{ID: "legacy", Title: "Legacy", Status: "active", Version: 1, CreatedAt: sharedTestTime, UpdatedAt: sharedTestTime})
				plan, e := f.s.PlanMigration(f.ctx, "actor", f.space, f.project)
				if e != nil {
					t.Fatal(e)
				}
				call = func() error { _, e := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); return e }
			}
			base := f.s.project.db
			mount := f.s.mounted
			fault := &lifecycleControlFaultDB{DB: base, readAt: 2}
			// Both owning services use the exact same physical adapter port. This tests
			// the session buffer's final admission, after Work prepared its own fence.
			f.s.project.db = fault
			f.s.mounted = migrationTestMount{fault}
			if e := call(); e == nil || fault.reads != 2 {
				t.Fatal("coupled native buffer ignored failed shared fence", kind, fault.reads, e)
			}
			f.s.project.db = base
			f.s.mounted = mount
			if e := call(); e != nil {
				t.Fatal("same coupled operation could not recover after rollback", kind, e)
			}
		})
	}
}
