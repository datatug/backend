package facade4datatug

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

func (s *PostmortemService) Action(ctx context.Context, actor string, r m.PostmortemAction) (m.PostmortemDetail, error) {
	var out m.PostmortemDetail
	if s == nil || s.Work == nil {
		return out, ErrDetectiveUnavailable
	}
	if detectiveScope(actor, r.SpaceID, r.ProjectID) != nil || !detectiveID(r.ItemID) || !detectiveID(r.OperationID) || r.ExpectedVersion < 1 || len(r.Rationale) > 2048 {
		return out, ErrDetectiveInvalid
	}
	wire, e := encodePostmortemAction(r)
	if e != nil {
		return out, e
	}
	if r.Action == "send-email" {
		return s.sendEmail(ctx, actor, r)
	}
	if r.Action == "promote" {
		return s.promote(ctx, actor, r)
	}
	if r.Action == "reconcile-promotion" {
		return s.reconcilePromotion(ctx, actor, r)
	}
	var owned m.PostmortemAction
	// wire was just encoded from this exact concrete type; all fields are
	// strings, typed slices, time.Time and validated RawMessage values.
	_ = json.Unmarshal(wire, &owned)
	r = owned
	digest := workHash(r)
	receiptID := "pm_" + workHash([]string{actor, r.OperationID})
	var token string
	if r.Action == "create-link" {
		token = newPostmortemToken()
	}
	err := s.Work.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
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
		rr, rd, e := readDetectiveDocument(ctx, tx, r.SpaceID, r.ProjectID, m.WorkReceiptsCollection, receiptID)
		if e != nil {
			return e
		}
		if rr.Exists() {
			var prior postmortemReceipt
			if json.Unmarshal(rd.Payload, &prior) != nil || prior.Actor != actor || prior.Digest != digest {
				return ErrDetectiveConflict
			}
			token = ""
			return nil
		}
		if r.Action != "cancel-promotion" {
			if e = s.checkPromotionLock(ctx, tx, r.SpaceID, r.ProjectID, w.ID); e != nil {
				return e
			}
		}
		if w.Version != r.ExpectedVersion {
			return ErrDetectiveConflict
		}
		report, e := currentPostmortem(ctx, tx, w)
		if e != nil {
			return e
		}
		at := dal.NormalizeTime(s.Work.project.now().UTC())
		u := &workUnit{tx: tx, space: r.SpaceID, project: r.ProjectID, at: at}
		if referenceErr := u.prepareReferences(ctx, actor); referenceErr != nil {
			return referenceErr
		}
		if slices.Contains([]string{"approve", "publish", "create-link", "revoke-link", "cancel-promotion"}, r.Action) && !a.access.CanManageAssignments {
			return ErrDetectiveUnauthorized
		}
		changed, e := s.mutateReport(ctx, u, actor, &w, &report, r, token)
		if e != nil {
			return e
		}
		if changed {
			annotatePostmortemIssues(&report.Draft)
			if report.Revision >= 50 {
				return ErrDetectiveCapacity
			}
			report.Revision++
			report.WorkItemID = w.ID
			report.AuthorID = actor
			report.At = at
			report.Digest = postmortemReportDigest(report)
			report.ApprovedBy = ""
			report.ApprovedAt = nil
			if e = validatePostmortemDraft(report.Draft, report.Evidence, false); e != nil {
				return e
			}
			if e = putPostmortemRevision(ctx, u, report); e != nil {
				return e
			}
			w.Postmortem.Revision = report.Revision
		}
		w.Version++
		w.UpdatedAt = at
		w.Lifecycle = m.WorkLifecycle(w.Type, w.Status)
		if e = u.put(ctx, m.WorkItemsCollection, w.ID, w.Version, w); e != nil {
			return e
		}
		// Keep the parent's denormalised presence/state in this transaction.
		if e = writePostmortemRef(ctx, u, w); e != nil {
			return e
		}
		if e = u.put(ctx, m.WorkActivityCollection, receiptID, 1, m.WorkActivity{ID: receiptID, ItemID: w.ID, Version: w.Version, ActorID: actor, Action: "postmortem-" + r.Action, At: at}); e != nil {
			return e
		}
		if e = u.put(ctx, m.WorkReceiptsCollection, receiptID, 1, postmortemReceipt{Actor: actor, Digest: digest, ItemID: w.ID, Version: w.Version}); e != nil {
			return e
		}
		return u.flush(ctx)
	})
	if err != nil {
		return out, err
	}
	out, err = s.Get(ctx, actor, r.SpaceID, r.ProjectID, r.ItemID)
	if token != "" {
		out.Token = publicToken(r.SpaceID, r.ProjectID, token)
	}
	return out, err
}
