package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// This file adds deterministic coverage for the remaining promotion, overlay,
// pin and legacy Watch-compatibility guards. It only reads and writes through
// the existing in-memory Firestore-profile fixtures; no production code and no
// existing test is modified.

type postmortemLookupMissPromoter struct{}

func (postmortemLookupMissPromoter) Save(context.Context, string, m.WorkItem, m.PostmortemRecommendation, string) (m.WorkTarget, string, error) {
	return m.WorkTarget{}, "", ErrDetectiveUnavailable
}

func (postmortemLookupMissPromoter) Lookup(context.Context, string, m.WorkItem, m.PostmortemRecommendation, string) (m.WorkTarget, string, bool, error) {
	return m.WorkTarget{}, "", false, nil
}

// putPostmortemCovRecord writes one detective document with an explicit payload.
func putPostmortemCovRecord(t *testing.T, f *workTestFixture, collection, id string, value any) {
	t.Helper()
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, d := m.NewDetectiveDocumentRecord(f.space, f.project, collection, id)
		if e := prepareDetectiveDocument(d, f.space, f.project, collection, id, 1, value, sharedTestTime, time.Time{}); e != nil {
			return e
		}
		return tx.Set(ctx, r)
	}); e != nil {
		t.Fatal(e)
	}
}

func readCovPostmortemRevision(t *testing.T, f *workTestFixture, itemID string, revision int64) m.PostmortemReport {
	t.Helper()
	var report m.PostmortemReport
	if e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		report, e = readPostmortemRevision(ctx, tx, f.space, f.project, postmortemID(itemID, revision))
		return e
	}); e != nil {
		t.Fatal(e)
	}
	return report
}

func promotionCovOperation(itemID string, p m.PostmortemRecommendation) string {
	return "promote_" + workHash([]any{itemID, p.ID, p.Revision})[:32]
}

func promotionCovIntent(f *workTestFixture, item m.WorkItem, actor string, p m.PostmortemRecommendation, r m.PostmortemAction, operation string) postmortemPromotionIntent {
	return postmortemPromotionIntent{
		WorkItemID:        item.ID,
		Actor:             actor,
		Digest:            workHash(p),
		Operation:         operation,
		State:             "pending",
		ProposalID:        p.ID,
		ProposalRevision:  p.Revision,
		WorkVersion:       item.Version,
		ClientOperationID: r.OperationID,
		RequestDigest:     workHash(r),
		ReportRevision:    item.Postmortem.Revision,
	}
}

func createCovPostmortemItem(t *testing.T, f *workTestFixture) m.WorkDetail {
	t.Helper()
	parent := f.create("case")
	parent = f.action(m.WorkAction{Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "closed", Summary: "Investigated"})
	return f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Coverage postmortem", Priority: "normal"}})
}

// TestPostmortemCoveragePromotionIntentWriteServiceFailure executes the
// project-write-service verification failure inside beginPromotion. The work
// fixture is a paid (non-demo) project, so expiring its plan makes the check
// reject the write before any Work or report read.
func TestPostmortemCoveragePromotionIntentWriteServiceFailure(t *testing.T) {
	f := newWorkTestFixture(t)
	var payer string
	if e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, admission := m.NewProjectAdmissionRecord(f.space, f.project)
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		payer = admission.PayerID
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if payer == "" {
		t.Fatal("fixture admission has no payer")
	}
	past := sharedTestTime.Add(-time.Hour)
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r := record.NewRecordWithData(m.NewCurrentPlanKey(payer), new(m.PlanRecord))
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		r.Data().(*m.PlanRecord).PaidUntil = &past
		return tx.Set(ctx, r)
	}); e != nil {
		t.Fatal(e)
	}
	s := &PostmortemService{Work: f.s}
	e := s.beginPromotion(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: "bogus-item", ExpectedVersion: 1, OperationID: "verify-failure"}, m.PostmortemRecommendation{}, "promote-op")
	if e == nil || errors.Is(e, ErrWorkNotFound) || !(errors.Is(e, ErrSharedProjectUnauthorized) || errors.Is(e, ErrPlanEffectUnproved)) {
		t.Fatalf("write-service verification failure not surfaced: %v", e)
	}
}

