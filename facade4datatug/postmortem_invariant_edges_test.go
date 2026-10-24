package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func invariantDraft(t *testing.T, input m.PostmortemDraft) m.PostmortemDraft {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	var result m.PostmortemDraft
	if err = json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPostmortemInvariantFactsAndBounds(t *testing.T) {
	evidence := []m.PostmortemEvidence{{ID: "receipt", Summary: "Receipt presence passed; carrier acceptance remains unknown"}}
	base := m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "verification", Text: "Receipt presence passed", Classification: "fact", EvidenceIDs: []string{"receipt"}}}}
	if err := validatePostmortemDraft(base, evidence, true); err != nil {
		t.Fatalf("supported extractive fact rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		change func(*m.PostmortemDraft)
		want   error
	}{
		{"invented recovery", func(d *m.PostmortemDraft) { d.Sections[0].Text = "Carrier accepted booking" }, ErrDetectiveInvalid},
		{"uncited fact", func(d *m.PostmortemDraft) { d.Sections[0].EvidenceIDs = nil }, ErrDetectiveInvalid},
		{"unknown evidence", func(d *m.PostmortemDraft) {
			d.Sections[0].Classification = "hypothesis"
			d.Sections[0].EvidenceIDs = []string{"other-project"}
		}, ErrDetectiveInvalid},
		{"duplicate section", func(d *m.PostmortemDraft) { d.Sections = append(d.Sections, d.Sections[0]) }, ErrDetectiveInvalid},
		{"unsupported classification", func(d *m.PostmortemDraft) { d.Sections[0].Classification = "confirmed" }, ErrDetectiveInvalid},
		{"oversized text", func(d *m.PostmortemDraft) {
			d.Sections[0].Classification = "unknown"
			d.Sections[0].Text = strings.Repeat("x", (48<<10)+1)
		}, ErrDetectiveCapacity},
		{"too many sections", func(d *m.PostmortemDraft) { d.Sections = make([]m.PostmortemSection, 14) }, ErrDetectiveCapacity},
		{"too many proposals", func(d *m.PostmortemDraft) { d.Recommendations = make([]m.PostmortemRecommendation, 21) }, ErrDetectiveCapacity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := invariantDraft(t, base)
			tc.change(&d)
			if err := validatePostmortemDraft(d, evidence, true); !errors.Is(err, tc.want) {
				t.Fatalf("unsafe report admitted: %v", err)
			}
		})
	}
	if err := validatePostmortemDraft(base, make([]m.PostmortemEvidence, 101), true); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("evidence budget admitted: %v", err)
	}
}

