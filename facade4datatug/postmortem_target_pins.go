package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

func (s *PostmortemService) validateOverlay(ctx context.Context, tx dal.ReadTransaction, actor string, w m.WorkItem, draft m.PostmortemDraft, selected ...string) error {
	if err := s.validatePostmortemTargetPins(ctx, tx, actor, w, draft, selected...); err != nil {
		return err
	}
	return s.validateOverlaySnapshot(ctx, tx, actor, w, draft, selected...)
}

// New approvals and saves require exact current catalog pins. Historical receipt
// lookup instead uses the immutable snapshot with current source authorization.
func (s *PostmortemService) validatePostmortemTargetPins(ctx context.Context, tx dal.ReadTransaction, actor string, w m.WorkItem, draft m.PostmortemDraft, selected ...string) error {
	proposals := map[string]m.PostmortemRecommendation{}
	for _, p := range draft.Recommendations {
		proposals[p.ID] = p
	}
	seen := map[string]bool{}
	var visit func(string) error
	visit = func(id string) error {
		if seen[id] {
			return nil
		}
		seen[id] = true
		p, exists := proposals[id]
		if !exists || p.State == "rejected" || p.State == "ignored" {
			return nil
		}
		if p.Target != nil {
			if p.Target.Kind != p.Kind {
				return ErrDetectiveInvalid
			}
			if err := s.validatePostmortemTarget(ctx, tx, w, actor, *p.Target, p.TargetVersion); err != nil {
				return err
			}
		}
		for _, dep := range p.Dependencies {
			if err := visit(dep.ProposalID); err != nil {
				return err
			}
		}
		return nil
	}
	if len(selected) > 0 {
		return visit(selected[0])
	}
	for id := range proposals {
		if err := visit(id); err != nil {
			return err
		}
	}
	return nil
}