// TestPostmortemCoverageBeginPromotionRequiresEdit executes the beginPromotion
// capability guard: a contributor who is not a participant of the item has read
// access but no edit capability.
func TestPostmortemCoverageBeginPromotionRequiresEdit(t *testing.T) {
	f := newWorkTestFixture(t)
	for _, member := range []struct{ id, role string }{{"developer", "contributor"}, {"reader", "viewer"}} {
		ref := contactFixtureRef(f.space, member.id)
		seedProjectContact(t, f.db, ref, member.id, true)
		linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, member.role)
	}
	item := f.create("case").Item
	s := &PostmortemService{Work: f.s}
	e := s.beginPromotion(f.ctx, "reader", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: item.ID, ExpectedVersion: item.Version, OperationID: "no-edit"}, m.PostmortemRecommendation{}, "promote-op")
	if !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatalf("beginPromotion by viewer = %v, want ErrDetectiveUnauthorized", e)
	}
}

// TestPostmortemCoverageBeginPromotionRequestDigestConflict executes the
// persisted-request digest fence: the same operation ID can only be retried
// with the exact request payload.
func TestPostmortemCoverageBeginPromotionRequestDigestConflict(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "cov-intent-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
	d = postmortemCommand(t, f, s, d, "cov-intent-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
	chosen := d.Report.Draft.Recommendations[0]
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cov-intent-replay", Action: "promote", ProposalID: chosen.ID}
	operation := promotionCovOperation(d.Work.Item.ID, chosen)
	if e := s.beginPromotion(f.ctx, "actor", r, chosen, operation); e != nil {
		t.Fatalf("first beginPromotion: %v", e)
	}
	changed := r
	changed.Rationale = "different request payload"
	if e := s.beginPromotion(f.ctx, "actor", changed, chosen, operation); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatalf("replayed request digest = %v, want ErrDetectiveConflict", e)
	}
}

