package facade4datatug

import (
	"errors"
	m "github.com/datatug/backend/models4datatug"
	"testing"
)

func TestPostmortemCanonicalRevisionApprovalAndConflict(t *testing.T) {
	f := newWorkTestFixture(t)
	parent := f.create("case")
	parent = f.action(m.WorkAction{Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "closed", Summary: "Investigation completed; cause remains unknown"})
	created := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Postmortem", Priority: "normal"}})
	s := &PostmortemService{Work: f.s}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: created.Item.ID, ExpectedVersion: created.Item.Version, OperationID: "save-draft", Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown", EvidenceIDs: []string{}}}, Recommendations: []m.PostmortemRecommendation{}}}
	saved, e := s.Action(f.ctx, "actor", r)
	if e != nil {
		t.Fatal(e)
	}
	if len(saved.Work.Capabilities.Transitions) != 0 {
		t.Fatal("generic Work transitions advertised for report lifecycle")
	}
	if saved.Report.Revision != 1 || saved.Work.Item.Type != "postmortem" {
		t.Fatalf("bad canonical detail %+v", saved)
	}
	replay, e := s.Action(f.ctx, "actor", r)
	if e != nil || replay.Work.Item.Version != saved.Work.Item.Version {
		t.Fatalf("replay %+v %v", replay, e)
	}
	r.OperationID = "stale"
	if _, e = s.Action(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatalf("stale accepted %v", e)
	}
	r.Draft = nil
	r.ExpectedVersion = saved.Work.Item.Version
	r.OperationID = "submit"
	r.Action = "submit"
	submitted, e := s.Action(f.ctx, "actor", r)
	if e != nil {
		t.Fatal(e)
	}
	r.ExpectedVersion = submitted.Work.Item.Version
	r.OperationID = "approve"
	r.Action = "approve"
	approved, e := s.Action(f.ctx, "actor", r)
	if e != nil {
		t.Fatal(e)
	}
	if approved.Work.Item.Status != "approved" || approved.Work.Item.Postmortem.ApprovedRevision != 1 {
		t.Fatal("approval missing")
	}
	history, e := s.Revisions(f.ctx, "actor", f.space, f.project, created.Item.ID)
	if e != nil || len(history) != 1 || history[0].ApprovedBy != "" {
		t.Fatalf("immutable revision changed: %+v %v", history, e)
	}
}
func TestPostmortemCannotManufactureEvidenceOrApproval(t *testing.T) {
	draft := m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Database caused it", Classification: "fact", EvidenceIDs: []string{"fake"}}}}
	if validatePostmortemDraft(draft, nil, false) == nil {
		t.Fatal("fabricated evidence accepted")
	}
	draft.Sections[0].EvidenceIDs = nil
	if validatePostmortemDraft(draft, nil, false) == nil {
		t.Fatal("uncited fact accepted")
	}
	p := m.PostmortemRecommendation{ID: "p1", Kind: "query", State: "approved", DTO: []byte(`{}`)}
	if preservePostmortemDecisions(m.PostmortemDraft{}, m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{p}}) == nil {
		t.Fatal("client approval accepted")
	}
}
func TestPostmortemUnavailableProjectScopeDoesNotMasqueradeAsServerFailure(t *testing.T) {
	f, s, d := postmortemFixture(t)
	if _, e := s.Get(f.ctx, "actor", f.space, "other", d.Work.Item.ID); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatalf("missing scope should deny access, got %v", e)
	}
	if _, e := s.Get(f.ctx, "outsider", f.space, f.project, d.Work.Item.ID); !errors.Is(e, ErrSharedProjectUnauthorized) && !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatalf("nonmember scope should deny access, got %v", e)
	}
}
