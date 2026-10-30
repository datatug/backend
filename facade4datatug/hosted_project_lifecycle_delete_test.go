package facade4datatug

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type hostedDeleteInvalidQueryTx struct{ dal.ReadwriteTransaction }

func (hostedDeleteInvalidQueryTx) Get(context.Context, record.Record) error { return nil }
func TestHostedLifecycleTypedDefinitionDeleteRejectsUnknownAndInvalidSources(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ctx := context.Background()
	if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for _, entry := range []struct {
			kind, id string
			scope    datatug.ProjectLifecycleScope
			tx       dal.ReadwriteTransaction
		}{{"query", "bad//id", f.scope, tx}, {"query", "absent", f.scope, tx}, {"query", "customers", f.scope, hostedDeleteInvalidQueryTx{tx}}, {"board", "one", f.scope, nil}, {"card", "absent", f.scope, tx}, {"entity", "unknown", f.scope, tx}} {
			if plan, err := prepareHostedDefinitionDelete(ctx, entry.tx, entry.scope, datatug.ProjectObjectRef{Kind: entry.kind, ID: entry.id}); err == nil || plan != nil {
				t.Fatal("unverified definition deletion prepared", entry.kind, entry.id, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
func TestHostedLifecycleDeleteBucketAndPreparationFailures(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ctx := context.Background()
	ref := datatug.ProjectObjectRef{Kind: "query", ID: "next"}
	for _, mode := range []string{"absent bucket", "corrupt bucket", "zero clock", "invalid generation", "prior tombstone sorting"} {
		t.Run(mode, func(t *testing.T) {
			if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				state, err := readProjectLifecycleState(ctx, tx, f.scope, nil)
				if err != nil {
					return err
				}
				shard := projectLifecycleShard(ref)
				at := sharedTestTime
				switch mode {
				case "absent bucket":
					delete(state.buckets, shard)
				case "corrupt bucket":
					b := state.buckets[shard]
					b.record.SetError(record.ErrNoError)
					b.stored.Payload = []byte(`{"unknown":true}`)
					state.buckets[shard] = b
				case "zero clock":
					at = time.Time{}
				case "invalid generation":
					state.generation = -1
				case "prior tombstone sorting":
					b := state.buckets[shard]
					b.record.SetError(record.ErrNoError)
					b.stored.Payload, _ = json.Marshal(projectLifecycleBucket{Version: 1, Archived: []datatug.ProjectObjectRef{}, History: []projectLifecycleHistoryIndex{}, Deleted: []datatug.ProjectObjectRef{{Kind: "card", ID: "prior"}}})
					state.buckets[shard] = b
				}
				plan, err := state.prepareDelete(ctx, tx, f.scope, ref, at)
				if mode == "prior tombstone sorting" {
					if err != nil || plan == nil {
						t.Fatal("tombstone extension rejected", err)
					}
				} else if err == nil || plan != nil {
					t.Fatal("invalid delete metadata prepared", mode, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, mode := range []string{"deleted", "generation capacity", "bucket capacity"} {
		t.Run(mode, func(t *testing.T) {
			if err := f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				state, e := readProjectLifecycleState(ctx, tx, f.scope, nil)
				if e != nil {
					return e
				}
				switch mode {
				case "deleted":
					state.deleted[ref] = true
				case "generation capacity":
					state.generation = math.MaxInt64
				case "bucket capacity":
					b := state.buckets[projectLifecycleShard(ref)]
					b.stored.Revision = math.MaxInt64
					state.buckets[projectLifecycleShard(ref)] = b
				}
				if state.canDelete(ref) {
					t.Fatal("blocked/capacity-limited delete advertised", mode)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestHostedLifecycleDeleteRejectsLatePreparationFailureBeforePhysicalWrites(t *testing.T) {
	for _, mode := range []string{"missing source", "zero clock", "invalid tombstone", "invalid resulting graph", "oversized receipt"} {
		t.Run(mode, func(t *testing.T) {
			f := newHostedLifecycleFixture(t)
			ctx := context.Background()
			ref := datatug.ProjectObjectRef{Kind: "query", ID: "customers"}
			if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				state, err := readProjectLifecycleState(ctx, tx, f.scope, nil)
				if err != nil {
					return err
				}
				scope := f.scope
				request := datatug.ProjectLifecycleWrite{OperationID: "late-failure", ExpectedRevision: "expected", Change: datatug.ProjectLifecycleChange{Object: ref, Action: "delete"}}
				view := ProjectLifecycleInventoryView{Snapshot: datatug.ProjectUsageSnapshot{Complete: true, Objects: []datatug.ProjectObjectUsage{{Ref: ref}}}}
				switch mode {
				case "missing source":
					request.Change.Object.ID = "absent"
				case "zero clock":
					f.services.Project.now = func() time.Time { return time.Time{} }
				case "invalid tombstone":
					state.deleted[ref] = true
				case "invalid resulting graph":
					other := datatug.ProjectObjectUsage{Ref: datatug.ProjectObjectRef{Kind: "query", ID: "duplicate"}, Title: "Duplicate"}
					view.Snapshot.Objects = append(view.Snapshot.Objects, other, other)
				case "oversized receipt":
					request.ExpectedRevision = strings.Repeat("x", m.MaxDetectiveRecordBytes)
				}
				r, doc := m.NewDetectiveDocumentRecord(scope.SpaceID, scope.Project, projectLifecycleReceipts, lifecycleReceiptID(scope.ActorID, request.OperationID))
				ack, err := f.services.Lifecycle.changeHostedDeleteInTransaction(ctx, tx, scope, request, state, view, r, doc, "digest")
				if err == nil || ack.OperationID != "" {
					t.Fatal("late preparation failure returned successful deletion", mode, ack, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			r, _ := m.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.Project, "~", "customers")
			if err := f.db.Get(ctx, r); err != nil {
				t.Fatal("late failure removed source", mode, err)
			}
		})
	}
}