func TestPostmortemInvariantProposalGraph(t *testing.T) {
	_, _, _, proposals := nativePostmortemFixture(t)
	for i := range proposals {
		proposals[i].Revision = 1
		proposals[i].State = "proposed"
	}
	base := m.PostmortemDraft{Recommendations: proposals}
	if err := validatePostmortemDraft(base, nil, true); err != nil {
		t.Fatalf("native dependency chain rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		change func(*m.PostmortemDraft)
		want   error
	}{
		{"invalid id", func(d *m.PostmortemDraft) { d.Recommendations[0].ID = "../foreign" }, ErrDetectiveInvalid},
		{"duplicate id", func(d *m.PostmortemDraft) { d.Recommendations = append(d.Recommendations, d.Recommendations[0]) }, ErrDetectiveInvalid},
		{"unsupported kind", func(d *m.PostmortemDraft) { d.Recommendations[0].Kind = "script" }, ErrDetectiveInvalid},
		{"unknown citation", func(d *m.PostmortemDraft) { d.Recommendations[0].EvidenceIDs = []string{"foreign"} }, ErrDetectiveInvalid},
		{"large rationale", func(d *m.PostmortemDraft) { d.Recommendations[0].Rationale = strings.Repeat("x", 2049) }, ErrDetectiveInvalid},
		{"large decision history", func(d *m.PostmortemDraft) { d.Recommendations[0].Decisions = make([]m.PostmortemDecision, 101) }, ErrDetectiveInvalid},
		{"invalid native definition", func(d *m.PostmortemDraft) { d.Recommendations[0].DTO = json.RawMessage(`{}`) }, ErrDetectiveInvalid},
		{"missing dependency", func(d *m.PostmortemDraft) { d.Recommendations[1].Dependencies[0].ProposalID = "missing" }, ErrDetectiveConflict},
		{"stale dependency", func(d *m.PostmortemDraft) { d.Recommendations[1].Dependencies[0].Revision = 2 }, ErrDetectiveConflict},
		{"dependency cycle", func(d *m.PostmortemDraft) {
			d.Recommendations[0].Dependencies = []m.PostmortemDependency{{ProposalID: proposals[2].ID, Revision: 1}}
		}, ErrDetectiveInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := invariantDraft(t, base)
			tc.change(&d)
			if err := validatePostmortemDraft(d, nil, true); !errors.Is(err, tc.want) {
				t.Fatalf("invalid proposal graph admitted: %v", err)
			}
		})
	}
	shared := invariantDraft(t, base)
	shared.Recommendations[2].Dependencies = append(shared.Recommendations[2].Dependencies, m.PostmortemDependency{ProposalID: proposals[0].ID, Revision: 1})
	if err := validatePostmortemDraft(shared, nil, true); err != nil {
		t.Fatalf("shared prerequisite rejected: %v", err)
	}
	for _, state := range []string{"ignored", "rejected"} {
		d := m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{{ID: "deferred", Kind: "query", State: state, DTO: json.RawMessage(`{}`)}}}
		if err := validatePostmortemDraft(d, nil, true); err != nil {
			t.Fatalf("%s draft incorrectly requires executable definition: %v", state, err)
		}
	}
	malformed := base
	malformed.Recommendations = []m.PostmortemRecommendation{{ID: "invalid", Kind: "query", DTO: json.RawMessage(`{`)}}
	if err := validatePostmortemDraft(malformed, nil, false); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("malformed draft JSON accepted: %v", err)
	}
	if err := validatePostmortemReadOnlyQuery(datatug.QueryDefWithFolderPath{}); err == nil {
		t.Fatal("unadmitted arbitrary query accepted")
	}
}

func TestPostmortemInvariantActionIntent(t *testing.T) {
	for _, action := range []string{"save", "submit", "approve", "close", "reopen", "cancel-promotion", "generate", "apply-generation", "proposal-decision", "adjust-proposal", "publish", "create-link", "revoke-link", "send-email", "promote", "reuse"} {
		if err := validatePostmortemAction(m.PostmortemAction{Action: action}); err != nil {
			t.Fatalf("known action %s rejected: %v", action, err)
		}
		if err := validatePostmortemAction(m.PostmortemAction{Action: action, EarlyDraft: true}); !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("cross-action authority admitted for %s: %v", action, err)
		}
	}
	if err := validatePostmortemAction(m.PostmortemAction{Action: "execute-script"}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unknown action accepted: %v", err)
	}
	malformed := m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{{DTO: json.RawMessage(`{`)}}}}
	if err := validatePostmortemAction(malformed); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unencodable intent admitted: %v", err)
	}
}

func TestPostmortemInvariantBindingsForNativeReferences(t *testing.T) {
	_, _, _, proposals := nativePostmortemFixture(t)
	for i := range proposals {
		proposals[i].Revision = 1
		proposals[i].State = "proposed"
	}
	base := m.PostmortemDraft{Recommendations: proposals}
	for _, tc := range []struct {
		name   string
		change func(*m.PostmortemDraft)
		want   bool
	}{
		{"selected leaf only", func(d *m.PostmortemDraft) { d.Recommendations[1].Dependencies = nil }, false},
		{"nested check requires pin", func(d *m.PostmortemDraft) {
			var c detective.Check
			_ = json.Unmarshal(d.Recommendations[1].DTO, &c)
			c.Steps[0].CheckID = "pm-check"
			c.Steps[0].QueryID = ""
			d.Recommendations[1].DTO, _ = json.Marshal(c)
		}, false},
		{"validator check requires pin", func(d *m.PostmortemDraft) {
			var c detective.Check
			_ = json.Unmarshal(d.Recommendations[1].DTO, &c)
			c.Steps[0].Validators = append(c.Steps[0].Validators, detective.Validator{CheckID: "pm-check"})
			d.Recommendations[1].DTO, _ = json.Marshal(c)
		}, false},
		{"malformed query remains editing draft", func(d *m.PostmortemDraft) { d.Recommendations[0].DTO = json.RawMessage(`{`) }, true},
		{"malformed check remains editing draft", func(d *m.PostmortemDraft) { d.Recommendations[1].DTO = json.RawMessage(`{`) }, true},
		{"malformed watch remains editing draft", func(d *m.PostmortemDraft) { d.Recommendations[2].DTO = json.RawMessage(`{`) }, true},
		{"ignored proposal excluded", func(d *m.PostmortemDraft) {
			d.Recommendations[1].State = "ignored"
			d.Recommendations[1].Dependencies = nil
		}, true},
		{"rejected proposal excluded", func(d *m.PostmortemDraft) {
			d.Recommendations[1].State = "rejected"
			d.Recommendations[1].Dependencies = nil
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := invariantDraft(t, base)
			tc.change(&d)
			err := validatePostmortemBindings(d)
			if (err == nil) != tc.want {
				t.Fatalf("binding admission wrong: %v", err)
			}
		})
	}
	d := invariantDraft(t, base)
	d.Recommendations[1].Dependencies = nil
	if err := validatePostmortemBindings(d, proposals[0].ID); err != nil {
		t.Fatalf("unselected incomplete draft blocked query: %v", err)
	}
}

