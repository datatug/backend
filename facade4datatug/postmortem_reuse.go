package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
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
	if e := s.validatePostmortemTarget(ctx, u.tx, w, actor, *r.Target, r.TargetVersion); e != nil {
		return e
	}
	proposal.Target = r.Target
	proposal.TargetVersion = r.TargetVersion
	proposal.SaveState = "reused"
	link := m.WorkLink{SourceID: w.ID, Relation: "reference", Target: *r.Target, CreatedBy: actor, CreatedAt: u.at}
	link.ID = m.WorkLinkID(link.SourceID, link.Relation, link.Target)
	return u.put(ctx, m.WorkLinksCollection, link.ID, 1, link)
}

func (s *PostmortemService) validatePostmortemTarget(ctx context.Context, tx dal.ReadTransaction, w m.WorkItem, actor string, target m.WorkTarget, version string) error {
	if target.StoreID != "firestore" || target.ProjectID != w.ProjectID || !detectiveID(target.ID) || version == "" || target.Kind != "query" && target.Folder != "" || target.Kind == "watch" && m.ValidateSharedProjectIdentifier(target.Environment) != nil {
		return ErrDetectiveInvalid
	}
	rootCheck := target.ID
	switch target.Kind {
	case "query":
		qr, q := m.NewSharedProjectQueryRecord(w.SpaceID, w.ProjectID, target.Folder, target.ID)
		if e := tx.Get(ctx, qr); e != nil {
			return e
		}
		if q.Validate() != nil || q.Revision != version {
			return ErrDetectiveConflict
		}
	case "check":
		c, e := postmortemRead[detective.Check](ctx, tx, w.SpaceID, w.ProjectID, m.DetectiveChecksCollection, target.ID)
		if e != nil {
			return e
		}
		if strconv.FormatInt(c.Version, 10) != version {
			return ErrDetectiveConflict
		}
	case "watch":
		definition, e := s.readReusedWatch(ctx, tx, actor, w, target, version)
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
	access, e := native.detectiveExecutionAccess(ctx, tx, actor, w.SpaceID, w.ProjectID)
	if e != nil {
		return e
	}
	resolver := postmortemOverlay{detectiveCatalogReader: detectiveCatalogReader{tx: tx, space: w.SpaceID, project: w.ProjectID}, access: access, detective: native, environment: target.Environment}
	if target.Kind == "query" {
		id := target.ID
		if target.Folder != "" && target.Folder != "~" {
			id = target.Folder + "/" + id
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
	return nil
}
