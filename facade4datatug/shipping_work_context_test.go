// Canonical Work context fixture independently authored during adversarial review.
package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	"testing"

	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

type canonicalShippingWork struct {
	s               *DetectiveService
	w               *workTestFixture
	request         HostedQueryRunRequest
	incident, child m.WorkDetail
	subject         sessioncontext.Subject
}

func canonicalShippingWorkFixture(t *testing.T) canonicalShippingWork {
	t.Helper()
	s, a, request, core, principal := shippingEvidenceFixtureWithCase(t, false)
	scope, subject, err := s.ShippingContextScope(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo")
	if err != nil {
		t.Fatal(err)
	}
	work, err := NewWorkService(s.project, s.shippingSessions.options.Mounted, func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return []m.WorkEnvironment{{EnvironmentID: scope.EnvironmentID, IdentityDomain: scope.IdentityDomain}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &workTestFixture{t: t, ctx: context.Background(), db: s.project.db, s: work, space: a.SpaceID, project: a.ProjectID}
	store, err := NewHostedIncidentStore(s.project, "firestore")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfigureIncidents(store, "firestore"); err != nil {
		t.Fatal(err)
	}
	plan, err := work.PlanMigration(f.ctx, "actor", a.SpaceID, a.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; plan.State != "ready" && attempt < 10; attempt++ {
		plan, err = work.MigrateLegacy(f.ctx, "actor", a.SpaceID, a.ProjectID, plan.Digest)
		if err != nil {
			t.Fatal(err)
		}
	}
	if plan.State != "ready" {
		t.Fatal("fixture migration incomplete")
	}
	incident := f.create("incident")
	snapshot := f.context(incident.Item.ID)
	bag := snapshot.Bags[0]
	value := apicontract.NewIntegerValue("11045")
	cmd := sessioncontext.Command{Action: "putEntry", OpID: "independent-order", SessionID: snapshot.Session.ID, ExpectedVersion: snapshot.Session.Version, BagID: bag.ID, ExpectedBagVersion: bag.Version, EntryID: "independent-order", RevisionID: "independent-order-r1", Alias: "order_id", Subject: &subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}}
	incident = f.action(m.WorkAction{Action: "context", OperationID: cmd.OpID, ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, ContextCommand: &cmd})
	child := f.action(m.WorkAction{Action: "create", ParentID: incident.Item.ID, ParentVersion: incident.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "case", Title: "Independent canonical investigation", Priority: "normal"}})
	snapshot = f.context(child.Item.ID)
	execution := f.action(m.WorkAction{Action: "execution-snapshot", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, SourceSessionVersion: snapshot.Session.Version, Selection: contextSelection(snapshot)})
	child = f.get(child.Item.ID)
	private, err := core.GetSnapshot(f.ctx, principal, execution.ExecutionSessionID)
	if err != nil {
		t.Fatal(err)
	}
	entry := private.Entries[0]
	for _, candidate := range private.Bags {
		if candidate.ID == entry.BagID {
			bag = candidate
		}
	}
	enabled := true
	_, err = core.Execute(f.ctx, principal, sessioncontext.Command{Action: "applyContext", OpID: "independent-apply", SessionID: private.Session.ID, ExpectedVersion: private.Session.Version, BagID: bag.ID, ExpectedBagVersion: bag.Version, ExpectedContextSetID: private.ContextSet.ID, ExpectedSlotVersion: 0, Scope: &scope, Enabled: &enabled, Selection: []sessioncontext.EntryRef{{EntryID: entry.ID, RevisionID: entry.CurrentRevisionID}}})
	if err != nil {
		t.Fatal(err)
	}
	private, err = core.GetSnapshot(f.ctx, principal, private.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	request.Evidence.IncidentRef = incident.Item.Incident.LegacyRef.String()
	request.Evidence.CaseID = child.Item.Case.LegacyCaseID
	request.Evidence.Context = m.ShippingEvidenceContext{SessionID: private.Session.ID, ExpectedSessionVersion: private.Session.Version, ExpectedContextSetID: private.ContextSet.ID, Scope: scope, Bindings: []m.ShippingEvidenceBinding{{InputName: "order_id", EntryID: entry.ID, RevisionID: entry.CurrentRevisionID}}}
	request.OperationID = "independent-canonical-run"
	return canonicalShippingWork{s: s, w: f, request: request, incident: incident, child: child, subject: subject}
}
func TestShippingWorkCanonicalShippingUsesPrivateAppliedCopy(t *testing.T) {
	f := canonicalShippingWorkFixture(t)
	var c detective.Case
	err := f.s.project.db.RunReadonlyTransaction(f.w.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return readDetectiveTyped(ctx, tx, f.w.space, f.w.project, m.DetectiveCasesCollection, f.child.Item.Case.LegacyCaseID, &c)
	})
	if err != nil || len(c.Context) != 0 {
		t.Fatalf("legacy map became duplicate authority: %+v %v", c.Context, err)
	}
	result, err := f.s.RunSavedQuery(f.w.ctx, "actor", f.request)
	if err != nil {
		t.Fatal(err)
	}
	if result.Result.Execution == nil {
		t.Fatal("no accepted actual SQL execution")
	}
}
func TestShippingWorkCanonicalChildSameValueRevisionRejectsOldPrivateCopy(t *testing.T) {
	f := canonicalShippingWorkFixture(t)
	snapshot := f.w.context(f.child.Item.ID)
	entry := snapshot.Entries[0]
	bag := snapshot.Bags[0]
	for _, candidate := range snapshot.Bags {
		if candidate.ID == entry.BagID {
			bag = candidate
		}
	}
	value := apicontract.NewIntegerValue("11045")
	cmd := sessioncontext.Command{Action: "putEntry", OpID: "independent-new-head", SessionID: snapshot.Session.ID, ExpectedVersion: snapshot.Session.Version, BagID: bag.ID, ExpectedBagVersion: bag.Version, EntryID: entry.ID, ExpectedEntryVersion: entry.Version, RevisionID: "independent-new-head-r2", Alias: entry.Alias, Subject: &f.subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}}
	f.w.action(m.WorkAction{Action: "context", OperationID: cmd.OpID, ItemID: f.child.Item.ID, ExpectedVersion: f.child.Item.Version, ContextCommand: &cmd})
	result, err := f.s.RunSavedQuery(f.w.ctx, "actor", f.request)
	if err == nil || result.Result.Execution != nil {
		t.Fatalf("stale private ancestry accepted: %+v %v", result, err)
	}
}
func TestShippingWorkCanonicalUnrelatedEnrichmentKeepsSelectedAuthority(t *testing.T) {
	f := canonicalShippingWorkFixture(t)
	before, err := f.s.RunSavedQuery(f.w.ctx, "actor", f.request)
	if err != nil {
		t.Fatal(err)
	}
	f.w.put(f.w.get(f.child.Item.ID).Item, "unrelated-finding")
	f.request.OperationID = "independent-after-enrichment"
	result, err := f.s.RunSavedQuery(f.w.ctx, "actor", f.request)
	if err != nil || result.Result.Execution == nil {
		t.Fatalf("unrelated enrichment invalidated selected copy: %v", err)
	}
	if before.AppliedManifestRef == "" || result.AppliedManifestRef != before.AppliedManifestRef {
		t.Fatal("Work audit bookkeeping rebound private selected criterion")
	}
}

func TestShippingWorkCanonicalActualCheckRetainsCurrentSourceCoordinates(t *testing.T) {
	f := canonicalShippingWorkFixture(t)
	one := apicontract.NewIntegerValue("1")
	check := detective.Check{ID: "work-shipping-check", Title: "Work-bound order receipt", Inputs: []detective.Input{{Name: "order_id", Type: apicontract.ValueTypeInteger, Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "receipt", Kind: "query", QueryID: f.request.QueryID, Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}, Validators: []detective.Validator{{ID: "one-receipt", Kind: "row-count", Scope: "set", Severity: "error", Expected: &one}}}}}
	_, e := f.s.Action(f.w.ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: f.w.space, OperationID: "work-save-receipt-check", ActionRequest: detective.ActionRequest{Type: "save-check", Project: f.w.project, Check: &check}})
	if e != nil {
		t.Fatal(e)
	}
	value := apicontract.NewIntegerValue("11045")
	result, e := f.s.Action(f.w.ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: f.w.space, OperationID: "work-run-receipt-check", Evidence: f.request.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: f.w.project, Environment: "demo", CaseID: f.child.Item.Case.LegacyCaseID, CheckID: check.ID, Inputs: map[string]detective.InputValue{"order_id": {Scalar: &value}}}})
	if e != nil || result.Run == nil || result.Run.Outcome != "pass" {
		t.Fatalf("actual bound Check %+v %v", result.Run, e)
	}
	ref, e := shippingCheckRunRef(f.w.project, *result.Run)
	if e != nil {
		t.Fatal(e)
	}
	retained, e := f.s.ReadShippingCheckRun(f.w.ctx, "actor", f.w.space, f.w.project, "demo", ref)
	if e != nil {
		t.Fatal(e)
	}
	if len(retained.Manifest.WorkContext) != 2 || retained.Manifest.Session.ID != f.request.Evidence.Context.SessionID || retained.Manifest.Inputs["order_id"].Scalar.Str != "11045" {
		t.Fatalf("current source provenance missing %+v", retained.Manifest)
	}
	seen := map[string]bool{}
	for _, source := range retained.Manifest.WorkContext {
		seen[source.WorkItemID] = true
		if source.EntryID == "" || source.RevisionID == "" || source.WorkVersion < 1 || source.SessionVersion < 1 || source.BagVersion < 1 {
			t.Fatal("incomplete canonical selection")
		}
	}
	if !seen[f.incident.Item.ID] || !seen[f.child.Item.ID] {
		t.Fatal("wrong canonical source items")
	}
}

