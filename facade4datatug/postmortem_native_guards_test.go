package facade4datatug

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestPostmortemNativePromotionRejectsMalformedAndUnsupportedDefinitions(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	native := s.Promote.(*NativePostmortemPromoter)
	for _, kind := range []string{"query", "check", "watch", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			_, _, err := native.Save(f.ctx, "actor", d.Work.Item, m.PostmortemRecommendation{Kind: kind, DTO: json.RawMessage(`{`)}, "bad-native-"+kind)
			if err == nil {
				t.Fatal("malformed native definition reached persistence")
			}
		})
	}
	noWatch := NewNativePostmortemPromoter(native.Detective, nil)
	if _, _, err := noWatch.Save(f.ctx, "actor", d.Work.Item, proposals[2], "offline-watch"); err != ErrDetectiveUnavailable {
		t.Fatalf("offline Watch: %v", err)
	}
	if _, err := (&PostmortemService{}).readReusedWatch(f.ctx, nil, "actor", d.Work.Item, m.WorkTarget{}, "1"); err != ErrDetectiveUnavailable {
		t.Fatalf("missing native authority: %v", err)
	}
}

func TestPostmortemReuseRejectsScopeKindAndUnapprovedPins(t *testing.T) {
	f, s, d, _ := nativePostmortemFixture(t)
	target := m.WorkTarget{Kind: "query", StoreID: "firestore", ProjectID: f.project, ID: "candidate", Folder: "~"}
	cases := []m.PostmortemAction{
		{ProposalID: "p", TargetVersion: "1"},
		{ProposalID: "p", Target: &m.WorkTarget{Kind: "query", StoreID: "other", ProjectID: f.project, ID: "candidate"}, TargetVersion: "1"},
		{ProposalID: "p", Target: &m.WorkTarget{Kind: "check", StoreID: "firestore", ProjectID: f.project, ID: "candidate", Folder: "forbidden"}, TargetVersion: "1"},
		{ProposalID: "p", Target: &m.WorkTarget{Kind: "watch", StoreID: "firestore", ProjectID: f.project, ID: "candidate"}, TargetVersion: "1"},
		{ProposalID: "missing", Target: &target, TargetVersion: "1"},
		{ProposalID: "p", Target: &target, TargetVersion: "1"},
	}
	for i, r := range cases {
		err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return s.reuseInTx(ctx, &workUnit{tx: tx}, d.Work.Item, "actor", r, &m.PostmortemReport{Draft: m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{{ID: "p", Kind: "query", State: "proposed"}}}})
		})
		if err != ErrDetectiveInvalid {
			t.Fatalf("case%d: %v", i, err)
		}
	}
}

func TestPostmortemNestedDependencyRemapUsesSavedNativeIDs(t *testing.T) {
	target := &m.WorkTarget{Kind: "check", ID: "saved-check", StoreID: "firestore", ProjectID: "project"}
	prerequisite := m.PostmortemRecommendation{ID: "dep", Revision: 2, State: "approved", Target: target, TargetVersion: "7"}
	proposal := m.PostmortemRecommendation{Kind: "check", DTO: json.RawMessage(`{"id":"new","steps":[{"id":"nested","kind":"check","checkId":"embedded-check"},{"id":"query","kind":"query","queryId":"shipping/q","validators":[{"id":"nested-validator","kind":"check","checkId":"embedded-check"}]}]}`), Dependencies: []m.PostmortemDependency{{ProposalID: "dep", Revision: 2, NativeID: "embedded-check"}}}
	mapped, err := remapPostmortemProposal(proposal, []m.PostmortemRecommendation{prerequisite})
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Steps []struct {
			CheckID    string `json:"checkId"`
			Validators []struct {
				CheckID string `json:"checkId"`
			} `json:"validators"`
		} `json:"steps"`
	}
	if json.Unmarshal(mapped.DTO, &result) != nil || result.Steps[0].CheckID != "saved-check" || result.Steps[1].Validators[0].CheckID != "saved-check" {
		t.Fatalf("nested references not remapped: %s", mapped.DTO)
	}
	proposal.Kind = "unsupported"
	if _, err = remapPostmortemProposal(proposal, []m.PostmortemRecommendation{prerequisite}); err != ErrDetectiveInvalid {
		t.Fatalf("unsupported dependent kind: %v", err)
	}
}

