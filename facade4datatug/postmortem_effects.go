package facade4datatug

import (
	"context"
	"encoding/json"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

type postmortemSend struct {
	WorkItemID, Actor, Digest, PublicationID, TokenHash, State, ProviderID string
	RecipientHashes                                                        []string
	At                                                                     time.Time
}

func (s *PostmortemService) sendEmail(ctx context.Context, actor string, r m.PostmortemAction) (m.PostmortemDetail, error) {
	var out m.PostmortemDetail
	if s.Email == nil {
		return out, ErrDetectiveUnavailable
	}
	base, e := url.Parse(s.PublicBaseURL)
	if e != nil || base.Scheme != "https" || base.Host == "" || base.User != nil {
		return out, ErrDetectiveUnavailable
	}
	if len(r.Recipients) < 1 || len(r.Recipients) > 10 {
		return out, ErrDetectiveInvalid
	}
	hashes := []string{}
	seen := map[string]bool{}
	for _, recipient := range r.Recipients {
		address, e := mail.ParseAddress(recipient)
		if e != nil || address.Address != recipient || strings.ContainsAny(recipient, "\r\n") || seen[recipient] {
			return out, ErrDetectiveInvalid
		}
		seen[recipient] = true
		hashes = append(hashes, workHash(recipient))
	}
	id := "send_" + workHash([]string{actor, r.OperationID})[:32]
	digest := workHash(r)
	dispatch := false
	var publication m.PostmortemPublication
	state := "unknown"
	e = s.Work.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		dispatch = false
		a, e := s.Work.access(ctx, tx, actor, r.SpaceID, r.ProjectID)
		if e != nil {
			return e
		}
		if e = s.Work.project.verifyQueryProjectWriteService(ctx, tx, a.access, s.Work.project.now().UTC()); e != nil {
			return e
		}
		if !a.access.CanSave || !a.access.CanManageAssignments {
			return ErrDetectiveUnauthorized
		}
		w, e := readWork(ctx, tx, r.SpaceID, r.ProjectID, r.ItemID)
		if e != nil {
			return e
		}
		prior, e := postmortemRead[postmortemSend](ctx, tx, r.SpaceID, r.ProjectID, m.PostmortemSendsCollection, id)
		if e == nil {
			state = prior.State
			if prior.Actor != actor || prior.Digest != digest {
				return ErrDetectiveConflict
			}
			return nil
		}
		if e != ErrWorkNotFound {
			return e
		}
		if w.Version != r.ExpectedVersion {
			return ErrDetectiveConflict
		}
		l, e := postmortemRead[storedPostmortemLink](ctx, tx, r.SpaceID, r.ProjectID, m.PostmortemLinksCollection, workHash(r.Token))
		if e != nil || l.Link.WorkItemID != w.ID || l.Link.PublicationID != r.PublicationID || l.Link.Revoked || !l.Link.ExpiresAt.After(s.Work.project.now().UTC()) {
			return ErrDetectiveInvalid
		}
		publication, e = postmortemRead[m.PostmortemPublication](ctx, tx, r.SpaceID, r.ProjectID, m.PostmortemPublicationsCollection, r.PublicationID)
		if e != nil {
			return e
		}
		if publication.WorkItemID != w.ID || publication.Digest != workHash(publication.Content) {
			return ErrDetectiveUnauthorized
		}
		day := s.Work.project.now().UTC().Format("2006-01-02")
		budgetID := workHash([]string{w.ID, day})
		br, bd, e := readDetectiveDocument(ctx, tx, r.SpaceID, r.ProjectID, "postmortemEmailBudgets", budgetID)
		if e != nil {
			return e
		}
		budget := postmortemEmailBudget{WorkItemID: w.ID, Day: day}
		if br.Exists() {
			if json.Unmarshal(bd.Payload, &budget) != nil || budget.WorkItemID != w.ID || budget.Day != day || budget.Count < 0 {
				return ErrDetectiveUnavailable
			}
		}
		if budget.Count >= 10 {
			return ErrDetectiveCapacity
		}
		budget.Count++
		u := &workUnit{tx: tx, space: r.SpaceID, project: r.ProjectID, at: dal.NormalizeTime(s.Work.project.now().UTC())}
		if referenceErr := u.prepareReferences(ctx, actor); referenceErr != nil {
			return referenceErr
		}
		if e = u.put(ctx, "postmortemEmailBudgets", budgetID, int64(budget.Count), budget); e != nil {
			return e
		}
		intent := postmortemSend{WorkItemID: w.ID, Actor: actor, Digest: digest, PublicationID: r.PublicationID, TokenHash: workHash(r.Token), RecipientHashes: hashes, State: "unknown", At: u.at}
		if e = u.put(ctx, m.PostmortemSendsCollection, id, 1, intent); e != nil {
			return e
		}
		dispatch = true
		return u.flush(ctx)
	})
	if e != nil {
		return out, e
	}
	providerIDs := []string{}
	if dispatch {
		state = "sent"
		for i, to := range r.Recipients {
			message := PostmortemEmailMessage{ID: id + "-" + string(rune('a'+i)), To: to, Subject: "Approved DataTug Postmortem", Body: postmortemEmailSummary(publication) + "\n\nAn approved Postmortem is available at " + strings.TrimRight(s.PublicBaseURL, "/") + "/postmortems/shared#token=" + url.QueryEscape(r.Token)}
			providerID, err := s.Email.Send(ctx, message)
			if err != nil {
				state = "unknown"
				break
			}
			providerIDs = append(providerIDs, providerID)
		}
		e = s.Work.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			intent, e := postmortemRead[postmortemSend](ctx, tx, r.SpaceID, r.ProjectID, m.PostmortemSendsCollection, id)
			if e != nil {
				return e
			}
			intent.State = state
			intent.ProviderID = strings.Join(providerIDs, ",")
			u := &workUnit{tx: tx, space: r.SpaceID, project: r.ProjectID, at: dal.NormalizeTime(s.Work.project.now().UTC())}
			if referenceErr := u.prepareReferences(ctx, actor); referenceErr != nil {
				return referenceErr
			}
			if e = u.put(ctx, m.PostmortemSendsCollection, id, 2, intent); e != nil {
				return e
			}
			return u.flush(ctx)
		})
	}
	if e != nil {
		return out, e
	}
	out, e = s.Get(ctx, actor, r.SpaceID, r.ProjectID, r.ItemID)
	out.SendStatus = state
	return out, e
}
func (s *PostmortemService) promote(ctx context.Context, actor string, r m.PostmortemAction) (m.PostmortemDetail, error) {
	return s.promoteWithMode(ctx, actor, r, false)
}

