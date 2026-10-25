package facade4datatug

import (
	"context"
	m "github.com/datatug/backend/models4datatug"
	"slices"
	"time"
)

func (s *PostmortemService) mutateReport(ctx context.Context, u *workUnit, actor string, w *m.WorkItem, report *m.PostmortemReport, r m.PostmortemAction, token string) (bool, error) {
	if w.Status == "closed" && (r.Action == "apply-generation" || r.Action == "reuse") {
		return false, ErrDetectiveConflict
	}
	switch r.Action {
	case "cancel-promotion":
		intent, e := postmortemRead[postmortemPromotionIntent](ctx, u.tx, w.SpaceID, w.ProjectID, "postmortemPromotions", w.ID)
		if e != nil {
			return false, e
		}
		intent.State = "unknown"
		return false, u.put(ctx, "postmortemPromotions", w.ID, 2, intent)
	case "save":
		if w.Status == "closed" || r.Draft == nil {
			return false, ErrDetectiveInvalid
		}
		ev, e := s.evidenceInTx(ctx, u.tx, actor, *w)
		if e != nil {
			return false, e
		}
		if e = preservePostmortemDecisions(report.Draft, *r.Draft); e != nil {
			return false, e
		}
		invalidatePostmortemDependents(r.Draft, actor, u.at)
		if e = validatePostmortemDraft(*r.Draft, ev, false); e != nil {
			return false, e
		}
		report.Draft = *r.Draft
		report.Evidence = ev
		report.Origin = "manual"
		w.Status = "draft"
		return true, nil
	case "apply-generation":
		c, e := postmortemRead[m.PostmortemCandidate](ctx, u.tx, r.SpaceID, r.ProjectID, m.PostmortemCandidatesCollection, r.CandidateID)
		if e != nil {
			return false, e
		}
		if c.WorkItemID != w.ID || c.ExpectedVersion != w.Version {
			return false, ErrDetectiveConflict
		}
		ev, e := s.evidenceInTx(ctx, u.tx, actor, *w)
		if e != nil {
			return false, e
		}
		if workHash(ev) != c.InputDigest {
			return false, ErrDetectiveConflict
		}
		report.Draft = c.Draft
		report.Evidence = ev
		report.Origin = "ai"
		w.Status = "draft"
		return true, nil
	case "submit":
		current, e := s.evidenceInTx(ctx, u.tx, actor, *w)
		if e != nil {
			return false, e
		}
		if workHash(current) != workHash(report.Evidence) {
			return false, ErrDetectiveConflict
		}
		if w.Status != "draft" || report.Revision == 0 {
			return false, ErrDetectiveInvalid
		}
		if e := validatePostmortemDraft(report.Draft, report.Evidence, true); e != nil {
			return false, e
		}
		if e := s.validateOverlay(ctx, u.tx, actor, *w, report.Draft); e != nil {
			return false, e
		}
		w.Status = "in-review"
	case "approve":
		current, e := s.evidenceInTx(ctx, u.tx, actor, *w)
		if e != nil {
			return false, e
		}
		if workHash(current) != workHash(report.Evidence) {
			return false, ErrDetectiveConflict
		}
		if w.Status != "in-review" || report.Revision == 0 {
			return false, ErrDetectiveInvalid
		}
		if e := validatePostmortemDraft(report.Draft, report.Evidence, true); e != nil {
			return false, e
		}
		if e := s.validateOverlay(ctx, u.tx, actor, *w, report.Draft); e != nil {
			return false, e
		}
		w.Status = "approved"
		w.Postmortem.ApprovedRevision = report.Revision
		w.Postmortem.ApprovedDigest = report.Digest
		return false, u.put(ctx, "postmortemApprovals", postmortemID(w.ID, report.Revision), 1, map[string]any{"workItemId": w.ID, "revision": report.Revision, "digest": report.Digest, "actorId": actor, "at": u.at})
	case "close":
		if w.Status != "approved" || w.Postmortem.ApprovedRevision == 0 {
			return false, ErrDetectiveInvalid
		}
		if e := w.Transition("closed", "Approved Postmortem closed", "", actor, r.CriteriaAccepted, u.at); e != nil {
			return false, e
		}
	case "reopen":
		if w.Status != "closed" {
			return false, ErrDetectiveInvalid
		}
		w.Status = "draft"
		w.Closure = nil
	case "proposal-decision", "adjust-proposal":
		if w.Status == "closed" {
			return false, ErrDetectiveConflict
		}
		found := false
		for i := range report.Draft.Recommendations {
			p := &report.Draft.Recommendations[i]
			if p.ID != r.ProposalID {
				continue
			}
			found = true
			if len(p.Decisions) >= 100 {
				return false, ErrDetectiveCapacity
			}
			if r.Action == "adjust-proposal" {
				if r.Proposal == nil || r.Proposal.ID != p.ID {
					return false, ErrDetectiveInvalid
				}
				previous := *p
				*p = *r.Proposal
				p.Revision = previous.Revision + 1
				p.State = "proposed"
				p.Decisions = previous.Decisions
				p.Target = nil
				p.SaveState = ""
				p.TargetVersion = ""
			} else {
				if !slices.Contains([]string{"approved", "rejected", "ignored"}, r.Decision) {
					return false, ErrDetectiveInvalid
				}
				if r.Decision == "approved" {
					if e := validatePostmortemNative(*p); e != nil {
						return false, e
					}
				}
				if r.Decision == "approved" {
					if e := s.validateOverlay(ctx, u.tx, actor, *w, report.Draft, p.ID); e != nil {
						return false, e
					}
				}
				p.State = r.Decision
			}
			p.Decisions = append(p.Decisions, m.PostmortemDecision{State: p.State, ActorID: actor, At: u.at, Revision: p.Revision, Rationale: r.Rationale})
		}
		if !found {
			return false, ErrWorkNotFound
		}
		invalidatePostmortemDependents(&report.Draft, actor, u.at)
		w.Status = "draft"
		return true, nil
	case "reuse":
		if e := s.reuseInTx(ctx, u, *w, actor, r, report); e != nil {
			return false, e
		}
		w.Status = "draft"
		return true, nil
	case "publish":
		if w.Postmortem.ApprovedRevision == 0 || r.ApprovedDigest != w.Postmortem.ApprovedDigest || !r.PreviewAcknowledged || r.Publication == nil {
			return false, ErrDetectiveInvalid
		}
		return false, s.publishInTx(ctx, u, w, actor, r)
	case "create-link":
		return false, s.createLinkInTx(ctx, u, w, r, token)
	case "revoke-link":
		return false, s.revokeLinkInTx(ctx, u, *w, r)
	default:
		return false, ErrDetectiveInvalid
	}
	return false, nil
}
func preservePostmortemDecisions(before, after m.PostmortemDraft) error {
	old := map[string]m.PostmortemRecommendation{}
	for _, p := range before.Recommendations {
		old[p.ID] = p
	}
	for i := range after.Recommendations {
		p := &after.Recommendations[i]
		prior, ok := old[p.ID]
		if !ok {
			if p.State != "" && p.State != "proposed" || len(p.Decisions) > 0 || p.Target != nil || p.SaveState != "" || p.TargetVersion != "" {
				return ErrDetectiveInvalid
			}
			p.State = "proposed"
			p.Revision = 1
			continue
		}
		if p.Kind != prior.Kind || workHash(p.EvidenceIDs) != workHash(prior.EvidenceIDs) || p.Rationale != prior.Rationale || workHash(p.DTO) != workHash(prior.DTO) || workHash(p.Dependencies) != workHash(prior.Dependencies) {
			p.Revision = prior.Revision + 1
			p.State = "proposed"
			p.Target = nil
			p.SaveState = ""
			p.TargetVersion = ""
		} else {
			p.Revision = prior.Revision
			p.State = prior.State
			p.Target = prior.Target
			p.SaveState = prior.SaveState
			p.TargetVersion = prior.TargetVersion
		}
		p.Decisions = prior.Decisions
	}
	return nil
}

