package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type watchLifecycleBatchProbe struct {
	points, batches, writes int
	ids                     []string
	err                     error
	mutate                  func(record.Record)
}
type watchLifecycleBatchTx struct {
	dal.ReadwriteTransaction
	probe *watchLifecycleBatchProbe
}

func (tx watchLifecycleBatchTx) Get(ctx context.Context, row record.Record) error {
	if row.Key().Collection() == projectLifecycleCollection {
		tx.probe.points++
	}
	return tx.ReadwriteTransaction.Get(ctx, row)
}
func (tx watchLifecycleBatchTx) GetMulti(ctx context.Context, rows []record.Record) error {
	tx.probe.batches++
	for _, row := range rows {
		if row.Key().Collection() != projectLifecycleCollection {
			return errors.New("batch escaped the lifecycle read set")
		}
		tx.probe.ids = append(tx.probe.ids, row.Key().ID.(string))
	}
	if tx.probe.err != nil {
		return tx.probe.err
	}
	if err := tx.ReadwriteTransaction.GetMulti(ctx, rows); err != nil {
		return err
	}
	if tx.probe.mutate != nil {
		for _, row := range rows {
			tx.probe.mutate(row)
		}
	}
	return nil
}
func (tx watchLifecycleBatchTx) Set(ctx context.Context, row record.Record) error {
	tx.probe.writes++
	return tx.ReadwriteTransaction.Set(ctx, row)
}

func TestWatchRetainedWriteBatchesExactLifecycleReadSetAndStillAdvancesFence(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	beforeRow, before := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, projectLifecycleCollection, "control")
	if err := f.db.Get(f.ctx, beforeRow); err != nil && !record.IsNotFound(err) {
		t.Fatal(err)
	}
	probe := new(watchLifecycleBatchProbe)
	s := &CloudWatchService{now: func() time.Time { return sharedTestTime }}
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		plan, err := s.prepareWatchRetainedWrite(ctx, watchLifecycleBatchTx{tx, probe}, WatchCloudScope{SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project, Environment: f.scope.Environment}, f.scope.SpaceID, f.scope.Project, nil)
		if err != nil {
			return err
		}
		if probe.points != 0 || probe.batches != 1 || len(probe.ids) != 17 || probe.writes != 0 {
			t.Fatalf("expected one current snapshot before writes, got points=%d batches=%d rows=%d writes=%d", probe.points, probe.batches, len(probe.ids), probe.writes)
		}
		seen := map[string]bool{}
		for _, id := range probe.ids {
			if seen[id] {
				t.Fatal("duplicate lifecycle record")
			}
			seen[id] = true
		}
		for _, id := range append([]string{"control"}, lifecycleArchiveIDs()...) {
			if !seen[id] {
				t.Fatalf("missing current lifecycle record %s", id)
			}
		}
		return plan.Persist()
	})
	if err != nil {
		t.Fatal(err)
	}
	row, control := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, projectLifecycleCollection, "control")
	if err := f.db.Get(f.ctx, row); err != nil || control.Revision != before.Revision+1 || probe.writes != 1 {
		t.Fatalf("final shared fence not advanced: revision=%d writes=%d err=%v", control.Revision, probe.writes, err)
	}
}

func TestWatchLifecycleBatchArchivesPreserveWritesAndDeletionStillFencesEveryShard(t *testing.T) {
	for _, shard := range []byte("0123456789abcdef") {
		for _, action := range []string{"archived", "deleted"} {
			t.Run(string(shard)+"/"+action, func(t *testing.T) {
				f := newLifecyclePersistenceFixture(t)
				object := datatug.ProjectObjectRef{Kind: "query"}
				for i := 0; ; i++ {
					object.ID = fmt.Sprint("protected-", i)
					if projectLifecycleShard(object) == shard {
						break
					}
				}
				lifecycleBoundaryDocument(t, f, projectLifecycleCollection, "control", 1, projectLifecycleControl{Version: 1, Generation: 1})
				bucket := projectLifecycleBucket{Version: 1, History: []projectLifecycleHistoryIndex{{Object: object, Digest: projectLifecycleHash("retained")}}}
				if action == "archived" {
					bucket.Archived = []datatug.ProjectObjectRef{object}
				} else {
					bucket.Deleted = []datatug.ProjectObjectRef{object}
				}
				lifecycleBoundaryDocument(t, f, projectLifecycleCollection, "archive-"+string(shard), 1, bucket)
				probe := new(watchLifecycleBatchProbe)
				err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					persist, err := prepareWatchProjectReferenceWrite(ctx, watchLifecycleBatchTx{tx, probe}, f.scope, sharedTestTime)
					if err != nil {
						return err
					}
					if persist == nil {
						t.Fatal("archive withheld a reference write closure")
					}
					return persist()
				})
				if action == "deleted" {
					if !errors.Is(err, datatug.ErrProjectUsageIncomplete) || probe.writes != 0 {
						t.Fatalf("delete fence lost: err=%v writes=%d", err, probe.writes)
					}
				} else if err != nil || probe.writes != 1 {
					t.Fatalf("visibility archive revoked reference write: err=%v writes=%d", err, probe.writes)
				}
			})
		}
	}
}

