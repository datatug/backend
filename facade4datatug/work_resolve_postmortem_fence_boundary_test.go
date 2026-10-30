package facade4datatug

import (
	"context"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

func TestWorkResolutionStagingRejectsFenceAndTypedSourceReadFailure(t *testing.T) {
	f := newWorkTestFixture(t)
	incident := f.create("incident")
	incident = f.action(m.WorkAction{Action: "transition", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, Status: "investigating", Summary: "Investigate"})
	incident = f.action(m.WorkAction{Action: "transition", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, Status: "recovering", Summary: "Recover"})
	for _, collection := range []string{projectLifecycleCollection, m.WorkItemsCollection, m.WorkActivityCollection} {
		t.Run(collection, func(t *testing.T) {
			if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				faulty := sharedQueryWriteFaultTx{ReadwriteTransaction: tx, collection: collection, err: errUsageReader}
				staged, e := prepareWorkResolve(ctx, faulty, hostedIncidentScope{actor: "actor", space: f.space, project: f.project, environment: "demo"}, incident.Item, HostedIncidentAction{OperationID: "native-resolve-fence", HumanNote: "Verified"}, sharedTestTime)
				if e == nil || staged != nil {
					t.Fatal("native resolution acquired writes after failed fence/source read", collection, e)
				}
				return nil
			}); e != nil {
				t.Fatal(e)
			}
		})
	}
	if got := f.get(incident.Item.ID); got.Item.Version != incident.Item.Version || got.Item.Status != "recovering" {
		t.Fatal("failed staging changed incident")
	}
}
func TestPostmortemAcceptedNativeEffectRequiresFenceForAcknowledgementAndReconciliation(t *testing.T) {
	for _, mode := range []string{"already matching target", "concurrent rejection"} {
		t.Run(mode, func(t *testing.T) {
			var f *workTestFixture
			var s *PostmortemService
			var d m.PostmortemDetail
			var proposals []m.PostmortemRecommendation
			f, s, d, proposals = nativePostmortemFixture(t)
			d = postmortemCommand(t, f, s, d, "fence-pm-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals[:1]}})
			d = postmortemCommand(t, f, s, d, "fence-pm-approve", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "approved"})
			if mode == "already matching target" {
				proposal := d.Report.Draft.Recommendations[0]
				native := s.Promote.(*NativePostmortemPromoter)
				target, version, e := native.Save(f.ctx, "actor", d.Work.Item, proposal, promotionCovOperation(d.Work.Item.ID, proposal))
				if e != nil {
					t.Fatal(e)
				}
				d = postmortemCommand(t, f, s, d, "fence-pm-reuse", m.PostmortemAction{Action: "reuse", ProposalID: proposal.ID, Target: &target, TargetVersion: version})
			}
			native := s.Promote.(*NativePostmortemPromoter)
			s.Detective = native.Detective
			base := f.s.project.db
			hit := false
			s.Promote = postmortemAfterEffect{delegate: native, after: func() {
				hit = true
				if mode == "concurrent rejection" {
					cancelled := postmortemCommand(t, f, s, d, "fence-pm-cancel", m.PostmortemAction{Action: "cancel-promotion"})
					postmortemCommand(t, f, s, cancelled, "fence-pm-reject", m.PostmortemAction{Action: "proposal-decision", ProposalID: "query-proposal", Decision: "rejected"})
				}
				f.s.project.db = sharedQueryWriteFaultDB{DB: base, collection: projectLifecycleCollection, err: errUsageReader}
			}}
			request := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "postmortem-fence-result", Action: "promote", ProposalID: "query-proposal"}
			if _, e := s.Action(f.ctx, "actor", request); e == nil || !hit {
				t.Fatal("native effect acknowledged without final shared fence", mode)
			}
			f.s.project.db = base
			s.Promote = native
			if _, e := s.Action(f.ctx, "actor", request); e != nil {
				t.Fatal("retained native effect could not reconcile after fence recovery", mode, e)
			}
		})
	}
}
