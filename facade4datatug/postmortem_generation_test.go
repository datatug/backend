package facade4datatug

import (
	"context"
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"github.com/strongo/aichat/ai"
	"iter"
	"testing"
)

type postmortemTestAI struct {
	calls int
	draft m.PostmortemDraft
	err   error
}

func (p *postmortemTestAI) Name() string { return "deterministic-test" }
func (p *postmortemTestAI) Stream(_ context.Context, r ai.ChatRequest) iter.Seq2[ai.Event, error] {
	return func(yield func(ai.Event, error) bool) {
		p.calls++
		if len(r.Tools) != 0 || r.ToolChoice != ai.ToolChoiceNone || len(r.ResponseSchema) == 0 {
			yield(ai.Event{}, ErrDetectiveInvalid)
			return
		}
		if p.err != nil {
			yield(ai.Event{}, p.err)
			return
		}
		raw, _ := json.Marshal(p.draft)
		yield(ai.Event{Type: ai.EventStructured, Structured: raw, Provider: p.Name(), Model: "fixture"}, nil)
	}
}
func TestPostmortemGenerationPreviewReplayAndExplicitApply(t *testing.T) {
	f, s, d := postmortemFixture(t)
	provider := &postmortemTestAI{draft: m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown; retained source does not prove cause", Classification: "unknown", EvidenceIDs: []string{}}}, Recommendations: []m.PostmortemRecommendation{}}}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "generation", Action: "generate"}
	candidate, e := s.Generate(f.ctx, "actor", r, provider)
	if e != nil {
		t.Fatal(e)
	}
	replay, e := s.Generate(f.ctx, "actor", r, provider)
	if e != nil || candidate.ID != replay.ID || provider.calls != 1 || candidate.Model != "fixture" {
		t.Fatalf("generation replay %+v %v calls=%d", replay, e, provider.calls)
	}
	before, e := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if e != nil || before.Report.Revision != 0 {
		t.Fatal("preview wrote report")
	}
	applied := postmortemCommand(t, f, s, d, "apply", m.PostmortemAction{Action: "apply-generation", CandidateID: candidate.ID})
	if applied.Report.Revision != 1 || applied.Report.Origin != "ai" {
		t.Fatal("explicit apply failed")
	}
}
func TestPostmortemGenerationRejectsCitationLaundering(t *testing.T) {
	f, s, d := postmortemFixture(t)
	ev, e := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if e != nil || len(ev) == 0 {
		t.Fatal(e)
	}
	provider := &postmortemTestAI{draft: m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "The database vendor deleted all orders", Classification: "fact", EvidenceIDs: []string{ev[0].ID}}}, Recommendations: []m.PostmortemRecommendation{}}}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "malicious"}
	if _, e = s.Generate(f.ctx, "actor", r, provider); e == nil {
		t.Fatal("valid ID laundered unsupported cause")
	}
	current, e := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if e != nil || current.Report.Revision != 0 {
		t.Fatal("rejected provider changed report")
	}
}
