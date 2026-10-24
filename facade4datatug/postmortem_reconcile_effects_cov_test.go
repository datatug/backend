package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

// This file adds deterministic, in-package coverage for the remaining
// reconciliation and promotion-effect guard branches. It only uses the
// existing in-memory fixtures plus a small local DB decorator that injects
// reads/writes for a named collection and transaction ordinal. No production
// code and no existing test is modified.

var (
	errPostmortemCovA2Verify = errors.New("postmortem cov-a2 injected verification read failure")
	errPostmortemCovA2Read   = errors.New("postmortem cov-a2 injected document read failure")
)

// postmortemCovA2Hook selects what the decorator should do in which transaction.
type postmortemCovA2Hook struct {
	failPlanFromRW    int    // fail "plan/current" reads in readwrite transactions >= this ordinal
	hideReceiptTx     int    // hide the receipt document in this readwrite transaction ordinal
	hideReceiptID     string // receipt document ID to hide
	demoteTx          int    // demote the actor's project role in this readwrite transaction ordinal
	failGetTx         int    // fail a collection read in this readwrite transaction ordinal
	failGetCollection string // collection whose Nth read should fail
	failGetOccurrence int    // 1-based occurrence of that collection read
	rw                int    // readwrite transaction counter
}

func (h *postmortemCovA2Hook) nextReadwrite() int {
	h.rw++
	return h.rw
}

type postmortemCovA2DB struct {
	dal.DB
	hook *postmortemCovA2Hook
}

func (d postmortemCovA2DB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, o ...dal.TransactionOption) error {
	return d.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(ctx, &postmortemCovA2ReadTx{ReadTransaction: tx, hook: d.hook, gets: map[string]int{}})
	}, o...)
}

func (d postmortemCovA2DB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, o ...dal.TransactionOption) error {
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		index := d.hook.nextReadwrite()
		read := &postmortemCovA2ReadTx{ReadTransaction: tx, hook: d.hook, txIndex: index, gets: map[string]int{}}
		return f(ctx, &postmortemCovA2WriteTx{ReadwriteTransaction: tx, read: read})
	}, o...)
}

type postmortemCovA2ReadTx struct {
	dal.ReadTransaction
	hook    *postmortemCovA2Hook
	txIndex int
	gets    map[string]int
}

func postmortemCovA2Collection(rec record.Record) string {
	if key := rec.Key(); key != nil {
		return key.Collection()
	}
	return ""
}

func postmortemCovA2KeyID(rec record.Record) string {
	if key := rec.Key(); key != nil {
		return fmt.Sprint(key.ID)
	}
	return ""
}

func (t *postmortemCovA2ReadTx) Get(ctx context.Context, rec record.Record) error {
	collection := postmortemCovA2Collection(rec)
	if t.hook.failPlanFromRW > 0 && t.txIndex >= t.hook.failPlanFromRW && collection == m.PlanCollection && postmortemCovA2KeyID(rec) == "current" {
		return errPostmortemCovA2Verify
	}
	if t.txIndex > 0 && t.txIndex == t.hook.failGetTx && t.hook.failGetCollection == collection {
		t.gets[collection]++
		if t.gets[collection] == t.hook.failGetOccurrence {
			return errPostmortemCovA2Read
		}
	}
	hide := t.txIndex > 0 && t.txIndex == t.hook.hideReceiptTx && t.hook.hideReceiptID != "" && collection == m.WorkReceiptsCollection && postmortemCovA2KeyID(rec) == t.hook.hideReceiptID
	if err := t.ReadTransaction.Get(ctx, rec); err != nil {
		return err
	}
	if hide {
		// A synthesized not-found must be recorded on the envelope: the package
		// readers ignore not-found errors but consult Record.Exists() afterwards.
		rec.SetError(record.ErrRecordNotFound)
		return record.ErrRecordNotFound
	}
	if t.txIndex > 0 && t.txIndex == t.hook.demoteTx {
		postmortemCovA2DemoteRole(rec)
	}
	return nil
}

type postmortemCovA2WriteTx struct {
	dal.ReadwriteTransaction
	read *postmortemCovA2ReadTx
}

func (t *postmortemCovA2WriteTx) Get(ctx context.Context, rec record.Record) error {
	return t.read.Get(ctx, rec)
}

