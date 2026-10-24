package facade4datatug

import (
	m "github.com/datatug/backend/models4datatug"
	"strconv"
	"testing"
)

// Inject interruptions at actual DAL boundaries, then recover via the same
// operation receipt. Native catalog authorities remain real, including replay.
func TestPostmortemNativePromotionRecoversPersistenceInterruptions(t *testing.T) {
	for _, kind := range []string{"query", "check", "watch"} {
		t.Run(kind, func(t *testing.T) {
			observed := 0
			for boundary := 0; boundary <= observed; boundary++ {
				t.Run(strconv.Itoa(boundary), func(t *testing.T) {
					f, s, d, proposals := nativePostmortemFixture(t)
					d = postmortemCommand(t, f, s, d, "fault-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
					for _, id := range []string{"query-proposal", "check-proposal", "watch-proposal"} {
						d = postmortemCommand(t, f, s, d, "fault-approve-"+id, m.PostmortemAction{Action: "proposal-decision", ProposalID: id, Decision: "approved"})
					}
					if kind != "query" {
						d = postmortemCommand(t, f, s, d, "fault-prerequisite-query", m.PostmortemAction{Action: "promote", ProposalID: "query-proposal"})
					}
					if kind == "watch" {
						d = postmortemCommand(t, f, s, d, "fault-prerequisite-check", m.PostmortemAction{Action: "promote", ProposalID: "check-proposal"})
					}
					r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "fault-target", Action: "promote", ProposalID: kind + "-proposal"}
					fault := &workIOFault{target: boundary}
					f.inject(fault)
					_, first := s.Action(f.ctx, "actor", r)
					if boundary == 0 {
						observed = fault.count
						if first != nil {
							t.Fatal(first)
						}
					}
					f.s.project.db = f.db
					recovered, e := s.Action(f.ctx, "actor", r)
					if e != nil {
						t.Fatalf("boundary%d/%d first=%v recovery=%v", boundary, observed, first, e)
					}
					found := false
					for _, p := range recovered.Report.Draft.Recommendations {
						if p.ID == r.ProposalID && p.Target != nil && p.SaveState == "saved" {
							found = true
						}
					}
					if !found {
						t.Fatalf("boundary%d lost committed target", boundary)
					}
					if boundary > 0 && !fault.triggered {
						t.Fatalf("boundary%d no longer meaningful", boundary)
					}
				})
			}
		})
	}
}
func nativePromotedPostmortem(t *testing.T) (*workTestFixture, *PostmortemService, m.PostmortemDetail) {
	t.Helper()
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "reuse-fault-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
	for _, id := range []string{"query-proposal", "check-proposal", "watch-proposal"} {
		d = postmortemCommand(t, f, s, d, "reuse-fault-approve-"+id, m.PostmortemAction{Action: "proposal-decision", ProposalID: id, Decision: "approved"})
	}
	for _, id := range []string{"query-proposal", "check-proposal", "watch-proposal"} {
		d = postmortemCommand(t, f, s, d, "reuse-fault-promote-"+id, m.PostmortemAction{Action: "promote", ProposalID: id})
	}
	return f, s, d
}
func TestPostmortemNativeReuseRecoversPersistenceInterruptions(t *testing.T) {
	for index, kind := range []string{"query", "check", "watch"} {
		t.Run(kind, func(t *testing.T) {
			observed := 0
			for boundary := 0; boundary <= observed; boundary++ {
				t.Run(strconv.Itoa(boundary), func(t *testing.T) {
					f, s, d := nativePromotedPostmortem(t)
					p := d.Report.Draft.Recommendations[index]
					r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "reuse-fault-target", Action: "reuse", ProposalID: p.ID, Target: p.Target, TargetVersion: p.TargetVersion}
					fault := &workIOFault{target: boundary}
					f.inject(fault)
					_, first := s.Action(f.ctx, "actor", r)
					if boundary == 0 {
						observed = fault.count
						if first != nil {
							t.Fatal(first)
						}
					}
					f.s.project.db = f.db
					recovered, e := s.Action(f.ctx, "actor", r)
					if e != nil {
						t.Fatalf("boundary%d/%d first=%v recovered=%v", boundary, observed, first, e)
					}
					if recovered.Report.Draft.Recommendations[index].SaveState != "reused" {
						t.Fatalf("boundary%d lost native reuse", boundary)
					}
				})
			}
		})
	}
}
