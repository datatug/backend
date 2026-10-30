package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

type PostmortemService struct {
	Detective     *DetectiveService
	Work          *WorkService
	Email         PostmortemEmailSender
	PublicBaseURL string
	Promote       PostmortemPromoter
}
type PostmortemEmailMessage struct{ ID, To, Subject, Body string }
type PostmortemEmailSender interface {
	Send(context.Context, PostmortemEmailMessage) (string, error)
}
type PostmortemPromoter interface {
	Save(context.Context, string, m.WorkItem, m.PostmortemRecommendation, string) (m.WorkTarget, string, error)
}
type postmortemReceipt struct {
	Actor, Digest, ItemID             string
	Version                           int64
	PublicationID, LinkID, SendStatus string
}

func postmortemID(item string, rev int64) string { return fmt.Sprintf("%s-r%d", item, rev) }
func postmortemRead[T any](ctx context.Context, tx dal.ReadTransaction, space, project, collection, id string) (T, error) {
	var value T
	r, d, e := readDetectiveDocument(ctx, tx, space, project, collection, id)
	if e != nil {
		return value, e
	}
	if !r.Exists() {
		return value, ErrWorkNotFound
	}
	if json.Unmarshal(d.Payload, &value) != nil {
		return value, ErrDetectiveUnavailable
	}
	return value, nil
}
func emptyPostmortem(id string) m.PostmortemReport {
	return m.PostmortemReport{WorkItemID: id, Draft: m.PostmortemDraft{Sections: []m.PostmortemSection{}, Recommendations: []m.PostmortemRecommendation{}}, Evidence: []m.PostmortemEvidence{}}
}
func currentPostmortem(ctx context.Context, tx dal.ReadTransaction, w m.WorkItem) (m.PostmortemReport, error) {
	if w.Type != "postmortem" || w.Postmortem == nil {
		return m.PostmortemReport{}, ErrDetectiveInvalid
	}
	if w.Postmortem.Revision == 0 {
		return emptyPostmortem(w.ID), nil
	}
	return readPostmortemRevision(ctx, tx, w.SpaceID, w.ProjectID, postmortemID(w.ID, w.Postmortem.Revision))
}
func (s *PostmortemService) Get(ctx context.Context, actor, space, project, id string) (m.PostmortemDetail, error) {
	var out m.PostmortemDetail
	if s == nil || s.Work == nil {
		return out, ErrDetectiveUnavailable
	}
	var e error
	out.Work, e = s.Work.Get(ctx, actor, space, project, id)
	if e != nil {
		return out, e
	}
	out.Publications = []m.PostmortemPublication{}
	out.Links = []m.PostmortemLink{}
	e = s.Work.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		a, e := s.Work.access(ctx, tx, actor, space, project)
		if e != nil {
			return e
		}
		w, e := readWork(ctx, tx, space, project, id)
		if e != nil {
			return e
		}
		s.Work.applyWriteCapability(ctx, tx, &a)
		out.Work.Item = w
		out.Work.Members = a.members
		out.Work.Capabilities = a.capabilities(actor, &w)
		out.Report, e = currentPostmortem(ctx, tx, w)
		if e != nil {
			return e
		}
		canReconcile := false
		intent, err := postmortemRead[postmortemPromotionIntent](ctx, tx, space, project, "postmortemPromotions", id)
		if err == nil {
			out.PromotionState = intent.State
			out.PromotionProposalID = intent.ProposalID
			canReconcile = intent.Actor == actor && (intent.State == "unknown" || intent.State == "pending") && out.Work.Capabilities.CanEdit
		} else if err != ErrWorkNotFound {
			return err
		}
		owner := a.access.CanSave && a.access.CanManageAssignments
		out.Capabilities = m.PostmortemCapabilities{CanApprove: owner, CanPublish: owner, CanShare: owner, CanReconcile: canReconcile}
		for _, id := range w.Postmortem.PublicationIDs {
			p, e := postmortemRead[m.PostmortemPublication](ctx, tx, space, project, m.PostmortemPublicationsCollection, id)
			if e != nil {
				return e
			}
			out.Publications = append(out.Publications, p)
		}
		for _, id := range w.Postmortem.LinkIDs {
			p, e := postmortemRead[storedPostmortemLink](ctx, tx, space, project, m.PostmortemLinksCollection, id)
			if e != nil {
				return e
			}
			out.Links = append(out.Links, p.Link)
		}
		return nil
	})
	return out, e
}
func (s *PostmortemService) Revisions(ctx context.Context, actor, space, project, id string) ([]m.PostmortemReport, error) {
	out := []m.PostmortemReport{}
	if s == nil || s.Work == nil {
		return out, ErrDetectiveUnavailable
	}
	e := s.Work.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, e := s.Work.access(ctx, tx, actor, space, project); e != nil {
			return e
		}
		w, e := readWork(ctx, tx, space, project, id)
		if e != nil {
			return e
		}
		if w.Postmortem == nil {
			return ErrDetectiveInvalid
		}
		for rev := int64(1); rev <= w.Postmortem.Revision; rev++ {
			p, e := readPostmortemRevision(ctx, tx, space, project, postmortemID(id, rev))
			if e != nil {
				return e
			}
			out = append(out, p)
		}
		return nil
	})
	return out, e
}

func (s *PostmortemService) nativeDetective() *DetectiveService {
	if s.Detective != nil {
		return s.Detective
	}
	if p, ok := s.Promote.(*NativePostmortemPromoter); ok {
		return p.Detective
	}
	return nil
}

func postmortemReportDigest(report m.PostmortemReport) string {
	draft := report.Draft
	evidence := report.Evidence
	if draft.Sections == nil {
		draft.Sections = []m.PostmortemSection{}
	}
	if draft.Recommendations == nil {
		draft.Recommendations = []m.PostmortemRecommendation{}
	}
	if evidence == nil {
		evidence = []m.PostmortemEvidence{}
	}
	return workHash(struct {
		Draft    m.PostmortemDraft
		Evidence []m.PostmortemEvidence
	}{draft, evidence})
}
