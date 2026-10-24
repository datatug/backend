package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"strings"
	"testing"
)

// These synthetic scoped persisted records test aggregate limits; they are not
// demo business evidence or provider execution receipts.
func TestPostmortemFourRunRichSourcesCannotCommitUnreadableRevision(t *testing.T) {
	f, s, d, _ := nativePostmortemFixture(t)
	sources := []m.WorkItem{f.get(d.Work.Item.ParentID).Item}
	for range 3 {
		c := f.create("case")
		c = f.action(m.WorkAction{Action: "transition", ItemID: c.Item.ID, ExpectedVersion: c.Item.Version, Status: "closed", Summary: "Capacity fixture"})
		sources = append(sources, c.Item)
		linked := f.action(m.WorkAction{Action: "link", ItemID: d.Work.Item.ID, ExpectedVersion: f.get(d.Work.Item.ID).Item.Version, Relation: "related", Target: &m.WorkTarget{Kind: "work", ID: c.Item.ID}})
		d.Work = linked
	}
	for i, source := range sources {
		var c detective.Case
		e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			return readDetectiveTyped(ctx, tx, f.space, f.project, m.DetectiveCasesCollection, source.Case.LegacyCaseID, &c)
		})
		if e != nil {
			t.Fatal(e)
		}
		for n := range 30 {
			id := fmt.Sprintf("capacity-%d-%d", i, n)
			c.RunRefs = append(c.RunRefs, id)
			workBoundsPut(t, f, m.DetectiveRunsCollection, id, detective.CheckRun{ID: id, Kind: "check", CheckID: "watch-authority", Definition: detective.Check{Version: 1}, CaseID: c.ID, Environment: "demo", ExecutionStatus: "completed", Outcome: "pass", Actor: "actor", StartedAt: sharedTestTime})
		}
		workBoundsPut(t, f, m.DetectiveCasesCollection, c.ID, c)
	}
	if _, e := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID); !errors.Is(e, ErrDetectiveCapacity) {
		t.Fatalf("aggregate capacity not enforced %v", e)
	}
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "oversized-evidence-save", Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}}}
	if _, e := s.Action(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveCapacity) {
		t.Fatalf("oversized save %v", e)
	}
	current, e := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if e != nil || current.Report.Revision != 0 || current.Work.Item.Version != d.Work.Item.Version {
		t.Fatalf("capacity failure corrupted report %+v %v", current.Report, e)
	}
}
func TestPostmortemEvidenceExplainsProjectedAndTruncatedHistories(t *testing.T) {
	f, s, d, _ := nativePostmortemFixture(t)
	source := f.get(d.Work.Item.ParentID).Item
	var c detective.Case
	e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return readDetectiveTyped(ctx, tx, f.space, f.project, m.DetectiveCasesCollection, source.Case.LegacyCaseID, &c)
	})
	if e != nil {
		t.Fatal(e)
	}
	for n := range 31 {
		c.RunRefs = append(c.RunRefs, fmt.Sprintf("missing-limited-run-%d", n))
	}
	workBoundsPut(t, f, m.DetectiveCasesCollection, c.ID, c)
	evidence, e := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	general, truncated := false, false
	for _, ev := range evidence {
		if ev.Kind == "limitation" && ev.Availability == "partial" {
			if strings.Contains(ev.Summary, "not complete histories") {
				general = true
			}
			if strings.Contains(ev.Summary, "Only 30") {
				truncated = true
			}
		}
	}
	if !general || !truncated || len(evidence) > 100 {
		t.Fatalf("missing visible limitations general=%v truncated=%v count=%d", general, truncated, len(evidence))
	}
}
