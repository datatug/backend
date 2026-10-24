package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"slices"
)

func (s *PostmortemService) Evidence(ctx context.Context, actor, space, project, id string) ([]m.PostmortemEvidence, error) {
	var out []m.PostmortemEvidence
	if s == nil || s.Work == nil {
		return nil, ErrDetectiveUnavailable
	}
	e := s.Work.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := s.Work.access(ctx, tx, actor, space, project)
		if e != nil {
			return e
		}
		w, e := readWork(ctx, tx, space, project, id)
		if e != nil {
			return e
		}
		out, e = s.evidenceInTx(ctx, tx, actor, w)
		return e
	})
	return out, e
}
func (s *PostmortemService) evidenceInTx(ctx context.Context, tx dal.ReadTransaction, actor string, w m.WorkItem) ([]m.PostmortemEvidence, error) {
	if w.Type != "postmortem" || w.ParentID == "" {
		return nil, ErrDetectiveInvalid
	}
	ids := []string{w.ParentID}
	links, _, _, e := workRelated(ctx, tx, w.SpaceID, w.ProjectID, w.ID)
	if e != nil {
		return nil, e
	}
	for _, l := range links {
		if l.Target.Kind == "work" && l.Relation == "related" {
			id := l.Target.ID
			if id == w.ID {
				id = l.SourceID
			}
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) > 10 {
		return nil, ErrDetectiveCapacity
	}
	out := []m.PostmortemEvidence{}
	for _, id := range ids {
		source, e := readWork(ctx, tx, w.SpaceID, w.ProjectID, id)
		if e != nil {
			return nil, e
		}
		if source.Type != "incident" && source.Type != "case" {
			continue
		}
		extra, e := s.retainedEvidence(ctx, tx, actor, source)
		if e != nil {
			return nil, e
		}
		if len(out)+len(extra)+2 > 100 {
			return nil, ErrDetectiveCapacity
		}
		out = append(out, extra...)
		out = append(out, m.PostmortemEvidence{ID: "history-limit-" + id, Kind: "limitation", SourceID: id, SourceVersion: source.Version, Digest: workHash([]string{id, "bounded-history"}), CapturedAt: source.UpdatedAt, Summary: "Evidence uses bounded Work activity and current investigation projections, not complete histories. Missing evidence does not establish that an event never occurred.", Availability: "partial"})
		summary := "Recorded " + source.Type + " Work item; status=" + source.Status
		if source.Closure != nil {
			summary += "; closure recorded at=" + source.Closure.At.UTC().Format("2006-01-02T15:04:05Z")
		}
		if len(summary) > 1024 {
			summary = summary[:1024]
		}
		out = append(out, m.PostmortemEvidence{ID: "work-" + id, Kind: "work", SourceID: id, SourceVersion: source.Version, Digest: workHash(source), CapturedAt: source.UpdatedAt, Summary: summary, Availability: "available"})
		_, events, _, e := workRelated(ctx, tx, w.SpaceID, w.ProjectID, id)
		if e != nil {
			return nil, e
		}
		for _, event := range events {
			if event.Action != "transition" {
				continue
			}
			text := "Recorded Work transition; outcome=" + event.Outcome + "; at=" + event.At.UTC().Format("2006-01-02T15:04:05Z")
			if len(text) > 1024 {
				text = text[:1024]
			}
			if len(out) >= 100 {
				return nil, ErrDetectiveCapacity
			}
			out = append(out, m.PostmortemEvidence{ID: "activity-" + event.ID, Kind: "work-activity", SourceID: id, SourceVersion: event.Version, Digest: workHash(event), CapturedAt: event.At, Summary: text, Availability: "available"})
			if len(out) > 100 {
				return nil, ErrDetectiveCapacity
			}
		}
	}
	return out, nil
}
