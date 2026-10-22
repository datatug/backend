package facade4datatug

import (
	"context"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
)

func TestCriterionCoverageReplayAndFinalizeRecheckFinalTransaction(t *testing.T) {
	for _, mode := range []string{"changed digest", "changed immutable actor", "intent disappeared", "designation moved"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, _, _, draft := criterionFixture(t)
			first, e := s.IncidentAction(ctx, "actor", draft)
			assetAssert.NoError(t, e)
			op := criterionReadOperation(t, s, draft)
			request := draft
			if mode == "designation moved" {
				request = criterionFinalizeRequest(draft, first.Event.Seq)
			}
			base := s.project.db
			moving := &sourceOperationMovingDB{DB: base}
			moving.change = func() {
				if mode == "intent disappeared" {
					assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
						return tx.Delete(ctx, models4datatug.NewDetectiveDocumentKey(draft.SpaceID, draft.Project, models4datatug.DetectiveIncidentIntentsCollection, criterionOperationID("actor", draft.OperationID)))
					}))
					return
				}
				if mode == "designation moved" {
					v := criterionCoverageClone(t, op.State)
					v.Active = false
					criterionCoveragePut(t, s, draft, criterionStateID(draft.IncidentRef), v)
					return
				}
				if mode == "changed digest" {
					op.Digest = "changed"
				} else {
					op.Mutation.Event.Actor.Via = "cli"
				}
				criterionReplaceOperation(t, s, draft, op)
			}
			s.project.db = moving
			out, e := s.IncidentAction(ctx, "actor", request)
			s.project.db = base
			if !moving.fired || e == nil || !reflect.DeepEqual(out, HostedIncidentResponse{}) {
				t.Fatal("changed final criterion authority admitted", e)
			}
			current, e := s.ProjectIncident(ctx, "actor", draft.SpaceID, draft.Project, draft.Environment, draft.IncidentRef)
			assetAssert.NoError(t, e)
			if current.Incident.LastSeq != first.Event.Seq {
				t.Fatal("final refusal appended event")
			}
		})
	}
}
func TestResolveCoverageSuccessfulRetryRechecksIntentAtCommit(t *testing.T) {
	ctx := context.Background()
	s, a, _, request, _, _ := resolveJourneyFixture(t)
	resolved, e := s.IncidentAction(ctx, "actor", request)
	assetAssert.NoError(t, e)
	var op resolveOperation
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return readDetectiveTyped(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentIntentsCollection, resolveOperationID("actor", request.OperationID), &op)
	}))
	base := s.project.db
	moving := &sourceOperationMovingDB{DB: base}
	moving.change = func() {
		op.Digest = "changed after historical authorization"
		criterionCoveragePut(t, s, request, resolveOperationID("actor", request.OperationID), op)
	}
	s.project.db = moving
	denied, e := s.IncidentAction(ctx, "actor", request)
	s.project.db = base
	if !moving.fired || e == nil || !reflect.DeepEqual(denied, HostedIncidentResponse{}) {
		t.Fatal("changed successful intent returned proof", e)
	}
	current, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.IncidentRef)
	assetAssert.NoError(t, e)
	if current.Incident.LastSeq != resolved.Event.Seq {
		t.Fatal("retry refusal changed history")
	}
}
