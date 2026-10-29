// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"reflect"
	"slices"
	"sort"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
)

// cloudPurgeTarget is one place where a deleted project's records may remain.
// keys returns up to limit of them; an empty result means the target is done.
type cloudPurgeTarget struct {
	id   string
	keys func(ctx context.Context, db dal.DB, limit int) ([]*record.Key, error)
}

// cloudProjectPurgeCollections are every DataTug collection a hosted project
// may hold (hostedLifecycleCollections) plus the cloud project's own
// connectionSaves receipts and the project lifecycle records.
func cloudProjectPurgeCollections() []string {
	out := append(hostedLifecycleCollections(), models4datatug.ProjectConnectionSavesCollection, projectLifecycleCollection, projectLifecycleReceipts)
	sort.Strings(out)
	return slices.Compact(out)
}

// cloudProjectPurgeTargets lists, in a fixed order, the direct children of the
// project's three private roots (the project record, its detective root and
// its session-context namespace) per collection, then the global watch queue
// rows, and last the fixed documents: the watch scope, quick-search state,
// per-user favorites and the two private roots themselves. Business
// queryActivity* billing evidence lives under the Space root, not under any
// of these, so it is kept.
func cloudProjectPurgeTargets(spaceID, projectID string, users []string) []cloudPurgeTarget {
	projectRecord, _ := models4datatug.NewSharedProjectRecord(spaceID, projectID)
	detective := models4datatug.NewDetectiveDocumentKey(spaceID, projectID, "checks", "root").Parent()
	session := record.NewKeyWithParentAndID(models4datatug.SharedProjectExtensionKey(spaceID), "sessionProjects", sessionProjectHash(projectID))
	roots := []struct {
		name string
		key  *record.Key
	}{{"project", projectRecord.Key()}, {"detective", detective}, {"session", session}}
	var targets []cloudPurgeTarget
	for _, collection := range cloudProjectPurgeCollections() {
		for _, root := range roots {
			ref := dal.NewCollectionRef(collection, "", root.key)
			targets = append(targets, cloudPurgeTarget{id: root.name + "/" + collection, keys: cloudPurgeQuery(collection, func(q dal.IQueryBuilder) dal.IQueryBuilder { return q }, ref)})
		}
	}
	changes := dal.NewCollectionRef(watchChangesCollection, "", watchGlobalRoot())
	targets = append(targets, cloudPurgeTarget{id: "global/" + watchChangesCollection, keys: cloudPurgeQuery(watchChangesCollection, func(q dal.IQueryBuilder) dal.IQueryBuilder {
		return q.WhereField("spaceID", dal.Equal, spaceID).WhereField("projectID", dal.Equal, projectID)
	}, changes)})
	fixed := []*record.Key{
		record.NewKeyWithParentAndID(watchGlobalRoot(), watchScopesCollection, watchHash([]string{spaceID, projectID})),
		detective, session,
	}
	for _, audience := range []string{"", "public", "private"} {
		scope := qs.Scope{Audience: audience, Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID}
		fixed = append(fixed, record.NewKeyWithID("projectQuickSearch", scope.Key()))
	}
	for _, user := range users {
		for _, api := range []string{"", "cloud"} {
			favorites, _ := models4datatug.NewFavoritesRecord(user, models4datatug.FavoriteProject{StoreID: models4datatug.FirestoreStoreID, ProjectID: projectID, SpaceID: spaceID, ProjectAPI: api})
			fixed = append(fixed, favorites.Key())
		}
	}
	return append(targets, cloudPurgeTarget{id: "fixed", keys: func(ctx context.Context, db dal.DB, _ int) ([]*record.Key, error) {
		var found []*record.Key
		for _, key := range fixed {
			err := db.Get(ctx, record.NewRecordWithData(key, &map[string]any{}))
			if err == nil {
				found = append(found, key)
			} else if !record.IsNotFound(err) {
				return nil, err
			}
		}
		return found, nil
	}})
}

func cloudPurgeQuery(collection string, where func(dal.IQueryBuilder) dal.IQueryBuilder, ref dal.CollectionRef) func(context.Context, dal.DB, int) ([]*record.Key, error) {
	return func(ctx context.Context, db dal.DB, limit int) ([]*record.Key, error) {
		query := where(dal.From(ref).NewQuery()).Limit(limit).SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey(collection, reflect.String, &map[string]any{})
		})
		rows, err := executeCompleteInventoryQuery(ctx, db, query)
		if err != nil {
			return nil, err
		}
		keys := make([]*record.Key, len(rows))
		for i, row := range rows {
			keys[i] = row.Key()
		}
		return keys, nil
	}
}

// purgeCloudProject deletes the deleted project's remaining records, target
// by target, at most lifecycle.batch records per transaction and
// lifecycle.budget reads per call. Each batch commits with the receipt's
// purgeCursor, so a later call resumes at the same target; re-reading a
// finished target finds it empty, so resuming is idempotent. It reports
// whether every target is empty, which it then records as purgeDone.
func (s *SharedProjectService) purgeCloudProject(ctx context.Context, lifecycle cloudProjectLifecycle, receiptKey *record.Key, spaceID, projectID string, deletion models4datatug.SharedProjectDeletion) bool {
	targets := cloudProjectPurgeTargets(spaceID, projectID, deletion.Users)
	next := 0
	for i, target := range targets {
		if target.id == deletion.PurgeCursor {
			next = i
		}
	}
	for budget := lifecycle.budget; next < len(targets); budget-- {
		if budget <= 0 {
			// Empty targets are not saved as they pass; save where this call stopped.
			_ = s.updateCloudDeletion(ctx, receiptKey, "purgeCursor", targets[next].id)
			return false
		}
		target := targets[next]
		keys, err := target.keys(ctx, s.db, lifecycle.batch)
		if err != nil {
			return false
		}
		if len(keys) == 0 {
			next++
			continue
		}
		if err := s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			for _, key := range keys {
				if err := tx.Delete(txCtx, key); err != nil {
					return err
				}
			}
			return tx.Update(txCtx, receiptKey, []update.Update{update.ByFieldPath([]string{"deleted", "purgeCursor"}, target.id)})
		}); err != nil {
			return false
		}
	}
	return s.updateCloudDeletion(ctx, receiptKey, "purgeDone", true) == nil
}
