package facade4datatug

import (
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"testing"
)

func TestPostmortemNativeWriteRequiresStillOwnedPendingIntent(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		t.Run(map[bool]string{false: "released", true: "replaced"}[replacement], func(t *testing.T) {
			f, s, d, proposals := nativePostmortemFixture(t)
			second := proposals[0]
			second.ID = "second"
			var query datatug.QueryDefWithFolderPath
			if err := json.Unmarshal(second.DTO, &query); err != nil {
				t.Fatal(err)
			}
			query.ID = "guard-second-query"
			second.DTO, _ = json.Marshal(query)
			d = postmortemCommand(t, f, s, d, "intent-guard-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{proposals[0], second}}})
			for _, id := range []string{proposals[0].ID, second.ID} {
				d = postmortemCommand(t, f, s, d, "intent-guard-approve-"+id, m.PostmortemAction{Action: "proposal-decision", ProposalID: id, Decision: "approved"})
			}
			native := s.Promote.(*NativePostmortemPromoter)
			s.Detective = native.Detective
			first := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "old-pending-writer", Action: "promote", ProposalID: proposals[0].ID}
			next := first
			next.OperationID = "new-pending-writer"
			next.ProposalID = second.ID
			s.Promote = postmortemRacePromoter{delegate: native, before: func() {
				oldOperation := "promote_" + workHash([]any{d.Work.Item.ID, proposals[0].ID, d.Report.Draft.Recommendations[0].Revision})[:32]
				if err := s.promotionFailure(f.ctx, "actor", first, oldOperation); err != nil {
					t.Fatal(err)
				}
				if replacement {
					newOperation := "promote_" + workHash([]any{d.Work.Item.ID, second.ID, d.Report.Draft.Recommendations[1].Revision})[:32]
					if err := s.beginPromotion(f.ctx, "actor", next, d.Report.Draft.Recommendations[1], newOperation); err != nil {
						t.Fatal(err)
					}
				}
			}}
			if _, err := s.Action(f.ctx, "actor", first); err != ErrDetectiveConflict {
				t.Fatalf("released/replaced intent allowed old native write: %v", err)
			}
			current, err := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
			if err != nil || current.Work.Item.Version != d.Work.Item.Version {
				t.Fatal("race changed canonical report version")
			}
			if replacement {
				if current.PromotionState != "pending" || current.PromotionProposalID != second.ID {
					t.Fatalf("old writer erased replacement lock: %+v", current)
				}
				s.Promote = native
				if _, err = s.Action(f.ctx, "actor", next); err != nil {
					t.Fatalf("replacement operation could not finish: %v", err)
				}
			}
			queries, err := native.Detective.project.ListSharedProjectQueries(f.ctx, "actor", f.space, f.project)
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range queries {
				if q.ID == "pm-query" {
					t.Fatal("old writer created catalog Query after losing its intent")
				}
			}
		})
	}
}
