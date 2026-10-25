package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"testing"
)

func TestPostmortemClosedAuthoringRequiresExplicitReopen(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	d = postmortemCommand(t, f, s, d, "close-report", m.PostmortemAction{Action: "close"})
	if d.Work.Item.Closure == nil {
		t.Fatal("shared closure missing")
	}
	closedRequest := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version}
	if err := s.beginPromotion(f.ctx, "actor", closedRequest, m.PostmortemRecommendation{}, "closed-intent"); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("transaction accepted closed effect intent: %v", err)
	}
	s.Promote = postmortemRacePromoter{before: func() { t.Fatal("closed report created catalog object") }}
	for _, action := range []string{"apply-generation", "reuse", "promote"} {
		r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "closed-" + action, Action: action}
		if _, e := s.Action(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveConflict) {
			t.Fatalf("closed %s admitted %v", action, e)
		}
	}
	provider := &postmortemTestAI{}
	if _, e := s.Generate(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "closed-generate", Action: "generate"}, provider); !errors.Is(e, ErrDetectiveConflict) || provider.calls != 0 {
		t.Fatalf("closed generation executed %v", e)
	}
	d = postmortemCommand(t, f, s, d, "explicit-reopen", m.PostmortemAction{Action: "reopen"})
	if d.Work.Item.Status != "draft" || d.Work.Item.Closure != nil {
		t.Fatal("reopen retained contradictory closure")
	}
}
func TestPostmortemPromotionCapacityIsCheckedBeforeExternalSave(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "cap-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
	d = postmortemCommand(t, f, s, d, "cap-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
	e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		w, e := readWork(ctx, tx, f.space, f.project, d.Work.Item.ID)
		if e != nil {
			return e
		}
		report, e := currentPostmortem(ctx, tx, w)
		if e != nil {
			return e
		}
		report.Revision = 50
		w.Postmortem.Revision = 50
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if e = putPostmortemRevision(ctx, u, report); e != nil {
			return e
		}
		if e = u.put(ctx, m.WorkItemsCollection, w.ID, w.Version, w); e != nil {
			return e
		}
		return u.flush(ctx)
	})
	if e != nil {
		t.Fatal(e)
	}
	s.Promote = postmortemRacePromoter{before: func() { t.Fatal("capacity checked after side effect") }}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "cap-promote", Action: "promote", ProposalID: "query-proposal"}
	if _, e = s.Action(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveCapacity) {
		t.Fatalf("revision50 promotion admitted %v", e)
	}
	if err := s.beginPromotion(f.ctx, "actor", r, d.Report.Draft.Recommendations[0], "capacity-intent"); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("transaction accepted revision50 effect intent: %v", err)
	}
}
