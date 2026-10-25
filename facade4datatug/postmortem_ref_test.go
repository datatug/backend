package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

var errPostmortemRefRead = errors.New("postmortem ref read failed")

// postmortemRefFaultDB fails reads of the postmortem reference index so the
// error branches of the projection are exercised without production changes.
type postmortemRefFaultDB struct {
	dal.DB
	calls *int
	fail  int
}

func (db postmortemRefFaultDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, opts ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(ctx, postmortemRefFaultTx{tx, db.calls, db.fail})
	}, opts...)
}
func (db postmortemRefFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, opts ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, postmortemRefFaultWrite{tx, db.calls, db.fail})
	}, opts...)
}

type postmortemRefFaultTx struct {
	dal.ReadTransaction
	calls *int
	fail  int
}

func (tx postmortemRefFaultTx) Get(ctx context.Context, r record.Record) error {
	if r.Key() != nil && strings.Contains(r.Key().String(), WorkPostmortemRefsCollection) {
		*tx.calls++
		if *tx.calls == tx.fail {
			return errPostmortemRefRead
		}
	}
	return tx.ReadTransaction.Get(ctx, r)
}

type postmortemRefFaultWrite struct {
	dal.ReadwriteTransaction
	calls *int
	fail  int
}

func (tx postmortemRefFaultWrite) Get(ctx context.Context, r record.Record) error {
	if r.Key() != nil && strings.Contains(r.Key().String(), WorkPostmortemRefsCollection) {
		*tx.calls++
		if *tx.calls == tx.fail {
			return errPostmortemRefRead
		}
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func readRefOf(t *testing.T, f *workTestFixture, parentID string) *m.WorkPostmortemRef {
	t.Helper()
	detail, e := f.s.Get(f.ctx, "actor", f.space, f.project, parentID)
	if e != nil {
		t.Fatal(e)
	}
	return detail.Item.PostmortemRef
}

// TestPostmortemRefLifecycleAndListFilter pins the approved presence design: one
// postmortem per incident/case, a parent-side state written in the same
// transaction without touching the parent item, no churn on draft saves, and
// list filters by existence, state and parent.
func TestPostmortemRefLifecycleAndListFilter(t *testing.T) {
	f := newWorkTestFixture(t)
	parent := f.create("case")
	parent = f.action(m.WorkAction{Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "closed", Summary: "Closed"})
	parentVersion := parent.Item.Version
	created := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Report", Priority: "normal"}})
	if ref := readRefOf(t, f, parent.Item.ID); ref == nil || ref.ID != created.Item.ID || ref.State != "draft" {
		t.Fatalf("ref after create: %+v", ref)
	}
	if after, _ := f.s.Get(f.ctx, "actor", f.space, f.project, parent.Item.ID); after.Item.Version != parentVersion {
		t.Fatalf("create bumped the parent version to %d", after.Item.Version)
	}
	if _, e := f.s.Action(f.ctx, "actor", m.WorkAction{SpaceID: f.space, ProjectID: f.project, OperationID: "second-postmortem", Action: "create", ParentID: parent.Item.ID, ParentVersion: parentVersion, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Second", Priority: "normal"}}); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatalf("second postmortem: %v, want conflict", e)
	}

	report := &PostmortemService{Work: f.s}
	detail, e := report.Get(f.ctx, "actor", f.space, f.project, created.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	detail, e = report.Action(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: detail.Work.Item.ID, ExpectedVersion: detail.Work.Item.Version, OperationID: "ref-save", Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}, Recommendations: []m.PostmortemRecommendation{}}})
	if e != nil {
		t.Fatal(e)
	}
	draftRef := readRefOf(t, f, parent.Item.ID)
	if draftRef.State != "draft" {
		t.Fatalf("draft ref: %+v", draftRef)
	}
	// A save that does not change the visible state must not rewrite the index.
	if detail, e = report.Action(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: detail.Work.Item.ID, ExpectedVersion: detail.Work.Item.Version, OperationID: "ref-save-2", Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Still unknown", Classification: "unknown"}}, Recommendations: []m.PostmortemRecommendation{}}}); e != nil {
		t.Fatal(e)
	}
	if ref := readRefOf(t, f, parent.Item.ID); !ref.UpdatedAt.Equal(draftRef.UpdatedAt) {
		t.Fatalf("no-op save rewrote the ref: %+v", ref)
	}
	detail, e = report.Action(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: detail.Work.Item.ID, ExpectedVersion: detail.Work.Item.Version, OperationID: "ref-submit", Action: "submit"})
	if e != nil {
		t.Fatal(e)
	}
	if ref := readRefOf(t, f, parent.Item.ID); ref.State != "in_review" {
		t.Fatalf("in-review ref: %+v", ref)
	}
	detail, e = report.Action(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: detail.Work.Item.ID, ExpectedVersion: detail.Work.Item.Version, OperationID: "ref-approve", Action: "approve"})
	if e != nil {
		t.Fatal(e)
	}
	if ref := readRefOf(t, f, parent.Item.ID); ref.State != "approved" {
		t.Fatalf("approved ref: %+v", ref)
	}
	detail, e = report.Action(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: detail.Work.Item.ID, ExpectedVersion: detail.Work.Item.Version, OperationID: "ref-close", Action: "close", CriteriaAccepted: true})
	if e != nil {
		t.Fatal(e)
	}
	if ref := readRefOf(t, f, parent.Item.ID); ref.State != "closed" {
		t.Fatalf("closed ref: %+v", ref)
	}
	if after, _ := f.s.Get(f.ctx, "actor", f.space, f.project, parent.Item.ID); after.Item.Version != parentVersion {
		t.Fatalf("state transitions bumped the parent version to %d", after.Item.Version)
	}

	none, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Postmortem: "none"})
	if e != nil || len(none.Items) != 0 {
		t.Fatalf("postmortem=none: %+v %v", none.Items, e)
	}
	any, _ := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Postmortem: "any"})
	if len(any.Items) != 1 || any.Items[0].ID != parent.Item.ID || any.Items[0].PostmortemRef.State != "closed" {
		t.Fatalf("postmortem=any: %+v", any.Items)
	}
	closed, _ := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Postmortem: "closed"})
	if len(closed.Items) != 1 {
		t.Fatalf("postmortem=closed: %+v", closed.Items)
	}
	inReview, _ := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Postmortem: "in_review"})
	if len(inReview.Items) != 0 {
		t.Fatalf("postmortem=in_review matched closed: %+v", inReview.Items)
	}
	children, _ := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Parent: parent.Item.ID})
	if len(children.Items) != 1 || children.Items[0].ID != created.Item.ID || children.ParentBriefs[parent.Item.ID].Title != parent.Item.Title {
		t.Fatalf("parent filter: %+v briefs=%+v", children.Items, children.ParentBriefs)
	}
	if _, e = f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Postmortem: "invalid"}); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatalf("invalid postmortem filter: %v", e)
	}
	if _, e = f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Parent: "not an id"}); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatalf("invalid parent filter: %v", e)
	}
}