// postmortemCovA2DemoteRole rewrites the reciprocal linkage the access reader
// consults so the actor becomes a viewer inside a single transaction. The
// project graph carries RolesOfItem while the contact graph carries RolesToItem;
// both must agree or the reader fails closed with a conflict instead.
func postmortemCovA2DemoteRole(rec record.Record) {
	switch data := rec.Data().(type) {
	case *m.SharedLinkedProject:
		postmortemCovA2SetRoles(data.Related["contactus"], true)
	case *contract4linkage.WithRelatedAndIDs:
		postmortemCovA2SetRoles(data.Related["datatug"], false)
	}
}

func postmortemCovA2SetRoles(collections contract4linkage.RelatedCollections, ofItem bool) {
	for _, items := range collections {
		for _, item := range items {
			if item == nil {
				continue
			}
			roles := contract4linkage.RelationshipRoles{"viewer": {}}
			if ofItem {
				item.RolesOfItem, item.RolesToItem = roles, nil
			} else {
				item.RolesToItem, item.RolesOfItem = roles, nil
			}
		}
	}
}

func postmortemCovA2ReceiptID(actor, operationID string) string {
	return "pm_" + workHash([]string{actor, operationID})
}

// postmortemCovA2PutDoc writes one detective document through the package's
// own work unit so payload encoding and validation stay identical to production.
func postmortemCovA2PutDoc(t *testing.T, db dal.DB, space, project, collection, id string, value any) {
	t.Helper()
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: space, project: project, at: sharedTestTime}
		if e := u.put(ctx, collection, id, 1, value); e != nil {
			return e
		}
		return u.flush(ctx)
	}); err != nil {
		t.Fatalf("seed %s/%s: %v", collection, id, err)
	}
}

func postmortemCovA2BumpWorkVersion(t *testing.T, f *workTestFixture, id string) {
	t.Helper()
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		w, e := readWork(ctx, tx, f.space, f.project, id)
		if e != nil {
			return e
		}
		w.Version++
		w.UpdatedAt = sharedTestTime
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if e = u.put(ctx, m.WorkItemsCollection, w.ID, w.Version, w); e != nil {
			return e
		}
		return u.flush(ctx)
	}); err != nil {
		t.Fatalf("bump work version: %v", err)
	}
}

// postmortemCovA2Promoter is a controllable PostmortemPromoter. It can inject a
// finalization receipt before the promotion transaction observes it, or run a
// hook that mutates state between beginPromotion and the write transaction.
type postmortemCovA2Promoter struct {
	t           *testing.T
	db          dal.DB
	space       string
	project     string
	target      m.WorkTarget
	version     string
	saveErr     error
	request     *m.PostmortemAction
	receipt     *postmortemReceipt
	afterSave   func()
	lookupFound bool
	afterLookup func()
}

func (p *postmortemCovA2Promoter) Save(_ context.Context, actor string, _ m.WorkItem, _ m.PostmortemRecommendation, _ string) (m.WorkTarget, string, error) {
	if p.afterSave != nil {
		p.afterSave()
	}
	if p.receipt != nil && p.request != nil {
		postmortemCovA2PutDoc(p.t, p.db, p.space, p.project, m.WorkReceiptsCollection, postmortemCovA2ReceiptID(actor, p.request.OperationID), *p.receipt)
	}
	if p.saveErr != nil {
		return m.WorkTarget{}, "", p.saveErr
	}
	return p.target, p.version, nil
}

func (p *postmortemCovA2Promoter) Lookup(_ context.Context, _ string, _ m.WorkItem, _ m.PostmortemRecommendation, _ string) (m.WorkTarget, string, bool, error) {
	if p.afterLookup != nil {
		p.afterLookup()
	}
	if p.saveErr != nil {
		return m.WorkTarget{}, "", false, p.saveErr
	}
	return p.target, p.version, p.lookupFound, nil
}

// postmortemCovA2ReplayableReconcile builds a paid-project postmortem whose
// promotion intent and receipt already match the original promotion request, so
// promoteWithMode replays the receipt without touching the native catalog.
func postmortemCovA2ReplayableReconcile(t *testing.T) (*workTestFixture, *PostmortemService, m.PostmortemDetail, m.PostmortemAction) {
	t.Helper()
	f, s, d := postmortemFixture(t)
	original := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cov-a2-original-promotion", Action: "promote", ProposalID: "cov-a2-proposal"}
	workBoundsPut(t, f, "postmortemPromotions", d.Work.Item.ID, postmortemPromotionIntent{
		WorkItemID: d.Work.Item.ID, Actor: "actor", State: "unknown",
		ClientOperationID: original.OperationID, WorkVersion: original.ExpectedVersion,
		ProposalID: original.ProposalID, RequestDigest: workHash(original),
	})
	workBoundsPut(t, f, m.WorkReceiptsCollection, postmortemCovA2ReceiptID("actor", original.OperationID), postmortemReceipt{
		Actor: "actor", Digest: workHash(original), ItemID: d.Work.Item.ID, Version: d.Work.Item.Version,
	})
	// The promotion itself must replay from the receipt above; this placeholder
	// only satisfies the configured-authority guard in promoteWithMode.
	s.Promote = &postmortemCovA2Promoter{t: t, db: f.db, space: f.space, project: f.project, lookupFound: true}
	return f, s, d, original
}

