package facade4datatug

import (
	"context"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"strconv"
)

func (s *PostmortemService) reuseInTx(ctx context.Context, u *workUnit, w m.WorkItem, actor string, r m.PostmortemAction, report *m.PostmortemReport) error {
	if r.Target == nil || r.Target.StoreID != "firestore" || r.Target.ProjectID != w.ProjectID || !detectiveID(r.Target.ID) || r.TargetVersion == "" {
		return ErrDetectiveInvalid
	}
	if r.Target.Kind != "query" && r.Target.Folder != "" {
		return ErrDetectiveInvalid
	}
	if r.Target.Kind == "watch" && m.ValidateSharedProjectIdentifier(r.Target.Environment) != nil {
		return ErrDetectiveInvalid
	}
	var proposal *m.PostmortemRecommendation
	for i := range report.Draft.Recommendations {
		if report.Draft.Recommendations[i].ID == r.ProposalID {
			proposal = &report.Draft.Recommendations[i]
		}
	}
	if proposal == nil || proposal.State != "approved" || proposal.Kind != r.Target.Kind {
		return ErrDetectiveInvalid
	}
	rootCheck := r.Target.ID
	switch r.Target.Kind {
	case "query":
		qr, q := m.NewSharedProjectQueryRecord(w.SpaceID, w.ProjectID, r.Target.Folder, r.Target.ID)
		if e := u.tx.Get(ctx, qr); e != nil {
			return e
		}
		if q.Validate() != nil || q.Revision != r.TargetVersion {
			return ErrDetectiveConflict
		}
	case "check":
		c, e := postmortemRead[detective.Check](ctx, u.tx, w.SpaceID, w.ProjectID, m.DetectiveChecksCollection, r.Target.ID)
		if e != nil {
			return e
		}
		if strconv.FormatInt(c.Version, 10) != r.TargetVersion {
			return ErrDetectiveConflict
		}
	case "watch":
		definition, e := s.readReusedWatch(ctx, u.tx, actor, w, *r.Target, r.TargetVersion)
		if e != nil {
			return e
		}
		rootCheck = definition.CheckID
	default:
		return ErrDetectiveInvalid
	}
	native := s.nativeDetective()
	if native == nil {
		return ErrDetectiveUnavailable
	}
	access, e := native.detectiveExecutionAccess(ctx, u.tx, actor, w.SpaceID, w.ProjectID)
	if e != nil {
		return e
	}
	resolver := postmortemOverlay{detectiveCatalogReader: detectiveCatalogReader{tx: u.tx, space: w.SpaceID, project: w.ProjectID}, access: access, detective: native, environment: r.Target.Environment}
	if r.Target.Kind == "query" {
		id := r.Target.ID
		if r.Target.Folder != "" && r.Target.Folder != "~" {
			id = r.Target.Folder + "/" + id
		}
		ok, e := resolver.QueryExists(ctx, id)
		if e != nil || !ok {
			return ErrDetectiveUnauthorized
		}
	} else {
		if _, e := detective.LoadCatalog(ctx, rootCheck, "", resolver); e != nil {
			return e
		}
	}
	proposal.Target = r.Target
	proposal.TargetVersion = r.TargetVersion
	proposal.SaveState = "reused"
	link := m.WorkLink{SourceID: w.ID, Relation: "reference", Target: *r.Target, CreatedBy: actor, CreatedAt: u.at}
	link.ID = m.WorkLinkID(link.SourceID, link.Relation, link.Target)
	return u.put(ctx, m.WorkLinksCollection, link.ID, 1, link)
}
