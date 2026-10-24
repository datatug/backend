package facade4datatug

import (
	"context"
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/detective"
	"testing"
)

func TestPostmortemRemappingRejectsUnpinnedOrMissingDependencies(t *testing.T) {
	target := m.WorkTarget{Kind: "query", ID: "existing", Folder: "folder", StoreID: "firestore", ProjectID: "p"}
	dependency := m.PostmortemRecommendation{ID: "q", Kind: "query", Revision: 2, State: "approved", Target: &target, TargetVersion: "q1"}
	check := detective.Check{ID: "c", Steps: []detective.Step{{ID: "s", Kind: "query", QueryID: "draft/q"}}}
	raw, _ := json.Marshal(check)
	chosen := m.PostmortemRecommendation{Kind: "check", DTO: raw, Dependencies: []m.PostmortemDependency{{NativeID: "draft/q", ProposalID: "q", Revision: 2}}}
	mapped, e := remapPostmortemProposal(chosen, []m.PostmortemRecommendation{dependency})
	if e != nil {
		t.Fatal(e)
	}
	var result detective.Check
	_ = json.Unmarshal(mapped.DTO, &result)
	if result.Steps[0].QueryID != "folder/existing" {
		t.Fatal("mapping not applied")
	}
	if _, e = remapPostmortemProposal(chosen, nil); e == nil {
		t.Fatal("missing dependency accepted")
	}
	chosen.Dependencies[0].NativeID = "different"
	if _, e = remapPostmortemProposal(chosen, []m.PostmortemRecommendation{dependency}); e == nil {
		t.Fatal("unrelated mapping accepted")
	}
	chosen.DTO = []byte(`{`)
	if _, e = remapPostmortemProposal(chosen, []m.PostmortemRecommendation{dependency}); e == nil {
		t.Fatal("invalid Check accepted")
	}
	definition := watch.Definition{CheckID: "draft-check"}
	raw, _ = json.Marshal(definition)
	chosen = m.PostmortemRecommendation{Kind: "watch", DTO: raw, Dependencies: []m.PostmortemDependency{{NativeID: "draft-check", ProposalID: "q", Revision: 2}}}
	dependency.Target = &m.WorkTarget{Kind: "check", ID: "saved-check"}
	dependency.TargetVersion = "3"
	mapped, e = remapPostmortemProposal(chosen, []m.PostmortemRecommendation{dependency})
	if e != nil {
		t.Fatal(e)
	}
	_ = json.Unmarshal(mapped.DTO, &definition)
	if definition.CheckID != "saved-check" || definition.CheckVersion != "3" {
		t.Fatal("Watch version not pinned")
	}
	chosen.DTO = []byte(`{`)
	if _, e = remapPostmortemProposal(chosen, []m.PostmortemRecommendation{dependency}); e == nil {
		t.Fatal("invalid Watch accepted")
	}
}
func TestPostmortemNativeUnavailableAndWatchIdentityScopes(t *testing.T) {
	var native *NativePostmortemPromoter
	if _, _, e := native.Save(context.Background(), "actor", m.WorkItem{}, m.PostmortemRecommendation{}, "op"); e == nil {
		t.Fatal("unbound native saver accepted")
	}
	f := newWorkTestFixture(t)
	if _, e := f.s.WatchArtifactLinks(f.ctx, "actor", f.space, f.project, "demo", "watch"); e == nil {
		t.Fatal("unbound Watch catalogue accepted")
	}
	f.s.ConfigureWatchArtifacts(nil)
	a := m.WorkTarget{Kind: "watch", ID: "same", Environment: "demo"}
	b := a
	b.Environment = "other"
	if workArtifactSubject(a) == workArtifactSubject(b) {
		t.Fatal("Watch environments collapsed")
	}
	a.Kind = "check"
	b.Kind = "check"
	if workArtifactSubject(a) != workArtifactSubject(b) {
		t.Fatal("Check environment became identity")
	}
}