func TestPostmortemWatchBacklinksRequireConfiguredNativeAdmission(t *testing.T) {
	f, _, _, _ := nativePostmortemFixture(t)
	f.s.ConfigureWatchArtifacts(nil)
	if _, err := f.s.WatchArtifactLinks(f.ctx, "actor", f.space, f.project, "demo", "watch"); err != ErrDetectiveUnavailable {
		t.Fatalf("unconfigured admission: %v", err)
	}
	f.s.watchArtifact = func(context.Context, dal.ReadTransaction, string, string, string, string, string) error {
		return ErrDetectiveUnauthorized
	}
	if _, err := f.s.WatchArtifactLinks(f.ctx, "actor", f.space, f.project, "", "watch"); err != ErrDetectiveInvalid {
		t.Fatalf("missing environment: %v", err)
	}
	if _, err := f.s.WatchArtifactLinks(f.ctx, "outsider", f.space, f.project, "demo", "watch"); err == nil {
		t.Fatal("outsider read backlinks")
	}
	if _, err := f.s.WatchArtifactLinks(f.ctx, "actor", f.space, f.project, "demo", "watch"); err != ErrDetectiveUnauthorized {
		t.Fatalf("native denial ignored: %v", err)
	}
}

func TestPostmortemNativeQueryOverlayRejectsMalformedAndMissingAuthority(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	native := s.Promote.(*NativePostmortemPromoter)
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, e := native.Detective.detectiveExecutionAccess(ctx, tx, "actor", f.space, f.project)
		if e != nil {
			return e
		}
		o := postmortemOverlay{detectiveCatalogReader: detectiveCatalogReader{tx: tx, space: f.space, project: f.project}, access: access, detective: native.Detective}
		if _, e = o.QueryExists(ctx, "../bad"); e == nil {
			t.Fatal("unsafe source identity accepted")
		}
		if _, e = o.QueryExists(ctx, "missing/query"); e == nil {
			t.Fatal("missing source admitted")
		}
		var q datatug.QueryDefWithFolderPath
		if e = json.Unmarshal(proposals[0].DTO, &q); e != nil {
			return e
		}
		o.queries = map[string]datatug.QueryDefWithFolderPath{"candidate": q}
		o.detective = nil
		if ok, e := o.QueryExists(ctx, "candidate"); ok || e == nil {
			t.Fatal("source admitted without native authority")
		}
		o.environment = "demo"
		if ok, _ := o.QueryExists(ctx, "candidate"); ok {
			t.Fatal("environment bypassed missing authority")
		}
		q.Text = "DELETE FROM requests"
		o.queries["candidate"] = q
		if _, e := o.QueryExists(ctx, "candidate"); e != ErrDetectiveInvalid {
			t.Fatalf("unsafe SQL: %v", e)
		}
		for i := range proposals {
			proposals[i].Revision = 1
			proposals[i].State = "proposed"
		}
		if e := (&PostmortemService{}).validateOverlay(ctx, tx, "actor", d.Work.Item, m.PostmortemDraft{Recommendations: proposals}); e != ErrDetectiveUnavailable {
			t.Fatalf("missing overlay service: %v", e)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPostmortemIncidentEvidenceKeepsOnlySameProjectRetainedRunReferences(t *testing.T) {
	f, s, d, _ := nativePostmortemFixture(t)
	source := d.Work.Item
	source.Incident = &m.WorkIncident{LegacyRef: &incidents.IncidentRef{IncidentID: "incident-evidence"}}
	source.Case = nil
	source.ID = "incident-source"
	incident := incidents.Incident{AssetRefs: []incidents.ArtifactRef{
		{Kind: incidents.RefCheckRun, CheckRun: &incidents.CheckRunRef{StoreID: "firestore", ProjectID: f.project, RunID: "missing-run"}},
		{Kind: incidents.RefCheckRun, CheckRun: &incidents.CheckRunRef{StoreID: "firestore", ProjectID: f.project, RunID: "missing-run"}},
		{Kind: incidents.RefCheckRun, CheckRun: &incidents.CheckRunRef{StoreID: "firestore", ProjectID: "forbidden-project", RunID: "foreign-run"}},
	}}
	workBoundsPut(t, f, m.DetectiveIncidentRecordsCollection, "incident-evidence", incident)
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		evidence, e := s.retainedEvidence(ctx, tx, "actor", source)
		if e != nil {
			return e
		}
		if len(evidence) != 1 || evidence[0].ID != "run-missing-run" || evidence[0].Availability != "unavailable" {
			t.Fatalf("unsafe or duplicate evidence: %+v", evidence)
		}
		source.Incident.LegacyRef.IncidentID = "deleted-incident"
		if _, e = s.retainedEvidence(ctx, tx, "actor", source); e == nil {
			t.Fatal("missing incident record silently accepted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPostmortemNativeWatchSaveRechecksActorAndPinnedCheck(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	native := s.Promote.(*NativePostmortemPromoter)
	if _, _, err := native.Save(f.ctx, "outsider", d.Work.Item, proposals[2], "outsider-watch"); err == nil {
		t.Fatal("unadmitted actor saved Watch")
	}
	var definition map[string]any
	if err := json.Unmarshal(proposals[2].DTO, &definition); err != nil {
		t.Fatal(err)
	}
	definition["checkId"] = "missing-check"
	raw, _ := json.Marshal(definition)
	proposal := proposals[2]
	proposal.DTO = raw
	if _, _, err := native.Save(f.ctx, "actor", d.Work.Item, proposal, "missing-check-watch"); err == nil {
		t.Fatal("Watch saved without current native Check")
	}
}

func TestPostmortemReuseRequiresCurrentNativeVersionAndService(t *testing.T) {
	f, s, d := nativePromotedPostmortem(t)
	for i, p := range d.Report.Draft.Recommendations {
		err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return s.reuseInTx(ctx, &workUnit{tx: tx}, d.Work.Item, "actor", m.PostmortemAction{ProposalID: p.ID, Target: p.Target, TargetVersion: "stale-version"}, &d.Report)
		})
		if err != ErrDetectiveConflict {
			t.Fatalf("stale target%d: %v", i, err)
		}
	}
	p := d.Report.Draft.Recommendations[0]
	disconnected := *s
	disconnected.Promote = nil
	disconnected.Detective = nil
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return disconnected.reuseInTx(ctx, &workUnit{tx: tx}, d.Work.Item, "actor", m.PostmortemAction{ProposalID: p.ID, Target: p.Target, TargetVersion: p.TargetVersion}, &d.Report)
	})
	if err != ErrDetectiveUnavailable {
		t.Fatalf("native authority disconnected: %v", err)
	}
	d.Report.Draft.Recommendations = []m.PostmortemRecommendation{{ID: "unsupported", Kind: "unknown", State: "approved"}}
	err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return s.reuseInTx(ctx, &workUnit{tx: tx}, d.Work.Item, "actor", m.PostmortemAction{ProposalID: "unsupported", Target: &m.WorkTarget{Kind: "unknown", StoreID: "firestore", ProjectID: f.project, ID: "target"}, TargetVersion: "1"}, &d.Report)
	})
	if err != ErrDetectiveInvalid {
		t.Fatalf("unsupported native target: %v", err)
	}
}

