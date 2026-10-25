package models4datatug

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestWorkDraftDeadlineAndPayloadBoundaries(t *testing.T) {
	for _, year := range []int{2000, 9999} {
		d := workReviewDraft("task")
		at := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
		d.DueAt = &at
		if err := d.Validate(); err != nil {
			t.Fatal(year, err)
		}
	}
	for _, at := range []time.Time{{}, time.Date(1999, 12, 31, 23, 59, 59, 0, time.UTC), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)} {
		d := workReviewDraft("task")
		d.DueAt = &at
		if !errors.Is(d.Validate(), ErrInvalidWork) {
			t.Fatalf("unsafe deadline accepted: %v", at)
		}
	}
	for _, tc := range []struct {
		name string
		edit func(*WorkDraft)
	}{
		{"criteria", func(d *WorkDraft) { d.Criteria = strings.Repeat("a", (16<<10)+1) }},
		{"impact", func(d *WorkDraft) { d.Impact = strings.Repeat("a", 4097) }},
		{"capacity", func(d *WorkDraft) {
			d.AssigneeIDs = nil
			for i := 0; i < 21; i++ {
				d.AssigneeIDs = append(d.AssigneeIDs, fmt.Sprint("user", i))
			}
			d.PrimaryAssigneeID = "user0"
		}},
		{"actor length", func(d *WorkDraft) { d.OwnerID = strings.Repeat("a", 129) }},
		{"nul", func(d *WorkDraft) { d.OwnerID = "actor\x00" }},
		{"backslash", func(d *WorkDraft) { d.OwnerID = "other\\actor" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := workReviewDraft("incident")
			tc.edit(&d)
			if !errors.Is(d.Validate(), ErrInvalidWork) {
				t.Fatal("invalid boundary accepted")
			}
		})
	}
	d := workReviewDraft("incident")
	d.Criteria = strings.Repeat("a", 16<<10)
	d.Description = d.Criteria
	d.Impact = strings.Repeat("a", 4096)
	d.OwnerID = strings.Repeat("a", 128)
	d.AssigneeIDs = nil
	for i := 0; i < 20; i++ {
		d.AssigneeIDs = append(d.AssigneeIDs, fmt.Sprint("user", i))
	}
	d.PrimaryAssigneeID = "user0"
	if err := d.Validate(); err != nil {
		t.Fatal("exact limits rejected", err)
	}
}
func TestWorkTransitionInvalidInputIsAtomic(t *testing.T) {
	for _, tc := range []struct{ summary, actor string }{{strings.Repeat("x", 4097), "lead"}, {"Completed", ""}, {"Completed", "../other"}, {"Completed", " lead"}} {
		w := WorkItem{Type: "case", Status: "active", Lifecycle: "active"}
		before := w
		if !errors.Is(w.Transition("closed", tc.summary, "", tc.actor, true, workReviewClock()), ErrWorkTransition) || !reflect.DeepEqual(w, before) {
			t.Fatal("invalid transition changed record")
		}
	}
	w := WorkItem{Type: "incident", Status: "watching", Lifecycle: "active", Closure: &WorkClosure{Outcome: "resolved"}, Incident: &WorkIncident{ResolvedAt: func() *time.Time { v := workReviewClock(); return &v }()}}
	if err := w.Transition("investigating", "New failure", "", "lead", false, workReviewClock()); err != nil || w.Closure != nil || w.Incident.ResolvedAt != nil {
		t.Fatalf("watching reopen retained obsolete proof metadata: %+v %v", w, err)
	}
}

func TestWorkActiveIncidentTransitionCannotClaimResolutionOutcome(t *testing.T) {
	for _, from := range []string{"open", "closed", "watching"} {
		w := WorkItem{Type: "incident", Status: from, Lifecycle: WorkLifecycle("incident", from)}
		before := w
		if err := w.Transition("investigating", "Investigate new evidence", "resolved", "lead", false, workReviewClock()); !errors.Is(err, ErrWorkTransition) || !reflect.DeepEqual(w, before) {
			t.Fatal("active transition accepted misleading outcome", from, err)
		}
		if err := w.Transition("investigating", "Investigate new evidence", "", "lead", false, workReviewClock()); err != nil {
			t.Fatal("valid active transition rejected", from, err)
		}
	}
}
