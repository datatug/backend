package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func bootstrapControl(t *testing.T, f *workTestFixture) (workMigrationControl, int64) {
	t.Helper()
	var control workMigrationControl
	var version int64
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		control, version, e = readWorkMigrationControl(ctx, tx, f.space, f.project)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	return control, version
}

func TestWorkFirstCreateRequiresLegacyMigrationBeforeCanonicalAuthority(t *testing.T) {
	f, plan := migrationEdgesFixture(t)
	request := m.WorkAction{Action: "create", OperationID: "blocked-canonical", Draft: &m.WorkDraft{Type: "task", Title: "Canonical work", Priority: "normal"}}
	if _, err := f.request(request); !errors.Is(err, ErrWorkMigrationRequired) {
		t.Fatalf("mixed authority admitted: %v", err)
	}
	if _, version := bootstrapControl(t, f); version != 0 {
		t.Fatal("rejected creation staged migration gate")
	}
	page, err := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
	if err != nil || len(page.Items) != 0 {
		t.Fatal("rejected create persisted Work", page, err)
	}
	if _, err = f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); err != nil {
		t.Fatal(err)
	}
	if created := f.action(request); created.Item.Type != "task" {
		t.Fatal("canonical create failed after explicit migration")
	}
	control, _ := bootstrapControl(t, f)
	if control.State != "ready" || control.Total != 3 {
		t.Fatal("create overwrote migration inventory", control)
	}
}

func TestWorkFirstCreateGateRollsBackWithDownstreamValidation(t *testing.T) {
	f := newWorkTestFixture(t)
	request := m.WorkAction{Action: "create", OperationID: "invalid-assignee", Draft: &m.WorkDraft{Type: "task", Title: "Invalid assignment", Priority: "normal", AssigneeIDs: []string{"outsider"}, PrimaryAssigneeID: "outsider"}}
	if _, err := f.request(request); err == nil {
		t.Fatal("invalid assignment accepted")
	}
	if _, version := bootstrapControl(t, f); version != 0 {
		t.Fatal("failed Work draft committed cutover gate")
	}
	native, err := NewDetectiveService(f.s.project, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = native.Action(f.ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: f.space, OperationID: "legacy-after-rollback", ActionRequest: detective.ActionRequest{Type: "create-case", Project: f.project, Case: &detective.Case{ID: "legacy-after-rollback", Title: "Legacy remains admitted"}}})
	if err != nil {
		t.Fatalf("rolled back gate disabled legacy writer: %v", err)
	}
	request.OperationID = "canonical-after-legacy"
	request.Draft.AssigneeIDs = nil
	request.Draft.PrimaryAssigneeID = ""
	if _, err = f.request(request); !errors.Is(err, ErrWorkMigrationRequired) {
		t.Fatal("legacy inventory overlooked after rollback", err)
	}
}

func TestWorkFirstCreateStagesEmptyReadyGateAndRetainsExistingProgress(t *testing.T) {
	f := newWorkTestFixture(t)
	f.create("task")
	control, version := bootstrapControl(t, f)
	if version != 1 || control.State != "ready" || control.Total != 0 || control.Cursor != 0 || control.Actor != "actor" || control.Digest != workHash([]WorkMigrationEntry{}) {
		t.Fatalf("invalid initial gate: %+v version%d", control, version)
	}
	f.create("case")
	after, nextVersion := bootstrapControl(t, f)
	if after != control || nextVersion != version {
		t.Fatal("later create rewrote cutover")
	}
	legacy, err := NewDetectiveService(f.s.project, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Action(f.ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: f.space, OperationID: "late-legacy", ActionRequest: detective.ActionRequest{Type: "create-case", Project: f.project, Case: &detective.Case{ID: "late-legacy", Title: "Must use Work"}}})
	if !errors.Is(err, ErrWorkMigrationRequired) {
		t.Fatal("legacy create bypassed established Work authority", err)
	}
	// A real partially imported inventory reserves its complete pending capacity.
	f, plan := migrationEdgesFixture(t)
	progress := workMigrationControl{SchemaVersion: 1, State: "migrating", Digest: plan.Digest, Total: 3, Cursor: 1, Actor: "actor"}
	workBoundsPut(t, f, m.WorkControlCollection, workMigrationControlID, progress)
	workBoundsPut(t, f, m.WorkControlCollection, "capacity", struct {
		Count int `json:"count"`
	}{3})
	f.create("task")
	after, nextVersion = bootstrapControl(t, f)
	if after != progress || nextVersion != 1 {
		t.Fatal("canonical create changed migration progress", after)
	}
}

func TestWorkFirstCreateGateEveryStorageInterruptionRollsBack(t *testing.T) {
	observed := 0
	for boundary := 0; boundary <= observed; boundary++ {
		f := newWorkTestFixture(t)
		fault := &workIOFault{target: boundary}
		f.inject(fault)
		execute := func(db dal.DB) error {
			return db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
				if e := u.admitCanonicalCreate(ctx, "actor"); e != nil {
					return e
				}
				return u.flush(ctx)
			})
		}
		err := execute(f.s.project.db)
		f.s.project.db = f.db
		if boundary == 0 {
			if err != nil {
				t.Fatal(err)
			}
			observed = fault.count
		} else {
			if err == nil || !fault.triggered {
				t.Fatalf("boundary%d ignored interruption", boundary)
			}
			if _, version := bootstrapControl(t, f); version != 0 {
				t.Fatalf("boundary%d committed partial gate", boundary)
			}
		}
		if err = execute(f.db); err != nil {
			t.Fatal(err)
		}
		control, version := bootstrapControl(t, f)
		if control.State != "ready" || version != 1 {
			t.Fatal("retry did not create one cutover gate", control, version)
		}
	}
}
