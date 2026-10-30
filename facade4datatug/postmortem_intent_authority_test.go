package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"testing"
)

func TestPostmortemPromotionIntentRechecksVersionApprovalAndActor(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "intent-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
	d = postmortemCommand(t, f, s, d, "intent-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
	chosen := d.Report.Draft.Recommendations[0]
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "intent-client", Action: "promote", ProposalID: chosen.ID}
	stale := r
	stale.ExpectedVersion--
	if err := s.beginPromotion(f.ctx, "actor", stale, chosen, "native-op"); err != ErrDetectiveConflict {
		t.Fatalf("stale intent: %v", err)
	}
	forged := chosen
	forged.Rationale = "Unapproved payload"
	if err := s.beginPromotion(f.ctx, "actor", r, forged, "native-op"); err != ErrDetectiveConflict {
		t.Fatalf("approval payload changed: %v", err)
	}
	if err := s.beginPromotion(f.ctx, "outsider", r, chosen, "native-op"); err == nil {
		t.Fatal("outsider staged effect")
	}
	if err := s.beginPromotion(f.ctx, "actor", r, chosen, "native-op"); err != nil {
		t.Fatal(err)
	}
	if err := s.beginPromotion(f.ctx, "actor", r, chosen, "other-native-op"); err != ErrDetectiveConflict {
		t.Fatalf("second native effect replaced pending intent: %v", err)
	}
	if err := s.beginPromotion(f.ctx, "actor", r, forged, "native-op"); err != ErrDetectiveConflict {
		t.Fatalf("native receipt accepted changed approval: %v", err)
	}
	if err := s.promotionFailure(f.ctx, "actor", r, "absent-native-op"); err == nil {
		t.Fatal("missing effect outcome synthesized")
	}
}

func TestPostmortemPromotionIntentAndFailureRecoverInterruptedTransactions(t *testing.T) {
	for _, stage := range []string{"intent", "failure"} {
		t.Run(stage, func(t *testing.T) {
			observed := 0
			for boundary := 0; boundary <= observed; boundary++ {
				f, s, d, proposals := nativePostmortemFixture(t)
				d = postmortemCommand(t, f, s, d, "intent-fault-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
				d = postmortemCommand(t, f, s, d, "intent-fault-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
				chosen := d.Report.Draft.Recommendations[0]
				r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "client-intent-fault", Action: "promote", ProposalID: chosen.ID}
				if stage == "failure" {
					if err := s.beginPromotion(f.ctx, "actor", r, chosen, "intent-fault"); err != nil {
						t.Fatal(err)
					}
				}
				fault := &workIOFault{target: boundary}
				f.inject(fault)
				invoke := func() error {
					if stage == "intent" {
						return s.beginPromotion(f.ctx, "actor", r, chosen, "intent-fault")
					}
					return s.promotionFailure(f.ctx, "actor", r, "intent-fault")
				}
				first := invoke()
				if boundary == 0 {
					observed = fault.count
					if first != nil {
						t.Fatal(first)
					}
				}
				f.s.project.db = f.db
				if err := invoke(); err != nil {
					t.Fatalf("%s boundary%d first=%v recovery=%v", stage, boundary, first, err)
				}
				if boundary > 0 && !fault.triggered {
					t.Fatalf("boundary%d never exercised", boundary)
				}
			}
		})
	}
}

func TestPostmortemPromotionRequiresConfiguredAuthorityCurrentVersionAndApproval(t *testing.T) {
	f, s, d := postmortemFixture(t)
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "promotion-guards", Action: "promote", ProposalID: "unapproved"}
	if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveUnavailable {
		t.Fatalf("missing native authority: %v", err)
	}
	s.Promote = NewNativePostmortemPromoter(nil, nil)
	ref := contactFixtureRef(f.space, "reader")
	seedProjectContact(t, f.db, ref, "reader", true)
	linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, "viewer")
	if _, err := s.Action(f.ctx, "reader", r); err != ErrDetectiveUnauthorized {
		t.Fatalf("viewer invoked native effect: %v", err)
	}
	r.ExpectedVersion++
	if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveConflict {
		t.Fatalf("stale native effect admitted: %v", err)
	}
	r.ExpectedVersion--
	if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveInvalid {
		t.Fatalf("unapproved native effect admitted: %v", err)
	}
	d = postmortemCommand(t, f, s, d, "shared-client-operation", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{}})
	r.ExpectedVersion = d.Work.Item.Version
	r.OperationID = "shared-client-operation"
	if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveConflict {
		t.Fatalf("operation receipt changed action: %v", err)
	}
}

func TestPostmortemPromotionRefusesCorruptedOrOrphanedIntent(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "orphan-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
	d = postmortemCommand(t, f, s, d, "orphan-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: proposals[0].ID, Decision: "approved"})
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version}
	workBoundsPut(t, f, "postmortemPromotions", d.Work.Item.ID, postmortemPromotionIntent{WorkItemID: d.Work.Item.ID, Actor: "actor", Operation: "orphan-operation", State: "unknown", Digest: "different-approval"})
	if err := s.beginPromotion(f.ctx, "actor", r, d.Report.Draft.Recommendations[0], "orphan-operation"); err != ErrDetectiveConflict {
		t.Fatalf("orphan intent changed approval: %v", err)
	}
	workBoundsPut(t, f, "postmortemPromotions", d.Work.Item.ID, "corrupted-intent")
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return s.checkPromotionLock(ctx, tx, f.space, f.project, d.Work.Item.ID)
	})
	if err != ErrDetectiveUnavailable {
		t.Fatalf("corrupt intent did not fail closed: %v", err)
	}
}
