package facade4datatug

import (
	"context"
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"testing"
)

type postmortemAfterEffect struct {
	delegate      PostmortemPromoter
	before, after func()
}

func (p postmortemAfterEffect) Save(ctx context.Context, actor string, w m.WorkItem, r m.PostmortemRecommendation, op string) (m.WorkTarget, string, error) {
	if p.before != nil {
		p.before()
	}
	target, version, err := p.delegate.Save(ctx, actor, w, r, op)
	if err == nil && p.after != nil {
		p.after()
	}
	return target, version, err
}

type postmortemReceiptOnly struct {
	native *NativePostmortemPromoter
	t      *testing.T
}

func (p postmortemReceiptOnly) Save(context.Context, string, m.WorkItem, m.PostmortemRecommendation, string) (m.WorkTarget, string, error) {
	p.t.Fatal("reconciliation invoked native Save")
	return m.WorkTarget{}, "", ErrDetectiveUnavailable
}
func (p postmortemReceiptOnly) Lookup(ctx context.Context, actor string, w m.WorkItem, r m.PostmortemRecommendation, op string) (m.WorkTarget, string, bool, error) {
	return p.native.Lookup(ctx, actor, w, r, op)
}

func TestPostmortemCancelledRejectedPromotionRecoversFinalizationInterruption(t *testing.T) {
	for _, kind := range []string{"query", "check", "watch"} {
		t.Run(kind, func(t *testing.T) {
			f, s, d, proposals := nativePostmortemFixture(t)
			d = postmortemCommand(t, f, s, d, "reconcile-fault-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
			for _, p := range proposals {
				d = postmortemCommand(t, f, s, d, "reconcile-approve-"+p.ID, m.PostmortemAction{Action: "proposal-decision", ProposalID: p.ID, Decision: "approved"})
			}
			if kind != "query" {
				d = postmortemCommand(t, f, s, d, "reconcile-prerequisite-query", m.PostmortemAction{Action: "promote", ProposalID: "query-proposal"})
			}
			if kind == "watch" {
				d = postmortemCommand(t, f, s, d, "reconcile-prerequisite-check", m.PostmortemAction{Action: "promote", ProposalID: "check-proposal"})
			}
			native := s.Promote.(*NativePostmortemPromoter)
			s.Detective = native.Detective
			proposalID := kind + "-proposal"
			calls := 0
			s.Promote = postmortemAfterEffect{delegate: native, after: func() {
				calls++
				cancelled := postmortemCommand(t, f, s, d, "reconcile-fault-cancel", m.PostmortemAction{Action: "cancel-promotion"})
				postmortemCommand(t, f, s, cancelled, "reconcile-fault-reject", m.PostmortemAction{Action: "proposal-decision", ProposalID: proposalID, Decision: "rejected"})

				if kind != "query" {
					var changed datatug.QueryDefWithFolderPath
					if err := json.Unmarshal(d.Report.Draft.Recommendations[0].DTO, &changed); err != nil {
						t.Fatal(err)
					}
					changed.Title = "Native query revised after accepted dependent save"
					if _, err := native.Detective.project.SaveSharedProjectQuery(f.ctx, "actor", f.space, dto.SaveQueryRequest{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: f.project}, OperationID: "revised-dependency-after-effect", IfMatch: d.Report.Draft.Recommendations[0].TargetVersion, Query: changed}); err != nil {
						t.Fatal(err)
					}
				}
				f.inject(&workIOFault{target: 1})
			}}
			r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "reconcile-fault-promote", Action: "promote", ProposalID: proposalID}
			if _, err := s.Action(f.ctx, "actor", r); err == nil {
				t.Fatal("finalization interruption was not exercised")
			}
			f.s.project.db = f.db
			s.Promote = postmortemReceiptOnly{native: native, t: t}
			recovered, err := s.Action(f.ctx, "actor", r)
			if err != nil {
				t.Fatalf("accepted native effect cannot reconcile after decision change: %v", err)
			}
			var p m.PostmortemRecommendation
			for _, candidate := range recovered.Report.Draft.Recommendations {
				if candidate.ID == proposalID {
					p = candidate
				}
			}
			if p.State != "rejected" || p.Target != nil || recovered.PromotionState != "reconcile" || calls != 1 {
				t.Fatalf("recovery overwrote review or repeated effect %+v state%s calls%d", p, recovered.PromotionState, calls)
			}
			linked := false
			for _, link := range recovered.Work.Links {
				if link.Target.Kind == kind && link.Target.ID == "pm-"+kind {
					linked = true
				}
			}
			if !linked {
				t.Fatal("receipt-derived native target lost provenance")
			}
			if _, err = s.Action(f.ctx, "actor", r); err != nil {
				t.Fatalf("reconciliation receipt replay: %v", err)
			}
		})
	}
}

