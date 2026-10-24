package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"testing"
)

func TestPostmortemReportActionsRejectInvalidLifecycleAndProposalReview(t *testing.T) {
	cases := []struct {
		name   string
		action m.PostmortemAction
		setup  func(*m.WorkItem, *m.PostmortemReport)
	}{
		{"save-without-draft", m.PostmortemAction{Action: "save"}, nil},
		{"save-forged-fact", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Classification: "fact", Text: "Unproven cause", EvidenceIDs: []string{"forged-source"}}}}}, nil},
		{"closed-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{}}, func(w *m.WorkItem, _ *m.PostmortemReport) { w.Status = "closed" }},
		{"missing-candidate", m.PostmortemAction{Action: "apply-generation", CandidateID: "absent"}, nil},
		{"submit-review-twice", m.PostmortemAction{Action: "submit"}, func(w *m.WorkItem, _ *m.PostmortemReport) { w.Status = "in-review" }},
		{"approve-before-submit", m.PostmortemAction{Action: "approve"}, nil},
		{"close-before-approval", m.PostmortemAction{Action: "close"}, nil},
		{"close-with-unaccepted-criteria", m.PostmortemAction{Action: "close"}, func(w *m.WorkItem, _ *m.PostmortemReport) {
			w.Status = "approved"
			w.Postmortem.ApprovedRevision = 1
			w.Criteria = "Review closure criteria"
		}},
		{"unconfigured-native-approval", m.PostmortemAction{Action: "proposal-decision", ProposalID: "p", Decision: "approved"}, func(_ *m.WorkItem, r *m.PostmortemReport) {
			q := shippingSQLDefinition("SELECT a.assignment_id AS n FROM requests r JOIN attempts t ON t.request_id=r.request_id JOIN assignments a ON a.attempt_id=t.attempt_id WHERE r.order_id=@order_id")
			r.Draft.Recommendations[0].DTO, _ = json.Marshal(q)
		}},
		{"reopen-open-report", m.PostmortemAction{Action: "reopen"}, nil},
		{"closed-proposal-review", m.PostmortemAction{Action: "proposal-decision", ProposalID: "p", Decision: "approved"}, func(w *m.WorkItem, _ *m.PostmortemReport) { w.Status = "closed" }},
		{"proposal-missing", m.PostmortemAction{Action: "proposal-decision", ProposalID: "absent", Decision: "approved"}, nil},
		{"adjust-without-dto", m.PostmortemAction{Action: "adjust-proposal", ProposalID: "p"}, nil},
		{"adjust-wrong-id", m.PostmortemAction{Action: "adjust-proposal", ProposalID: "p", Proposal: &m.PostmortemRecommendation{ID: "other"}}, nil},
		{"invalid-decision", m.PostmortemAction{Action: "proposal-decision", ProposalID: "p", Decision: "execute"}, nil},
		{"malformed-approval", m.PostmortemAction{Action: "proposal-decision", ProposalID: "p", Decision: "approved"}, nil},
		{"decision-capacity", m.PostmortemAction{Action: "proposal-decision", ProposalID: "p", Decision: "ignored"}, func(_ *m.WorkItem, r *m.PostmortemReport) {
			r.Draft.Recommendations[0].Decisions = make([]m.PostmortemDecision, 100)
		}},
		{"reuse-without-target", m.PostmortemAction{Action: "reuse", ProposalID: "p"}, nil},
		{"invalid-publication", m.PostmortemAction{Action: "publish"}, nil},
		{"unknown-action", m.PostmortemAction{Action: "unknown"}, nil},
		{"cancel-missing-intent", m.PostmortemAction{Action: "cancel-promotion"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, s, d := postmortemFixture(t)
			d = postmortemCommand(t, f, s, d, "review-guards-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}}})
			w, report := d.Work.Item, d.Report
			report.Draft.Recommendations = []m.PostmortemRecommendation{{ID: "p", Kind: "query", Revision: 1, State: "proposed"}}
			if tc.setup != nil {
				tc.setup(&w, &report)
			}
			r := tc.action
			r.SpaceID = f.space
			r.ProjectID = f.project
			r.ItemID = w.ID
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				_, e := s.mutateReport(ctx, &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}, "actor", &w, &report, r, "")
				return e
			})
			if err == nil {
				t.Fatal("invalid report action admitted")
			}
			persisted, e := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
			if e != nil || persisted.Work.Item.Version != d.Work.Item.Version || persisted.Report.Digest != d.Report.Digest {
				t.Fatal("rejected action changed persisted report")
			}
		})
	}
}

