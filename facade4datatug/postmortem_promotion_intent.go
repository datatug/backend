package facade4datatug

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

type postmortemPromotionIntent struct {
	WorkItemID, Actor, Digest, Operation, State, ProposalID string
	ClientOperationID, RequestDigest                        string
	ReportRevision                                          int64
	ProposalRevision, WorkVersion                           int64
	Target                                                  *m.WorkTarget
	TargetVersion                                           string
}

func (s *PostmortemService) beginPromotion(ctx context.Context, actor string, r m.PostmortemAction, chosen m.PostmortemRecommendation, op string) error {
	return s.Work.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		a, e := s.Work.access(ctx, tx, actor, r.SpaceID, r.ProjectID)
		if e != nil {
			return e
		}
		if e = s.Work.project.verifyQueryProjectWriteService(ctx, tx, a.access, s.Work.project.now().UTC()); e != nil {
			return e
		}
		w, e := readWork(ctx, tx, r.SpaceID, r.ProjectID, r.ItemID)
		if e != nil {
			return e
		}
		if !a.capabilities(actor, &w).CanEdit {
			return ErrDetectiveUnauthorized
		}
		report, e := currentPostmortem(ctx, tx, w)
		if e != nil {
			return e
		}
		if w.Status == "closed" {
			return ErrDetectiveConflict
		}
		if report.Revision >= 50 {
			return ErrDetectiveCapacity
		}
		lock, e := postmortemRead[postmortemPromotionIntent](ctx, tx, r.SpaceID, r.ProjectID, "postmortemPromotions", w.ID)
		if e != nil && e != ErrWorkNotFound {
			return e
		}
		if e == nil && lock.State == "pending" && (lock.Operation != op || lock.Actor != actor) {
			return ErrDetectiveConflict
		}
		prior, priorErr := postmortemRead[postmortemPromotionIntent](ctx, tx, r.SpaceID, r.ProjectID, "postmortemPromotionOutcomes", promotionOutcomeID(op, actor))
		if priorErr != nil && priorErr != ErrWorkNotFound {
			return priorErr
		}
		if priorErr == nil && prior.Digest != workHash(chosen) {
			return ErrDetectiveConflict
		}
		if lock.Operation == op && lock.Digest != workHash(chosen) {
			return ErrDetectiveConflict
		}
		if w.Version != r.ExpectedVersion {
			return ErrDetectiveConflict
		}
		matched := false
		for _, p := range report.Draft.Recommendations {
			if p.ID == chosen.ID && p.Revision == chosen.Revision && p.State == "approved" && workHash(p) == workHash(chosen) {
				matched = true
			}
		}
		if !matched {
			return ErrDetectiveConflict
		}
		if e = s.validateOverlay(ctx, tx, actor, w, report.Draft, chosen.ID); e != nil {
			return e
		}
		requestID := "pm_" + workHash([]string{actor, r.OperationID})
		requestPrior, requestErr := postmortemRead[postmortemPromotionIntent](ctx, tx, r.SpaceID, r.ProjectID, "postmortemPromotionRequests", requestID)
		if requestErr != nil && requestErr != ErrWorkNotFound {
			return requestErr
		}
		if requestErr == nil && (requestPrior.Actor != actor || requestPrior.WorkItemID != w.ID || requestPrior.RequestDigest != workHash(r)) {
			return ErrDetectiveConflict
		}
		intent := postmortemPromotionIntent{WorkItemID: w.ID, Actor: actor, Digest: workHash(chosen), Operation: op, State: "pending", ProposalID: chosen.ID, ProposalRevision: chosen.Revision, WorkVersion: w.Version, ClientOperationID: r.OperationID, RequestDigest: workHash(r), ReportRevision: report.Revision}
		u := &workUnit{tx: tx, space: r.SpaceID, project: r.ProjectID, at: dal.NormalizeTime(s.Work.project.now().UTC())}
		if referenceErr := u.prepareReferences(ctx, actor); referenceErr != nil {
			return referenceErr
		}
		if e = u.put(ctx, "postmortemPromotionRequests", "pm_"+workHash([]string{actor, r.OperationID}), 1, intent); e != nil {
			return e
		}
		if e = u.put(ctx, "postmortemPromotionOutcomes", promotionOutcomeID(op, actor), 1, intent); e != nil {
			return e
		}
		if e = u.put(ctx, "postmortemPromotions", w.ID, 1, intent); e != nil {
			return e
		}
		return u.flush(ctx)
	})
}
func (s *PostmortemService) checkPromotionLock(ctx context.Context, tx dal.ReadTransaction, space, project, id string) error {
	r, d, e := readDetectiveDocument(ctx, tx, space, project, "postmortemPromotions", id)
	if e != nil {
		return e
	}
	if r.Exists() {
		var intent postmortemPromotionIntent
		if json.Unmarshal(d.Payload, &intent) != nil {
			return ErrDetectiveUnavailable
		}
		if intent.State == "pending" {
			return ErrDetectiveConflict
		}
	}
	return nil
}
func (s *PostmortemService) promotionFailure(ctx context.Context, actor string, r m.PostmortemAction, operation string) error {
	return s.Work.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		intent, e := postmortemRead[postmortemPromotionIntent](ctx, tx, r.SpaceID, r.ProjectID, "postmortemPromotionOutcomes", promotionOutcomeID(operation, actor))
		if e != nil {
			return e
		}
		lock, e := postmortemRead[postmortemPromotionIntent](ctx, tx, r.SpaceID, r.ProjectID, "postmortemPromotions", r.ItemID)
		if e != nil {
			return e
		}
		if intent.State == "saved" || intent.State == "reconcile" {
			return nil
		}
		intent.State = "unknown"
		u := &workUnit{tx: tx, space: r.SpaceID, project: r.ProjectID, at: dal.NormalizeTime(s.Work.project.now().UTC())}
		if referenceErr := u.prepareReferences(ctx, actor); referenceErr != nil {
			return referenceErr
		}
		if e = u.put(ctx, "postmortemPromotionOutcomes", promotionOutcomeID(operation, actor), 2, intent); e != nil {
			return e
		}
		if lock.Operation == operation && lock.Actor == actor {
			if e = u.put(ctx, "postmortemPromotions", r.ItemID, 2, intent); e != nil {
				return e
			}
		}
		return u.flush(ctx)
	})
}

func promotionOutcomeID(operation, actor string) string { return workHash([]string{operation, actor}) }

// Cleanup persists only effect metadata and never retries an external write.
// A disconnected request must not leave the project permanently author-locked.
func (s *PostmortemService) cleanupPromotion(ctx context.Context, actor string, r m.PostmortemAction, operation string) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = s.promotionFailure(cleanup, actor, r, operation)
}