func TestShippingWorkCanonicalMissingScopeAndUnauthorizedSelectionsFailClosed(t *testing.T) {
	for _, mode := range []string{"missing-current-entry", "wrong-scope", "unauthorized-investigator"} {
		t.Run(mode, func(t *testing.T) {
			f := canonicalShippingWorkFixture(t)
			actor := "actor"
			switch mode {
			case "missing-current-entry":
				snapshot := f.w.context(f.child.Item.ID)
				entry := snapshot.Entries[0]
				var bag sessioncontext.Bag
				for _, candidate := range snapshot.Bags {
					if candidate.ID == entry.BagID {
						bag = candidate
					}
				}
				command := sessioncontext.Command{Action: "clearBag", OpID: "work-clear-selected", SessionID: snapshot.Session.ID, ExpectedVersion: snapshot.Session.Version, BagID: bag.ID, ExpectedBagVersion: bag.Version}
				f.w.action(m.WorkAction{Action: "context", OperationID: command.OpID, ItemID: f.child.Item.ID, ExpectedVersion: f.child.Item.Version, ContextCommand: &command})
			case "wrong-scope":
				f.request.Evidence.Context.Scope.IdentityDomain = "unrelated-source"
			case "unauthorized-investigator":
				actor = "outsider"
			}
			result, e := f.s.RunSavedQuery(f.w.ctx, actor, f.request)
			if e == nil || result.Result.Execution != nil {
				t.Fatalf("%s admitted protected execution %v", mode, e)
			}
		})
	}
}
