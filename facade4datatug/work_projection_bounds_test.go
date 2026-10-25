package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

func TestWorkCaseIncidentProjectionRejectsCorruptIndexesAndIgnoresUnrelatedEdges(t *testing.T) {
	for _, mode := range []string{"malformed", "deleted", "artifact", "blocks", "wrong-source"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkTestFixture(t)
			c := f.create("case").Item
			link := m.WorkLink{ID: "restored-edge", SourceID: c.ID, Relation: "related", Target: m.WorkTarget{Kind: "work", ID: "missing"}, CreatedBy: "actor", CreatedAt: sharedTestTime}
			switch mode {
			case "deleted":
				link.Deleted = true
			case "artifact":
				link.Target.Kind = "check"
			case "blocks":
				link.Relation = "blocks"
			case "wrong-source":
				link.SourceID = "foreign"
			}
			raw, _ := json.Marshal(link)
			if mode == "malformed" {
				raw = json.RawMessage(`"not-a-link"`)
			}
			r, d := m.NewDetectiveDocumentRecord(f.space, f.project, m.WorkLinksCollection, link.ID)
			if e := prepareDetectiveDocument(d, f.space, f.project, m.WorkLinksCollection, link.ID, 1, json.RawMessage(raw), sharedTestTime, time.Time{}); e != nil {
				t.Fatal(e)
			}
			// Model a restored stale index; normal writes omit deleted/unrelated subjects.
			d.WorkSubjects = []string{c.ID}
			if e := workBoundsSet(f, r); e != nil {
				t.Fatal(e)
			}
			e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				refs, e := workCaseIncidentRefs(ctx, tx, c, nil)
				if e == nil && len(refs) != 0 {
					t.Fatal("unrelated incident materialized", refs)
				}
				return e
			})
			if mode == "malformed" || mode == "wrong-source" {
				if !errors.Is(e, ErrDetectiveUnavailable) {
					t.Fatal("corrupt index accepted", e)
				}
			} else if e != nil {
				t.Fatal("unrelated edge treated as incident", e)
			}
		})
	}
}

type workOutcomeReadFailure struct {
	dal.ReadwriteTransaction
	eventID string
	failure error
}

func (tx workOutcomeReadFailure) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == m.DetectiveIncidentEventsCollection && r.Key().ID == tx.eventID {
		return tx.failure
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
