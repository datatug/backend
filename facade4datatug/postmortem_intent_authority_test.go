package facade4datatug

import (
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