// TestPostmortemRefPublishedOutranksStatus covers the published state and the
// filter matching rules. A published postmortem stays visible as published.
func TestPostmortemRefPublishedOutranksStatus(t *testing.T) {
	f, _, d := publishedPostmortem(t)
	ref := readRefOf(t, f, d.Work.Item.ParentID)
	if ref == nil || ref.State != "published" {
		t.Fatalf("published ref: %+v", ref)
	}
	published, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Postmortem: "published"})
	if e != nil || len(published.Items) != 1 || published.Items[0].ID != d.Work.Item.ParentID {
		t.Fatalf("published filter: %+v %v", published.Items, e)
	}
	if _, e = f.s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID); e != nil {
		t.Fatal(e)
	}
	report := &PostmortemService{Work: f.s}
	detail, e := report.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	detail, e = report.Action(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: detail.Work.Item.ID, ExpectedVersion: detail.Work.Item.Version, OperationID: "close-published", Action: "close", CriteriaAccepted: true})
	if e != nil {
		t.Fatal(e)
	}
	if ref := readRefOf(t, f, d.Work.Item.ParentID); ref.State != "published" {
		t.Fatalf("closing a published postmortem changed the ref to %q", ref.State)
	}
	if !postmortemRefMatches(&m.WorkPostmortemRef{ID: "w", State: "closed"}, "closed") || postmortemRefMatches(&m.WorkPostmortemRef{ID: "w", State: "closed"}, "approved") {
		t.Fatal("ref matching is not exact")
	}
	if !postmortemRefMatches(nil, "none") || !postmortemRefMatches(&m.WorkPostmortemRef{}, "none") || postmortemRefMatches(&m.WorkPostmortemRef{}, "any") || postmortemRefMatches(nil, "draft") {
		t.Fatal("ref matching does not treat an absent reference as none")
	}
}

