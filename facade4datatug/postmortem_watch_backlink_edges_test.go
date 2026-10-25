package facade4datatug

import (
	"context"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"testing"
)

func TestPostmortemWatchBacklinksFailClosedOnCorruptAndMissingSources(t *testing.T) {
	for _, kind := range []string{"corrupt", "deleted", "wrong-environment", "missing-source"} {
		t.Run(kind, func(t *testing.T) {
			f := newWorkTestFixture(t)
			item := f.create("task")
			f.s.watchArtifact = func(context.Context, dal.ReadTransaction, string, string, string, string, string) error { return nil }
			target := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: "firestore", ProjectID: f.project, Environment: "demo"}
			subject := workArtifactSubject(target)
			link := m.WorkLink{ID: "bad-link", SourceID: item.Item.ID, Relation: "reference", Target: target}
			var payload any = link
			switch kind {
			case "corrupt":
				payload = "damaged backlink"
			case "deleted":
				link.Deleted = true
				payload = link
			case "wrong-environment":
				link.Target.Environment = "private"
				payload = link
			case "missing-source":
				link.SourceID = "missing-item"
				payload = link
			}
			workBoundsIndexedPayload(t, f, m.WorkLinksCollection, link.ID, subject, payload)
			if _, err := f.s.WatchArtifactLinks(f.ctx, "actor", f.space, f.project, "demo", "watch"); err == nil {
				t.Fatal("unsafe backlink admitted")
			}
		})
	}
}

func TestPostmortemWatchBacklinksBoundProviderResults(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task")
	f.s.watchArtifact = func(context.Context, dal.ReadTransaction, string, string, string, string, string) error { return nil }
	target := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: "firestore", ProjectID: f.project, Environment: "demo"}
	for i := 0; i < 201; i++ {
		id := fmt.Sprintf("link-%03d", i)
		workBoundsIndexedPayload(t, f, m.WorkLinksCollection, id, workArtifactSubject(target), m.WorkLink{ID: id, SourceID: item.Item.ID, Relation: "reference", Target: target})
	}
	if _, err := f.s.WatchArtifactLinks(f.ctx, "actor", f.space, f.project, "demo", "watch"); err != ErrDetectiveCapacity {
		t.Fatalf("provider overcapacity was silently truncated: %v", err)
	}
}
