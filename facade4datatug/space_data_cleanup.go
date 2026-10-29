// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"reflect"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
)

// spaceDataCollections are the collections DataTug writes directly under
// spaces/{spaceID}/ext/datatug, except projects, admissions and the create
// receipts, which spaceHoldsLiveDataTugProjects reads. Any document in one of them is DataTug data the Space must keep:
// projects, admissions, an account's plan and quota records, Business
// queryActivity* billing evidence, query-edit evidence, and the detective and
// session roots of a project that was not deleted through delete_project.
var spaceDataCollections = []string{
	models4datatug.ProtectedProjectQuotaCollection,
	models4datatug.PlanCollection, models4datatug.AIUsageCollection, models4datatug.DetectiveProjectsCollection, "sessionProjects",
	models4datatug.QueryEditCandidateCollection, models4datatug.QueryActivityContextsCollection, models4datatug.QueryActivityContextQuotasCollection,
	models4datatug.QueryActivityReceiptsCollection, models4datatug.QueryActivityPendingCollection, models4datatug.QueryActivityPeriodCheckpointsCollection,
	"queryActivityDrainCursors",
}

// maxSpaceDeletionTombstones bounds the deleted-project receipts one cleanup reads.
const maxSpaceDeletionTombstones = 100

// SpaceDataCleanupParticipant is DataTug's participant in Core's delete_space
// (contract4spaceus). Its cleanup is empty only when the Space's DataTug root
// holds no records but the create receipts of projects that were deleted and
// fully purged; those receipts are kept as deletion tombstones, so a replayed
// create can never re-create the project or its Space. DeleteSpaceData deletes
// only the root document spaces/{spaceID}/ext/datatug. It reads only in
// PrepareSpaceDataCleanup and writes only in DeleteSpaceData.
func SpaceDataCleanupParticipant() contract4spaceus.SpaceDataCleanupParticipant {
	return spaceDataCleanupParticipant{}
}

type spaceDataCleanupParticipant struct{}

func (spaceDataCleanupParticipant) PrepareSpaceDataCleanup(ctx context.Context, tx dal.ReadwriteTransaction, request contract4spaceus.SpaceDataCleanupRequest) (contract4spaceus.SpaceDataCleanup, error) {
	spaceID := string(request.SpaceID)
	root := models4datatug.SharedProjectExtensionKey(spaceID)
	live, err := spaceHoldsLiveDataTugProjects(ctx, tx, spaceID)
	if err != nil || live {
		return spaceDataCleanup{}, err
	}
	for _, collection := range spaceDataCollections {
		rows, err := executeCompleteInventoryQuery(ctx, tx, dal.From(dal.NewCollectionRef(collection, "", root)).NewQuery().Limit(1).SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey(collection, reflect.String, &map[string]any{})
		}))
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			return spaceDataCleanup{}, nil
		}
	}
	// Rows of any purge family at any depth below the root, including rows
	// whose parent document is gone, which no first-level query can see.
	for _, collection := range cloudProjectPurgeCollections() {
		keys, err := cloudPurgeKeys(ctx, tx, cloudSubtreeQuery(collection, root, 1), collection, root.String()+"/")
		if err != nil {
			return nil, err
		}
		if len(keys) > 0 {
			return spaceDataCleanup{}, nil
		}
	}
	receipts, err := readSpaceCreateReceipts(ctx, tx, spaceID)
	if err != nil {
		return nil, err
	}
	for _, receipt := range receipts {
		if !receipt.Deleted.PurgeDone {
			return spaceDataCleanup{}, nil
		}
	}
	rootRecord := record.NewRecordWithData(root, &map[string]any{})
	if err := tx.Get(ctx, rootRecord); err != nil {
		if record.IsNotFound(err) {
			return spaceDataCleanup{empty: true}, nil
		}
		return nil, err
	}
	return spaceDataCleanup{empty: true, root: root}, nil
}

// errTooManyCreateReceipts stops a receipt read past maxSpaceDeletionTombstones.
var errTooManyCreateReceipts = errors.New("too many project create receipts")

// readSpaceCreateReceipts reads the Space's project create receipts, at most
// maxSpaceDeletionTombstones.
func readSpaceCreateReceipts(ctx context.Context, executor dal.QueryExecutor, spaceID string) ([]*models4datatug.SharedProjectCreateReceipt, error) {
	collection := models4datatug.SharedProjectCreateReceiptsCollection
	rows, err := executeCompleteInventoryQuery(ctx, executor, dal.From(dal.NewCollectionRef(collection, "", models4datatug.SharedProjectExtensionKey(spaceID))).NewQuery().Limit(maxSpaceDeletionTombstones+1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(collection, reflect.String, new(models4datatug.SharedProjectCreateReceipt))
	}))
	if err != nil {
		return nil, err
	}
	if len(rows) > maxSpaceDeletionTombstones {
		return nil, errTooManyCreateReceipts
	}
	receipts := make([]*models4datatug.SharedProjectCreateReceipt, len(rows))
	for i, row := range rows {
		receipts[i], _ = row.Data().(*models4datatug.SharedProjectCreateReceipt)
	}
	return receipts, nil
}

// spaceHoldsLiveDataTugProjects is the cheap check, shared by the cleanup
// participant and delete_project, of whether a Space still serves DataTug
// projects: any project record, any owner admission, or any create receipt
// whose project was not deleted. Past maxSpaceDeletionTombstones receipts the
// answer is yes.
func spaceHoldsLiveDataTugProjects(ctx context.Context, executor dal.QueryExecutor, spaceID string) (bool, error) {
	root := models4datatug.SharedProjectExtensionKey(spaceID)
	for _, collection := range []string{models4datatug.ProjectsCollection, models4datatug.ProjectAdmissionCollection} {
		rows, err := executeCompleteInventoryQuery(ctx, executor, dal.From(dal.NewCollectionRef(collection, "", root)).NewQuery().Limit(1).SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey(collection, reflect.String, &map[string]any{})
		}))
		if err != nil || len(rows) > 0 {
			return err == nil, err
		}
	}
	receipts, err := readSpaceCreateReceipts(ctx, executor, spaceID)
	if errors.Is(err, errTooManyCreateReceipts) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	for _, receipt := range receipts {
		if receipt.Deleted == nil {
			return true, nil
		}
	}
	return false, nil
}

type spaceDataCleanup struct {
	empty bool
	root  *record.Key
}

func (c spaceDataCleanup) IsEmpty() bool { return c.empty }

func (c spaceDataCleanup) DeleteSpaceData(ctx context.Context, tx dal.ReadwriteTransaction) error {
	if c.root == nil {
		return nil
	}
	return tx.Delete(ctx, c.root)
}
