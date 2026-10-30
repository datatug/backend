package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

type postmortemPromotionRequest struct {
	intent   postmortemPromotionIntent
	report   m.PostmortemReport
	proposal m.PostmortemRecommendation
}

func (s *PostmortemService) promotionRequest(ctx context.Context, actor string, r m.PostmortemAction) (*postmortemPromotionRequest, error) {
	var out *postmortemPromotionRequest
	err := s.Work.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		intent, err := postmortemRead[postmortemPromotionIntent](ctx, tx, r.SpaceID, r.ProjectID, "postmortemPromotionRequests", "pm_"+workHash([]string{actor, r.OperationID}))
		if err == ErrWorkNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		if intent.Actor != actor || intent.WorkItemID != r.ItemID || intent.ClientOperationID != r.OperationID || intent.RequestDigest != workHash(r) || intent.WorkVersion != r.ExpectedVersion || intent.ProposalID != r.ProposalID || intent.ReportRevision < 1 || intent.ReportRevision > 50 || intent.Operation != "promote_"+workHash([]any{r.ItemID, intent.ProposalID, intent.ProposalRevision})[:32] {
			return ErrDetectiveConflict
		}
		report, err := readPostmortemRevision(ctx, tx, r.SpaceID, r.ProjectID, postmortemID(r.ItemID, intent.ReportRevision))
		if err != nil {
			return err
		}
		if report.WorkItemID != r.ItemID || report.Revision != intent.ReportRevision {
			return ErrDetectiveConflict
		}
		for _, p := range report.Draft.Recommendations {
			if p.ID == intent.ProposalID && p.Revision == intent.ProposalRevision && p.State == "approved" && workHash(p) == intent.Digest {
				w, err := readWork(ctx, tx, r.SpaceID, r.ProjectID, r.ItemID)
				if err != nil {
					return err
				}
				if err = s.validateOverlaySnapshot(ctx, tx, actor, w, report.Draft, p.ID); err != nil {
					return err
				}
				out = &postmortemPromotionRequest{intent: intent, report: report, proposal: p}
				return nil
			}
		}
		return ErrDetectiveConflict
	})
	return out, err
}