func postmortemCovA2ReconcileAction(f *workTestFixture, itemID string, version int64, op string) m.PostmortemAction {
	return m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: itemID, ExpectedVersion: version, OperationID: op, Action: "reconcile-promotion"}
}

func postmortemCovA2PromoteAction(f *workTestFixture, itemID string, version int64, op, proposalID string) m.PostmortemAction {
	return m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: itemID, ExpectedVersion: version, OperationID: op, Action: "promote", ProposalID: proposalID}
}

// TestPostmortemCoverageReconcileWriteVerification covers the first transaction
// verification failure at postmortem_reconcile.go:32.
func TestPostmortemCoverageReconcileWriteVerification(t *testing.T) {
	f, s, d := postmortemFixture(t)
	hook := &postmortemCovA2Hook{failPlanFromRW: 1}
	f.s.project.db = postmortemCovA2DB{DB: f.db, hook: hook}
	r := postmortemCovA2ReconcileAction(f, d.Work.Item.ID, d.Work.Item.Version, "cov-a2-reconcile-verify")
	if _, err := s.Action(f.ctx, "actor", r); !errors.Is(err, errPostmortemCovA2Verify) {
		t.Fatalf("first-transaction verification failure = %v", err)
	}
}

// TestPostmortemCoverageReconcileUnauthorized covers the edit-capability guard
// at postmortem_reconcile.go:39 for a viewer with read access.
func TestPostmortemCoverageReconcileUnauthorized(t *testing.T) {
	f, s, d := postmortemFixture(t)
	ref := contactFixtureRef(f.space, "cov-a2-viewer")
	seedProjectContact(t, f.db, ref, "cov-a2-viewer", true)
	linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, "viewer")
	r := postmortemCovA2ReconcileAction(f, d.Work.Item.ID, d.Work.Item.Version, "cov-a2-reconcile-viewer")
	if _, err := s.Action(f.ctx, "cov-a2-viewer", r); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("viewer reconciliation = %v, want ErrDetectiveUnauthorized", err)
	}
}

// TestPostmortemCoverageReconcileIntentGuards covers the reconciliation intent,
// expected-version and promotion intent mismatch branches.
func TestPostmortemCoverageReconcileIntentGuards(t *testing.T) {
	t.Run("reconciliation-identity", func(t *testing.T) {
		f, s, d := postmortemFixture(t)
		op := "cov-a2-reconciliation-mismatch"
		workBoundsPut(t, f, "postmortemReconciliations", postmortemCovA2ReceiptID("actor", op), postmortemReconciliationIntent{
			Actor: "different-actor", ItemID: d.Work.Item.ID, Digest: "different-digest",
			Original: m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "original", Action: "promote"},
		})
		r := postmortemCovA2ReconcileAction(f, d.Work.Item.ID, d.Work.Item.Version, op)
		if _, err := s.Action(f.ctx, "actor", r); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("reconciliation identity mismatch = %v", err)
		}
	})
	t.Run("expected-version", func(t *testing.T) {
		f, s, d := postmortemFixture(t)
		r := postmortemCovA2ReconcileAction(f, d.Work.Item.ID, d.Work.Item.Version+1, "cov-a2-reconcile-version")
		if _, err := s.Action(f.ctx, "actor", r); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("expected-version mismatch = %v", err)
		}
	})
	t.Run("promotion-state", func(t *testing.T) {
		f, s, d := postmortemFixture(t)
		workBoundsPut(t, f, "postmortemPromotions", d.Work.Item.ID, postmortemPromotionIntent{
			WorkItemID: d.Work.Item.ID, Actor: "actor", State: "saved", ClientOperationID: "cov-a2-original",
		})
		r := postmortemCovA2ReconcileAction(f, d.Work.Item.ID, d.Work.Item.Version, "cov-a2-reconcile-state")
		if _, err := s.Action(f.ctx, "actor", r); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("promotion intent state = %v", err)
		}
	})
	t.Run("promotion-digest", func(t *testing.T) {
		f, s, d := postmortemFixture(t)
		workBoundsPut(t, f, "postmortemPromotions", d.Work.Item.ID, postmortemPromotionIntent{
			WorkItemID: d.Work.Item.ID, Actor: "actor", State: "unknown",
			ClientOperationID: "cov-a2-original", WorkVersion: d.Work.Item.Version,
			ProposalID: "cov-a2-proposal", RequestDigest: "tampered-request-digest",
		})
		r := postmortemCovA2ReconcileAction(f, d.Work.Item.ID, d.Work.Item.Version, "cov-a2-reconcile-digest")
		if _, err := s.Action(f.ctx, "actor", r); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("promotion intent digest = %v", err)
		}
	})
}