// TestPostmortemCoveragePromotionFailureAfterSavedOutcome executes the terminal
// branch that leaves an already-confirmed outcome untouched.
func TestPostmortemCoveragePromotionFailureAfterSavedOutcome(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "cov-saved-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
	d = postmortemCommand(t, f, s, d, "cov-saved-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
	d = postmortemCommand(t, f, s, d, "cov-saved-promote", m.PostmortemAction{Action: "promote", ProposalID: "query-proposal"})
	chosen := d.Report.Draft.Recommendations[0]
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cov-saved-promote", Action: "promote", ProposalID: chosen.ID}
	if e := s.promotionFailure(f.ctx, "actor", r, promotionCovOperation(d.Work.Item.ID, chosen)); e != nil {
		t.Fatalf("promotionFailure after saved outcome = %v, want nil", e)
	}
}

// TestPostmortemCoveragePromotionRequestIntentGuards executes the three
// promotionRequest rejection branches: request digest mismatch, report
// identity/revision mismatch and a missing matching recommendation.
func TestPostmortemCoveragePromotionRequestIntentGuards(t *testing.T) {
	t.Run("request-digest", func(t *testing.T) {
		f, s, d, proposals := nativePostmortemFixture(t)
		d = postmortemCommand(t, f, s, d, "cov-req-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
		d = postmortemCommand(t, f, s, d, "cov-req-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
		chosen := d.Report.Draft.Recommendations[0]
		r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cov-req-op", Action: "promote", ProposalID: chosen.ID}
		intent := promotionCovIntent(f, d.Work.Item, "actor", chosen, r, promotionCovOperation(d.Work.Item.ID, chosen))
		intent.RequestDigest = "tampered"
		putPostmortemCovRecord(t, f, "postmortemPromotionRequests", "pm_"+workHash([]string{"actor", r.OperationID}), intent)
		if _, e := s.promotionRequest(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveConflict) {
			t.Fatalf("request digest mismatch = %v, want ErrDetectiveConflict", e)
		}
	})
	t.Run("report-revision", func(t *testing.T) {
		f, s, d, proposals := nativePostmortemFixture(t)
		d = postmortemCommand(t, f, s, d, "cov-rev-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
		d = postmortemCommand(t, f, s, d, "cov-rev-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
		chosen := d.Report.Draft.Recommendations[0]
		r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cov-rev-op", Action: "promote", ProposalID: chosen.ID}
		// Persist a revision-2 document that still claims revision 1, so its
		// identity no longer matches the intent's requested revision.
		moved := readCovPostmortemRevision(t, f, d.Work.Item.ID, d.Work.Item.Postmortem.Revision)
		moved.Draft.Recommendations = []m.PostmortemRecommendation{}
		moved.Evidence = []m.PostmortemEvidence{}
		moved.Digest = postmortemReportDigest(moved)
		// The document is stored under revision 3 but still claims the current
		// revision, exactly like a corrupted immutable revision record.
		putPostmortemCovRecord(t, f, m.PostmortemRevisionsCollection, postmortemID(d.Work.Item.ID, 3), postmortemStoredRevision{PostmortemReport: moved})
		intent := promotionCovIntent(f, d.Work.Item, "actor", chosen, r, promotionCovOperation(d.Work.Item.ID, chosen))
		intent.ReportRevision = 3
		putPostmortemCovRecord(t, f, "postmortemPromotionRequests", "pm_"+workHash([]string{"actor", r.OperationID}), intent)
		if _, e := s.promotionRequest(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveConflict) {
			t.Fatalf("report revision mismatch = %v, want ErrDetectiveConflict", e)
		}
	})
	t.Run("missing-proposal", func(t *testing.T) {
		f, s, d, proposals := nativePostmortemFixture(t)
		d = postmortemCommand(t, f, s, d, "cov-miss-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
		d = postmortemCommand(t, f, s, d, "cov-miss-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
		chosen := d.Report.Draft.Recommendations[0]
		ghost := chosen
		ghost.ID = "absent-proposal"
		r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cov-miss-op", Action: "promote", ProposalID: ghost.ID}
		intent := promotionCovIntent(f, d.Work.Item, "actor", ghost, r, promotionCovOperation(d.Work.Item.ID, ghost))
		putPostmortemCovRecord(t, f, "postmortemPromotionRequests", "pm_"+workHash([]string{"actor", r.OperationID}), intent)
		if _, e := s.promotionRequest(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveConflict) {
			t.Fatalf("missing proposal = %v, want ErrDetectiveConflict", e)
		}
	})
}

// TestPostmortemCoveragePromotionTargetHistoryErrors executes the historical
// promotion branches: remap conflict from an earlier rejected approval, a
// promoter without receipt lookup and a stale historical proposal identity.
func TestPostmortemCoveragePromotionTargetHistoryErrors(t *testing.T) {
	t.Run("remap-conflict", func(t *testing.T) {
		f, s, d, proposals := nativePostmortemFixture(t)
		var q datatug.QueryDefWithFolderPath
		if e := json.Unmarshal(proposals[0].DTO, &q); e != nil {
			t.Fatal(e)
		}
		second := proposals[0]
		second.ID = "dependent-query"
		q.ID = "parallel-query"
		second.DTO, _ = json.Marshal(q)
		second.Dependencies = []m.PostmortemDependency{{NativeID: "shipping/pm-query", ProposalID: "query-proposal", Revision: 1}}
		independent := proposals[0]
		d = postmortemCommand(t, f, s, d, "cov-remap-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{independent, second}}})
		for _, id := range []string{independent.ID, second.ID} {
			d = postmortemCommand(t, f, s, d, "cov-remap-approve-"+id, m.PostmortemAction{Action: "proposal-decision", ProposalID: id, Decision: "approved"})
		}
		var chosen m.PostmortemRecommendation
		for _, p := range d.Report.Draft.Recommendations {
			if p.ID == second.ID {
				chosen = p
			}
		}
		r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cov-remap-op", Action: "promote", ProposalID: chosen.ID}
		putPostmortemCovRecord(t, f, "postmortemPromotionRequests", "pm_"+workHash([]string{"actor", r.OperationID}), promotionCovIntent(f, d.Work.Item, "actor", chosen, r, promotionCovOperation(d.Work.Item.ID, chosen)))
		native := s.Promote.(*NativePostmortemPromoter)
		s.Detective = native.Detective
		s.Promote = postmortemUnavailableEffect{}
		if _, e := s.Action(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveConflict) {
			t.Fatalf("historical remap conflict = %v, want ErrDetectiveConflict", e)
		}
	})
	t.Run("no-receipt-lookup", func(t *testing.T) {
		f, s, d, proposals := nativePostmortemFixture(t)
		d = postmortemCommand(t, f, s, d, "cov-lookup-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
		d = postmortemCommand(t, f, s, d, "cov-lookup-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
		chosen := d.Report.Draft.Recommendations[0]
		r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cov-lookup-op", Action: "promote", ProposalID: chosen.ID}
		putPostmortemCovRecord(t, f, "postmortemPromotionRequests", "pm_"+workHash([]string{"actor", r.OperationID}), promotionCovIntent(f, d.Work.Item, "actor", chosen, r, promotionCovOperation(d.Work.Item.ID, chosen)))
		native := s.Promote.(*NativePostmortemPromoter)
		s.Detective = native.Detective
		s.Promote = postmortemUnavailableEffect{}
		if _, e := s.Action(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveUnavailable) {
			t.Fatalf("promoter without lookup = %v, want ErrDetectiveUnavailable", e)
		}
	})
	t.Run("stale-history", func(t *testing.T) {
		f, s, d, proposals := nativePostmortemFixture(t)
		original := proposals[0]
		d = postmortemCommand(t, f, s, d, "cov-stale-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{original}}})
		d = postmortemCommand(t, f, s, d, "cov-stale-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: original.ID, Decision: "approved"})
		first, firstRevision := d.Report.Draft.Recommendations[0], d.Report.Revision
		var q datatug.QueryDefWithFolderPath
		if e := json.Unmarshal(original.DTO, &q); e != nil {
			t.Fatal(e)
		}
		q.Title = "Revised before the stale attempt"
		changed := original
		changed.DTO, _ = json.Marshal(q)
		d = postmortemCommand(t, f, s, d, "cov-stale-resave", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{changed}}})
		d = postmortemCommand(t, f, s, d, "cov-stale-reapprove", m.PostmortemAction{Action: "proposal-decision", ProposalID: original.ID, Decision: "approved"})
		r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cov-stale-op", Action: "promote", ProposalID: original.ID}
		intent := promotionCovIntent(f, d.Work.Item, "actor", first, r, promotionCovOperation(d.Work.Item.ID, first))
		intent.ReportRevision = firstRevision
		intent.ProposalRevision = first.Revision
		intent.Digest = workHash(first)
		putPostmortemCovRecord(t, f, "postmortemPromotionRequests", "pm_"+workHash([]string{"actor", r.OperationID}), intent)
		native := s.Promote.(*NativePostmortemPromoter)
		s.Detective = native.Detective
		s.Promote = postmortemLookupMissPromoter{}
		if _, e := s.Action(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveConflict) {
			t.Fatalf("stale historical proposal = %v, want ErrDetectiveConflict", e)
		}
	})
}

// TestPostmortemCoveragePromotionTargetRemapFailure executes the final remap
// failure for a proposal whose satisfied dependency cannot be bound: a query
// recommendation that declares a dependency has no remap rule.
func TestPostmortemCoveragePromotionTargetRemapFailure(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	var q datatug.QueryDefWithFolderPath
	if e := json.Unmarshal(proposals[0].DTO, &q); e != nil {
		t.Fatal(e)
	}
	dependent := proposals[0]
	dependent.ID = "dependent-query"
	q.ID = "dependent-query"
	dependent.DTO, _ = json.Marshal(q)
	dependent.Dependencies = []m.PostmortemDependency{{NativeID: "shipping/pm-query", ProposalID: "query-proposal", Revision: 1}}
	d = postmortemCommand(t, f, s, d, "cov-remap2-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{proposals[0], dependent}}})
	for _, id := range []string{"query-proposal", "dependent-query"} {
		d = postmortemCommand(t, f, s, d, "cov-remap2-approve-"+id, m.PostmortemAction{Action: "proposal-decision", ProposalID: id, Decision: "approved"})
	}
	d = postmortemCommand(t, f, s, d, "cov-remap2-promote-base", m.PostmortemAction{Action: "promote", ProposalID: "query-proposal"})
	if _, e := s.Action(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cov-remap2-promote-dependent", Action: "promote", ProposalID: "dependent-query"}); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatalf("dependency remap failure = %v, want ErrDetectiveInvalid", e)
	}
}

// TestPostmortemCoverageActionManageAssignmentsAndRevisionCapacity executes the
// manage-assignments guard for review actions and the report revision capacity
// fence reached after a report is already at its maximum revision.
func TestPostmortemCoverageActionManageAssignmentsAndRevisionCapacity(t *testing.T) {
	t.Run("manage-assignments", func(t *testing.T) {
		f := newWorkTestFixture(t)
		ref := contactFixtureRef(f.space, "developer")
		seedProjectContact(t, f.db, ref, "developer", true)
		linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, "contributor")
		parent := f.create("case")
		parent = f.action(m.WorkAction{Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "closed", Summary: "Investigated"})
		created := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Contributor report", Priority: "normal", OwnerID: "developer", AssigneeIDs: []string{"developer"}, PrimaryAssigneeID: "developer"}})
		s := &PostmortemService{Work: f.s}
		_, e := s.Action(f.ctx, "developer", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: created.Item.ID, ExpectedVersion: created.Item.Version, OperationID: "cov-manage-approve", Action: "approve"})
		if !errors.Is(e, ErrDetectiveUnauthorized) {
			t.Fatalf("contributor approval = %v, want ErrDetectiveUnauthorized", e)
		}
	})
	t.Run("revision-capacity", func(t *testing.T) {
		f, s, d, _ := nativePostmortemFixture(t)
		draft := func() *m.PostmortemDraft { return &m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{}} }
		for i := 1; i <= 50; i++ {
			d = postmortemCommand(t, f, s, d, fmt.Sprintf("cov-capacity-save-%d", i), m.PostmortemAction{Action: "save", Draft: draft()})
		}
		if d.Report.Revision != 50 {
			t.Fatalf("fixture report revision = %d, want 50", d.Report.Revision)
		}
		_, e := s.Action(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cov-capacity-overflow", Action: "save", Draft: draft()})
		if !errors.Is(e, ErrDetectiveCapacity) {
			t.Fatalf("save beyond report capacity = %v, want ErrDetectiveCapacity", e)
		}
	})
}

// TestPostmortemCoverageTargetPinsAndOverlayGuards executes the target-pin and
// binding guards that run before a native promotion or review decision.
func TestPostmortemCoverageTargetPinsAndOverlayGuards(t *testing.T) {
	runOverlay := func(t *testing.T, f *workTestFixture, s *PostmortemService, item m.WorkItem, draft m.PostmortemDraft) error {
		t.Helper()
		var err error
		if e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			err = s.validateOverlay(ctx, tx, "actor", item, draft)
			return nil
		}); e != nil {
			t.Fatal(e)
		}
		return err
	}
	t.Run("pin-kind-mismatch", func(t *testing.T) {
		f, s, d, proposals := nativePostmortemFixture(t)
		draft := m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{{ID: "pin-kind", Kind: "query", State: "proposed", Revision: 1, DTO: proposals[0].DTO, Target: &m.WorkTarget{Kind: "check", ID: "pm-query", StoreID: m.FirestoreStoreID, ProjectID: f.project}, TargetVersion: "1"}}}
		if e := runOverlay(t, f, s, d.Work.Item, draft); !errors.Is(e, ErrDetectiveInvalid) {
			t.Fatalf("target kind mismatch = %v, want ErrDetectiveInvalid", e)
		}
	})
	t.Run("pin-target-invalid", func(t *testing.T) {
		f, s, d, proposals := nativePostmortemFixture(t)
		draft := m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{{ID: "pin-store", Kind: "query", State: "proposed", Revision: 1, DTO: proposals[0].DTO, Target: &m.WorkTarget{Kind: "query", ID: "pm-query", StoreID: "other-store", ProjectID: f.project}, TargetVersion: "1"}}}
		if e := runOverlay(t, f, s, d.Work.Item, draft); !errors.Is(e, ErrDetectiveInvalid) {
			t.Fatalf("invalid pinned target = %v, want ErrDetectiveInvalid", e)
		}
	})
	t.Run("unbound-embedded-reference", func(t *testing.T) {
		f, s, d, proposals := nativePostmortemFixture(t)
		draft := m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{
			{ID: "embedded-query", Kind: "query", State: "approved", Revision: 1, DTO: proposals[0].DTO},
			{ID: "embedded-check", Kind: "check", State: "approved", Revision: 1, DTO: proposals[1].DTO},
		}}
		if e := runOverlay(t, f, s, d.Work.Item, draft); !errors.Is(e, ErrDetectiveInvalid) {
			t.Fatalf("unbound embedded reference = %v, want ErrDetectiveInvalid", e)
		}
	})
}

// TestPostmortemCoverageWatchPromotionPaidTierAndGuard executes the paid-tier
// Watch save path and the before-definition guard failure that aborts a native
// Watch save after its promotion intent is no longer pending.
func TestPostmortemCoverageWatchPromotionPaidTierAndGuard(t *testing.T) {
	t.Run("paid-tier", func(t *testing.T) {
		f, s, d, proposals := nativePostmortemFixture(t)
		native := s.Promote.(*NativePostmortemPromoter)
		native.Watch.now = func() time.Time { return sharedTestTime.Add(time.Hour) }
		d = postmortemCommand(t, f, s, d, "cov-paid-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
		for _, p := range proposals {
			d = postmortemCommand(t, f, s, d, "cov-paid-approve-"+p.ID, m.PostmortemAction{Action: "proposal-decision", ProposalID: p.ID, Decision: "approved"})
		}
		for _, id := range []string{"query-proposal", "check-proposal"} {
			d = postmortemCommand(t, f, s, d, "cov-paid-promote-"+id, m.PostmortemAction{Action: "promote", ProposalID: id})
		}
		d = postmortemCommand(t, f, s, d, "cov-paid-promote-watch", m.PostmortemAction{Action: "promote", ProposalID: "watch-proposal"})
		for _, p := range d.Report.Draft.Recommendations {
			if p.ID == "watch-proposal" && (p.Target == nil || p.Target.Kind != "watch" || p.SaveState != "saved") {
				t.Fatalf("paid-tier Watch promotion not saved: %+v", p)
			}
		}
	})
	t.Run("before-definition-guard", func(t *testing.T) {
		f, s, d, proposals := nativePostmortemFixture(t)
		d = postmortemCommand(t, f, s, d, "cov-guard-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
		for _, p := range proposals {
			d = postmortemCommand(t, f, s, d, "cov-guard-approve-"+p.ID, m.PostmortemAction{Action: "proposal-decision", ProposalID: p.ID, Decision: "approved"})
		}
		for _, id := range []string{"query-proposal", "check-proposal"} {
			d = postmortemCommand(t, f, s, d, "cov-guard-promote-"+id, m.PostmortemAction{Action: "promote", ProposalID: id})
		}
		native := s.Promote.(*NativePostmortemPromoter)
		s.Detective = native.Detective
		version := d.Work.Item.Version
		s.Promote = postmortemRacePromoter{delegate: native, before: func() {
			if _, e := s.Action(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: version, OperationID: "cov-guard-cancel", Action: "cancel-promotion"}); e != nil {
				t.Fatalf("cancel before native Watch save: %v", e)
			}
		}}
		if _, e := s.Action(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: version, OperationID: "cov-guard-promote-watch", Action: "promote", ProposalID: "watch-proposal"}); e == nil {
			t.Fatal("native Watch save passed a released promotion intent")
		}
	})
}

// TestPostmortemCoverageWorkLinkUnknownArtifactKind executes the unknown
// non-Work artifact kind rejection in the Work link command.
func TestPostmortemCoverageWorkLinkUnknownArtifactKind(t *testing.T) {
	f, _, d, _ := nativePostmortemFixture(t)
	if _, e := f.request(m.WorkAction{Action: "link", ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, Relation: "reference", Target: &m.WorkTarget{Kind: "unknown-artifact", ID: "customers", StoreID: m.FirestoreStoreID, ProjectID: f.project}}); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatalf("unknown artifact kind = %v, want ErrDetectiveUnavailable", e)
	}
}

// putCovWorkLink persists one Work link document with explicit subjects and an
// optional raw payload override, modelling both current links and the
// environment-free links written by release 795 and earlier.
func putCovWorkLink(t *testing.T, f *workTestFixture, id string, link m.WorkLink, subjects []string, raw []byte) {
	t.Helper()
	link.ID = id
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, d := m.NewDetectiveDocumentRecord(f.space, f.project, m.WorkLinksCollection, id)
		if e := prepareDetectiveDocument(d, f.space, f.project, m.WorkLinksCollection, id, 1, link, sharedTestTime, time.Time{}); e != nil {
			return e
		}
		if raw != nil {
			d.Payload = raw
		}
		d.WorkSubjects = subjects
		return tx.Set(ctx, r)
	}); e != nil {
		t.Fatal(e)
	}
}

func covCollectWatchLinkedItems(f *workTestFixture, watchID string, binding WorkWatchBinding) ([]m.WorkItem, error) {
	items := []m.WorkItem{}
	e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return collectWatchLinkedItems(ctx, tx, f.space, f.project, watchID, binding, map[string]bool{}, &items)
	})
	return items, e
}