func invariantStore(t *testing.T, f *workTestFixture, write func(context.Context, *workUnit) error) error {
	t.Helper()
	return f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if err := write(ctx, u); err != nil {
			return err
		}
		return u.flush(ctx)
	})
}

func TestPostmortemInvariantStoredRevisionIntegrity(t *testing.T) {
	f, _, _ := postmortemFixture(t)
	report := m.PostmortemReport{WorkItemID: "bounded-report", Revision: 1, Draft: m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{{ID: "proposal", Kind: "query", DTO: json.RawMessage(`{}`)}}}, Evidence: []m.PostmortemEvidence{{ID: "retained", Summary: "Safe retained summary"}}}
	report.Digest = postmortemReportDigest(report)
	if err := invariantStore(t, f, func(ctx context.Context, u *workUnit) error { return putPostmortemRevision(ctx, u, report) }); err != nil {
		t.Fatal(err)
	}
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		loaded, err := readPostmortemRevision(ctx, tx, f.space, f.project, postmortemID(report.WorkItemID, 1))
		if err != nil {
			return err
		}
		if loaded.Digest != report.Digest || len(loaded.Evidence) != 1 || len(loaded.Draft.Recommendations) != 1 {
			t.Fatal("split revision lost evidence or proposals")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		stored postmortemStoredRevision
		want   error
	}{
		{"oversized manifest", postmortemStoredRevision{ProposalIDs: make([]string, 21)}, ErrDetectiveCapacity},
		{"missing proposal", postmortemStoredRevision{ProposalIDs: []string{"missing-proposal"}}, ErrWorkNotFound},
		{"missing evidence", postmortemStoredRevision{EvidenceIDs: []string{"missing-evidence"}}, ErrWorkNotFound},
		{"checksum mismatch", postmortemStoredRevision{PostmortemReport: m.PostmortemReport{Digest: "forged", Draft: m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Manufactured"}}}}}, ErrDetectiveUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := invariantStore(t, f, func(ctx context.Context, u *workUnit) error {
				return u.put(ctx, m.PostmortemRevisionsCollection, "corrupt", 1, tc.stored)
			}); err != nil {
				t.Fatal(err)
			}
			err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				_, err := readPostmortemRevision(ctx, tx, f.space, f.project, "corrupt")
				return err
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("unreadable or corrupt revision admitted: %v", err)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		report m.PostmortemReport
	}{
		{"too many evidence", m.PostmortemReport{Evidence: make([]m.PostmortemEvidence, 101)}},
		{"oversized proposal", m.PostmortemReport{Draft: m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{{ID: "large", Rationale: strings.Repeat("x", 201<<10)}}}}},
		{"oversized report", m.PostmortemReport{Draft: m.PostmortemDraft{Sections: []m.PostmortemSection{{Text: strings.Repeat("x", 201<<10)}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := invariantStore(t, f, func(ctx context.Context, u *workUnit) error { return putPostmortemRevision(ctx, u, tc.report) })
			if !errors.Is(err, ErrDetectiveCapacity) {
				t.Fatalf("storage capacity bypassed: %v", err)
			}
		})
	}
}