// TestPostmortemCoverageReconcileSecondTransaction covers the second transaction
// verification failure (101) and edit-capability guard (108). The promotion
// itself replays a stored receipt, so no native catalog write is needed.
func TestPostmortemCoverageReconcileSecondTransaction(t *testing.T) {
	t.Run("write-verification", func(t *testing.T) {
		f, s, d, _ := postmortemCovA2ReplayableReconcile(t)
		f.s.project.db = postmortemCovA2DB{DB: f.db, hook: &postmortemCovA2Hook{failPlanFromRW: 2}}
		r := postmortemCovA2ReconcileAction(f, d.Work.Item.ID, d.Work.Item.Version, "cov-a2-reconcile-second-verify")
		if _, err := s.Action(f.ctx, "actor", r); !errors.Is(err, errPostmortemCovA2Verify) {
			t.Fatalf("second-transaction verification failure = %v", err)
		}
	})
	t.Run("unauthorized", func(t *testing.T) {
		f, s, d, _ := postmortemCovA2ReplayableReconcile(t)
		f.s.project.db = postmortemCovA2DB{DB: f.db, hook: &postmortemCovA2Hook{demoteTx: 2}}
		r := postmortemCovA2ReconcileAction(f, d.Work.Item.ID, d.Work.Item.Version, "cov-a2-reconcile-second-viewer")
		if _, err := s.Action(f.ctx, "actor", r); !errors.Is(err, ErrDetectiveUnauthorized) {
			t.Fatalf("second-transaction capability guard = %v", err)
		}
	})
}

// TestPostmortemCoverageReconcileReceiptMismatch covers the receipt identity
// conflict at postmortem_reconcile.go:112-113: the promotion receipt replayed by
// promoteWithMode belongs to the original "promote" action, not the
// reconciliation request that reused the operation ID.
func TestPostmortemCoverageReconcileReceiptMismatch(t *testing.T) {
	f, s, d, original := postmortemCovA2ReplayableReconcile(t)
	hook := &postmortemCovA2Hook{hideReceiptTx: 1, hideReceiptID: postmortemCovA2ReceiptID("actor", original.OperationID)}
	f.s.project.db = postmortemCovA2DB{DB: f.db, hook: hook}
	r := postmortemCovA2ReconcileAction(f, d.Work.Item.ID, d.Work.Item.Version, original.OperationID)
	if _, err := s.Action(f.ctx, "actor", r); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("receipt identity mismatch = %v", err)
	}
}

// TestPostmortemCoverageReconcileReceiptReplay covers the matching-receipt branch
// at postmortem_reconcile.go:115. The first receipt read of the second
// reconciliation attempt is hidden so the request re-enters the transaction,
// while the stored reconciliation receipt still matches the request digest.
func TestPostmortemCoverageReconcileReceiptReplay(t *testing.T) {
	f, s, d, _ := postmortemCovA2ReplayableReconcile(t)
	op := "cov-a2-reconcile-replay"
	r := postmortemCovA2ReconcileAction(f, d.Work.Item.ID, d.Work.Item.Version, op)
	workBoundsPut(t, f, m.WorkReceiptsCollection, postmortemCovA2ReceiptID("actor", op), postmortemReceipt{
		Actor: "actor", Digest: workHash(r), ItemID: d.Work.Item.ID, Version: d.Work.Item.Version,
	})
	before, e := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	f.s.project.db = postmortemCovA2DB{DB: f.db, hook: &postmortemCovA2Hook{hideReceiptTx: 1, hideReceiptID: postmortemCovA2ReceiptID("actor", op)}}
	result, err := s.Action(f.ctx, "actor", r)
	if err != nil {
		t.Fatalf("matching receipt replay = %v", err)
	}
	if result.Work.Item.Version != before.Work.Item.Version {
		t.Fatalf("matching receipt replay mutated work version %d -> %d", before.Work.Item.Version, result.Work.Item.Version)
	}
}

