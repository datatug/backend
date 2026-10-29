// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// cloudPurgeTarget is one place where a deleted project's records may remain.
// keys returns up to limit of them; an empty result means the target is done.
type cloudPurgeTarget struct {
	id   string
	keys func(ctx context.Context, db dal.DB, limit int) ([]*record.Key, error)
}

// cloudPurgeNestedFirst are the families that nest below another family's
// documents. They are purged before their parents. The purge finds rows at
// any depth either way, so the order only keeps parents from being deleted
// while their children remain.
var cloudPurgeNestedFirst = []string{"shippingRevisions", models4datatug.ShippingBlobCollection, models4datatug.WorkActivityCollection}

// cloudProjectPurgeCollections are every DataTug collection a hosted project
// may hold (hostedLifecycleCollections) plus the cloud project's own
// connectionSaves receipts, the project lifecycle records and the detective
// demo records, nested families first.
func cloudProjectPurgeCollections() []string {
	out := append(hostedLifecycleCollections(), models4datatug.ProjectConnectionSavesCollection, projectLifecycleCollection, projectLifecycleReceipts, models4datatug.DetectiveDemoCollection)
	sort.Strings(out)
	out = slices.Compact(out)
	rest := slices.DeleteFunc(slices.Clone(out), func(name string) bool { return slices.Contains(cloudPurgeNestedFirst, name) })
	return append(slices.Clone(cloudPurgeNestedFirst), rest...)
}

// cloudProjectRoots are the project's three private roots: its record, its
// detective root and its session-context namespace.
func cloudProjectRoots(spaceID, projectID string) (project, detective, session *record.Key) {
	projectRecord, _ := models4datatug.NewSharedProjectRecord(spaceID, projectID)
	detective = models4datatug.NewDetectiveDocumentKey(spaceID, projectID, "checks", "root").Parent()
	session = record.NewKeyWithParentAndID(models4datatug.SharedProjectExtensionKey(spaceID), "sessionProjects", sessionProjectHash(projectID))
	return projectRecord.Key(), detective, session
}

// cloudProjectPurgeTargets lists, in a fixed order, every purge collection
// under the project's roots: session-context collections under the session
// namespace, every other collection under the project record and the
// detective root. Each is read at any depth, so nested families and rows
// whose parent document is already gone are found. Then come the global watch
// queue rows, and last the fixed documents: the watch scope, quick-search
// state, per-user favorites and the two private roots themselves. Business
// queryActivity* billing evidence lives under the Space root, outside every
// target, so it is kept.
func cloudProjectPurgeTargets(spaceID, projectID string, users []string) []cloudPurgeTarget {
	project, detective, session := cloudProjectRoots(spaceID, projectID)
	type root struct {
		name string
		key  *record.Key
	}
	var targets []cloudPurgeTarget
	for _, collection := range cloudProjectPurgeCollections() {
		roots := []root{{"project", project}, {"detective", detective}}
		if slices.Contains(sessioncontext.Collections(), collection) {
			roots = []root{{"session", session}}
		}
		for _, r := range roots {
			targets = append(targets, cloudPurgeTarget{id: r.name + "/" + collection, keys: cloudPurgeSubtree(collection, r.key)})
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
		return cloudPurgeKeys(ctx, db, where(dal.From(ref).NewQuery()).Limit(limit), collection, "")
	}
}

// cloudPurgeSubtree reads the first rows of collection at any depth below
// root: a collection-group query ordered by document path and started at the
// root, whose subtree is contiguous in that order. The first row outside the
// subtree ends it.
func cloudPurgeSubtree(collection string, root *record.Key) func(context.Context, dal.DB, int) ([]*record.Key, error) {
	return func(ctx context.Context, db dal.DB, limit int) ([]*record.Key, error) {
		return cloudPurgeKeys(ctx, db, cloudSubtreeQuery(collection, root, limit), collection, root.String()+"/")
	}
}

func cloudSubtreeQuery(collection string, root *record.Key, limit int) dal.IQueryBuilder {
	return dal.From(dal.NewCollectionGroupRef(collection, "")).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).StartFrom(dal.Cursor(root.String())).Limit(limit)
}

func cloudPurgeKeys(ctx context.Context, db dal.QueryExecutor, builder dal.IQueryBuilder, collection, prefix string) ([]*record.Key, error) {
	rows, err := executeCompleteInventoryQuery(ctx, db, builder.SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(collection, reflect.String, &map[string]any{})
	}))
	if err != nil {
		return nil, err
	}
	keys := make([]*record.Key, 0, len(rows))
	for _, row := range rows {
		if !strings.HasPrefix(row.Key().String(), prefix) {
			break
		}
		keys = append(keys, row.Key())
	}
	return keys, nil
}

// purgeCloudProject deletes the deleted project's remaining records, target
// by target, at most lifecycle.batch records per transaction, at most
// lifecycle.budget reads per call and only until the call's deadline. Each batch commits with the receipt's
// purgeCursor, so a later call resumes at the same target; re-reading a
// finished target finds it empty, so resuming is idempotent. It reports
// whether every target is empty, which it then records as purgeDone.
func (s *SharedProjectService) purgeCloudProject(ctx context.Context, lifecycle cloudProjectLifecycle, deadline time.Time, receiptKey *record.Key, spaceID, projectID string, deletion models4datatug.SharedProjectDeletion) bool {
	targets := cloudProjectPurgeTargets(spaceID, projectID, deletion.Users)
	next := 0
	for i, target := range targets {
		if target.id == deletion.PurgeCursor {
			next = i
		}
	}
	for budget := lifecycle.budget; next < len(targets); budget-- {
		if budget <= 0 || !lifecycle.clock().Before(deadline) {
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
