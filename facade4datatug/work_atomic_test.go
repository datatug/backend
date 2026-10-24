package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"testing"
)

// Walk every actual I/O boundary of a command, then retry its immutable receipt.
// This checks failure atomicity and response-loss recovery, including the reads
// performed after commit; it does not depend on source line or call-site numbers.
type workIOFault struct {
	target, count int
	triggered     bool
}

func (f *workIOFault) step() error {
	f.count++
	if f.target == f.count {
		f.triggered = true
		return errors.New("injected persistence interruption")
	}
	return nil
}

type workFaultRead struct {
	dal.ReadTransaction
	fault *workIOFault
}

func (t workFaultRead) Get(ctx context.Context, r record.Record) error {
	if e := t.fault.step(); e != nil {
		return e
	}
	return t.ReadTransaction.Get(ctx, r)
}
func (t workFaultRead) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if e := t.fault.step(); e != nil {
		return nil, e
	}
	return t.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

type workFaultWrite struct {
	dal.ReadwriteTransaction
	fault *workIOFault
}

func (t workFaultWrite) Get(ctx context.Context, r record.Record) error {
	return (workFaultRead{t.ReadwriteTransaction, t.fault}).Get(ctx, r)
}
func (t workFaultWrite) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	return (workFaultRead{t.ReadwriteTransaction, t.fault}).ExecuteQueryToRecordsReader(ctx, q)
}
func (t workFaultWrite) Set(ctx context.Context, r record.Record) error {
	if e := t.fault.step(); e != nil {
		return e
	}
	return t.ReadwriteTransaction.Set(ctx, r)
}
func (f *workTestFixture) inject(fault *workIOFault) {
	f.s.project.db = incidentFaultDB{DB: f.db, wrapRO: func(tx dal.ReadTransaction) dal.ReadTransaction { return workFaultRead{tx, fault} }, wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction { return workFaultWrite{tx, fault} }}
}

func TestWorkCreationRecoversEveryStorageInterruption(t *testing.T) {
	for _, kind := range []string{"incident", "case", "task"} {
		t.Run(kind, func(t *testing.T) {
			// First count actual boundaries. Each subsequent run owns a fresh store.
			observed := 0
			for boundary := 0; boundary <= observed; boundary++ {
				f := newWorkTestFixture(t)
				draft := &m.WorkDraft{Type: kind, Title: "Accountable operational work", Priority: "normal"}
				if kind == "incident" {
					draft.Severity, draft.Environment = "major", "demo"
				}
				request := m.WorkAction{OperationID: "recover-create", Action: "create", Draft: draft}
				fault := &workIOFault{target: boundary}
				f.inject(fault)
				interrupted, e := f.request(request)
				f.s.project.db = f.db
				if boundary == 0 {
					if e != nil {
						t.Fatal(e)
					}
					observed = fault.count
				} else if e == nil && (!fault.triggered || interrupted.Capabilities.CanEdit) {
					t.Fatalf("boundary%d failed to degrade post-commit capability", boundary)
				}
				result := f.action(request)
				page, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
				if e != nil || len(page.Items) != 1 || page.Items[0].ID != result.Item.ID || result.Item.Version != 1 || len(result.Activity) != 1 {
					t.Fatalf("boundary%d duplicated or lost canonical commit: %+v %v", boundary, result, e)
				}
				if snapshot := f.context(result.Item.ID); len(snapshot.Bags) != 1 || snapshot.Session.WorkItemID != result.Item.ID {
					t.Fatalf("boundary%d lost native bag association", boundary)
				}
			}
		})
	}
}
func TestWorkCommentRecoversEveryStorageInterruption(t *testing.T) {
	observed := 0
	for boundary := 0; boundary <= observed; boundary++ {
		f := newWorkTestFixture(t)
		item := f.create("task")
		request := m.WorkAction{OperationID: "recover-comment", Action: "comment", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Comment: "Receipt-bound note"}
		fault := &workIOFault{target: boundary}
		f.inject(fault)
		interrupted, e := f.request(request)
		f.s.project.db = f.db
		if boundary == 0 {
			if e != nil {
				t.Fatal(e)
			}
			observed = fault.count
		} else if e == nil && (!fault.triggered || interrupted.Capabilities.CanEdit) {
			t.Fatalf("boundary%d failed to degrade post-commit capability", boundary)
		}
		result := f.action(request)
		if result.Item.Version != 2 || len(result.Activity) != 2 || result.Activity[1].Comment != "Receipt-bound note" {
			t.Fatal(fmt.Sprintf("boundary%d lost/duplicated audit", boundary))
		}
	}
}