// postmortemCovA2ApprovedNative returns a native-watch fixture postmortem with a
// single approved query recommendation and the detective authority wired in.
func postmortemCovA2ApprovedNative(t *testing.T) (*workTestFixture, *PostmortemService, m.PostmortemDetail) {
	t.Helper()
	f, s, d, proposals := nativePostmortemFixture(t)
	native := s.Promote.(*NativePostmortemPromoter)
	s.Detective = native.Detective
	d = postmortemCommand(t, f, s, d, "cov-a2-effects-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
	d = postmortemCommand(t, f, s, d, "cov-a2-effects-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
	return f, s, d
}

func postmortemCovA2QueryTarget() (m.WorkTarget, string) {
	return m.WorkTarget{Kind: "query", ID: "pm-query"}, "1"
}

// postmortemCovA2BumpProposalRevision advances the stored proposal revision of
// the current immutable report revision. A promoted recommendation keeps its
// saved target; a later revision is therefore a distinct native operation that
// reaches the "already saved" finalization branch instead of the mutation path.
func postmortemCovA2BumpProposalRevision(t *testing.T, f *workTestFixture, d m.PostmortemDetail) m.PostmortemRecommendation {
	t.Helper()
	revisionID := postmortemID(d.Work.Item.ID, d.Work.Item.Postmortem.Revision)
	var report m.PostmortemReport
	if err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		report, e = readPostmortemRevision(ctx, tx, f.space, f.project, revisionID)
		return e
	}); err != nil {
		t.Fatalf("read report revision: %v", err)
	}
	if len(report.Draft.Recommendations) != 1 {
		t.Fatalf("expected one recommendation, got %d", len(report.Draft.Recommendations))
	}
	report.Draft.Recommendations[0].Revision++
	report.Digest = postmortemReportDigest(report)
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if e := putPostmortemRevision(ctx, u, report); e != nil {
			return e
		}
		return u.flush(ctx)
	}); err != nil {
		t.Fatalf("bump proposal revision: %v", err)
	}
	return report.Draft.Recommendations[0]
}

// TestPostmortemCoverageEffectsPromotionUnauthorized covers the write-transaction
// capability guard at postmortem_effects.go:203. The actor is demoted to viewer
// only inside the promotion write transaction, after the initial read allowed it.
func TestPostmortemCoverageEffectsPromotionUnauthorized(t *testing.T) {
	f, s, d := postmortemCovA2ApprovedNative(t)
	target, version := postmortemCovA2QueryTarget()
	f.s.project.db = postmortemCovA2DB{DB: f.db, hook: &postmortemCovA2Hook{demoteTx: 2}}
	s.Promote = &postmortemCovA2Promoter{t: t, db: f.db, space: f.space, project: f.project, target: target, version: version}
	r := postmortemCovA2PromoteAction(f, d.Work.Item.ID, d.Work.Item.Version, "cov-a2-effects-demoted", "query-proposal")
	if _, err := s.Action(f.ctx, "actor", r); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("demoted promotion actor = %v, want ErrDetectiveUnauthorized", err)
	}
}