func TestPostmortemManualSaveReviewAndApprovalRecoverInterruptedTransactions(t *testing.T) {
	for _, stage := range []string{"save", "submit", "approve", "apply-generation"} {
		t.Run(stage, func(t *testing.T) {
			observed := 0
			for boundary := 0; boundary <= observed; boundary++ {
				f, s, d := postmortemFixture(t)
				draft := &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}}
				if stage != "save" && stage != "apply-generation" {
					d = postmortemCommand(t, f, s, d, "action-fault-save", m.PostmortemAction{Action: "save", Draft: draft})
				}
				if stage == "approve" {
					d = postmortemCommand(t, f, s, d, "action-fault-submit", m.PostmortemAction{Action: "submit"})
				}
				r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "action-fault", Action: stage}
				if stage == "save" {
					r.Draft = draft
				}
				if stage == "apply-generation" {
					candidate, err := s.Generate(f.ctx, "actor", m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "candidate-for-apply-fault", Action: "generate"}, &postmortemTestAI{draft: *draft})
					if err != nil {
						t.Fatal(err)
					}
					r.CandidateID = candidate.ID
				}
				fault := &workIOFault{target: boundary}
				f.inject(fault)
				_, first := s.Action(f.ctx, "actor", r)
				if boundary == 0 {
					observed = fault.count
					if first != nil {
						t.Fatal(first)
					}
				}
				f.s.project.db = f.db
				recovered, err := s.Action(f.ctx, "actor", r)
				if err != nil {
					t.Fatalf("%s boundary%d first=%v recovery=%v", stage, boundary, first, err)
				}
				if recovered.Work.Item.Version != d.Work.Item.Version+1 {
					t.Fatalf("%s boundary%d duplicated or lost version", stage, boundary)
				}
				if boundary > 0 && !fault.triggered {
					t.Fatalf("boundary%d never exercised", boundary)
				}
			}
		})
	}
}

func TestPostmortemActionEnvelopeAndUnavailableAuthorityCannotMutate(t *testing.T) {
	f, s, d := postmortemFixture(t)
	valid := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "guard", Action: "save", Draft: &m.PostmortemDraft{}}
	for _, service := range []*PostmortemService{nil, {}} {
		if _, err := service.Action(f.ctx, "actor", valid); err != ErrDetectiveUnavailable {
			t.Fatalf("missing authority: %v", err)
		}
	}
	cases := []m.PostmortemAction{valid, valid, valid}
	cases[0].OperationID = "../unsafe"
	cases[1].ExpectedVersion = 0
	cases[2].Action = "submit"
	for _, r := range cases {
		if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveInvalid {
			t.Fatalf("invalid envelope: %v", err)
		}
	}
	if _, err := s.Action(f.ctx, "outsider", valid); err == nil {
		t.Fatal("outsider mutation admitted")
	}
}

func TestPostmortemReviewRequiresCurrentEvidenceAndNativeGraph(t *testing.T) {
	for _, action := range []string{"submit", "approve"} {
		for _, reason := range []string{"stale-evidence", "invalid-draft", "missing-native-authority"} {
			t.Run(action+"-"+reason, func(t *testing.T) {
				f, s, d := postmortemFixture(t)
				d = postmortemCommand(t, f, s, d, "review-base", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}}})
				w, report := d.Work.Item, d.Report
				if action == "approve" {
					w.Status = "in-review"
				}
				switch reason {
				case "stale-evidence":
					report.Evidence = nil
				case "invalid-draft":
					report.Draft.Sections[0].Classification = "proven-by-ai"
				case "missing-native-authority":
					q := shippingSQLDefinition("SELECT a.assignment_id AS n FROM requests r JOIN attempts t ON t.request_id=r.request_id JOIN assignments a ON a.attempt_id=t.attempt_id WHERE r.order_id=@order_id")
					raw, _ := json.Marshal(q)
					report.Draft.Recommendations = []m.PostmortemRecommendation{{ID: "native-query", Kind: "query", Revision: 1, State: "approved", DTO: raw}}
				}
				err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					_, e := s.mutateReport(ctx, &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}, "actor", &w, &report, m.PostmortemAction{Action: action}, "")
					return e
				})
				if err == nil {
					t.Fatal("unverifiable review admitted")
				}
				if reason == "stale-evidence" && err != ErrDetectiveConflict {
					t.Fatalf("expected stale evidence conflict: %v", err)
				}
				if reason == "missing-native-authority" && err != ErrDetectiveUnavailable {
					t.Fatalf("native graph was not checked: %v", err)
				}
			})
		}
	}
}

