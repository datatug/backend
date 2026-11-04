package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestRetainedWorkInventoryRejectsTypedReferenceAndVersionCorruption(t *testing.T) {
	modes := []string{"item scope", "orphan parent", "link identity", "link relation", "work reference relation", "foreign artifact", "query folder", "check folder", "watch environment", "valid query reference", "valid check reference", "valid watch reference", "orphan link source", "orphan link target", "proposal state", "duplicate selection", "proposal future version", "receipt identity", "receipt digest", "receipt future version", "watch identity", "watch duplicate context", "watch orphan item", "activity identity", "activity future version"}
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			f := newWorkTestFixture(t)
			a, b := f.create("task").Item, f.create("task").Item
			if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
				collection, id, version := m.WorkItemsCollection, a.ID, a.Version
				var value any = a
				switch mode {
				case "item scope":
					a.ProjectID = "other"
					value = a
				case "orphan parent":
					a.ParentID = "missing"
					value = a
				case "link identity", "link relation", "work reference relation", "foreign artifact", "query folder", "check folder", "watch environment", "valid query reference", "valid check reference", "valid watch reference", "orphan link source", "orphan link target":
					v := m.WorkLink{SourceID: a.ID, Relation: "related", Target: m.WorkTarget{Kind: "work", ID: b.ID}, CreatedBy: "actor", CreatedAt: sharedTestTime}
					switch mode {
					case "link relation":
						v.Relation = "future"
					case "work reference relation":
						v.Relation = "reference"
					case "foreign artifact":
						v.Relation = "reference"
						v.Target = m.WorkTarget{Kind: "query", StoreID: m.GithubStoreID, ProjectID: f.project, Folder: "~", ID: "q"}
					case "query folder", "valid query reference":
						v.Relation = "reference"
						v.Target = m.WorkTarget{Kind: "query", StoreID: m.FirestoreStoreID, ProjectID: f.project, Folder: "~", ID: "q"}
						if mode == "query folder" {
							v.Target.Folder = "../outside"
						}
					case "check folder", "valid check reference":
						v.Relation = "reference"
						v.Target = m.WorkTarget{Kind: "check", StoreID: m.FirestoreStoreID, ProjectID: f.project, ID: "check"}
						if mode == "check folder" {
							v.Target.Folder = "folder"
						}
					case "watch environment", "valid watch reference":
						v.Relation = "reference"
						v.Target = m.WorkTarget{Kind: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project, ID: "watch", Environment: "demo"}
						if mode == "watch environment" {
							v.Target.Environment = "bad/environment"
						}
					case "orphan link source":
						v.SourceID = "missing"
					case "orphan link target":
						v.Target.ID = "missing"
					}
					v.ID = m.WorkLinkID(v.SourceID, v.Relation, v.Target)
					if mode == "link identity" {
						v.ID = "wrong-link-identity"
					}
					collection, id, version, value = m.WorkLinksCollection, v.ID, 1, v
				case "proposal state", "duplicate selection", "proposal future version":
					v := m.WorkProposal{ID: "boundary-proposal", SourceID: a.ID, TargetID: b.ID, SourceVersion: a.Version, TargetVersion: b.Version, SourceSessionVersion: 1, TargetSessionVersion: 1, Selection: []sessioncontext.EntryRef{{EntryID: "entry", RevisionID: "revision"}}, State: "proposed", ActorID: "actor", CreatedAt: sharedTestTime}
					if mode == "proposal state" {
						v.State = "future"
					}
					if mode == "duplicate selection" {
						v.Selection = append(v.Selection, v.Selection[0])
					}
					if mode == "proposal future version" {
						v.SourceVersion++
					}
					collection, id, version, value = "workProposals", v.ID, 1, v
				case "receipt identity", "receipt digest", "receipt future version":
					v := workReceipt{Actor: "actor", Operation: "boundary-receipt", Digest: watchHash("digest"), ItemID: a.ID, Version: a.Version}
					id = workHash([]string{v.Actor, v.Operation})
					if mode == "receipt identity" {
						v.Actor = "other"
					}
					if mode == "receipt digest" {
						v.Digest = "not-hex"
					}
					if mode == "receipt future version" {
						v.Version++
					}
					collection, version, value = m.WorkReceiptsCollection, 1, v
				case "watch identity", "watch duplicate context", "watch orphan item":
					v := m.WorkWatchEvidence{ID: "boundary-watch", ItemID: a.ID, WatchID: "watch", ContextEntryIDs: []string{"entry"}, Event: m.WorkWatchEvent{ID: "event", Namespace: "native", Project: "project", Environment: "demo", WatchID: "watch", RunID: "run", CheckID: "check"}}
					if mode == "watch identity" {
						v.Event.WatchID = "other"
					}
					if mode == "watch duplicate context" {
						v.ContextEntryIDs = append(v.ContextEntryIDs, "entry")
					}
					if mode == "watch orphan item" {
						v.ItemID = "missing"
					}
					collection, id, version, value = workWatchEvidenceCollection, v.ID, 1, v
				case "activity identity", "activity future version":
					v := m.WorkActivity{ID: "boundary-activity", ItemID: a.ID, Version: a.Version + 1, ActorID: "actor", Action: "updated", At: dal.NormalizeTime(sharedTestTime)}
					if mode == "activity identity" {
						v.At = sharedTestTime.AddDate(0, 0, 1)
					}
					if err := u.putActivity(ctx, v); err != nil {
						return err
					}
					return u.flush(ctx)
				}
				if err := u.put(ctx, collection, id, version, value); err != nil {
					return err
				}
				return u.flush(ctx)
			}); err != nil {
				t.Fatal(err)
			}
			out, err := retainedWorkRead(f, projectUsageReadBudget{Documents: 1000, Bytes: 16 << 20})
			valid := mode == "valid query reference" || mode == "valid check reference" || mode == "valid watch reference"
			if valid {
				if err != nil || len(out.Links) != 1 {
					t.Fatal("valid owning artifact selector lost", mode, out, err)
				}
			} else if !errors.Is(err, datatug.ErrProjectUsageIncomplete) || !reflect.DeepEqual(out, retainedWorkInventory{}) {
				t.Fatal("corrupt retained Work source accepted", mode, out, err)
			}
		})
	}
}

