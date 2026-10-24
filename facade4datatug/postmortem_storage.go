package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

type postmortemStoredRevision struct {
	m.PostmortemReport
	ProposalIDs []string `json:"proposalIds,omitempty"`
	EvidenceIDs []string `json:"evidenceRecordIds,omitempty"`
}

func putPostmortemRevision(ctx context.Context, u *workUnit, report m.PostmortemReport) error {
	if len(report.Evidence) > 100 || len(report.Draft.Recommendations) > 20 {
		return ErrDetectiveCapacity
	}
	stored := postmortemStoredRevision{PostmortemReport: report}
	stored.Draft.Recommendations = nil
	stored.Evidence = nil
	root := postmortemID(report.WorkItemID, report.Revision)
	for _, p := range report.Draft.Recommendations {
		id := root + "-p-" + p.ID
		raw, _ := json.Marshal(p)
		if len(raw) > 200<<10 {
			return ErrDetectiveCapacity
		}
		if e := u.put(ctx, "postmortemProposals", id, 1, p); e != nil {
			return e
		}
		stored.ProposalIDs = append(stored.ProposalIDs, id)
	}
	for _, ev := range report.Evidence {
		id := root + "-e-" + workHash(ev.ID)[:24]
		if e := u.put(ctx, "postmortemEvidence", id, 1, ev); e != nil {
			return e
		}
		stored.EvidenceIDs = append(stored.EvidenceIDs, id)
	}
	raw, _ := json.Marshal(stored)
	if len(raw) > 200<<10 {
		return ErrDetectiveCapacity
	}
	return u.put(ctx, m.PostmortemRevisionsCollection, root, 1, stored)
}
func readPostmortemRevision(ctx context.Context, tx dal.ReadTransaction, space, project, id string) (m.PostmortemReport, error) {
	stored, e := postmortemRead[postmortemStoredRevision](ctx, tx, space, project, m.PostmortemRevisionsCollection, id)
	if e != nil {
		return m.PostmortemReport{}, e
	}
	out := stored.PostmortemReport
	out.Draft.Recommendations = []m.PostmortemRecommendation{}
	out.Evidence = []m.PostmortemEvidence{}
	if len(stored.ProposalIDs) > 20 || len(stored.EvidenceIDs) > 100 {
		return out, ErrDetectiveCapacity
	}
	for _, id := range stored.ProposalIDs {
		p, e := postmortemRead[m.PostmortemRecommendation](ctx, tx, space, project, "postmortemProposals", id)
		if e != nil {
			return out, e
		}
		out.Draft.Recommendations = append(out.Draft.Recommendations, p)
	}
	for _, id := range stored.EvidenceIDs {
		ev, e := postmortemRead[m.PostmortemEvidence](ctx, tx, space, project, "postmortemEvidence", id)
		if e != nil {
			return out, e
		}
		out.Evidence = append(out.Evidence, ev)
	}
	if out.Digest != postmortemReportDigest(out) {
		return out, ErrDetectiveUnavailable
	}
	return out, nil
}
