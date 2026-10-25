package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

func TestWorkRelatedTitlesFollowCanonicalEditsAndProjectAuthority(t *testing.T) {
	f := newWorkTestFixture(t)
	parent := f.create("incident")
	child := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "case", Title: "Investigate shipment allocation", Priority: "normal"}})
	want := m.WorkRelatedItem{ID: child.Item.ID, Type: "case", Title: child.Item.Title}
	if got := f.get(parent.Item.ID).RelatedItems; len(got) != 1 || got[0] != want {
		t.Fatalf("parent child display: %+v", got)
	}
	if got := child.RelatedItems; len(got) != 1 || got[0].ID != parent.Item.ID || got[0].Title != parent.Item.Title {
		t.Fatalf("child parent display: %+v", got)
	}
	child = f.action(m.WorkAction{Action: "edit", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, Draft: &m.WorkDraft{Type: "case", Title: "Carrier assignment missing", Priority: "high", OwnerID: child.Item.OwnerID, AssigneeIDs: child.Item.AssigneeIDs, PrimaryAssigneeID: child.Item.PrimaryAssigneeID}})
	f.action(m.WorkAction{Action: "link", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, Relation: "related", Target: &m.WorkTarget{Kind: "work", ID: parent.Item.ID}})
	if got := f.get(parent.Item.ID).RelatedItems; len(got) != 1 || got[0].Title != child.Item.Title {
		t.Fatalf("duplicate/stale display metadata: %+v", got)
	}
	denied, err := f.s.Get(f.ctx, "outsider", f.space, f.project, parent.Item.ID)
	if !errors.Is(err, ErrSharedProjectUnauthorized) || len(denied.RelatedItems) != 0 {
		t.Fatal("related title leaked outside project", denied.RelatedItems, err)
	}
	corrupt := child.Item
	corrupt.ProjectID = "foreign-project"
	corrupt.Version = 1 // Keep envelope version valid to isolate the scope check.
	workBoundsPut(t, f, m.WorkItemsCollection, child.Item.ID, corrupt)
	if _, err = f.s.Get(f.ctx, "actor", f.space, f.project, parent.Item.ID); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal("foreign scoped projection accepted", err)
	}
}

func TestWorkRelatedDisplayMissingCorruptAndBoundedRelationships(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task").Item
	edge := m.WorkLink{SourceID: "current", Target: m.WorkTarget{Kind: "work", ID: item.ID}}
	read := func(links []m.WorkLink) (out []m.WorkRelatedItem, err error) {
		err = f.s.project.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			out, err = workRelatedItems(ctx, tx, f.space, f.project, "current", links)
			return err
		})
		return
	}
	links := []m.WorkLink{
		edge, edge,
		{SourceID: "current", Target: m.WorkTarget{Kind: "work", ID: "missing"}},
		{SourceID: "current", Target: m.WorkTarget{Kind: "work", ID: "current"}},
		{SourceID: "current", Target: m.WorkTarget{Kind: "check", ID: "check"}},
		{Deleted: true, SourceID: "current", Target: m.WorkTarget{Kind: "work", ID: "deleted"}},
	}
	if got, err := read(links); err != nil || len(got) != 1 || got[0].ID != item.ID {
		t.Fatal("duplicate or unavailable target display", got, err)
	}
	for _, target := range []m.WorkTarget{
		{Kind: "work", ID: item.ID, ProjectID: "foreign"},
		{Kind: "work", ID: item.ID, StoreID: "git"},
	} {
		if _, err := read([]m.WorkLink{{SourceID: "current", Target: target}}); !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatal("foreign target accepted", err)
		}
	}
	if _, err := read([]m.WorkLink{{SourceID: "unrelated", Target: edge.Target}}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal("unrelated edge accepted", err)
	}
	for _, invalid := range []m.WorkLink{
		{SourceID: "current", Target: m.WorkTarget{Kind: "work", ID: "../foreign"}},
		{SourceID: "../foreign", Target: m.WorkTarget{Kind: "work", ID: "current"}},
	} {
		if _, err := read([]m.WorkLink{invalid}); !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatal("malformed persisted endpoint accepted", err)
		}
	}
	if _, err := read(make([]m.WorkLink, 201)); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatal("unbounded display projection", err)
	}
	fault := &workIOFault{target: 1}
	f.inject(fault)
	if _, err := read([]m.WorkLink{edge}); err == nil || !fault.triggered {
		t.Fatal("display read failure swallowed", err)
	}
}