type workRetainedCancelCloseReader struct {
	dal.RecordsReader
	cancel context.CancelFunc
}

func (r workRetainedCancelCloseReader) Close() error {
	err := r.RecordsReader.Close()
	r.cancel()
	return err
}

type workRetainedCancelAfterRead struct {
	dal.ReadTransaction
	cancel context.CancelFunc
}

func (tx workRetainedCancelAfterRead) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	reader, err := tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
	if err == nil && q.(dal.StructuredQuery).From().Base().(interface{ Name() string }).Name() == m.WorkActivityCollection {
		return workRetainedCancelCloseReader{reader, tx.cancel}, nil
	}
	return reader, err
}
func TestRetainedWorkInventoryCancellationAfterRawReadReturnsNoPrivateRows(t *testing.T) {
	f := newWorkTestFixture(t)
	f.create("task")
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.space, Project: f.project}
	if err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		selected, cancel := context.WithCancel(ctx)
		defer cancel()
		out, err := readRetainedWorkInventory(selected, workRetainedCancelAfterRead{tx, cancel}, scope, &projectUsageReadBudget{Documents: 1000, Bytes: 16 << 20})
		if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(out, retainedWorkInventory{}) {
			t.Fatal("canceled typed projection leaked partial private Work", out, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		first := &hostedFinalCancelContext{Context: ctx}
		if _, err := readRetainedWorkInventory(first, tx, scope, &projectUsageReadBudget{Documents: 1000, Bytes: 16 << 20}); err != nil {
			return err
		}
		selected, cancel := context.WithCancel(ctx)
		defer cancel()
		last := &hostedFinalCancelContext{Context: selected, cancel: cancel, at: first.checks}
		out, err := readRetainedWorkInventory(last, tx, scope, &projectUsageReadBudget{Documents: 1000, Bytes: 16 << 20})
		if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(out, retainedWorkInventory{}) {
			t.Fatal("final cancellation returned retained private Work", out, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var missingContext context.Context
	if out, err := readRetainedWorkInventory(missingContext, nil, scope, nil); err == nil || !reflect.DeepEqual(out, retainedWorkInventory{}) {
		t.Fatal("unbounded/nil Work source accepted")
	}
}
func TestRetainedWorkCollectionRejectsMalformedPhysicalEnvelopes(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task").Item
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.space, Project: f.project}
	r, doc := m.NewDetectiveDocumentRecord(f.space, f.project, m.WorkItemsCollection, item.ID)
	if err := f.db.Get(f.ctx, r); err != nil {
		t.Fatal(err)
	}
	row := hostedNeutralRow(t, r.Key(), doc)
	for _, mode := range []string{"open", "cancel during", "nil row", "neutral overflow", "duplicate", "nested direct", "nested activity", "invalid payload", "foreign envelope"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			budget := projectUsageReadBudget{Documents: 100, Bytes: 16 << 20}
			collection := m.WorkItemsCollection
			reader := &mockInventoryReader{rows: []record.Record{row}}
			tx := hostedRegistryReadTx{reader: reader}
			raw := *row.Data().(*map[string]any)
			switch mode {
			case "open":
				tx.err = errUsageReader
			case "cancel during":
				tx.reader = hostedCancelReader{reader, cancel}
			case "nil row":
				reader.rows = []record.Record{nil}
			case "neutral overflow":
				budget.Bytes = len(row.Key().String()) + 128
			case "duplicate":
				reader.rows = append(reader.rows, row)
			case "nested direct":
				reader.rows = []record.Record{record.NewRecordWithData(record.NewKeyWithParentAndID(row.Key(), collection, "nested"), &raw)}
			case "nested activity":
				collection = m.WorkActivityCollection
				reader.rows = []record.Record{record.NewRecordWithData(record.NewKeyWithParentAndID(row.Key().Parent(), collection, fmt.Sprintf("%020d", int64(math.MaxInt64)-1)), &raw)}
			case "foreign envelope":
				copy := *doc
				copy.SpaceID = "foreign"
				reader.rows = []record.Record{hostedNeutralRow(t, row.Key(), copy)}
			case "invalid payload":
				copy := *doc
				copy.Payload = []byte(`{"future":true}`)
				reader.rows = []record.Record{hostedNeutralRow(t, row.Key(), &copy)}
			}
			out, err := readRetainedWorkCollection(ctx, tx, scope, collection, &budget)
			if mode == "invalid payload" {
				if err != nil || len(out) != 1 {
					t.Fatal("collection reader rejected a syntactic envelope before typed projection", out, err)
				}
			} else if err == nil || out != nil {
				t.Fatal("untrusted physical Work envelope accepted", mode, out, err)
			}
		})
	}
}