func covWatchItemLinkedForBinding(f *workTestFixture, item m.WorkItem, watchID string, binding WorkWatchBinding) (bool, error) {
	linked := false
	e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		linked, e = watchItemLinkedForBinding(ctx, tx, item, watchID, binding)
		return e
	})
	return linked, e
}

// covEvidenceFaultRead fails only the retained Watch-evidence query, leaving
// the native and legacy link scans intact.
type covEvidenceFaultRead struct{ dal.ReadTransaction }

func (tx covEvidenceFaultRead) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if structured, ok := q.(dal.StructuredQuery); ok {
		if from, ok := structured.From().Base().(dal.CollectionRef); ok && from.Name() == workWatchEvidenceCollection {
			return nil, errors.New("injected Watch evidence read failure")
		}
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

func covLegacyWatchSubject(f *workTestFixture, watchID string) string {
	return legacyWatchArtifactSubject(m.WorkTarget{Kind: "watch", ID: watchID, StoreID: m.FirestoreStoreID, ProjectID: f.project})
}

// TestPostmortemCoverageWorkWatchLegacyDiscoveryEdges executes every rejection
// and deduplication branch of collectWatchLinkedItems: duplicate native links,
// the environment-free early return, malformed legacy payloads, deleted or
// foreign legacy links, missing Work items, unprovable legacy identities and a
// failed retained-evidence read.
func TestPostmortemCoverageWorkWatchLegacyDiscoveryEdges(t *testing.T) {
	t.Run("duplicate-native-link", func(t *testing.T) {
		f, item := legacyWatchFixture(t)
		binding := f.s.watch.bindings[0]
		target := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project, Environment: binding.Environment}
		native := workArtifactSubject(target)
		link := m.WorkLink{SourceID: item.ID, Relation: "reference", Target: target, CreatedBy: "actor", CreatedAt: sharedTestTime}
		putCovWorkLink(t, f, "cov-native-dup-a", link, []string{native}, nil)
		putCovWorkLink(t, f, "cov-native-dup-b", link, []string{native}, nil)
		items, e := covCollectWatchLinkedItems(f, "watch", binding)
		if e != nil {
			t.Fatalf("duplicate native links: %v", e)
		}
		if len(items) != 1 || items[0].ID != item.ID {
			t.Fatalf("duplicate native links appended twice: %+v", items)
		}
	})
	t.Run("environment-free-binding", func(t *testing.T) {
		f, _ := legacyWatchFixture(t)
		_, e := covCollectWatchLinkedItems(f, "watch", WorkWatchBinding{})
		if e != nil {
			t.Fatalf("environment-free binding = %v", e)
		}
	})
	t.Run("malformed-legacy-payload", func(t *testing.T) {
		f, item := legacyWatchFixture(t)
		binding := f.s.watch.bindings[0]
		subject := covLegacyWatchSubject(f, "watch")
		legacyTarget := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project, Environment: "local-work-demo"}
		putCovWorkLink(t, f, "cov-malformed-collect", m.WorkLink{SourceID: item.ID, Relation: "reference", Target: legacyTarget}, []string{subject}, []byte("123"))
		if _, e := covCollectWatchLinkedItems(f, "watch", binding); !errors.Is(e, ErrDetectiveUnavailable) {
			t.Fatalf("malformed legacy payload = %v, want ErrDetectiveUnavailable", e)
		}
	})
	t.Run("deleted-legacy-link", func(t *testing.T) {
		f, item := legacyWatchFixture(t)
		binding := f.s.watch.bindings[0]
		subject := covLegacyWatchSubject(f, "watch")
		legacyTarget := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project, Environment: "local-work-demo"}
		putCovWorkLink(t, f, "cov-deleted-legacy", m.WorkLink{Deleted: true, SourceID: item.ID, Relation: "reference", Target: legacyTarget}, []string{subject}, nil)
		if _, e := covCollectWatchLinkedItems(f, "watch", binding); !errors.Is(e, ErrDetectiveUnavailable) {
			t.Fatalf("deleted legacy link = %v, want ErrDetectiveUnavailable", e)
		}
	})
	t.Run("foreign-legacy-identity", func(t *testing.T) {
		f, item := legacyWatchFixture(t)
		binding := f.s.watch.bindings[0]
		subject := covLegacyWatchSubject(f, "watch")
		other := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: "other-store", ProjectID: f.project, Environment: "local-work-demo"}
		putCovWorkLink(t, f, "cov-foreign-legacy", m.WorkLink{SourceID: "other-source", Relation: "reference", Target: other}, []string{subject}, nil)
		items, e := covCollectWatchLinkedItems(f, "watch", binding)
		if e != nil || len(items) != 1 || items[0].ID != item.ID {
			t.Fatalf("foreign legacy identity = %+v, %v", items, e)
		}
	})
	t.Run("missing-legacy-work-item", func(t *testing.T) {
		f, _ := legacyWatchFixture(t)
		binding := f.s.watch.bindings[0]
		subject := covLegacyWatchSubject(f, "watch")
		legacyTarget := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project, Environment: "local-work-demo"}
		putCovWorkLink(t, f, "cov-missing-source", m.WorkLink{SourceID: "missing-work-item", Relation: "reference", Target: legacyTarget}, []string{subject}, nil)
		if _, e := covCollectWatchLinkedItems(f, "watch", binding); !errors.Is(e, ErrWorkNotFound) {
			t.Fatalf("missing legacy Work item = %v, want ErrWorkNotFound", e)
		}
	})
	t.Run("evidence-read-failure", func(t *testing.T) {
		f, _ := legacyWatchFixture(t)
		binding := f.s.watch.bindings[0]
		db := incidentFaultDB{DB: f.db, wrapRO: func(tx dal.ReadTransaction) dal.ReadTransaction { return covEvidenceFaultRead{tx} }}
		items := []m.WorkItem{}
		e := db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			return collectWatchLinkedItems(ctx, tx, f.space, f.project, "watch", binding, map[string]bool{}, &items)
		})
		if e == nil || !strings.Contains(e.Error(), "injected Watch evidence read failure") {
			t.Fatalf("evidence read failure = %v", e)
		}
	})
}

