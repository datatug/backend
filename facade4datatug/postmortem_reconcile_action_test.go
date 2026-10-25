package facade4datatug

import (
	"context"
	m "github.com/datatug/backend/models4datatug"
	"testing"
)

func uncertainPostmortemQuery(t *testing.T) (*workTestFixture, *PostmortemService, m.PostmortemDetail, *NativePostmortemPromoter) {
	t.Helper()
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "uncertain-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
	d = postmortemCommand(t, f, s, d, "uncertain-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: proposals[0].ID, Decision: "approved"})
	native := s.Promote.(*NativePostmortemPromoter)
	s.Detective = native.Detective
	s.Promote = postmortemAfterEffect{delegate: native, after: func() { f.inject(&workIOFault{target: 1}) }}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "uncertain-promote", Action: "promote", ProposalID: proposals[0].ID}
	if _, err := s.Action(f.ctx, "actor", r); err == nil {
		t.Fatal("native acceptance did not exercise finalization fault")
	}
	f.s.project.db = f.db
	s.Promote = postmortemReceiptOnly{native: native, t: t}
	current, err := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if err != nil || !current.Capabilities.CanReconcile {
		t.Fatalf("interrupted accepted effect not actionable: %+v %v", current, err)
	}
	return f, s, current, native
}

func TestPostmortemExplicitReconciliationUsesOnlyReceiptAndReplays(t *testing.T) {
	f, s, d, _ := uncertainPostmortemQuery(t)
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "explicit-reconcile", Action: "reconcile-promotion"}
	result, err := s.Action(f.ctx, "actor", r)
	if err != nil || result.PromotionState != "saved" || result.Report.Draft.Recommendations[0].Target == nil || result.Capabilities.CanReconcile {
		t.Fatalf("explicit receipt reconciliation failed: %+v %v", result, err)
	}
	replay, err := s.Action(f.ctx, "actor", r)
	if err != nil || replay.Work.Item.Version != result.Work.Item.Version || replay.Report.Digest != result.Report.Digest {
		t.Fatalf("reconciliation repeated mutation: %v", err)
	}
	r.ExpectedVersion++
	if _, err = s.Action(f.ctx, "actor", r); err != ErrDetectiveConflict {
		t.Fatalf("reconciliation receipt changed request: %v", err)
	}
}

func TestPostmortemReconciliationCannotImpersonateOriginalActor(t *testing.T) {
	f, s, d := postmortemFixture(t)
	original := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "original-owner-operation", Action: "promote", ProposalID: "p"}
	workBoundsPut(t, f, "postmortemPromotions", d.Work.Item.ID, postmortemPromotionIntent{WorkItemID: d.Work.Item.ID, Actor: "actor", State: "unknown", ClientOperationID: original.OperationID, WorkVersion: original.ExpectedVersion, ProposalID: original.ProposalID, RequestDigest: workHash(original)})
	ref := contactFixtureRef(f.space, "other")
	seedProjectContact(t, f.db, ref, "other", true)
	linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, "contributor")
	f.action(m.WorkAction{Action: "edit", ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, Draft: &m.WorkDraft{Type: "postmortem", Title: d.Work.Item.Title, Priority: "normal", OwnerID: "actor", AssigneeIDs: []string{"other"}, PrimaryAssigneeID: "other"}})
	other, err := s.Get(f.ctx, "other", f.space, f.project, d.Work.Item.ID)
	if err != nil || other.Capabilities.CanReconcile || !other.Work.Capabilities.CanEdit {
		t.Fatalf("different actor received receipt authority: %v", err)
	}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: other.Work.Item.Version, OperationID: "different-actor-reconcile", Action: "reconcile-promotion"}
	if _, err = s.Action(f.ctx, "other", r); err != ErrDetectiveUnauthorized {
		t.Fatalf("original actor impersonation: %v", err)
	}
}

func TestPostmortemMissingReceiptReconciliationNeverRetriesSave(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "missing-receipt-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
	d = postmortemCommand(t, f, s, d, "missing-receipt-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: proposals[0].ID, Decision: "approved"})
	native := s.Promote.(*NativePostmortemPromoter)
	s.Detective = native.Detective
	s.Promote = postmortemUnavailableEffect{}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "no-native-effect", Action: "promote", ProposalID: proposals[0].ID}
	if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveUnavailable {
		t.Fatal(err)
	}
	s.Promote = postmortemReceiptOnly{native: native, t: t}
	r.Action = "reconcile-promotion"
	r.ProposalID = ""
	r.OperationID = "probe-only"
	if _, err := s.Action(f.ctx, "actor", r); err != ErrPostmortemUnconfirmed {
		t.Fatalf("missing receipt must remain unconfirmed: %v", err)
	}
	current, err := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if err != nil || current.Report.Draft.Recommendations[0].Target != nil || current.Work.Item.Version != d.Work.Item.Version {
		t.Fatal("unconfirmed lookup created a catalog mapping")
	}
}

func TestPostmortemCancelledRequestMetadataCleanupCanBeReconciled(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "cancelled-request-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
	d = postmortemCommand(t, f, s, d, "cancelled-request-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: proposals[0].ID, Decision: "approved"})
	native := s.Promote.(*NativePostmortemPromoter)
	s.Detective = native.Detective
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	s.Promote = postmortemAfterEffect{delegate: native, after: func() { cancel(); f.inject(&workIOFault{target: 1}) }}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cancelled-response", Action: "promote", ProposalID: proposals[0].ID}
	if _, err := s.Action(ctx, "actor", r); err == nil {
		t.Fatal("cancelled response was not interrupted")
	}
	f.s.project.db = f.db
	s.Promote = postmortemReceiptOnly{native: native, t: t}
	current, err := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if err != nil || !current.Capabilities.CanReconcile {
		t.Fatalf("cancelled request stranded accepted effect: %v", err)
	}
	r.Action = "reconcile-promotion"
	r.ProposalID = ""
	r.OperationID = "reconcile-cancelled-response"
	r.ExpectedVersion = current.Work.Item.Version
	if _, err = s.Action(f.ctx, "actor", r); err != nil {
		t.Fatalf("detached metadata recovery: %v", err)
	}
}

func TestPostmortemReconcileReceiptRecoversAllPersistenceBoundaries(t *testing.T) {
	observed := 0
	for boundary := 0; boundary <= observed; boundary++ {
		f, s, d, _ := uncertainPostmortemQuery(t)
		r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "reconcile-fault-boundary", Action: "reconcile-promotion"}
		fault := &workIOFault{target: boundary}
		f.inject(fault)
		_, first := s.Action(f.ctx, "actor", r)
		if boundary == 0 {
			observed = fault.count
			if first != nil {
				t.Fatal(first)
			}
		}
		f.s.project.db = f.db
		recovered, err := s.Action(f.ctx, "actor", r)
		if err != nil || recovered.PromotionState != "saved" || recovered.Report.Draft.Recommendations[0].Target == nil {
			t.Fatalf("boundary%d/%d first=%v receipt recovery=%v", boundary, observed, first, err)
		}
		if boundary > 0 && !fault.triggered {
			t.Fatalf("boundary%d never exercised", boundary)
		}
	}
}