func TestWatchLifecycleBatchFailsClosedOnReadAndValidationErrors(t *testing.T) {
	for _, mode := range []string{"batch error", "record error", "envelope", "work hydration", "control schema", "bucket schema", "generation exhausted", "cancelled", "cancel after batch"} {
		t.Run(mode, func(t *testing.T) {
			f := newLifecyclePersistenceFixture(t)
			control := projectLifecycleControl{Version: 1, Generation: 1}
			if mode == "control schema" {
				control.Version = 2
			}
			if mode == "generation exhausted" {
				control.Generation = math.MaxInt64
			}
			lifecycleBoundaryDocument(t, f, projectLifecycleCollection, "control", control.Generation, control)
			if mode == "bucket schema" {
				lifecycleBoundaryDocument(t, f, projectLifecycleCollection, "archive-f", 1, projectLifecycleBucket{Version: 2, History: []projectLifecycleHistoryIndex{}})
			}
			probe := new(watchLifecycleBatchProbe)
			if mode == "batch error" {
				probe.err = context.DeadlineExceeded
			}
			if mode == "record error" {
				probe.mutate = func(row record.Record) {
					if row.Key().ID == "archive-f" {
						row.SetError(context.DeadlineExceeded)
					}
				}
			}
			if mode == "envelope" {
				probe.mutate = func(row record.Record) {
					if row.Key().ID == "control" {
						row.Data().(*models4datatug.DetectiveDocument).ProjectID = "other"
					}
				}
			}
			if mode == "work hydration" {
				probe.mutate = func(row record.Record) {
					if row.Key().ID == "control" {
						row.Data().(*models4datatug.DetectiveDocument).WorkItemID = "missing-work"
					}
				}
			}
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				if mode == "cancelled" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				if mode == "cancel after batch" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					defer cancel()
					probe.mutate = func(record.Record) { cancel() }
				}
				persist, err := prepareWatchProjectReferenceWrite(ctx, watchLifecycleBatchTx{tx, probe}, f.scope, sharedTestTime)
				if persist != nil {
					t.Fatal("failed snapshot acquired write closure")
				}
				return err
			})
			if err == nil || probe.writes != 0 {
				t.Fatalf("read failure authorized write: err=%v writes=%d", err, probe.writes)
			}
		})
	}
}

func TestWatchLifecycleBatchRejectsInvalidScopeOrClockBeforeStorage(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	for _, mode := range []string{"scope", "clock"} {
		scope, at := f.scope, sharedTestTime
		if mode == "scope" {
			scope.Project = "../other"
		} else {
			at = time.Time{}
		}
		persist, err := prepareWatchProjectReferenceWrite(f.ctx, nil, scope, at)
		if !errors.Is(err, datatug.ErrProjectLifecycleInvalid) || persist != nil {
			t.Fatal("invalid boundary reached storage", err)
		}
	}
}

func TestWatchLifecycleBatchClearsVerifiedCoverageBeforeUnknownWrite(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	coverage := hostedLifecycleCoverage{Version: 1, Mount: "mount", Registry: hostedLifecycleRegistryDigest(), CreatedAt: sharedTestTime, Verified: true}
	coverage.Epoch = hostedLifecycleEpoch(f.scope.SpaceID, f.scope.Project, coverage.Mount, coverage.Registry, coverage.CreatedAt)
	lifecycleBoundaryDocument(t, f, projectLifecycleCollection, "control", 1, projectLifecycleControl{Version: 1, Generation: 1, Coverage: &coverage})
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		persist, err := prepareWatchProjectReferenceWrite(ctx, tx, f.scope, sharedTestTime)
		if err != nil {
			return err
		}
		return persist()
	}); err != nil {
		t.Fatal(err)
	}
	row, doc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, projectLifecycleCollection, "control")
	if err := f.db.Get(f.ctx, row); err != nil {
		t.Fatal(err)
	}
	var control projectLifecycleControl
	if err := json.Unmarshal(doc.Payload, &control); err != nil {
		t.Fatal(err)
	}
	if control.Generation != 2 || control.Coverage == nil || control.Coverage.Verified || control.Coverage.Epoch != coverage.Epoch || doc.Revision != 2 {
		t.Fatalf("unprojected Watch write retained stale verification: %+v", control)
	}
}
