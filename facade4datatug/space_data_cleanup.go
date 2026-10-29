// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"reflect"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
)

// spaceDataCollections are the collections DataTug writes directly under
// spaces/{spaceID}/ext/datatug, except the create receipts, which are read
// separately. Any document in one of them is DataTug data the Space must keep:
// projects, admissions, an account's plan and quota records, Business
// queryActivity* billing evidence, query-edit evidence, and the detective and
// session roots of a project that was not deleted through delete_project.
var spaceDataCollections = []string{
	models4datatug.ProjectsCollection, models4datatug.ProjectAdmissionCollection, models4datatug.ProtectedProjectQuotaCollection,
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
	root := models4datatug.SharedProjectExtensionKey(string(request.SpaceID))
	for _, collection := range spaceDataCollections {
		query := dal.From(dal.NewCollectionRef(collection, "", root)).NewQuery().Limit(1).SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey(collection, reflect.String, &map[string]any{})
		})
		rows, err := executeCompleteInventoryQuery(ctx, tx, query)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			return spaceDataCleanup{}, nil
		}
	}
	collection := models4datatug.SharedProjectCreateReceiptsCollection
	query := dal.From(dal.NewCollectionRef(collection, "", root)).NewQuery().Limit(maxSpaceDeletionTombstones + 1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(collection, reflect.String, new(models4datatug.SharedProjectCreateReceipt))
	})
	receipts, err := executeCompleteInventoryQuery(ctx, tx, query)
	if err != nil {
		return nil, err
	}
	if len(receipts) > maxSpaceDeletionTombstones {
		return spaceDataCleanup{}, nil
	}
	for _, row := range receipts {
		if receipt, _ := row.Data().(*models4datatug.SharedProjectCreateReceipt); receipt == nil || receipt.Deleted == nil || !receipt.Deleted.PurgeDone {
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
