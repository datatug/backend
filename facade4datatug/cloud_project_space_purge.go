// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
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
// connectionSaves receipts, its invite pin attempts, the project lifecycle
// records and the detective demo records, nested families first.
func cloudProjectPurgeCollections() []string {
	out := append(hostedLifecycleCollections(), models4datatug.ProjectConnectionSavesCollection, models4datatug.CloudInviteAttemptsCollection, projectLifecycleCollection, projectLifecycleReceipts, models4datatug.DetectiveDemoCollection)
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
		fixed = append(fixed, qs.StateKey(scope.Key()))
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

// cloudPurgeSubtree reads the first rows of collection at any depth below
// root (cloudSubtreeKeys).
func cloudPurgeSubtree(collection string, root *record.Key) func(context.Context, dal.DB, int) ([]*record.Key, error) {
	return func(ctx context.Context, db dal.DB, limit int) ([]*record.Key, error) {
		return cloudSubtreeKeys(ctx, db, collection, root, limit)
	}
}

const (
	// cloudSubtreePage is the smallest page a subtree read asks for.
	cloudSubtreePage = 20
	// cloudSubtreeMaxSkips bounds the sibling rows one subtree read passes over.
	cloudSubtreeMaxSkips = 1000
)

// errCloudSubtreeSkips leaves a subtree read pending: it passed over more
// sibling rows than cloudSubtreeMaxSkips without reaching the subtree's end.
var errCloudSubtreeSkips = errors.New("too many sibling rows before the end of the subtree")

// cloudSubtreeKeys returns up to limit rows of collection at any depth below
// root, including rows whose parent document is gone. It pages through a
// collection-group query ordered by document path and started at the root.
// The order is correct whether the backend compares paths segment by
// segment (Firestore) or as strings (the in-memory database): under either
// order, a row below the root starts with root+"/"; a row that starts with
// the root's path but continues otherwise is a sibling (root "p" and sibling
// "p-a" sort on either side of the subtree depending on the order) and is
// skipped; the first row that does not start with the root's path at all is
// past the subtree under both orders, so it ends the read.
func cloudSubtreeKeys(ctx context.Context, db dal.QueryExecutor, collection string, root *record.Key, limit int) ([]*record.Key, error) {
	rootPath := root.String()
	page := max(limit, cloudSubtreePage)
	var keys []*record.Key
	skipped := 0
	after := ""
	for {
		builder := dal.From(dal.NewCollectionGroupRef(collection, "")).NewQuery().OrderBy(dal.Ascending(dal.DocumentID()))
		if after == "" {
			builder = builder.StartFrom(dal.Cursor(rootPath))
		} else {
			builder = builder.StartAfter(dal.Cursor(after))
		}
		rows, err := executeCompleteInventoryQuery(ctx, db, builder.Limit(page).SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey(collection, reflect.String, &map[string]any{})
		}))
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			path := row.Key().String()
			switch {
			case strings.HasPrefix(path, rootPath+"/"):
				if keys = append(keys, row.Key()); len(keys) == limit {
					return keys, nil
				}
			case strings.HasPrefix(path, rootPath):
				if skipped++; skipped > cloudSubtreeMaxSkips {
					return nil, errCloudSubtreeSkips
				}
			default:
				return keys, nil
			}
			after = path
		}
		if len(rows) < page || len(keys) > 0 {
			return keys, nil
		}
	}
}

func cloudPurgeQuery(collection string, where func(dal.IQueryBuilder) dal.IQueryBuilder, ref dal.CollectionRef) func(context.Context, dal.DB, int) ([]*record.Key, error) {
	return func(ctx context.Context, db dal.DB, limit int) ([]*record.Key, error) {
		rows, err := executeCompleteInventoryQuery(ctx, db, where(dal.From(ref).NewQuery()).Limit(limit).SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey(collection, reflect.String, &map[string]any{})
		}))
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
