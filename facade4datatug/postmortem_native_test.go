package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"strconv"
	"testing"
)

func nativePostmortemFixture(t *testing.T) (*workTestFixture, *PostmortemService, m.PostmortemDetail, []m.PostmortemRecommendation) {
	t.Helper()
	cloud := newWatchAuthorityFixture(t)
	project := cloud.s.detective.project
	project.db = watchAuthorityDB{project.db}
	db := project.db
	work, e := NewWorkService(project, migrationTestMount{db}, func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return []m.WorkEnvironment{{EnvironmentID: "demo", IdentityDomain: "native-source"}}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	work.ConfigureWatchArtifacts(cloud.s)
	plan, e := work.PlanMigration(context.Background(), "actor", cloud.scope.SpaceID, cloud.scope.ProjectID)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = work.MigrateLegacy(context.Background(), "actor", cloud.scope.SpaceID, cloud.scope.ProjectID, plan.Digest); e != nil {
		t.Fatal(e)
	}
	f := &workTestFixture{t: t, ctx: context.Background(), db: db, s: work, space: cloud.scope.SpaceID, project: cloud.scope.ProjectID}
	parent := f.create("case")
	parent = f.action(m.WorkAction{Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "closed", Summary: "Investigated"})
	created := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Native report", Priority: "normal"}})
	service := &PostmortemService{Work: work, Promote: NewNativePostmortemPromoter(cloud.s.detective, cloud.s)}
	detail, e := service.Get(f.ctx, "actor", f.space, f.project, created.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	q := shippingSQLDefinition("SELECT a.assignment_id AS n FROM requests r JOIN attempts t ON t.request_id=r.request_id JOIN assignments a ON a.attempt_id=t.attempt_id WHERE r.order_id=@order_id")
	q.ID = "pm-query"
	q.CreatedAt = ""
	queryJSON, _ := json.Marshal(q)
	var check detective.Check
	e = db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return readDetectiveTyped(ctx, tx, f.space, f.project, m.DetectiveChecksCollection, "watch-authority", &check)
	})
	if e != nil {
		t.Fatal(e)
	}
	check.ID = "pm-check"
	check.Version = 0
	check.Steps[0].QueryID = "shipping/pm-query"
	checkJSON, _ := json.Marshal(check)
	definition := cloud.definition
	definition.ID = "pm-watch"
	definition.CheckID = check.ID
	definition.CheckVersion = "1"
	order := apicontract.NewIntegerValue("11045")
	definition.Inputs = map[string]detective.InputValue{"order_id": {Scalar: &order}}
	watchJSON, _ := json.Marshal(definition)
	proposals := []m.PostmortemRecommendation{{ID: "query-proposal", Kind: "query", DTO: queryJSON}, {ID: "check-proposal", Kind: "check", DTO: checkJSON, Dependencies: []m.PostmortemDependency{{NativeID: "shipping/pm-query", ProposalID: "query-proposal", Revision: 1}}}, {ID: "watch-proposal", Kind: "watch", DTO: watchJSON, Dependencies: []m.PostmortemDependency{{NativeID: "pm-check", ProposalID: "check-proposal", Revision: 1}}}}
	return f, service, detail, proposals
}
func TestPostmortemNativeProposalsStayEmbeddedUntilExplicitPromotion(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "native-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}, Recommendations: proposals}})
	for _, id := range []string{"query-proposal", "check-proposal", "watch-proposal"} {
		d = postmortemCommand(t, f, s, d, "approve-"+id, m.PostmortemAction{Action: "proposal-decision", ProposalID: id, Decision: "approved"})
	}
	native := s.Promote.(*NativePostmortemPromoter)
	queries, e := native.Detective.project.ListSharedProjectQueries(f.ctx, "actor", f.space, f.project)
	if e != nil {
		t.Fatal(e)
	}
	for _, q := range queries {
		if q.ID == "pm-query" {
			t.Fatal("approval created query")
		}
	}
	state, e := native.Detective.State(f.ctx, "actor", f.space, f.project, "")
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range state.Checks {
		if c.ID == "pm-check" {
			t.Fatal("approval created Check")
		}
	}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "premature-watch", Action: "promote", ProposalID: "watch-proposal"}
	if _, e = s.Action(f.ctx, "actor", r); e == nil {
		t.Fatal("Watch promoted before explicit prerequisite saves")
	}
	for _, id := range []string{"query-proposal", "check-proposal", "watch-proposal"} {
		d = postmortemCommand(t, f, s, d, "promote-"+id, m.PostmortemAction{Action: "promote", ProposalID: id})
	}
	for _, p := range d.Report.Draft.Recommendations {
		if p.Target == nil || p.SaveState != "saved" {
			t.Fatalf("save mapping absent %+v", p)
		}
	}
	e = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		p := d.Report.Draft.Recommendations[2]
		definition, e := s.readReusedWatch(ctx, tx, "actor", d.Work.Item, *p.Target, p.TargetVersion)
		if e != nil {
			return e
		}
		if definition.Enabled || definition.Lifecycle != "paused" {
			t.Fatal("promotion activated recurring work")
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	backlinks, e := f.s.WatchArtifactLinks(f.ctx, "actor", f.space, f.project, "demo", "pm-watch")
	if e != nil || len(backlinks.Items) != 1 || backlinks.Items[0].ID != d.Work.Item.ID {
		t.Fatalf("native backlink %+v %v", backlinks, e)
	}
}
func TestPostmortemReusesExistingNativeArtifactsWithoutCopies(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "reuse-setup-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
	for _, id := range []string{"query-proposal", "check-proposal", "watch-proposal"} {
		d = postmortemCommand(t, f, s, d, "reuse-setup-approve-"+id, m.PostmortemAction{Action: "proposal-decision", ProposalID: id, Decision: "approved"})
		if id != "watch-proposal" {
			d = postmortemCommand(t, f, s, d, "reuse-setup-promote-"+id, m.PostmortemAction{Action: "promote", ProposalID: id})
		}
	}
	d = postmortemCommand(t, f, s, d, "reuse-setup-promote-watch", m.PostmortemAction{Action: "promote", ProposalID: "watch-proposal"})
	targets := d.Report.Draft.Recommendations
	// One postmortem per parent: the reuse report needs its own closed case.
	parent := f.create("case")
	parent = f.action(m.WorkAction{Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "closed", Summary: "Closed"})
	work := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Reuse report", Priority: "normal"}})
	second, e := s.Get(f.ctx, "actor", f.space, f.project, work.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	second = postmortemCommand(t, f, s, second, "second-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
	for i, id := range []string{"query-proposal", "check-proposal", "watch-proposal"} {
		second = postmortemCommand(t, f, s, second, "second-approve-"+id, m.PostmortemAction{Action: "proposal-decision", ProposalID: id, Decision: "approved"})
		second = postmortemCommand(t, f, s, second, "second-reuse-"+id, m.PostmortemAction{Action: "reuse", ProposalID: id, Target: targets[i].Target, TargetVersion: targets[i].TargetVersion})
	}
	for i, p := range second.Report.Draft.Recommendations {
		if p.SaveState != "reused" || p.Target.ID != targets[i].Target.ID {
			t.Fatal("reuse copied native artifact")
		}
	}
	backlinks, e := f.s.WatchArtifactLinks(f.ctx, "actor", f.space, f.project, "demo", "pm-watch")
	if e != nil || len(backlinks.Items) != 2 {
		t.Fatalf("reuse backlink count%d err%v", len(backlinks.Items), e)
	}
}
func TestPostmortemAdjustDependencyChainRetainsDraftAndInvalidatesApprovals(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "adjust-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: proposals}})
	for _, id := range []string{"query-proposal", "check-proposal", "watch-proposal"} {
		d = postmortemCommand(t, f, s, d, "adjust-approve-"+id, m.PostmortemAction{Action: "proposal-decision", ProposalID: id, Decision: "approved"})
	}
	q := d.Report.Draft.Recommendations[0]
	q.Rationale = "Adjusted preventive query rationale"
	d = postmortemCommand(t, f, s, d, "adjust-query", m.PostmortemAction{Action: "adjust-proposal", ProposalID: q.ID, Proposal: &q})
	for _, p := range d.Report.Draft.Recommendations {
		if p.State != "proposed" || p.Revision != 2 {
			t.Fatalf("dependent approval remained current %+v", p)
		}
	}
	if len(d.Report.Draft.Recommendations[1].ValidationIssues) == 0 {
		t.Fatal("stale pin has no visible issue")
	}
	d = postmortemCommand(t, f, s, d, "reapprove-query", m.PostmortemAction{Action: "proposal-decision", ProposalID: q.ID, Decision: "approved"})
	c := d.Report.Draft.Recommendations[1]
	c.Dependencies[0].Revision = 2
	d = postmortemCommand(t, f, s, d, "adjust-check", m.PostmortemAction{Action: "adjust-proposal", ProposalID: c.ID, Proposal: &c})
	d = postmortemCommand(t, f, s, d, "reapprove-check", m.PostmortemAction{Action: "proposal-decision", ProposalID: c.ID, Decision: "approved"})
	w := d.Report.Draft.Recommendations[2]
	w.Dependencies[0].Revision = d.Report.Draft.Recommendations[1].Revision
	var definition watch.Definition
	_ = json.Unmarshal(w.DTO, &definition)
	definition.CheckVersion = strconv.FormatInt(w.Dependencies[0].Revision, 10)
	w.DTO, _ = json.Marshal(definition)
	d = postmortemCommand(t, f, s, d, "adjust-watch", m.PostmortemAction{Action: "adjust-proposal", ProposalID: w.ID, Proposal: &w})
	d = postmortemCommand(t, f, s, d, "reapprove-watch", m.PostmortemAction{Action: "proposal-decision", ProposalID: w.ID, Decision: "approved"})
	for _, p := range d.Report.Draft.Recommendations {
		if p.State != "approved" || len(p.ValidationIssues) > 0 {
			t.Fatalf("repaired graph not reviewable %+v", p)
		}
	}
}
