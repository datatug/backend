package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

type postmortemNativeGuardKey struct{}
type postmortemNativeGuard struct {
	actor, space, project, kind, operation string
	check                                  func(context.Context, dal.ReadTransaction) error
}

func guardNativePostmortemWrite(ctx context.Context, tx dal.ReadTransaction, actor, space, project, kind, operation string) error {
	guard, exists := ctx.Value(postmortemNativeGuardKey{}).(postmortemNativeGuard)
	if !exists {
		return nil
	}
	if actor != guard.actor || space != guard.space || project != guard.project || kind != guard.kind || operation != guard.operation {
		return ErrDetectiveConflict
	}
	return guard.check(ctx, tx)
}

func (s *PostmortemService) nativePromotionContext(ctx context.Context, actor string, r m.PostmortemAction, chosen m.PostmortemRecommendation, operation string) context.Context {
	return context.WithValue(ctx, postmortemNativeGuardKey{}, postmortemNativeGuard{actor: actor, space: r.SpaceID, project: r.ProjectID, kind: chosen.Kind, operation: operation, check: func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.Work.access(ctx, tx, actor, r.SpaceID, r.ProjectID)
		if err != nil {
			return err
		}
		w, err := readWork(ctx, tx, r.SpaceID, r.ProjectID, r.ItemID)
		if err != nil {
			return err
		}
		if !access.capabilities(actor, &w).CanEdit {
			return ErrDetectiveUnauthorized
		}
		if w.Version != r.ExpectedVersion || w.Status == "closed" {
			return ErrDetectiveConflict
		}
		intent, err := postmortemRead[postmortemPromotionIntent](ctx, tx, r.SpaceID, r.ProjectID, "postmortemPromotions", r.ItemID)
		if err == ErrWorkNotFound {
			return ErrDetectiveConflict
		}
		if err != nil {
			return err
		}
		if intent.State != "pending" || intent.Actor != actor || intent.Operation != operation || intent.WorkItemID != w.ID || intent.WorkVersion != r.ExpectedVersion || intent.ProposalID != chosen.ID || intent.ProposalRevision != chosen.Revision || intent.Digest != workHash(chosen) || intent.ClientOperationID != r.OperationID || intent.RequestDigest != workHash(r) {
			return ErrDetectiveConflict
		}
		report, err := currentPostmortem(ctx, tx, w)
		if err != nil {
			return err
		}
		if report.Revision >= 50 {
			return ErrDetectiveCapacity
		}
		for _, p := range report.Draft.Recommendations {
			if p.ID == chosen.ID && p.State == "approved" && p.Revision == chosen.Revision && workHash(p) == workHash(chosen) {
				return s.validateOverlay(ctx, tx, actor, w, report.Draft, p.ID)
			}
		}
		return ErrDetectiveConflict
	}})
}
