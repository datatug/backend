package facade4datatug

import (
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"testing"
)

func TestPostmortemNativeDTOValidation(t *testing.T) {
	query := shippingSQLDefinition("SELECT request_id AS n FROM requests WHERE order_id=@order_id")
	query.CreatedAt = ""
	raw, _ := json.Marshal(query)
	p := m.PostmortemRecommendation{ID: "query", Kind: "query", Revision: 1, State: "proposed", DTO: raw}
	if e := validatePostmortemNative(p); e != nil {
		t.Fatalf("unsaved native DTO rejected %v", e)
	}
	query.Text = "DELETE FROM requests"
	bad, _ := json.Marshal(query)
	for _, p := range []m.PostmortemRecommendation{{Kind: "query", DTO: bad}, {Kind: "query", DTO: []byte(`{"unknown":"secret"}`)}, {Kind: "check", DTO: []byte(`{}`)}, {Kind: "watch", DTO: []byte(`{"checkId":"x","checkVersion":"1"}`)}, {Kind: "watch", DTO: []byte(`{`)}, {Kind: "unknown", DTO: []byte(`{}`)}} {
		if validatePostmortemNative(p) == nil {
			t.Fatal("invalid executable accepted")
		}
	}
}
func TestPostmortemExecutionSemanticChangesInvalidateApproval(t *testing.T) {
	before := m.PostmortemRecommendation{ID: "p", Kind: "query", Revision: 3, State: "approved", DTO: []byte(`{}`), Target: &m.WorkTarget{Kind: "query", ID: "saved"}, SaveState: "saved"}
	after := before
	after.Kind = "watch"
	draft := m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{after}}
	if e := preservePostmortemDecisions(m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{before}}, draft); e != nil {
		t.Fatal(e)
	}
	if draft.Recommendations[0].State != "proposed" || draft.Recommendations[0].Target != nil || draft.Recommendations[0].Revision != 4 {
		t.Fatal("semantic edit retained approval")
	}
}
func TestPostmortemBindingsRequireExplicitPinnedDependencies(t *testing.T) {
	_, _, _, proposals := nativePostmortemFixture(t)
	for i := range proposals {
		proposals[i].Revision = 1
		proposals[i].State = "proposed"
	}
	draft := m.PostmortemDraft{Recommendations: proposals}
	if e := validatePostmortemBindings(draft); e != nil {
		t.Fatal(e)
	}
	draft.Recommendations[1].Dependencies = nil
	if validatePostmortemBindings(draft) == nil {
		t.Fatal("implicit query dependency admitted")
	}
}
func TestPostmortemOrdinarySaveCannotForgeCatalogVersionPins(t *testing.T) {
	before := m.PostmortemRecommendation{ID: "p", Kind: "query", Revision: 3, State: "approved", DTO: []byte(`{}`), Target: &m.WorkTarget{Kind: "query", ID: "saved"}, TargetVersion: "server-version", SaveState: "saved"}
	after := before
	after.TargetVersion = "forged-version"
	draft := m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{after}}
	if e := preservePostmortemDecisions(m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{before}}, draft); e != nil {
		t.Fatal(e)
	}
	if draft.Recommendations[0].TargetVersion != "server-version" {
		t.Fatal("client replaced server catalog version")
	}
	newDraft := m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{{ID: "new", Kind: "query", DTO: []byte(`{}`), TargetVersion: "forged-version"}}}
	if preservePostmortemDecisions(m.PostmortemDraft{}, newDraft) == nil {
		t.Fatal("new proposal forged saved version")
	}
}
