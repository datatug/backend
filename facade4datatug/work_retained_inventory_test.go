package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func retainedWorkRead(f *workTestFixture, budget projectUsageReadBudget) (retainedWorkInventory, error) {
	var out retainedWorkInventory
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		out, err = readRetainedWorkInventory(ctx, tx, datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.space, Project: f.project}, &budget)
		return err
	})
	return out, err
}

func TestRetainedWorkInventoryKeepsInactiveSourcesFromRealWriters(t *testing.T) {
	f := newWorkTestFixture(t)
	a, b := f.create("task"), f.create("task")
	a = f.action(m.WorkAction{Action: "link", ItemID: a.Item.ID, ExpectedVersion: a.Item.Version, Relation: "related", Target: &m.WorkTarget{Kind: "work", ID: b.Item.ID}})
	link := a.Links[0]
	a = f.action(m.WorkAction{Action: "unlink", ItemID: a.Item.ID, ExpectedVersion: a.Item.Version, LinkID: link.ID})
	a = f.put(a.Item, "context-entry")
	source, target := f.context(a.Item.ID), f.context(b.Item.ID)
	a = f.action(m.WorkAction{Action: "propose-context", ItemID: a.Item.ID, ExpectedVersion: a.Item.Version, TargetItemID: b.Item.ID, TargetVersion: b.Item.Version, SourceSessionVersion: source.Session.Version, TargetSessionVersion: target.Session.Version, Selection: contextSelection(source)})
	proposal := a.Proposals[0]
	f.action(m.WorkAction{Action: "cancel-context", ItemID: a.Item.ID, ExpectedVersion: a.Item.Version, ProposalID: proposal.ID})
	out, err := retainedWorkRead(f, projectUsageReadBudget{Documents: 1000, Bytes: 16 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 2 || !out.Links[link.ID].Deleted || out.Proposals[proposal.ID].State != "cancelled" || len(out.Receipts) == 0 || len(out.Activity[a.Item.ID]) < 5 {
		t.Fatalf("retained source missing: %+v", out)
	}
	for _, limit := range []projectUsageReadBudget{{Documents: 1, Bytes: 16 << 20}, {Documents: 1000, Bytes: 1}} {
		if partial, err := retainedWorkRead(f, limit); !errors.Is(err, datatug.ErrProjectUsageIncomplete) || !reflect.DeepEqual(partial, retainedWorkInventory{}) {
			t.Fatal("limit returned partial source material", err)
		}
	}
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	f.ctx = ctx
	if partial, err := retainedWorkRead(f, projectUsageReadBudget{Documents: 1000, Bytes: 16 << 20}); !errors.Is(err, context.Canceled) || !reflect.DeepEqual(partial, retainedWorkInventory{}) {
		t.Fatal("cancellation returned inventory", err)
	}
}

func TestRetainedWorkInventoryRejectsCorruptMetadataAndOrphanActivity(t *testing.T) {
	for _, mode := range []string{"metadata", "payload", "orphan activity"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkTestFixture(t)
			item := f.create("task").Item
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				if mode == "orphan activity" {
					u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
					if err := u.putActivity(ctx, m.WorkActivity{ID: "orphan-event", ItemID: "absent-item", Version: 1, ActorID: "actor", Action: "created", At: dal.NormalizeTime(sharedTestTime)}); err != nil {
						return err
					}
					return u.flush(ctx)
				}
				r, d, err := readDetectiveDocument(ctx, tx, f.space, f.project, m.WorkItemsCollection, item.ID)
				if err != nil {
					return err
				}
				if mode == "metadata" {
					d.WorkSubjects = []string{"unexplained-reference"}
				} else {
					var body map[string]any
					_ = json.Unmarshal(d.Payload, &body)
					body["futureReference"] = "unknown"
					d.Payload, _ = json.Marshal(body)
				}
				return tx.Set(ctx, r)
			})
			if err != nil {
				t.Fatal(err)
			}
			if partial, err := retainedWorkRead(f, projectUsageReadBudget{Documents: 1000, Bytes: 16 << 20}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) || !reflect.DeepEqual(partial, retainedWorkInventory{}) {
				t.Fatal("corrupt source accepted", err)
			}
		})
	}
}