// TestPostmortemCoverageEffectsReceiptBranches covers the receipt-conflict and
// receipt-replay branches inside the promotion write transaction (207, 208, 210).
func TestPostmortemCoverageEffectsReceiptBranches(t *testing.T) {
	target, version := postmortemCovA2QueryTarget()
	t.Run("matching-receipt-replay", func(t *testing.T) {
		f, s, d := postmortemCovA2ApprovedNative(t)
		r := postmortemCovA2PromoteAction(f, d.Work.Item.ID, d.Work.Item.Version, "cov-a2-effects-receipt-replay", "query-proposal")
		s.Promote = &postmortemCovA2Promoter{t: t, db: f.db, space: f.space, project: f.project, target: target, version: version,
			request: &r, receipt: &postmortemReceipt{Actor: "actor", Digest: workHash(r), ItemID: d.Work.Item.ID, Version: d.Work.Item.Version}}
		result, err := s.Action(f.ctx, "actor", r)
		if err != nil {
			t.Fatalf("matching receipt replay = %v", err)
		}
		if result.Work.Item.Version != d.Work.Item.Version {
			t.Fatalf("matching receipt replay mutated work version %d -> %d", d.Work.Item.Version, result.Work.Item.Version)
		}
	})
	t.Run("changed-receipt-digest", func(t *testing.T) {
		f, s, d := postmortemCovA2ApprovedNative(t)
		r := postmortemCovA2PromoteAction(f, d.Work.Item.ID, d.Work.Item.Version, "cov-a2-effects-receipt-mismatch", "query-proposal")
		s.Promote = &postmortemCovA2Promoter{t: t, db: f.db, space: f.space, project: f.project, target: target, version: version,
			request: &r, receipt: &postmortemReceipt{Actor: "actor", Digest: "changed-request-digest", ItemID: d.Work.Item.ID, Version: d.Work.Item.Version}}
		if _, err := s.Action(f.ctx, "actor", r); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("changed receipt digest = %v, want ErrDetectiveConflict", err)
		}
	})
}

// TestPostmortemCoverageEffectsSavedFinalization covers the already-saved
// promotion branch write failures at postmortem_effects.go:235, 239 and 243.
func TestPostmortemCoverageEffectsSavedFinalization(t *testing.T) {
	cases := []struct {
		name       string
		collection string
		occurrence int
	}{
		{"outcome", "postmortemPromotionOutcomes", 2},
		{"lock", "postmortemPromotions", 2},
		{"receipt", m.WorkReceiptsCollection, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, s, d := postmortemCovA2ApprovedNative(t)
			d = postmortemCommand(t, f, s, d, "cov-a2-effects-saved-native", m.PostmortemAction{Action: "promote", ProposalID: "query-proposal"})
			saved := d.Report.Draft.Recommendations[0]
			if saved.Target == nil {
				t.Fatal("native promotion did not map the recommendation")
			}
			postmortemCovA2BumpProposalRevision(t, f, d)
			s.Promote = &postmortemCovA2Promoter{t: t, db: f.db, space: f.space, project: f.project, target: *saved.Target, version: saved.TargetVersion}
			f.s.project.db = postmortemCovA2DB{DB: f.db, hook: &postmortemCovA2Hook{failGetTx: 2, failGetCollection: c.collection, failGetOccurrence: c.occurrence}}
			r := postmortemCovA2PromoteAction(f, d.Work.Item.ID, d.Work.Item.Version, "cov-a2-effects-saved-final", "query-proposal")
			if _, err := s.Action(f.ctx, "actor", r); !errors.Is(err, errPostmortemCovA2Read) {
				t.Fatalf("saved-branch %s write failure = %v", c.name, err)
			}
		})
	}
}

// TestPostmortemCoverageEffectsReconcileFinalization covers the unconfirmed
// promotion branch write failures at postmortem_effects.go:271, 274, 277 and 281.
// The work version moves after beginPromotion, so the transaction must reconcile
// instead of re-saving, while the pending lock is still owned by this actor.
func TestPostmortemCoverageEffectsReconcileFinalization(t *testing.T) {
	target, version := postmortemCovA2QueryTarget()
	cases := []struct {
		name       string
		collection string
		occurrence int
	}{
		{"link", m.WorkLinksCollection, 1},
		{"receipt", m.WorkReceiptsCollection, 2},
		{"outcome", "postmortemPromotionOutcomes", 2},
		{"lock", "postmortemPromotions", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, s, d := postmortemCovA2ApprovedNative(t)
			r := postmortemCovA2PromoteAction(f, d.Work.Item.ID, d.Work.Item.Version, "cov-a2-effects-reconcile-final", "query-proposal")
			s.Promote = &postmortemCovA2Promoter{t: t, db: f.db, space: f.space, project: f.project, target: target, version: version,
				afterSave: func() { postmortemCovA2BumpWorkVersion(t, f, d.Work.Item.ID) }}
			f.s.project.db = postmortemCovA2DB{DB: f.db, hook: &postmortemCovA2Hook{failGetTx: 2, failGetCollection: c.collection, failGetOccurrence: c.occurrence}}
			if _, err := s.Action(f.ctx, "actor", r); !errors.Is(err, errPostmortemCovA2Read) {
				t.Fatalf("reconcile-branch %s write failure = %v", c.name, err)
			}
		})
	}
}
