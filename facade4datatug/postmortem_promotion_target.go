package facade4datatug

import (
	"context"
	m "github.com/datatug/backend/models4datatug"
)

// Resolve an accepted operation before considering another native write. A
// historical approval permits receipt lookup, never a fresh save after rejection.
func (s *PostmortemService) promotionTarget(ctx context.Context, actor string, r m.PostmortemAction, detail m.PostmortemDetail, lookupOnly bool) (m.PostmortemRecommendation, m.WorkTarget, string, string, error) {
	var chosen m.PostmortemRecommendation
	var target m.WorkTarget
	version, operation := "", ""
	all := detail.Report.Draft.Recommendations
	history, err := s.promotionRequest(ctx, actor, r)
	if err != nil {
		return chosen, target, version, operation, err
	}
	if history != nil {
		chosen = history.proposal
		all = history.report.Draft.Recommendations
		operation = history.intent.Operation
		mapped, err := remapPostmortemProposal(chosen, all)
		if err != nil {
			return chosen, target, version, operation, err
		}
		lookup, ok := s.Promote.(postmortemPromotionLookup)
		if !ok {
			return chosen, target, version, operation, ErrDetectiveUnavailable
		}
		var found bool
		target, version, found, err = lookup.Lookup(ctx, actor, detail.Work.Item, mapped, operation)
		if err != nil || found {
			return chosen, target, version, operation, err
		}
	}
	if lookupOnly {
		return chosen, target, version, operation, ErrPostmortemUnconfirmed
	}
	if detail.Work.Item.Status == "closed" {
		return chosen, target, version, operation, ErrDetectiveConflict
	}
	if detail.Report.Revision >= 50 {
		return chosen, target, version, operation, ErrDetectiveCapacity
	}
	if detail.Work.Item.Version != r.ExpectedVersion {
		return chosen, target, version, operation, ErrDetectiveConflict
	}
	var current *m.PostmortemRecommendation
	for i := range detail.Report.Draft.Recommendations {
		p := &detail.Report.Draft.Recommendations[i]
		if p.ID == r.ProposalID {
			current = p
		}
	}
	if current == nil || current.State != "approved" {
		return chosen, target, version, operation, ErrDetectiveInvalid
	}
	if history != nil && workHash(*current) != workHash(chosen) {
		return chosen, target, version, operation, ErrDetectiveConflict
	}
	if history == nil {
		chosen = *current
		operation = "promote_" + workHash([]any{r.ItemID, chosen.ID, chosen.Revision})[:32]
	}
	for _, dep := range chosen.Dependencies {
		found := false
		for _, p := range all {
			if p.ID == dep.ProposalID && p.Revision == dep.Revision && p.Target != nil {
				found = true
			}
		}
		if !found {
			return chosen, target, version, operation, ErrDetectiveConflict
		}
	}
	mapped, err := remapPostmortemProposal(chosen, all)
	if err != nil {
		return chosen, target, version, operation, err
	}
	if err = s.beginPromotion(ctx, actor, r, chosen, operation); err != nil {
		return chosen, target, version, operation, err
	}
	target, version, err = s.Promote.Save(s.nativePromotionContext(ctx, actor, r, chosen, operation), actor, detail.Work.Item, mapped, operation)
	if err != nil {
		s.cleanupPromotion(ctx, actor, r, operation)
	}
	return chosen, target, version, operation, err
}