func (s *PostmortemService) promoteWithMode(ctx context.Context, actor string, r m.PostmortemAction, lookupOnly bool) (m.PostmortemDetail, error) {
	var out m.PostmortemDetail
	if s.Promote == nil {
		return out, ErrDetectiveUnavailable
	}
	detail, e := s.Get(ctx, actor, r.SpaceID, r.ProjectID, r.ItemID)
	if e != nil {
		return out, e
	}
	if !detail.Work.Capabilities.CanEdit {
		return out, ErrDetectiveUnauthorized
	}
	receiptID := "pm_" + workHash([]string{actor, r.OperationID})
	replay := false
	e = s.Work.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		receipt, err := postmortemRead[postmortemReceipt](ctx, tx, r.SpaceID, r.ProjectID, m.WorkReceiptsCollection, receiptID)
		if err == ErrWorkNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		if receipt.Actor != actor || receipt.Digest != workHash(r) {
			return ErrDetectiveConflict
		}
		replay = true
		return nil
	})
	if e != nil {
		return out, e
	}
	if replay {
		return detail, nil
	}
	chosen, target, version, operation, e := s.promotionTarget(ctx, actor, r, detail, lookupOnly)
	if e != nil {
		return out, e
	}
	e = s.Work.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		a, e := s.Work.access(ctx, tx, actor, r.SpaceID, r.ProjectID)
		if e != nil {
			return e
		}
		w, e := readWork(ctx, tx, r.SpaceID, r.ProjectID, r.ItemID)
		if e != nil {
			return e
		}
		if !a.capabilities(actor, &w).CanEdit {
			return ErrDetectiveUnauthorized
		}
		prior, receiptErr := postmortemRead[postmortemReceipt](ctx, tx, r.SpaceID, r.ProjectID, m.WorkReceiptsCollection, receiptID)
		if receiptErr == nil {
			if prior.Actor != actor || prior.Digest != workHash(r) {
				return ErrDetectiveConflict
			}
			return nil
		}
		if receiptErr != ErrWorkNotFound {
			return receiptErr
		}
		report, e := currentPostmortem(ctx, tx, w)
		if e != nil {
			return e
		}
		intent, e := postmortemRead[postmortemPromotionIntent](ctx, tx, r.SpaceID, r.ProjectID, "postmortemPromotions", w.ID)
		if e != nil {
			return e
		}
		ownsLock := intent.Operation == operation && intent.Actor == actor
		outcome, e := postmortemRead[postmortemPromotionIntent](ctx, tx, r.SpaceID, r.ProjectID, "postmortemPromotionOutcomes", promotionOutcomeID(operation, actor))
		if e != nil {
			return e
		}
		outcome.Target = &target
		outcome.TargetVersion = version
		for _, p := range report.Draft.Recommendations {
			if p.ID == chosen.ID && p.Revision == chosen.Revision && p.Target != nil && workHash(*p.Target) == workHash(target) && p.TargetVersion == version {
				u := &workUnit{tx: tx, space: r.SpaceID, project: r.ProjectID, at: dal.NormalizeTime(s.Work.project.now().UTC())}
				if referenceErr := u.prepareReferences(ctx, actor); referenceErr != nil {
					return referenceErr
				}
				outcome.State = "saved"
				if e = u.put(ctx, "postmortemPromotionOutcomes", promotionOutcomeID(operation, actor), 2, outcome); e != nil {
					return e
				}
				if ownsLock {
					if e = u.put(ctx, "postmortemPromotions", w.ID, 2, outcome); e != nil {
						return e
					}
				}
				if e = u.put(ctx, m.WorkReceiptsCollection, receiptID, 1, postmortemReceipt{Actor: actor, Digest: workHash(r), ItemID: w.ID, Version: w.Version}); e != nil {
					return e
				}
				return u.flush(ctx)
			}
		}
		found := false
		for i := range report.Draft.Recommendations {
			p := &report.Draft.Recommendations[i]
			if p.ID == chosen.ID && p.Revision == chosen.Revision && p.State == "approved" && w.Version == r.ExpectedVersion {
				p.Target = &target
				p.TargetVersion = version
				p.SaveState = "saved"
				found = true
			}
		}
		found = found && ownsLock
		outcome.State = "saved"
		if !found {
			outcome.State = "reconcile"
		}
		if ownsLock {
			intent = outcome
		}
		if !found {
			u := &workUnit{tx: tx, space: r.SpaceID, project: r.ProjectID, at: dal.NormalizeTime(s.Work.project.now().UTC())}
			if referenceErr := u.prepareReferences(ctx, actor); referenceErr != nil {
				return referenceErr
			}
			link := m.WorkLink{SourceID: w.ID, Relation: "reference", Target: target, CreatedBy: actor, CreatedAt: report.At}
			link.ID = m.WorkLinkID(link.SourceID, link.Relation, link.Target)
			if e = u.put(ctx, m.WorkLinksCollection, link.ID, 1, link); e != nil {
				return e
			}
			if e = u.put(ctx, m.WorkReceiptsCollection, receiptID, 1, postmortemReceipt{Actor: actor, Digest: workHash(r), ItemID: w.ID, Version: w.Version}); e != nil {
				return e
			}
			if e = u.put(ctx, "postmortemPromotionOutcomes", promotionOutcomeID(operation, actor), 2, outcome); e != nil {
				return e
			}
			if ownsLock {
				if e = u.put(ctx, "postmortemPromotions", w.ID, 2, intent); e != nil {
					return e
				}
			}
			return u.flush(ctx)
		}
		report.Revision++
		report.Digest = postmortemReportDigest(report)
		report.AuthorID = actor
		report.At = dal.NormalizeTime(s.Work.project.now().UTC())
		w.Postmortem.Revision = report.Revision
		w.Version++
		w.UpdatedAt = report.At
		w.Status = "draft"
		w.Lifecycle = "open"
		u := &workUnit{tx: tx, space: r.SpaceID, project: r.ProjectID, at: report.At}
		if referenceErr := u.prepareReferences(ctx, actor); referenceErr != nil {
			return referenceErr
		}
		link := m.WorkLink{SourceID: w.ID, Relation: "reference", Target: target, CreatedBy: actor, CreatedAt: report.At}
		link.ID = m.WorkLinkID(link.SourceID, link.Relation, link.Target)
		if e = u.put(ctx, m.WorkLinksCollection, link.ID, 1, link); e != nil {
			return e
		}
		if e = u.put(ctx, m.WorkActivityCollection, receiptID, 1, m.WorkActivity{ID: receiptID, ItemID: w.ID, Version: w.Version, ActorID: actor, Action: "postmortem-promote", Fields: []string{"recommendation", "links"}, At: report.At}); e != nil {
			return e
		}
		if e = putPostmortemRevision(ctx, u, report); e != nil {
			return e
		}
		if e = u.put(ctx, m.WorkReceiptsCollection, receiptID, 1, postmortemReceipt{Actor: actor, Digest: workHash(r), ItemID: w.ID, Version: w.Version}); e != nil {
			return e
		}
		if e = u.put(ctx, "postmortemPromotionOutcomes", promotionOutcomeID(operation, actor), 2, outcome); e != nil {
			return e
		}
		if e = u.put(ctx, "postmortemPromotions", w.ID, 2, intent); e != nil {
			return e
		}
		if e = u.put(ctx, m.WorkItemsCollection, w.ID, w.Version, w); e != nil {
			return e
		}
		// Promotion rewrites the approved item back to draft.
		if e = writePostmortemRef(ctx, u, w); e != nil {
			return e
		}
		return u.flush(ctx)
	})
	if e != nil {
		s.cleanupPromotion(ctx, actor, r, operation)
		return out, e
	}
	return s.Get(ctx, actor, r.SpaceID, r.ProjectID, r.ItemID)
}
func postmortemEmailSummary(publication m.PostmortemPublication) string {
	summary := "Approved Postmortem"
	for i, section := range publication.Content.Sections {
		if i == 0 || section.Name == "executive-summary" {
			summary = section.Text
		}
		if section.Name == "executive-summary" {
			break
		}
	}
	runes := []rune(summary)
	if len(runes) > 1000 {
		summary = string(runes[:1000]) + "…"
	}
	return summary
}

type postmortemEmailBudget struct {
	WorkItemID, Day string
	Count           int
}
