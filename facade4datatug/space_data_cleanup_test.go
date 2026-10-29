// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"fmt"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// prepareCleanup runs DataTug's participant the way Core's delete_space does:
// prepare (reads), then, when empty, delete (writes), in one transaction.
func prepareCleanup(t *testing.T, db dal.DB, space string) (empty bool, err error) {
	t.Helper()
	err = db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		cleanup, err := SpaceDataCleanupParticipant().PrepareSpaceDataCleanup(ctx, tx, contract4spaceus.SpaceDataCleanupRequest{SpaceID: coretypes.SpaceID(space), ModuleID: "datatug", ActorUserID: cloudOwner})
		if err != nil {
			return err
		}
		if empty = cleanup.IsEmpty(); empty {
			return cleanup.DeleteSpaceData(ctx, tx)
		}
		return nil
	})
	return empty, err
}

func seedSpaceDoc(t *testing.T, db dal.DB, records ...record.Record) {
	t.Helper()
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for _, r := range records {
			if err := tx.Set(ctx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func tombstone(command string, deleted *models4datatug.SharedProjectDeletion) record.Record {
	r, receipt := models4datatug.NewSharedProjectCreateReceiptRecord("space1", command)
	*receipt = models4datatug.SharedProjectCreateReceipt{Version: 1, ActorID: cloudOwner, SpaceID: "space1", CommandID: command, Title: cloudTitle, ProjectID: "p-" + command, CreatedAt: sharedTestTime, Deleted: deleted,
		RequestDigest: models4datatug.SharedProjectCreateDigest(cloudOwner, "space1", command, cloudTitle)}
	return r
}

func TestSpaceDataCleanupParticipant(t *testing.T) {
	root := models4datatug.SharedProjectExtensionKey("space1")
	t.Run("nothing stored", func(t *testing.T) {
		if empty, err := prepareCleanup(t, sneatcoretesting.NewMemoryDB(), "space1"); err != nil || !empty {
			t.Fatalf("empty Space = %v, %v", empty, err)
		}
	})
	t.Run("only the root and purged tombstones", func(t *testing.T) {
		db := sneatcoretesting.NewMemoryDB()
		seedSpaceDoc(t, db, doc(root), tombstone("c1", &models4datatug.SharedProjectDeletion{ActorID: cloudOwner, PurgeDone: true}))
		if empty, err := prepareCleanup(t, db, "space1"); err != nil || !empty {
			t.Fatalf("tombstones only = %v, %v", empty, err)
		}
		if recordExists(t, db, root) {
			t.Fatal("the DataTug root was not deleted")
		}
		if !recordExists(t, db, tombstone("c1", nil).Key()) {
			t.Fatal("a tombstone was deleted")
		}
	})
	for _, collection := range spaceDataCollections {
		t.Run("data in "+collection, func(t *testing.T) {
			db := sneatcoretesting.NewMemoryDB()
			seedSpaceDoc(t, db, doc(root), doc(record.NewKeyWithParentAndID(root, collection, "x")))
			if empty, err := prepareCleanup(t, db, "space1"); err != nil || empty {
				t.Fatalf("%s = %v, %v", collection, empty, err)
			}
			if !recordExists(t, db, root) {
				t.Fatal("a refused cleanup deleted the root")
			}
		})
	}
	for name, key := range map[string]*record.Key{
		"a project":              record.NewKeyWithParentAndID(root, models4datatug.ProjectsCollection, "p1"),
		"an admission":           record.NewKeyWithParentAndID(root, models4datatug.ProjectAdmissionCollection, "p1"),
		"an orphaned nested row": shippingRevisionKey("space1", "gone", "g1", "shippingRevisions", 1),
	} {
		t.Run(name, func(t *testing.T) {
			db := sneatcoretesting.NewMemoryDB()
			seedSpaceDoc(t, db, doc(key))
			if empty, err := prepareCleanup(t, db, "space1"); err != nil || empty {
				t.Fatalf("%s = %v, %v", name, empty, err)
			}
		})
	}
	for name, deleted := range map[string]*models4datatug.SharedProjectDeletion{
		"a live project's receipt": nil,
		"a purge still pending":    {ActorID: cloudOwner},
	} {
		t.Run(name, func(t *testing.T) {
			db := sneatcoretesting.NewMemoryDB()
			seedSpaceDoc(t, db, tombstone("c1", deleted))
			if empty, err := prepareCleanup(t, db, "space1"); err != nil || empty {
				t.Fatalf("%s = %v, %v", name, empty, err)
			}
		})
	}
	t.Run("more tombstones than one cleanup reads", func(t *testing.T) {
		db := sneatcoretesting.NewMemoryDB()
		var records []record.Record
		for i := 0; i <= maxSpaceDeletionTombstones; i++ {
			records = append(records, tombstone(fmt.Sprintf("c%d", i), &models4datatug.SharedProjectDeletion{ActorID: cloudOwner, PurgeDone: true}))
		}
		seedSpaceDoc(t, db, records...)
		if empty, err := prepareCleanup(t, db, "space1"); err != nil || empty {
			t.Fatalf("too many tombstones = %v, %v", empty, err)
		}
	})
	t.Run("read failures", func(t *testing.T) {
		for _, fault := range []struct {
			kind string
			skip int
		}{{"Query", 0}, {"Query", 1}, {"Query", 2}, {"Query", 3}, {"Query", 3 + len(spaceDataCollections)}, {"Query", 3 + len(spaceDataCollections) + len(cloudProjectPurgeCollections())}, {"Get", 0}} {
			seen, triggered := 0, false
			db := spaceLifecycleFaultDB{DB: sneatcoretesting.NewMemoryDB(), kind: fault.kind, skip: fault.skip, seen: &seen, triggered: &triggered}
			if _, err := prepareCleanup(t, db, "space1"); err == nil || !triggered {
				t.Fatalf("%+v = %v", fault, err)
			}
		}
	})
}

// After a dedicated project is deleted and purged, its Space holds no DataTug
// data: only the create receipt, kept as the deletion tombstone.
func TestDeletedDedicatedProjectLeavesItsSpaceCleanable(t *testing.T) {
	f := newCloudFixture(t)
	f.seedCloudLifecycle()
	_, kept := f.seedPurgeRows()
	if empty, err := prepareCleanup(t, f.db, cloudSpace); err != nil || empty {
		t.Fatalf("before delete = %v, %v", empty, err)
	}
	if result := f.mustDelete(cloudOwner); result.PurgePending {
		t.Fatalf("delete = %+v", result)
	}
	// The kept Business evidence and the neighbour's row would keep the Space;
	// drop them for this check.
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for _, key := range kept[1:] {
			if err := tx.Delete(ctx, key); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if empty, err := prepareCleanup(t, f.db, cloudSpace); err != nil || !empty {
		t.Fatalf("after delete = %v, %v", empty, err)
	}
}

// A sibling module root that sorts first as a string neither hides an orphan
// behind it nor counts as DataTug data.
func TestSpaceDataCleanupProbeSkipsSiblingRoots(t *testing.T) {
	sibling := record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "space1"), "ext", "datatug-x"), "queries", "q")
	orphan := record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(models4datatug.SharedProjectExtensionKey("space1"), "projects", "gone"), "queries", "q")
	db := sneatcoretesting.NewMemoryDB()
	seedSpaceDoc(t, db, doc(sibling))
	if empty, err := prepareCleanup(t, db, "space1"); err != nil || !empty {
		t.Fatalf("sibling only = %v, %v", empty, err)
	}
	seedSpaceDoc(t, db, doc(orphan))
	if empty, err := prepareCleanup(t, db, "space1"); err != nil || empty {
		t.Fatalf("orphan behind a sibling = %v, %v", empty, err)
	}
}
