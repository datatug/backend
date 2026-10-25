package facade4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

// deriveFaultDB fails the parent-link query or a chosen Work item read, so the
// reconciliation error branches are exercised without production changes.
type deriveFaultDB struct {
	dal.DB
	failQuery  bool
	failReadID string
}

func (db deriveFaultDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, opts ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(ctx, deriveFaultTx{tx, db.failQuery, db.failReadID})
	}, opts...)
}
func (db deriveFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, opts ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, deriveFaultWrite{tx, db.failQuery, db.failReadID})
	}, opts...)
}

type deriveFaultTx struct {
	dal.ReadTransaction
	failQuery  bool
	failReadID string
}

func (tx deriveFaultTx) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	if tx.failQuery {
		return nil, errors.New("parent link query failed")
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, query)
}
func (tx deriveFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.failReadID != "" && r.Key() != nil && strings.Contains(r.Key().String(), tx.failReadID) {
		return errors.New("child read failed")
	}
	return tx.ReadTransaction.Get(ctx, r)
}

type deriveFaultWrite struct {
	dal.ReadwriteTransaction
	failQuery  bool
	failReadID string
}

func (tx deriveFaultWrite) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	if tx.failQuery {
		return nil, errors.New("parent link query failed")
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, query)
}
func (tx deriveFaultWrite) Get(ctx context.Context, r record.Record) error {
	if tx.failReadID != "" && r.Key() != nil && strings.Contains(r.Key().String(), tx.failReadID) {
		return errors.New("child read failed")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

// dropRef deletes the reference index document to simulate a report written
// before the index existed.
func dropRef(t *testing.T, f *workTestFixture, parentID string) {
	t.Helper()
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, m.NewDetectiveDocumentKey(f.space, f.project, WorkPostmortemRefsCollection, parentID))
	}); e != nil {
		t.Fatal(e)
	}
}

// TestPostmortemRefLazyReconciliation covers reports written before the index:
// reads derive the reference from the canonical parent link, filters still
// match, and a second create is still refused.
func TestPostmortemRefLazyReconciliation(t *testing.T) {
	f, _, d := publishedPostmortem(t)
	parentID := d.Work.Item.ParentID
	dropRef(t, f, parentID)
	parent, e := f.s.Get(f.ctx, "actor", f.space, f.project, parentID)
	if e != nil {
		t.Fatal(e)
	}
	if parent.Item.PostmortemRef == nil || parent.Item.PostmortemRef.ID != d.Work.Item.ID || parent.Item.PostmortemRef.State != "published" {
		t.Fatalf("derived parent ref: %+v", parent.Item.PostmortemRef)
	}
	derived, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{Postmortem: "published"})
	if e != nil || len(derived.Items) != 1 || derived.Items[0].ID != parentID {
		t.Fatalf("derived list: %+v %v", derived.Items, e)
	}
	if _, e = f.s.Action(f.ctx, "actor", m.WorkAction{SpaceID: f.space, ProjectID: f.project, OperationID: "legacy-second", Action: "create", ParentID: parentID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Second", Priority: "normal"}}); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatalf("second create over a pre-existing report: %v", e)
	}
}

