package models4datatug

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func workReviewClock() time.Time { return time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC) }
func workReviewDraft(kind string) WorkDraft {
	d := WorkDraft{Type: kind, Title: "Investigate delayed shipment", Priority: "high", OwnerID: "lead", AssigneeIDs: []string{"developer", "operator"}, PrimaryAssigneeID: "developer"}
	if kind == "incident" {
		d.Severity, d.Environment = "major", "production"
	}
	return d
}

func TestWorkDraftAssignmentsAndTypeBoundaries(t *testing.T) {
	for _, kind := range []string{"incident", "case", "task"} {
		t.Run(kind, func(t *testing.T) {
			if err := workReviewDraft(kind).Validate(); err != nil {
				t.Fatalf("valid %s draft: %v", kind, err)
			}
		})
	}
	cases := []struct {
		name string
		edit func(*WorkDraft)
	}{
		{"duplicate executors", func(d *WorkDraft) { d.AssigneeIDs = []string{"developer", "developer"} }},
		{"missing primary", func(d *WorkDraft) { d.PrimaryAssigneeID = "" }},
		{"primary outside assignment", func(d *WorkDraft) { d.PrimaryAssigneeID = "outsider" }},
		{"primary without assignees", func(d *WorkDraft) { d.AssigneeIDs = nil }},
		{"invalid assignee identifier", func(d *WorkDraft) { d.AssigneeIDs[0] = "other/project"; d.PrimaryAssigneeID = "other/project" }},
		{"invalid owner identifier", func(d *WorkDraft) { d.OwnerID = "lead\n" }},
		{"whitespace title", func(d *WorkDraft) { d.Title = " \n\t" }},
		{"title too long", func(d *WorkDraft) { d.Title = strings.Repeat("界", 257) }},
		{"description too large", func(d *WorkDraft) { d.Description = strings.Repeat("a", 16<<10+1) }},
		{"unknown priority", func(d *WorkDraft) { d.Priority = "P0" }},
		{"artefact is not work", func(d *WorkDraft) { d.Type = "watch" }},
		{"postmortem is not enabled", func(d *WorkDraft) { d.Type = "postmortem" }},
		{"incident extension on task", func(d *WorkDraft) { d.Severity = "major" }},
		{"incident impact on task", func(d *WorkDraft) { d.Impact = "All orders" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := workReviewDraft("task")
			c.edit(&d)
			if !errors.Is(d.Validate(), ErrInvalidWork) {
				t.Fatal("invalid draft accepted")
			}
		})
	}
	d := workReviewDraft("task")
	d.Title = strings.Repeat("界", 256)
	if err := d.Validate(); err != nil {
		t.Fatalf("256 Unicode characters should be accepted: %v", err)
	}
	d.AssigneeIDs, d.PrimaryAssigneeID = nil, ""
	if err := d.Validate(); err != nil {
		t.Fatalf("explicitly unassigned draft shape should be valid: %v", err)
	}
	d = workReviewDraft("incident")
	d.Environment = ""
	if err := d.Validate(); err == nil {
		t.Fatal("incident without environment accepted")
	}
	d = workReviewDraft("incident")
	d.Severity = "catastrophic"
	if err := d.Validate(); err == nil {
		t.Fatal("unknown incident severity accepted")
	}
}

func TestWorkOverdueUsesDeadlineAndTypeLifecycle(t *testing.T) {
	now := workReviewClock()
	before, after := now.Add(-time.Nanosecond), now.Add(time.Nanosecond)
	cases := []struct {
		name, kind, status, staleLifecycle string
		due                                *time.Time
		want                               bool
	}{
		{"no deadline", "task", "open", "open", nil, false},
		{"deadline equal now", "task", "open", "open", &now, false},
		{"deadline just passed", "task", "open", "open", &before, true},
		{"deadline future", "task", "open", "open", &after, false},
		{"blocked task", "task", "blocked", "active", &before, true},
		{"done task", "task", "done", "open", &before, false},
		{"cancelled task", "task", "cancelled", "active", &before, false},
		{"closed case", "case", "closed", "active", &before, false},
		{"archived case", "case", "archived", "active", &before, false},
		{"resolved incident", "incident", "resolved", "active", &before, false},
		{"watching incident", "incident", "watching", "done", &before, true},
		{"unknown type", "query", "open", "open", &before, false},
		{"unknown type status", "case", "open", "open", &before, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := WorkItem{Type: c.kind, Status: c.status, Lifecycle: c.staleLifecycle, DueAt: c.due}
			if got := w.Overdue(now); got != c.want {
				t.Fatalf("overdue = %v; want %v", got, c.want)
			}
		})
	}
}

