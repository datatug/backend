package facade4datatug

import (
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"testing"
)

func TestPostmortemDependentPromotionRejectsChangedSavedNativeQuery(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "pin-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
	for _, p := range proposals {
		d = postmortemCommand(t, f, s, d, "pin-approve-"+p.ID, m.PostmortemAction{Action: "proposal-decision", ProposalID: p.ID, Decision: "approved"})
	}
	d = postmortemCommand(t, f, s, d, "pin-save-query", m.PostmortemAction{Action: "promote", ProposalID: "query-proposal"})
	p := d.Report.Draft.Recommendations[0]
	var q datatug.QueryDefWithFolderPath
	if err := json.Unmarshal(p.DTO, &q); err != nil {
		t.Fatal(err)
	}
	q.Title = "Changed after approved dependency pin"
	native := s.Promote.(*NativePostmortemPromoter)
	if _, err := native.Detective.project.SaveSharedProjectQuery(f.ctx, "actor", f.space, dto.SaveQueryRequest{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: f.project}, OperationID: "change-saved-query", IfMatch: p.TargetVersion, Query: q}); err != nil {
		t.Fatal(err)
	}
	independent := q
	independent.ID = "independent-query"
	raw, _ := json.Marshal(independent)
	draft := d.Report.Draft
	draft.Recommendations = append(append([]m.PostmortemRecommendation{}, draft.Recommendations...), m.PostmortemRecommendation{ID: "independent-proposal", Kind: "query", DTO: raw})
	d = postmortemCommand(t, f, s, d, "add-independent-proposal", m.PostmortemAction{Action: "save", Draft: &draft})
	d = postmortemCommand(t, f, s, d, "approve-independent-proposal", m.PostmortemAction{Action: "proposal-decision", ProposalID: "independent-proposal", Decision: "approved"})
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "promote-stale-dependency", Action: "promote", ProposalID: "check-proposal"}
	if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveConflict {
		t.Fatalf("saved native Query pin changed but dependent promoted: %v", err)
	}
}