func TestPostmortemGenerationApplicationRequiresMatchingReportAndEvidence(t *testing.T) {
	for _, reason := range []string{"foreign-report", "stale-evidence"} {
		t.Run(reason, func(t *testing.T) {
			f, s, d := postmortemFixture(t)
			c := m.PostmortemCandidate{ID: "candidate-guard", WorkItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, InputDigest: "mismatched-evidence"}
			if reason == "foreign-report" {
				c.WorkItemID = "other-report"
			}
			workBoundsPut(t, f, m.PostmortemCandidatesCollection, c.ID, c)
			r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "apply-guard", Action: "apply-generation", CandidateID: c.ID}
			if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveConflict {
				t.Fatalf("candidate guard: %v", err)
			}
			current, err := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
			if err != nil || current.Work.Item.Version != d.Work.Item.Version {
				t.Fatal("invalid candidate changed current draft")
			}
		})
	}
}

func TestPostmortemInvalidAdjustedKindCannotReplaceCurrentRevision(t *testing.T) {
	f, s, d := postmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "adjust-base", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{{ID: "p", Kind: "query", DTO: json.RawMessage(`{}`)}}}})
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "invalid-adjust", Action: "adjust-proposal", ProposalID: "p", Proposal: &m.PostmortemRecommendation{ID: "p", Kind: "execute", DTO: json.RawMessage(`{}`)}}
	if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveInvalid {
		t.Fatalf("invalid adjusted native definition: %v", err)
	}
	current, err := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if err != nil || current.Report.Digest != d.Report.Digest || current.Work.Item.Version != d.Work.Item.Version {
		t.Fatal("invalid adjusted DTO committed")
	}
}

func TestPostmortemManualSaveCannotInjectServerOwnedApprovalAndTargets(t *testing.T) {
	for _, field := range []string{"state", "target", "target-version", "decisions"} {
		t.Run(field, func(t *testing.T) {
			f, s, d := postmortemFixture(t)
			p := m.PostmortemRecommendation{ID: "new-proposal", Kind: "query", DTO: json.RawMessage(`{}`)}
			switch field {
			case "state":
				p.State = "approved"
			case "target":
				p.Target = &m.WorkTarget{Kind: "query", ID: "unreviewed", StoreID: "firestore", ProjectID: f.project}
			case "target-version":
				p.TargetVersion = "forged-version"
			case "decisions":
				p.Decisions = []m.PostmortemDecision{{State: "approved", ActorID: "owner"}}
			}
			r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "spoof-approval", Action: "save", Draft: &m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{p}}}
			if _, err := s.Action(f.ctx, "actor", r); err != ErrDetectiveInvalid {
				t.Fatalf("server-owned field %s accepted: %v", field, err)
			}
			current, err := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
			if err != nil || current.Report.Revision != 0 || current.Work.Item.Version != d.Work.Item.Version {
				t.Fatal("spoofed approval changed report")
			}
		})
	}
}

func TestPostmortemActionReceiptRejectsChangedPayloadAndNonReport(t *testing.T) {
	f, s, d := postmortemFixture(t)
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "receipt-bound", Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Classification: "unknown", Text: "Unknown"}}}}
	accepted, err := s.Action(f.ctx, "actor", r)
	if err != nil {
		t.Fatal(err)
	}
	r.Draft.Sections[0].Text = "Changed intent"
	if _, err = s.Action(f.ctx, "actor", r); err != ErrDetectiveConflict {
		t.Fatalf("changed payload reused receipt: %v", err)
	}
	current, err := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if err != nil || current.Report.Digest != accepted.Report.Digest || current.Work.Item.Version != accepted.Work.Item.Version {
		t.Fatal("receipt conflict changed report")
	}
	other := f.create("case")
	r.ItemID = other.Item.ID
	r.ExpectedVersion = other.Item.Version
	r.OperationID = "case-is-not-report"
	if _, err = s.Action(f.ctx, "actor", r); err != ErrDetectiveInvalid {
		t.Fatalf("Case admitted report mutation: %v", err)
	}
}
