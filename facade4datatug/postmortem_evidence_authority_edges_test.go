package facade4datatug

import (
	"context"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"strings"
	"testing"
)

func TestPostmortemEvidenceReadGuardsAndRelatedSourceDirection(t *testing.T) {
	for _, s := range []*PostmortemService{nil, {}} {
		if _, err := s.Evidence(context.Background(), "actor", "space", "project", "item"); err != ErrDetectiveUnavailable {
			t.Fatalf("unconfigured evidence: %v", err)
		}
	}
	f, s, d := postmortemFixture(t)
	if _, err := s.Evidence(f.ctx, "outsider", f.space, f.project, d.Work.Item.ID); err == nil {
		t.Fatal("outsider read evidence")
	}
	if _, err := s.Evidence(f.ctx, "actor", f.space, f.project, "absent"); err != ErrWorkNotFound {
		t.Fatalf("missing evidence report: %v", err)
	}
	task := f.create("task")
	if _, err := s.Evidence(f.ctx, "actor", f.space, f.project, task.Item.ID); err != ErrDetectiveInvalid {
		t.Fatalf("non-report evidence: %v", err)
	}
	related := f.create("case")
	f.action(m.WorkAction{Action: "link", ItemID: related.Item.ID, ExpectedVersion: related.Item.Version, Relation: "related", Target: &m.WorkTarget{Kind: "work", ID: d.Work.Item.ID}})
	f.action(m.WorkAction{Action: "link", ItemID: task.Item.ID, ExpectedVersion: task.Item.Version, Relation: "related", Target: &m.WorkTarget{Kind: "work", ID: d.Work.Item.ID}})
	evidence, err := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range evidence {
		if ev.SourceID == related.Item.ID {
			found = true
		}
		if ev.SourceID == task.Item.ID {
			t.Fatal("task became investigation evidence")
		}
	}
	if !found {
		t.Fatal("reverse related Case was omitted")
	}
}

func TestPostmortemEvidenceBoundsRestoredMetadataAndSourceBreadth(t *testing.T) {
	f, s, d := postmortemFixture(t)
	source := f.get(d.Work.Item.ParentID).Item
	source.Status = strings.Repeat("restored-status-", 200)
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if err := u.put(ctx, m.WorkItemsCollection, source.ID, source.Version, source); err != nil {
			return err
		}
		return u.flush(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	workBoundsPut(t, f, m.WorkActivityCollection, "restored-event", m.WorkActivity{ID: "restored-event", ItemID: source.ID, Version: source.Version + 1, ActorID: "actor", Action: "transition", Outcome: strings.Repeat("restored-outcome-", 200), At: sharedTestTime})
	evidence, err := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if err != nil {
		t.Fatal(err)
	}
	truncated := 0
	for _, ev := range evidence {
		if len(ev.Summary) > 1024 {
			t.Fatal("oversized restored metadata reached provider evidence")
		}
		if len(ev.Summary) == 1024 {
			truncated++
		}
	}
	if truncated != 2 {
		t.Fatalf("expected bounded metadata and activity, got%d", truncated)
	}
	for i := 0; i < 10; i++ {
		task := f.create("task")
		f.action(m.WorkAction{Action: "link", ItemID: task.Item.ID, ExpectedVersion: task.Item.Version, Relation: "related", Target: &m.WorkTarget{Kind: "work", ID: d.Work.Item.ID}})
	}
	if _, err = s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID); err != ErrDetectiveCapacity {
		t.Fatalf("source breadth exceeded: %v", err)
	}
}

func TestPostmortemEvidenceReadRecoversPersistenceInterruptions(t *testing.T) {
	observed := 0
	for boundary := 0; boundary <= observed; boundary++ {
		f, s, d := postmortemFixture(t)
		fault := &workIOFault{target: boundary}
		f.inject(fault)
		_, first := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
		if boundary == 0 {
			observed = fault.count
			if first != nil {
				t.Fatal(first)
			}
		}
		f.s.project.db = f.db
		evidence, err := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
		if err != nil || len(evidence) == 0 {
			t.Fatalf("boundary%d first=%v recovery=%v", boundary, first, err)
		}
		if boundary > 0 && !fault.triggered {
			t.Fatalf("boundary%d was not exercised", boundary)
		}
	}
}

func TestPostmortemEvidenceAcceptsExactly100AndRejects101(t *testing.T) {
	f, s, d := postmortemFixture(t)
	source := f.get(d.Work.Item.ParentID).Item
	for i := 0; i < 97; i++ {
		id := fmt.Sprintf("retained-transition-%d", i)
		workBoundsPut(t, f, m.WorkActivityCollection, id, m.WorkActivity{ID: id, ItemID: source.ID, Version: int64(100 + i), ActorID: "actor", Action: "transition", Outcome: "unresolved", At: sharedTestTime})
	}
	evidence, err := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if err != nil || len(evidence) != 100 {
		t.Fatalf("100 retained evidence boundary: count%d error%v", len(evidence), err)
	}
	workBoundsPut(t, f, m.WorkActivityCollection, "overflow-transition", m.WorkActivity{ID: "overflow-transition", ItemID: source.ID, Version: 1000, ActorID: "actor", Action: "transition", Outcome: "unresolved", At: sharedTestTime})
	if _, err = s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID); err != ErrDetectiveCapacity {
		t.Fatalf("101 retained evidence accepted: %v", err)
	}
}
