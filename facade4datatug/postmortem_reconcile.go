package facade4datatug

import (
	"context"
	"errors"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

var ErrPostmortemUnconfirmed = errors.New("native catalog receipt is not confirmed")

type postmortemReconciliationIntent struct {
	Actor, ItemID, Digest string
	Original              m.PostmortemAction
}

// Reconciliation confirms an existing native receipt only. It cannot retry a
// catalog write, even when the original proposal remains approved.
func (s *PostmortemService) reconcilePromotion(ctx context.Context, actor string, r m.PostmortemAction) (m.PostmortemDetail, error) {
	var out m.PostmortemDetail
	var original m.PostmortemAction
	replay := false
	id := "pm_" + workHash([]string{actor, r.OperationID})
	err := s.Work.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		replay = false
		original = m.PostmortemAction{}
		access, err := s.Work.access(ctx, tx, actor, r.SpaceID, r.ProjectID)
		if err != nil {
			return err
		}
		if err = s.Work.project.verifyQueryProjectWriteService(ctx, tx, access.access, s.Work.project.now().UTC()); err != nil {
			return err
		}
		w, err := readWork(ctx, tx, r.SpaceID, r.ProjectID, r.ItemID)
		if err != nil {
			return err
		}
		if !access.capabilities(actor, &w).CanEdit {
			return ErrDetectiveUnauthorized
		}
		prior, err := postmortemRead[postmortemReceipt](ctx, tx, r.SpaceID, r.ProjectID, m.WorkReceiptsCollection, id)
		if err == nil {
			if prior.Actor != actor || prior.ItemID != r.ItemID || prior.Digest != workHash(r) {
				return ErrDetectiveConflict
			}
			replay = true
			return nil
		}
		if err != ErrWorkNotFound {
			return err
		}
		accepted, acceptedErr := postmortemRead[postmortemReconciliationIntent](ctx, tx, r.SpaceID, r.ProjectID, "postmortemReconciliations", id)
		if acceptedErr == nil {
			original = accepted.Original
			if accepted.Actor != actor || accepted.ItemID != w.ID || accepted.Digest != workHash(r) || original.Action != "promote" || original.SpaceID != r.SpaceID || original.ProjectID != r.ProjectID || original.ItemID != r.ItemID || validatePostmortemAction(original) != nil {
				return ErrDetectiveConflict
			}
			return nil
		}
		if acceptedErr != ErrWorkNotFound {
			return acceptedErr
		}
		if w.Version != r.ExpectedVersion {
			return ErrDetectiveConflict
		}
		intent, err := postmortemRead[postmortemPromotionIntent](ctx, tx, r.SpaceID, r.ProjectID, "postmortemPromotions", r.ItemID)
		if err != nil {
			return err
		}
		if intent.Actor != actor {
			return ErrDetectiveUnauthorized
		}
		if intent.WorkItemID != w.ID || (intent.State != "unknown" && intent.State != "pending") || intent.ClientOperationID == "" {
			return ErrDetectiveConflict
		}
		original = m.PostmortemAction{SpaceID: r.SpaceID, ProjectID: r.ProjectID, ItemID: w.ID, ExpectedVersion: intent.WorkVersion, OperationID: intent.ClientOperationID, Action: "promote", ProposalID: intent.ProposalID}
		if intent.RequestDigest != workHash(original) {
			return ErrDetectiveConflict
		}
		u := &workUnit{tx: tx, space: r.SpaceID, project: r.ProjectID, at: dal.NormalizeTime(s.Work.project.now().UTC())}
		if referenceErr := u.prepareReferences(ctx, actor); referenceErr != nil {
			return referenceErr
		}
		if err = u.put(ctx, "postmortemReconciliations", id, 1, postmortemReconciliationIntent{Actor: actor, ItemID: w.ID, Digest: workHash(r), Original: original}); err != nil {
			return err
		}
		return u.flush(ctx)
	})
	if err != nil {
		return out, err
	}
	if replay {
		return s.Get(ctx, actor, r.SpaceID, r.ProjectID, r.ItemID)
	}
	if out, err = s.promoteWithMode(ctx, actor, original, true); err != nil {
		return out, err
	}
	err = s.Work.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := s.Work.access(ctx, tx, actor, r.SpaceID, r.ProjectID)
		if err != nil {
			return err
		}
		if err = s.Work.project.verifyQueryProjectWriteService(ctx, tx, access.access, s.Work.project.now().UTC()); err != nil {
			return err
		}
		w, err := readWork(ctx, tx, r.SpaceID, r.ProjectID, r.ItemID)
		if err != nil {
			return err
		}
		if !access.capabilities(actor, &w).CanEdit {
			return ErrDetectiveUnauthorized
		}
		prior, err := postmortemRead[postmortemReceipt](ctx, tx, r.SpaceID, r.ProjectID, m.WorkReceiptsCollection, id)
		if err == nil {
			if prior.Actor != actor || prior.ItemID != r.ItemID || prior.Digest != workHash(r) {
				return ErrDetectiveConflict
			}
			return nil
		}
		if err != ErrWorkNotFound {
			return err
		}
		u := &workUnit{tx: tx, space: r.SpaceID, project: r.ProjectID, at: dal.NormalizeTime(s.Work.project.now().UTC())}
		if referenceErr := u.prepareReferences(ctx, actor); referenceErr != nil {
			return referenceErr
		}
		if err = u.put(ctx, m.WorkReceiptsCollection, id, 1, postmortemReceipt{Actor: actor, Digest: workHash(r), ItemID: w.ID, Version: w.Version}); err != nil {
			return err
		}
		return u.flush(ctx)
	})
	if err != nil {
		return out, err
	}
	return s.Get(ctx, actor, r.SpaceID, r.ProjectID, r.ItemID)
}