type postmortemUnavailableEffect struct{}

func (postmortemUnavailableEffect) Save(context.Context, string, m.WorkItem, m.PostmortemRecommendation, string) (m.WorkTarget, string, error) {
	return m.WorkTarget{}, "", ErrDetectiveUnavailable
}

func TestPostmortemRejectedInterruptedOperationWithoutReceiptNeverCreatesCatalog(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "no-effect-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
	d = postmortemCommand(t, f, s, d, "no-effect-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: proposals[0].ID, Decision: "approved"})
	native := s.Promote.(*NativePostmortemPromoter)
	s.Detective = native.Detective
	s.Promote = postmortemAfterEffect{delegate: postmortemUnavailableEffect{}, before: func() {
		cancelled := postmortemCommand(t, f, s, d, "no-effect-cancel", m.PostmortemAction{Action: "cancel-promotion"})
		postmortemCommand(t, f, s, cancelled, "no-effect-reject", m.PostmortemAction{Action: "proposal-decision", ProposalID: proposals[0].ID, Decision: "rejected"})
	}}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "no-effect-promote", Action: "promote", ProposalID: proposals[0].ID}
	if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveUnavailable {
		t.Fatalf("original interrupted save: %v", err)
	}
	s.Promote = postmortemReceiptOnly{native: native, t: t}
	if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveConflict {
		t.Fatalf("rejected missing receipt must conflict: %v", err)
	}
	queries, err := native.Detective.project.ListSharedProjectQueries(f.ctx, "actor", f.space, f.project)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range queries {
		if q.ID == "pm-query" {
			t.Fatal("reconciliation created rejected native Query")
		}
	}
}

func TestPostmortemNativeReceiptLookupBindsExactAcceptedRequest(t *testing.T) {
	f, s, d := nativePromotedPostmortem(t)
	native := s.Promote.(*NativePostmortemPromoter)
	for _, p := range d.Report.Draft.Recommendations[:2] {
		mapped, err := remapPostmortemProposal(p, d.Report.Draft.Recommendations)
		if err != nil {
			t.Fatal(err)
		}
		op := "promote_" + workHash([]any{d.Work.Item.ID, p.ID, p.Revision})[:32]
		target, version, found, err := native.Lookup(f.ctx, "actor", d.Work.Item, mapped, op)
		if err != nil || !found || target.ID != p.Target.ID || version != p.TargetVersion {
			t.Fatalf("accepted %s receipt: %+v %s %v %v", p.Kind, target, version, found, err)
		}
		var dto map[string]any
		if err = json.Unmarshal(mapped.DTO, &dto); err != nil {
			t.Fatal(err)
		}
		dto["title"] = "Different reviewed request"
		mapped.DTO, _ = json.Marshal(dto)
		if _, _, _, err = native.Lookup(f.ctx, "actor", d.Work.Item, mapped, op); err != ErrDetectiveConflict {
			t.Fatalf("receipt accepted changed %s request: %v", p.Kind, err)
		}
	}
}

func TestPostmortemDifferentClientOperationCannotRelockSavedProposal(t *testing.T) {
	f, s, d := nativePromotedPostmortem(t)
	native := s.Promote.(*NativePostmortemPromoter)
	s.Detective = native.Detective
	s.Promote = postmortemReceiptOnly{native: native, t: t}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "new-operation-for-saved", Action: "promote", ProposalID: "query-proposal"}
	if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveConflict {
		t.Fatalf("new command must not rebind saved native operation: %v", err)
	}
	current, err := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if err != nil || current.PromotionState == "pending" || current.Work.Item.Version != d.Work.Item.Version || current.Report.Digest != d.Report.Digest {
		t.Fatalf("rejected duplicate changed report or lock: %+v %v", current, err)
	}
}

func TestPostmortemPreexistingNativeReceiptAndReusedTargetCompletesIntent(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "precreated-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
	d = postmortemCommand(t, f, s, d, "precreated-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: proposals[0].ID, Decision: "approved"})
	p := d.Report.Draft.Recommendations[0]
	native := s.Promote.(*NativePostmortemPromoter)
	canonical := "promote_" + workHash([]any{d.Work.Item.ID, p.ID, p.Revision})[:32]
	target, version, err := native.Save(f.ctx, "actor", d.Work.Item, p, canonical)
	if err != nil {
		t.Fatal(err)
	}
	d = postmortemCommand(t, f, s, d, "precreated-reuse", m.PostmortemAction{Action: "reuse", ProposalID: p.ID, Target: &target, TargetVersion: version})
	d = postmortemCommand(t, f, s, d, "precreated-native-replay", m.PostmortemAction{Action: "promote", ProposalID: p.ID})
	if d.PromotionState != "saved" || d.Capabilities.CanReconcile {
		t.Fatalf("confirmed matching native target left a pending lock: %+v", d)
	}
}
