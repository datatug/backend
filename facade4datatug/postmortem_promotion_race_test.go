package facade4datatug

import (
	"context"
	"errors"
	m "github.com/datatug/backend/models4datatug"
	"testing"
)

type postmortemRacePromoter struct {
	delegate PostmortemPromoter
	before   func()
}

func (p postmortemRacePromoter) Save(ctx context.Context, actor string, w m.WorkItem, r m.PostmortemRecommendation, op string) (m.WorkTarget, string, error) {
	if p.before != nil {
		p.before()
	}
	return p.delegate.Save(ctx, actor, w, r, op)
}
func TestPostmortemPendingPromotionFencesDecisionAndRecoversReplay(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "race-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{}, Recommendations: proposals[:1]}})
	d = postmortemCommand(t, f, s, d, "race-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
	native := s.Promote.(*NativePostmortemPromoter)
	s.Detective = native.Detective
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "race-promote", Action: "promote", ProposalID: "query-proposal"}
	called := 0
	s.Promote = postmortemRacePromoter{delegate: native, before: func() {
		called++
		reject := r
		reject.Action = "proposal-decision"
		reject.OperationID = "racing-reject"
		reject.Decision = "rejected"
		if _, e := s.Action(f.ctx, "actor", reject); !errors.Is(e, ErrDetectiveConflict) {
			t.Fatalf("pending decision race not fenced %v", e)
		}
	}}
	saved, e := s.Action(f.ctx, "actor", r)
	if e != nil {
		t.Fatal(e)
	}
	if saved.Report.Draft.Recommendations[0].Target == nil {
		t.Fatal("missing saved target")
	}
	replay, e := s.Action(f.ctx, "actor", r)
	if e != nil || called != 1 || replay.Report.Draft.Recommendations[0].Target == nil {
		t.Fatalf("promotion replay recursed calls=%d err=%v", called, e)
	}
}
