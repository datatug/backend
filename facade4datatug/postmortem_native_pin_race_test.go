package facade4datatug

import (
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"testing"
)

func TestPostmortemNativeMutationRechecksDependencyAfterIntentAdmission(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "pin-race-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
	for _, p := range proposals {
		d = postmortemCommand(t, f, s, d, "pin-race-approve-"+p.ID, m.PostmortemAction{Action: "proposal-decision", ProposalID: p.ID, Decision: "approved"})
	}
	d = postmortemCommand(t, f, s, d, "pin-race-query", m.PostmortemAction{Action: "promote", ProposalID: "query-proposal"})
	p := d.Report.Draft.Recommendations[0]
	var q datatug.QueryDefWithFolderPath
	if err := json.Unmarshal(p.DTO, &q); err != nil {
		t.Fatal(err)
	}
	q.Title = "Changed after intent admission"
	native := s.Promote.(*NativePostmortemPromoter)
	s.Detective = native.Detective
	changedAfterAdmission := false
	s.Promote = postmortemRacePromoter{delegate: native, before: func() {
		_, err := native.Detective.project.SaveSharedProjectQuery(f.ctx, "actor", f.space, dto.SaveQueryRequest{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: f.project}, OperationID: "change-between-admission-and-save", IfMatch: p.TargetVersion, Query: q})
		if err != nil {
			t.Fatal(err)
		}
		changedAfterAdmission = true
	}}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "pin-race-check", Action: "promote", ProposalID: "check-proposal"}
	if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveConflict {
		t.Fatalf("dependency changed between intent and native save: %v", err)
	}
	if !changedAfterAdmission {
		t.Fatal("native write boundary was not reached")
	}
	state, err := native.Detective.State(f.ctx, "actor", f.space, f.project, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range state.Checks {
		if c.ID == "pm-check" {
			t.Fatal("unreviewed dependency revision created native Check")
		}
	}
}