func TestPostmortemOverlayEnforcesUniqueNativeIDsAndWatchGraphPins(t *testing.T) {
	f, s, d, base := nativePostmortemFixture(t)
	for i := range base {
		base[i].Revision = 1
		base[i].State = "proposed"
	}
	var definition watch.Definition
	if err := json.Unmarshal(base[2].DTO, &definition); err != nil {
		t.Fatal(err)
	}
	makeWatch := func(change func(*watch.Definition)) m.PostmortemRecommendation {
		v := definition
		change(&v)
		p := base[2]
		p.Dependencies = nil
		p.DTO, _ = json.Marshal(v)
		return p
	}
	cases := []struct {
		name      string
		proposals []m.PostmortemRecommendation
	}{
		{"duplicate-query", []m.PostmortemRecommendation{base[0], base[0]}},
		{"duplicate-check", []m.PostmortemRecommendation{base[1], base[1]}},
		{"foreign-watch-scope", []m.PostmortemRecommendation{makeWatch(func(v *watch.Definition) { v.Namespace = "foreign-space" })}},
		{"missing-watch-check", []m.PostmortemRecommendation{makeWatch(func(v *watch.Definition) { v.CheckID = "missing-check" })}},
		{"stale-watch-pin", []m.PostmortemRecommendation{makeWatch(func(v *watch.Definition) { v.CheckID = "watch-authority"; v.CheckVersion = "999" })}},
		{"invalid-watch-inputs", []m.PostmortemRecommendation{makeWatch(func(v *watch.Definition) { v.CheckID = "watch-authority"; v.Inputs = nil })}},
		{"invalid-native-query", []m.PostmortemRecommendation{{ID: "bad", Kind: "query", DTO: json.RawMessage(`{`), Revision: 1, State: "proposed"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				return s.validateOverlay(ctx, tx, "actor", d.Work.Item, m.PostmortemDraft{Recommendations: tc.proposals})
			})
			if err == nil {
				t.Fatal("invalid overlay admitted")
			}
		})
	}
	rejected := base[0]
	rejected.State = "rejected"
	rejected.DTO = json.RawMessage(`{`)
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return s.validateOverlay(ctx, tx, "actor", d.Work.Item, m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{rejected}})
	})
	if err != nil {
		t.Fatalf("rejected proposal blocked unrelated graph: %v", err)
	}
}