// TestPostmortemRefGuardsAndErrors covers the no-op guards, the malformed and
// failed reference reads, and the parent brief projection.
func TestPostmortemRefGuardsAndErrors(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("case").Item
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if e := writePostmortemRef(ctx, u, m.WorkItem{ID: "incident", Type: "incident", ParentID: "w-parent"}); e != nil {
			return e
		}
		return writePostmortemRef(ctx, u, m.WorkItem{ID: "postmortem", Type: "postmortem"})
	}); e != nil {
		t.Fatal(e)
	}
	if ref, e := readPostmortemRef(f.ctx, nil, f.space, f.project, ""); e != nil || ref != nil {
		t.Fatalf("empty parent ref: %+v %v", ref, e)
	}

	// A failed reference read propagates from the write projection and from Get.
	original := f.db
	first := 0
	zero := 0
	f.s.project.db = postmortemRefFaultDB{DB: original, calls: &first, fail: 1}
	e := postmortemRefFaultDB{DB: original, calls: &zero, fail: 1}.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		return writePostmortemRef(ctx, u, m.WorkItem{ID: "w-pm", Type: "postmortem", ParentID: item.ID, Status: "draft"})
	})
	if !errors.Is(e, errPostmortemRefRead) {
		t.Fatalf("write projection error: %v", e)
	}
	if _, e = f.s.Get(f.ctx, "actor", f.space, f.project, item.ID); !errors.Is(e, errPostmortemRefRead) {
		t.Fatalf("get projection error: %v", e)
	}
	f.s.project.db = original

	// Create propagates a reference read failure from the uniqueness check.
	conflictParent := f.create("case")
	conflictParent = f.action(m.WorkAction{Action: "transition", ItemID: conflictParent.Item.ID, ExpectedVersion: conflictParent.Item.Version, Status: "closed", Summary: "Closed"})
	reset := 0
	f.s.project.db = postmortemRefFaultDB{DB: original, calls: &reset, fail: 1}
	if _, e = f.s.Action(f.ctx, "actor", m.WorkAction{SpaceID: f.space, ProjectID: f.project, OperationID: "ref-read-fault", Action: "create", ParentID: conflictParent.Item.ID, ParentVersion: conflictParent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Faulty", Priority: "normal"}}); !errors.Is(e, errPostmortemRefRead) {
		t.Fatalf("create uniqueness read error: %v", e)
	}
	// The second read (the in-transaction uniqueness check) fails after the
	// legacy pre-check passed.
	inTx := 0
	f.s.project.db = postmortemRefFaultDB{DB: original, calls: &inTx, fail: 2}
	if _, e = f.s.Action(f.ctx, "actor", m.WorkAction{SpaceID: f.space, ProjectID: f.project, OperationID: "ref-uniqueness-fault", Action: "create", ParentID: conflictParent.Item.ID, ParentVersion: conflictParent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Faulty uniqueness", Priority: "normal"}}); !errors.Is(e, errPostmortemRefRead) {
		t.Fatalf("create uniqueness in-transaction error: %v", e)
	}
	// The third read (the write projection) fails after the legacy pre-check and
	// the in-transaction uniqueness check passed.
	second := 0
	f.s.project.db = postmortemRefFaultDB{DB: original, calls: &second, fail: 3}
	if _, e = f.s.Action(f.ctx, "actor", m.WorkAction{SpaceID: f.space, ProjectID: f.project, OperationID: "ref-write-fault", Action: "create", ParentID: conflictParent.Item.ID, ParentVersion: conflictParent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Faulty write", Priority: "normal"}}); !errors.Is(e, errPostmortemRefRead) {
		t.Fatalf("create projection write error: %v", e)
	}
	f.s.project.db = original

	// A malformed reference document fails the list closed.
	if e = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, d := m.NewDetectiveDocumentRecord(f.space, f.project, WorkPostmortemRefsCollection, item.ID)
		if e := prepareDetectiveDocument(d, f.space, f.project, WorkPostmortemRefsCollection, item.ID, 1, m.WorkPostmortemRef{}, sharedTestTime, time.Time{}); e != nil {
			return e
		}
		return tx.Set(ctx, r)
	}); e != nil {
		t.Fatal(e)
	}
	if e = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		ref, e := readPostmortemRef(ctx, tx, f.space, f.project, item.ID)
		if !errors.Is(e, ErrDetectiveUnavailable) || ref != nil {
			return fmt.Errorf("empty-id ref: %+v %v", ref, e)
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{}); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatalf("malformed ref list: %v", e)
	}

	if briefs := workParentBriefs([]m.WorkItem{item}, []m.WorkItem{{ID: "child", ParentID: "missing"}}); len(briefs) != 0 {
		t.Fatalf("brief for missing parent: %+v", briefs)
	}
	if briefs := workParentBriefs([]m.WorkItem{item}, []m.WorkItem{{ID: "child"}}); len(briefs) != 0 {
		t.Fatalf("brief for parentless item: %+v", briefs)
	}
}