func TestWorkTaskClosureAndReopenRetainDomainIntegrity(t *testing.T) {
	now := workReviewClock()
	w := WorkItem{Type: "task", Status: "open", Lifecycle: "open", Criteria: "Confirm remediation with the existing check"}
	before := w
	if err := w.Transition("done", "Fixed", "", "developer", true, now); !errors.Is(err, ErrWorkTransition) {
		t.Fatal("open task skipped in-progress")
	}
	if !reflect.DeepEqual(w, before) {
		t.Fatal("invalid transition changed item")
	}
	if err := w.Transition("in-progress", "Started", "", "developer", false, now); err != nil {
		t.Fatal(err)
	}
	before = w
	if err := w.Transition("done", "Checked", "", "developer", false, now); !errors.Is(err, ErrWorkTransition) {
		t.Fatal("completion bypassed criteria")
	}
	if !reflect.DeepEqual(w, before) {
		t.Fatal("failed criteria changed item")
	}
	local := now.In(time.FixedZone("UTC+2", 2*60*60))
	if err := w.Transition("done", "  Check passed  ", "", "developer", true, local); err != nil {
		t.Fatal(err)
	}
	if w.Status != "done" || w.Lifecycle != "done" || w.Closure == nil || w.Closure.Summary != "Check passed" || w.Closure.ActorID != "developer" || !w.Closure.At.Equal(now) || w.Closure.At.Location() != time.UTC {
		t.Fatalf("incorrect closure: %+v", w)
	}
	if err := w.Transition("open", "Regression found", "", "lead", false, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if w.Closure != nil || w.Lifecycle != "open" {
		t.Fatalf("reopened task retained active closure: %+v", w)
	}
}

func TestWorkCaseCloseArchiveRestore(t *testing.T) {
	now := workReviewClock()
	w := WorkItem{Type: "case", Status: "active", Lifecycle: "active", Case: &WorkCase{LegacyCaseID: "original-case", ScenarioIDs: []string{"shipment"}}}
	extension := *w.Case
	if err := w.Transition("closed", " ", "", "investigator", false, now); !errors.Is(err, ErrWorkTransition) {
		t.Fatal("case closed without findings/reason")
	}
	for _, status := range []string{"closed", "archived", "active"} {
		if err := w.Transition(status, "Evidence reviewed", "", "investigator", false, now); err != nil {
			t.Fatalf("transition to %s: %v", status, err)
		}
	}
	if w.Closure != nil || w.Lifecycle != "active" || !reflect.DeepEqual(*w.Case, extension) {
		t.Fatalf("restore lost specialised references or retained closure: %+v", w)
	}
}

func TestWorkIncidentOutcomeSurvivesWatchingAndReopen(t *testing.T) {
	now := workReviewClock()
	w := WorkItem{Type: "incident", Status: "recovering", Lifecycle: "active", Incident: &WorkIncident{Severity: "major", Environment: "production"}}
	if err := w.Transition("resolved", "Shipment recovered", "", "lead", true, now); !errors.Is(err, ErrWorkTransition) {
		t.Fatal("incident resolved without outcome")
	}
	if err := w.Transition("resolved", "Shipment recovered", "resolved", "lead", true, now); err != nil {
		t.Fatal(err)
	}
	if w.Closure == nil || w.Closure.Outcome != "resolved" || w.Incident.ResolvedAt == nil || !w.Incident.ResolvedAt.Equal(now) {
		t.Fatalf("resolution metadata missing: %+v", w)
	}
	if err := w.Transition("watching", "Observe recovery", "resolved", "lead", true, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Watching must retain the resolution/outcome. In the current model Closure is
	// its only durable location; if outcome moves to WorkIncident, update this
	// assertion to that public field instead of dropping the preservation check.
	if w.Closure == nil || w.Closure.Outcome != "resolved" {
		t.Fatal("watching discarded the outcome required by its own lifecycle")
	}
	if err := w.Transition("closed", "Recovery stable", "resolved", "lead", true, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := w.Transition("investigating", "Delay recurred", "", "lead", false, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if w.Closure != nil || w.Incident.ResolvedAt != nil || w.Lifecycle != "active" {
		t.Fatalf("reopen retained current resolution: %+v", w)
	}
}

func TestWorkTransitionRejectsForeignOutcomeAndInvalidClock(t *testing.T) {
	for _, kind := range []string{"case", "task"} {
		t.Run(kind+" outcome", func(t *testing.T) {
			status, target := "active", "closed"
			if kind == "task" {
				status, target = "in-progress", "done"
			}
			w := WorkItem{Type: kind, Status: status, Lifecycle: "active"}
			if !errors.Is(w.Transition(target, "Completed", "false-alarm", "developer", true, workReviewClock()), ErrWorkTransition) {
				t.Fatal("Incident outcome accepted for another type")
			}
		})
	}
	w := WorkItem{Type: "case", Status: "active", Lifecycle: "active"}
	if !errors.Is(w.Transition("closed", "Completed", "", "developer", true, time.Time{}), ErrWorkTransition) {
		t.Fatal("zero time accepted into durable closure")
	}
}

func TestWorkRelationshipIdentitySymmetryAndDirection(t *testing.T) {
	for _, relation := range []string{"related", "duplicates"} {
		forward := WorkLinkID("a", relation, WorkTarget{Kind: "work", ID: "b"})
		reverse := WorkLinkID("b", relation, WorkTarget{Kind: "work", ID: "a"})
		if forward != reverse {
			t.Fatalf("%s has duplicate reverse identity", relation)
		}
	}
	for _, relation := range []string{"parent", "blocks"} {
		if WorkLinkID("a", relation, WorkTarget{Kind: "work", ID: "b"}) == WorkLinkID("b", relation, WorkTarget{Kind: "work", ID: "a"}) {
			t.Fatalf("%s lost direction", relation)
		}
	}
	target := WorkTarget{Kind: "query", ID: "inspect", StoreID: "firestore", ProjectID: "project", Folder: "orders", Environment: "production"}
	base := WorkLinkID("a", "reference", target)
	variants := []WorkTarget{target, target, target, target, target}
	variants[0].Folder = "shipments"
	variants[1].Environment = "staging"
	variants[2].ProjectID = "other"
	variants[3].StoreID = "github.com"
	variants[4].Kind = "check"
	for _, variant := range variants {
		if WorkLinkID("a", "reference", variant) == base {
			t.Fatalf("artefact identity lost scope: %+v", variant)
		}
	}
	if WorkLinkID("a", "related", WorkTarget{Kind: "work", ID: "b"}) == WorkLinkID("a", "duplicates", WorkTarget{Kind: "work", ID: "b"}) {
		t.Fatal("link types collided")
	}
}

func TestWorkParticipantsAndTransitionCatalogIsolation(t *testing.T) {
	if (WorkItem{}).Participant("") {
		t.Fatal("empty actor is a participant of an uninitialized item")
	}
	w := WorkItem{OwnerID: "lead", AssigneeIDs: []string{"investigator", "operator"}}
	if !w.Participant("lead") || !w.Participant("operator") || w.Participant("outsider") {
		t.Fatal("ownership and execution responsibility mixed")
	}
	allowed := WorkTransitions("case", "active")
	allowed[0] = "forged"
	if reflect.DeepEqual(allowed, WorkTransitions("case", "active")) {
		t.Fatal("caller mutated global transition policy")
	}
	if len(WorkTransitions("watch", "active")) != 0 || WorkLifecycle("postmortem", "active") != "" {
		t.Fatal("artefacts or future type acquired work lifecycle")
	}
}