func TestRetainedWorkActivityForeignSchemaIsChargedBeforeSkip(t *testing.T) {
	f := newWorkTestFixture(t)
	raw := map[string]any{"unrelated": []any{math.NaN(), "foreign"}}
	row := record.NewRecordWithData(record.NewKeyWithParentAndID(record.NewKeyWithID("other", "product"), m.WorkActivityCollection, "foreign"), &raw)
	reader := &mockInventoryReader{rows: []record.Record{row}}
	tx := favoriteInventoryReaderTx{reader: reader}
	budget := projectUsageReadBudget{Documents: 10, Bytes: 10000}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.space, Project: f.project}
	out, err := readRetainedWorkCollection(f.ctx, tx, scope, m.WorkActivityCollection, &budget)
	if err != nil || len(out) != 0 || budget.Documents != 9 || budget.Bytes == 10000 {
		t.Fatal("foreign row decoded or uncharged", err)
	}
}

func TestRetainedWorkReaderDiscardsReadCloseAndPhysicalIdentityFailures(t *testing.T) {
	f := newWorkTestFixture(t)
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.space, Project: f.project}
	boom := errors.New("source read failed")
	for _, reader := range []*mockInventoryReader{{nextErr: boom}, {closeErr: boom}} {
		budget := projectUsageReadBudget{Documents: 10, Bytes: 10000}
		out, err := readRetainedWorkCollection(f.ctx, favoriteInventoryReaderTx{reader: reader}, scope, m.WorkItemsCollection, &budget)
		if !errors.Is(err, boom) || out != nil {
			t.Fatal("reader failure returned source material", err)
		}
	}
	// CollectionPath alone omits document IDs; an equally shaped foreign parent
	// must not be accepted for a direct collection query.
	foreign := m.NewDetectiveDocumentKey(f.space, "other-project", m.WorkItemsCollection, "item")
	raw := map[string]any{}
	row := record.NewRecordWithData(foreign, &raw)
	budget := projectUsageReadBudget{Documents: 10, Bytes: 10000}
	out, err := readRetainedWorkCollection(f.ctx, favoriteInventoryReaderTx{reader: &mockInventoryReader{rows: []record.Record{row}}}, scope, m.WorkItemsCollection, &budget)
	if !errors.Is(err, datatug.ErrProjectUsageIncomplete) || out != nil {
		t.Fatal("foreign physical project accepted", err)
	}
}

func TestRetainedWorkInventoryPreservesAdmittedExternalWatchEvidence(t *testing.T) {
	f, _ := newWorkWatchFixture(t)
	created, err := f.s.WatchAction(f.ctx, "actor", watchCreate(f, "incident", "retained-watch-source"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := retainedWorkRead(f, projectUsageReadBudget{Documents: 1000, Bytes: 16 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.WatchEvidence) != 1 {
		t.Fatal("retained Watch evidence absent")
	}
	for _, evidence := range out.WatchEvidence {
		if evidence.ItemID != created.Item.ID || evidence.Event.Namespace != "native" || evidence.Event.Project != "project" || evidence.Event.CheckID != "native-check" || evidence.Event.CheckRunRef != "native-run-1" {
			t.Fatal("native Watch selector rebound to operational Work scope")
		}
	}
}

// Activity written before persisted instants were normalised keeps a
// sub-microsecond At in its payload while storage holds UpdatedAt at storage
// precision; the inventory must still accept it.
func TestRetainedWorkInventoryAcceptsLegacySubMicrosecondActivity(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task").Item
	legacy := dal.NormalizeTime(sharedTestTime).Add(321 * time.Nanosecond)
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		id := fmt.Sprintf("%020d", int64(math.MaxInt64)-item.Version)
		d := new(m.DetectiveDocument)
		r := record.NewRecordWithData(record.NewKeyWithParentAndID(workActivityParent(f.space, f.project, item.ID), m.WorkActivityCollection, id), d)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		var body map[string]any
		if err := json.Unmarshal(d.Payload, &body); err != nil {
			return err
		}
		body["at"] = legacy.Format(time.RFC3339Nano)
		d.Payload, _ = json.Marshal(body)
		d.UpdatedAt = legacy
		return tx.Set(ctx, r)
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := retainedWorkRead(f, projectUsageReadBudget{Documents: 1000, Bytes: 16 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Activity[item.ID]) != 1 || !out.Activity[item.ID][0].At.Equal(legacy) {
		t.Fatalf("legacy activity missing: %+v", out.Activity[item.ID])
	}
}