func TestPostmortemRetainedSourceAdmissionChecksExecutedDependencyGraph(t *testing.T) {
	f, s, d, _ := nativePostmortemFixture(t)
	native := s.nativeDetective()
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, e := native.detectiveExecutionAccess(ctx, tx, "actor", f.space, f.project)
		if e != nil {
			return e
		}
		check, e := postmortemRead[detective.Check](ctx, tx, f.space, f.project, m.DetectiveChecksCollection, "watch-authority")
		if e != nil {
			return e
		}
		dependency := check
		dependency.ID = "snapshot-dependency"
		root := check
		root.Steps = []detective.Step{{ID: "nested", Kind: "check", CheckID: dependency.ID, Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}}}
		run := detective.CheckRun{CheckID: root.ID, Definition: root, Environment: "demo", Dependencies: []detective.Check{dependency}}
		if !postmortemRunSourceAllowed(ctx, tx, native, access, d.Work.Item, run) {
			t.Fatal("authorized retained dependency graph was rejected")
		}
		run.CheckID = "deleted-check"
		run.Definition.ID = "deleted-check"
		if postmortemRunSourceAllowed(ctx, tx, native, access, d.Work.Item, run) {
			t.Fatal("deleted current Check admitted historical snapshot")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPostmortemCatalogOverlayRejectsCorruptedNativeQueryAndRevokedReader(t *testing.T) {
	f, s, d, _ := nativePostmortemFixture(t)
	native := s.nativeDetective()
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, e := native.detectiveExecutionAccess(ctx, tx, "actor", f.space, f.project)
		if e != nil {
			return e
		}
		check, e := postmortemRead[detective.Check](ctx, tx, f.space, f.project, m.DetectiveChecksCollection, "watch-authority")
		if e != nil {
			return e
		}
		resolver := postmortemOverlay{detectiveCatalogReader: detectiveCatalogReader{tx: sharedQueryReadFaultTx{ReadTransaction: tx, corruptRead: true}, space: f.space, project: f.project}, access: access, detective: native}
		if ok, e := resolver.QueryExists(ctx, check.Steps[0].QueryID); ok || e != ErrDetectiveInvalid {
			t.Fatalf("corrupted native Query revision admitted: ok=%v error=%v", ok, e)
		}
		if _, e := s.retainedEvidence(ctx, tx, "outsider", d.Work.Item); e == nil {
			t.Fatal("revoked reader obtained retained evidence")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPostmortemWatchCoordinatorConfigurationFailsClosed(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	native := s.Promote.(*NativePostmortemPromoter)
	native.Watch.limits.MinIntervalSeconds = 4
	if _, _, err := native.Save(f.ctx, "actor", d.Work.Item, proposals[2], "bad-coordinator-config"); err == nil {
		t.Fatal("native Watch saved with invalid coordinator configuration")
	}
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := native.Watch.readWorkWatch(ctx, tx, "actor", WatchCloudScope{SpaceID: f.space, ProjectID: f.project, Environment: "demo"}, "any-watch")
		return e
	})
	if err == nil {
		t.Fatal("native Watch read accepted invalid coordinator configuration")
	}
}

func TestPostmortemWatchPromotionAdmitsPaidIdentityWithoutActivation(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	native := s.Promote.(*NativePostmortemPromoter)
	identity := native.Watch.identity
	native.Watch.identity = func(ctx context.Context, tx dal.ReadTransaction, actor string) (watch.RecipientAuthority, error) {
		current, err := identity(ctx, tx, actor)
		current.Paid = true
		return current, err
	}
	var definition watch.Definition
	if err := json.Unmarshal(proposals[2].DTO, &definition); err != nil {
		t.Fatal(err)
	}
	definition.ID = "paid-reviewed-watch"
	definition.CheckID = "watch-authority"
	proposal := proposals[2]
	proposal.DTO, _ = json.Marshal(definition)
	target, version, err := native.Save(f.ctx, "actor", d.Work.Item, proposal, "paid-watch-save")
	if err != nil {
		t.Fatal(err)
	}
	err = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		saved, e := s.readReusedWatch(ctx, tx, "actor", d.Work.Item, target, version)
		if e != nil {
			return e
		}
		if saved.Enabled || saved.Lifecycle != "paused" {
			t.Fatal("paid identity bypassed explicit activation")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