func invalidatePostmortemDependents(draft *m.PostmortemDraft, actor string, at time.Time) {
	for round := 0; round < len(draft.Recommendations); round++ {
		versions := map[string]int64{}
		for _, p := range draft.Recommendations {
			versions[p.ID] = p.Revision
		}
		changed := false
		for i := range draft.Recommendations {
			p := &draft.Recommendations[i]
			if p.State != "approved" {
				continue
			}
			for _, dep := range p.Dependencies {
				if versions[dep.ProposalID] != dep.Revision {
					p.Revision++
					p.State = "proposed"
					p.Target = nil
					p.TargetVersion = ""
					p.SaveState = ""
					p.Decisions = append(p.Decisions, m.PostmortemDecision{State: "proposed", ActorID: actor, At: at, Revision: p.Revision, Rationale: "Dependency revised; review required"})
					changed = true
					break
				}
			}
		}
		if !changed {
			return
		}
	}
}

func annotatePostmortemIssues(draft *m.PostmortemDraft) {
	versions := map[string]int64{}
	for _, p := range draft.Recommendations {
		versions[p.ID] = p.Revision
	}
	for i := range draft.Recommendations {
		p := &draft.Recommendations[i]
		p.ValidationIssues = nil
		if validatePostmortemNative(*p) != nil {
			p.ValidationIssues = append(p.ValidationIssues, "Native definition requires adjustment before approval")
		}
		for _, dep := range p.Dependencies {
			if versions[dep.ProposalID] != dep.Revision {
				p.ValidationIssues = append(p.ValidationIssues, "Dependency pin is missing or stale: "+dep.ProposalID)
			}
		}
	}
}