// TestPostmortemCoverageWorkWatchLegacyBindingEdges executes the item-scoped
// compatibility lookup branches: the environment-free early return, malformed
// and foreign legacy links, a failed evidence read and the retained-evidence
// evaluation guards.
func TestPostmortemCoverageWorkWatchLegacyBindingEdges(t *testing.T) {
	t.Run("environment-free-binding", func(t *testing.T) {
		f, item := legacyWatchFixture(t)
		linked, e := covWatchItemLinkedForBinding(f, item, "watch", WorkWatchBinding{})
		if e != nil || linked {
			t.Fatalf("environment-free binding = %v, %v", linked, e)
		}
	})
	t.Run("malformed-legacy-payload", func(t *testing.T) {
		f, item := legacyWatchFixture(t)
		subject := covLegacyWatchSubject(f, "watch")
		legacyTarget := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project, Environment: "local-work-demo"}
		putCovWorkLink(t, f, "cov-malformed-binding", m.WorkLink{SourceID: item.ID, Relation: "reference", Target: legacyTarget}, []string{subject}, []byte("123"))
		if _, e := covWatchItemLinkedForBinding(f, item, "watch", f.s.watch.bindings[0]); !errors.Is(e, ErrDetectiveUnavailable) {
			t.Fatalf("malformed legacy payload = %v, want ErrDetectiveUnavailable", e)
		}
	})
	t.Run("foreign-source-legacy-link", func(t *testing.T) {
		f, item := legacyWatchFixture(t)
		subject := covLegacyWatchSubject(f, "watch")
		legacyTarget := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project, Environment: "local-work-demo"}
		putCovWorkLink(t, f, "cov-foreign-source", m.WorkLink{SourceID: "other-source", Relation: "reference", Target: legacyTarget}, []string{subject}, nil)
		linked, e := covWatchItemLinkedForBinding(f, item, "watch", f.s.watch.bindings[0])
		if e != nil || !linked {
			t.Fatalf("proven legacy link after foreign source = %v, %v", linked, e)
		}
	})
	t.Run("foreign-identity-legacy-link", func(t *testing.T) {
		f, item := legacyWatchFixture(t)
		subject := covLegacyWatchSubject(f, "watch")
		other := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: "other-store", ProjectID: f.project, Environment: "local-work-demo"}
		putCovWorkLink(t, f, "cov-foreign-identity", m.WorkLink{SourceID: item.ID, Relation: "reference", Target: other}, []string{subject}, nil)
		linked, e := covWatchItemLinkedForBinding(f, item, "watch", f.s.watch.bindings[0])
		if e != nil || !linked {
			t.Fatalf("proven legacy link after foreign identity = %v, %v", linked, e)
		}
	})
	t.Run("evidence-read-failure", func(t *testing.T) {
		f, item := legacyWatchFixture(t)
		binding := f.s.watch.bindings[0]
		db := incidentFaultDB{DB: f.db, wrapRO: func(tx dal.ReadTransaction) dal.ReadTransaction { return covEvidenceFaultRead{tx} }}
		e := db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := watchItemLinkedForBinding(ctx, tx, item, "watch", binding)
			return e
		})
		if e == nil || !strings.Contains(e.Error(), "injected Watch evidence read failure") {
			t.Fatalf("evidence read failure = %v", e)
		}
	})
	t.Run("incomplete-binding", func(t *testing.T) {
		f, item := legacyWatchFixture(t)
		e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			proven, e := legacyWatchEvidenceProves(ctx, tx, item, "watch", WorkWatchBinding{Namespace: "native", CoordinatorProject: "project"})
			if e != nil || proven {
				return fmt.Errorf("incomplete binding proved=%v err=%v", proven, e)
			}
			return nil
		})
		if e != nil {
			t.Fatal(e)
		}
	})
	t.Run("evidence-read-failure-direct", func(t *testing.T) {
		f, item := legacyWatchFixture(t)
		binding := f.s.watch.bindings[0]
		db := incidentFaultDB{DB: f.db, wrapRO: func(tx dal.ReadTransaction) dal.ReadTransaction { return covEvidenceFaultRead{tx} }}
		e := db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := legacyWatchEvidenceProves(ctx, tx, item, "watch", binding)
			return e
		})
		if e == nil || !strings.Contains(e.Error(), "injected Watch evidence read failure") {
			t.Fatalf("direct evidence read failure = %v", e)
		}
	})
	t.Run("unrelated-evidence", func(t *testing.T) {
		f, item := legacyWatchFixture(t)
		binding := f.s.watch.bindings[0]
		e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			proven, e := legacyWatchEvidenceProves(ctx, tx, item, "other-watch", binding)
			if e != nil || proven {
				return fmt.Errorf("unrelated evidence proved=%v err=%v", proven, e)
			}
			return nil
		})
		if e != nil {
			t.Fatal(e)
		}
	})
}