// TestPostmortemRefDeriveGuards covers the derivation guards: no parent, a
// deleted parent link, a non-postmortem child, a missing child, and two legacy
// reports where the newest wins.
func TestPostmortemRefDeriveGuards(t *testing.T) {
	f := newWorkTestFixture(t)
	parent := f.create("case")
	parent = f.action(m.WorkAction{Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "closed", Summary: "Closed"})
	pm := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Report", Priority: "normal"}})
	child := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "task", Title: "Follow-up", Priority: "normal"}})
	dropRef(t, f, parent.Item.ID)

	// A task child on the same parent is not a postmortem.
	derive := func() *m.WorkPostmortemRef {
		t.Helper()
		var ref *m.WorkPostmortemRef
		if e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			var e error
			ref, e = derivePostmortemRef(ctx, tx, f.space, f.project, parent.Item.ID)
			return e
		}); e != nil {
			t.Fatal(e)
		}
		return ref
	}
	if ref := derive(); ref == nil || ref.ID != pm.Item.ID {
		t.Fatalf("derived ref: %+v", ref)
	}

	// The call without a parent is a no-op.
	if e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		ref, e := derivePostmortemRef(ctx, tx, f.space, f.project, "")
		if e != nil || ref != nil {
			return errors.New("empty parent derived a reference")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}

	// Deleting the postmortem link removes the derived presence.
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, m.NewDetectiveDocumentKey(f.space, f.project, m.WorkLinksCollection, m.WorkLinkID(parent.Item.ID, "parent", m.WorkTarget{Kind: "work", ID: pm.Item.ID})))
	}); e != nil {
		t.Fatal(e)
	}
	if ref := derive(); ref != nil {
		t.Fatalf("deleted link still derived %+v (task child %s)", ref, child.Item.ID)
	}

	// A parent link to a missing child is skipped, not fatal.
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		link := m.WorkLink{ID: "missing-child-link", SourceID: parent.Item.ID, Relation: "parent", Target: m.WorkTarget{Kind: "work", ID: "w-missing"}}
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if e := u.put(ctx, m.WorkLinksCollection, link.ID, 1, link); e != nil {
			return e
		}
		return u.flush(ctx)
	}); e != nil {
		t.Fatal(e)
	}
	if ref := derive(); ref != nil {
		t.Fatalf("missing child derived %+v", ref)
	}

	// Two legacy reports: the newest UpdatedAt wins.
	newer := m.WorkItem{ID: "w-newer", SpaceID: f.space, ProjectID: f.project, Type: "postmortem", Status: "approved", ParentID: parent.Item.ID, Version: 1, CreatedBy: "actor", CreatedAt: sharedTestTime, UpdatedAt: sharedTestTime.Add(time.Hour), Postmortem: &m.WorkPostmortem{}}
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if e := u.put(ctx, m.WorkItemsCollection, newer.ID, 1, newer); e != nil {
			return e
		}
		link := m.WorkLink{ID: "newer-link", SourceID: parent.Item.ID, Relation: "parent", Target: m.WorkTarget{Kind: "work", ID: newer.ID}}
		if e := u.put(ctx, m.WorkLinksCollection, link.ID, 1, link); e != nil {
			return e
		}
		return u.flush(ctx)
	}); e != nil {
		t.Fatal(e)
	}
	if ref := derive(); ref == nil || ref.ID != newer.ID || ref.State != "approved" {
		t.Fatalf("newest legacy report not selected: %+v", ref)
	}
}

// TestPostmortemRefReconciliationErrors covers the error branches of the lazy
// fallback: a failed link query and a failed child read are reported, not
// silently treated as "no postmortem".
func TestPostmortemRefReconciliationErrors(t *testing.T) {
	f, _, d := publishedPostmortem(t)
	parentID := d.Work.Item.ParentID
	dropRef(t, f, parentID)
	original := f.db

	f.s.project.db = deriveFaultDB{DB: original, failQuery: true}
	if _, e := f.s.Get(f.ctx, "actor", f.space, f.project, parentID); e == nil || e.Error() != "parent link query failed" {
		t.Fatalf("get link query error: %v", e)
	}
	if _, e := legacyPostmortemForParent(f.ctx, f.s.project, f.space, f.project, parentID); e == nil || e.Error() != "parent link query failed" {
		t.Fatalf("create link query error: %v", e)
	}
	f.s.project.db = deriveFaultDB{DB: original, failReadID: d.Work.Item.ID}
	if _, e := f.s.Get(f.ctx, "actor", f.space, f.project, parentID); e == nil || e.Error() != "child read failed" {
		t.Fatalf("get child read error: %v", e)
	}
	f.s.project.db = original
}

// TestPostmortemPromotionReconcilesRef covers the approved -> promote -> draft
// transition, which rewrites the item outside the postmortem action path.
func TestPostmortemPromotionReconcilesRef(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "promote-ref-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
	d = postmortemCommand(t, f, s, d, "promote-ref-approve-proposal", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
	d = postmortemCommand(t, f, s, d, "promote-ref-submit", m.PostmortemAction{Action: "submit"})
	d = postmortemCommand(t, f, s, d, "promote-ref-approve", m.PostmortemAction{Action: "approve"})
	if ref := readRefOf(t, f, d.Work.Item.ParentID); ref.State != "approved" {
		t.Fatalf("approved ref: %+v", ref)
	}
	target := d.Report.Draft.Recommendations[0]
	d = postmortemCommand(t, f, s, d, "promote-ref-promote", m.PostmortemAction{Action: "promote", ProposalID: "query-proposal"})
	if d.Work.Item.Status != "draft" {
		t.Fatalf("promotion status: %q", d.Work.Item.Status)
	}
	if ref := readRefOf(t, f, d.Work.Item.ParentID); ref.State != "draft" {
		t.Fatalf("promotion left a stale ref: %+v (target %+v)", ref, target.Target)
	}
}
