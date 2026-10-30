package facade4datatug

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strconv"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/datatug/datatug-core/pkg/datatug"
)

const watchChangesCollection = "watchChanges"
const watchScopesCollection = "watchScopes"
const watchQueueBatch = 20

type WatchChange struct {
	SourceCursor string     `json:"sourceCursor,omitempty" firestore:"sourceCursor,omitempty"`
	ID           string     `json:"id" firestore:"id"`
	SpaceID      string     `json:"spaceID" firestore:"spaceID"`
	ProjectID    string     `json:"projectID" firestore:"projectID"`
	Environment  string     `json:"environment" firestore:"environment"`
	Kind         string     `json:"kind" firestore:"kind"`
	ResourceID   string     `json:"resourceId" firestore:"resourceId"`
	Revision     string     `json:"revision" firestore:"revision"`
	State        string     `json:"state" firestore:"state"`
	NotBefore    time.Time  `json:"notBefore" firestore:"notBefore"`
	CreatedAt    time.Time  `json:"createdAt" firestore:"createdAt"`
	PublishedAt  time.Time  `json:"publishedAt,omitempty" firestore:"publishedAt,omitempty"`
	RetryAt      time.Time  `json:"retryAt,omitempty" firestore:"retryAt,omitempty"`
	Generation   int64      `json:"generation,omitempty" firestore:"generation,omitempty"`
	ExpiresAt    *time.Time `json:"expiresAt,omitempty" firestore:"expiresAt,omitempty"`
	CompletedAt  time.Time  `json:"completedAt,omitempty" firestore:"completedAt,omitempty"`
}
type watchActiveScope struct {
	SpaceID     string    `firestore:"spaceID"`
	ProjectID   string    `firestore:"projectID"`
	Environment string    `firestore:"environment"`
	Enabled     bool      `firestore:"enabled"`
	NextTick    time.Time `firestore:"nextTick"`
	Generation  int64     `firestore:"generation"`
	TickID      string    `firestore:"tickID"`
}
type WatchQueueReport struct{ Published, Processed, Examined int }

func watchChangeRecord(id string, v *WatchChange) record.Record {
	return record.NewRecordWithData(record.NewKeyWithParentAndID(watchGlobalRoot(), watchChangesCollection, id), v)
}
func watchScopeRecord(scope WatchCloudScope, v *watchActiveScope) record.Record {
	return record.NewRecordWithData(record.NewKeyWithParentAndID(watchGlobalRoot(), watchScopesCollection, watchHash([]string{scope.SpaceID, scope.ProjectID})), v)
}

// writeWatchChange performs writes only. Call it after all authorisation/source
// reads in the mutation transaction. Publishing is deliberately outside it.
func writeWatchChange(ctx context.Context, tx dal.ReadwriteTransaction, scope WatchCloudScope, kind, id, revision string, at time.Time, mutationID ...string) error {
	if scope.SpaceID == "" || scope.ProjectID == "" || kind == "" || id == "" || revision == "" || at.IsZero() {
		return watch.ErrInvalid
	}
	identity := []string{scope.SpaceID, scope.ProjectID, scope.Environment, kind, id, revision}
	identity = append(identity, mutationID...)
	eventID := watchHash(identity)
	change := WatchChange{ID: eventID, SpaceID: scope.SpaceID, ProjectID: scope.ProjectID, Environment: scope.Environment, Kind: kind, ResourceID: watchHash(id), Revision: revision, State: "pending", NotBefore: at, CreatedAt: at}
	return tx.Insert(ctx, watchChangeRecord(eventID, &change))
}
func (s *CloudWatchService) PublishChanges(ctx context.Context, limit int) (WatchQueueReport, error) {
	var result WatchQueueReport
	if s == nil || s.enqueue == nil || limit < 1 || limit > watchQueueBatch {
		return result, watch.ErrInvalid
	}
	query := dal.From(dal.NewCollectionRef(watchChangesCollection, "", watchGlobalRoot())).NewQuery().Where(dal.WhereField("state", dal.Equal, "pending")).OrderBy(dal.Ascending(dal.DocumentID())).Limit(limit).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithData(record.NewIncompleteKey(watchChangesCollection, reflect.String, watchGlobalRoot()), new(WatchChange))
	})
	reader, err := s.db.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return result, err
	}
	defer func() { _ = reader.Close() }()
	var failures []error
	for result.Examined < limit {
		row, e := reader.Next()
		if errors.Is(e, dal.ErrNoMoreRecords) || errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return result, e
		}
		result.Examined++
		change, ok := row.Data().(*WatchChange)
		if !ok || change.ID != row.Key().ID || !detectiveID(change.ID) || change.State != "pending" {
			return result, watch.ErrInvalid
		}
		delay := change.NotBefore.Sub(s.now().UTC())
		if delay < 0 {
			delay = 0
		}
		if e = s.enqueue(ctx, change.ID, delay); e != nil {
			failures = append(failures, errors.New("Watch change publication unavailable"))
			continue
		}
		e = s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			var current WatchChange
			if err := tx.Get(ctx, watchChangeRecord(change.ID, &current)); err != nil {
				return err
			}
			if current.State != "pending" {
				return nil
			}
			current.State = "queued"
			current.PublishedAt = s.now().UTC()
			current.RetryAt = current.PublishedAt
			if current.NotBefore.After(current.RetryAt) {
				current.RetryAt = current.NotBefore
			}
			current.RetryAt = current.RetryAt.Add(2 * time.Minute)
			return tx.Set(ctx, watchChangeRecord(change.ID, &current))
		})
		if e != nil {
			failures = append(failures, e)
		} else {
			result.Published++
		}
	}
	return result, errors.Join(failures...)
}
func (s *CloudWatchService) workerStore(scope WatchCloudScope) (*watch.Store, error) {
	return s.store(scope, func(ctx context.Context, tx dal.ReadTransaction) error {
		project, _ := models4datatug.NewSharedProjectRecord(scope.SpaceID, scope.ProjectID)
		if err := tx.Get(ctx, project); err != nil {
			if record.IsNotFound(err) {
				return watch.ErrNotFound
			}
			return err
		}
		return nil
	})
}

// ProcessChange is safe after a duplicate or out-of-order queue delivery. The
// event supplies routing only; all truth, source pins and authority are reread.
func (s *CloudWatchService) ProcessChange(ctx context.Context, id string) (WatchQueueReport, error) {
	var result WatchQueueReport
	if s == nil || !detectiveID(id) {
		return result, watch.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var change WatchChange
	if err := s.db.Get(ctx, watchChangeRecord(id, &change)); err != nil {
		return result, err
	}
	if change.ID != id {
		return result, watch.ErrInvalid
	}
	if change.State == "done" {
		return result, nil
	}
	if change.NotBefore.After(s.now().UTC()) {
		return result, watch.ErrConflict
	}
	scope := WatchCloudScope{SpaceID: change.SpaceID, ProjectID: change.ProjectID, Environment: change.Environment}
	var active watchActiveScope
	err := s.db.Get(ctx, watchScopeRecord(scope, &active))
	if err != nil && !record.IsNotFound(err) {
		return result, err
	}
	if change.Kind == "tick" && (err != nil || !active.Enabled || active.TickID != change.ID || active.Generation != change.Generation) {
		return s.finishWatchChange(ctx, change, scope, active.Generation, time.Time{}, false, true)
	}
	// A project-scoped engine checks each definition's own environment. The
	// registry environment is routing metadata only, never an authority grant.
	if scope.Environment == "" {
		scope.Environment = active.Environment
	}
	if scope.Environment == "" {
		return s.finishWatchChange(ctx, change, scope, active.Generation, time.Time{}, false, false)
	}

	if scope.Validate() != nil {
		return result, watch.ErrInvalid
	}
	store, err := s.workerStore(scope)
	if err != nil {
		return result, err
	}
	if change.Kind == "query" || change.Kind == "check" || change.Kind == "validator" || change.Kind == "query-validators" {
		nextCursor, e := store.RevalidateSources(ctx, watch.Scope{Namespace: scope.SpaceID, Project: scope.ProjectID}, 10, change.SourceCursor)
		if e != nil {
			return s.watchWorkerFailure(ctx, change, scope, active.Generation, e)
		}
		if nextCursor != "" {
			e = s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				var current WatchChange
				if e := tx.Get(ctx, watchChangeRecord(change.ID, &current)); e != nil {
					return e
				}
				if current.State == "done" || current.SourceCursor != change.SourceCursor {
					return nil
				}
				current.SourceCursor = nextCursor
				current.State = "pending"
				current.NotBefore = s.now().UTC()
				return tx.Set(ctx, watchChangeRecord(current.ID, &current))
			})
			if e != nil {
				return result, e
			}
			_, e = s.PublishChanges(ctx, watchQueueBatch)
			return result, e
		}
	}
	server := s.server(store, scope, watchdaemon.Credential{})
	if err = server.RunCoordinatorTick(ctx, 10); err != nil {
		return s.watchWorkerFailure(ctx, change, scope, active.Generation, err)
	}
	next, work, err := store.NextWakeup(ctx)
	if err != nil {
		return s.watchWorkerFailure(ctx, change, scope, active.Generation, err)
	}

	return s.finishWatchChange(ctx, change, scope, active.Generation, next, work, false)
}

// Source absence is not proof that a project was deleted. Only a fresh canonical
// project NotFound may stop this scope; storage/provider failures stay retryable.
func (s *CloudWatchService) watchWorkerFailure(ctx context.Context, change WatchChange, scope WatchCloudScope, generation int64, cause error) (WatchQueueReport, error) {
	project, _ := models4datatug.NewSharedProjectRecord(change.SpaceID, change.ProjectID)
	err := s.db.Get(ctx, project)
	if record.IsNotFound(err) {
		return s.finishWatchChange(ctx, change, scope, generation, time.Time{}, false, false)
	}
	if err != nil {
		return WatchQueueReport{}, err
	}
	return WatchQueueReport{}, cause
}

func (s *CloudWatchService) finishWatchChange(ctx context.Context, change WatchChange, scope WatchCloudScope, observedGeneration int64, next time.Time, work, obsolete bool) (WatchQueueReport, error) {
	var result WatchQueueReport
	err := s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		result = WatchQueueReport{}
		var current WatchChange
		if err := tx.Get(ctx, watchChangeRecord(change.ID, &current)); err != nil {
			return err
		}
		if current.State == "done" {
			return nil
		}
		project, _ := models4datatug.NewSharedProjectRecord(change.SpaceID, change.ProjectID)
		projectErr := tx.Get(ctx, project)
		if projectErr != nil && !record.IsNotFound(projectErr) {
			return projectErr
		}
		desiredWork := work && projectErr == nil
		var active watchActiveScope
		err := tx.Get(ctx, watchScopeRecord(scope, &active))
		if err != nil && !record.IsNotFound(err) {
			return err
		}
		if current.Kind == "tick" && (active.TickID != current.ID || active.Generation != current.Generation || !active.Enabled) {
			obsolete = true
		}
		at := s.now().UTC()
		var tick *WatchChange
		updateScope := !obsolete && scope.Environment != ""
		if updateScope {
			if desiredWork {
				if !next.After(at) {
					next = at.Add(time.Second)
				}
				next = next.Add(time.Second - time.Nanosecond).Truncate(time.Second)
				// A newer generation owns its wakeup even after it becomes due: an
				// older mutation may have calculated next before urgent work arrived.
				// Otherwise retain an existing future tick that already wakes no later.
				keep := active.Enabled && active.TickID != current.ID && !active.NextTick.After(next) && (active.Generation != observedGeneration || active.NextTick.After(at))
				if !keep {
					if active.Generation == int64(^uint64(0)>>1) {
						return watch.ErrCapacity
					}
					active.Generation++
					active.SpaceID, active.ProjectID, active.Environment = scope.SpaceID, scope.ProjectID, scope.Environment
					active.Enabled, active.NextTick = true, next
					active.TickID = watchHash([]string{scope.SpaceID, scope.ProjectID, "tick", strconv.FormatInt(active.Generation, 10)})
					tick = &WatchChange{ID: active.TickID, SpaceID: scope.SpaceID, ProjectID: scope.ProjectID, Environment: scope.Environment, Kind: "tick", ResourceID: "coordinator", Revision: strconv.FormatInt(active.Generation, 10), Generation: active.Generation, State: "pending", NotBefore: next, CreatedAt: at}
				}
			} else if active.Generation == observedGeneration {
				active.Enabled = false
				active.TickID = ""
			}
		}
		lifecycleScope := datatug.ProjectLifecycleScope{ActorID: "watch-coordinator", Storage: models4datatug.FirestoreStoreID, SpaceID: scope.SpaceID, Project: scope.ProjectID, Environment: scope.Environment}
		var persistReferences func() error
		if tick != nil {
			if err = s.requireCurrentWatchEnvironment(ctx, tx, scope); err != nil {
				return err
			}
			// ResourceID is a wakeup hash, not a Query/Check identity. The new
			// scheduler source declares only its exact project environment.
			persistReferences, err = PrepareProjectReferenceWrite(ctx, tx, lifecycleScope, datatug.ProjectObjectRef{Kind: "snapshot", ID: "watch-coordinator/" + projectLifecycleHash(scope)}, []datatug.ProjectObjectRef{{Kind: "environment", ID: scope.Environment}}, at)
		} else {
			persistReferences, err = prepareReferencePreservingProjectWrite(ctx, tx, lifecycleScope, at)
		}
		if err != nil {
			return err
		}
		if updateScope {
			if tick != nil {
				if err := tx.Insert(ctx, watchChangeRecord(tick.ID, tick)); err != nil {
					return err
				}
			}
			if err := tx.Set(ctx, watchScopeRecord(scope, &active)); err != nil {
				return err
			}
		}
		current.State, current.CompletedAt = "done", at
		expiresAt := at.Add(7 * 24 * time.Hour)
		current.ExpiresAt = &expiresAt
		if err := tx.Set(ctx, watchChangeRecord(change.ID, &current)); err != nil {
			return err
		}
		if err = persistReferences(); err != nil {
			return err
		}
		result.Processed = 1
		return nil
	})
	if err == nil && s.enqueue != nil {
		_, err = s.PublishChanges(ctx, watchQueueBatch)
	}
	return result, err
}

// CatchUp rotates a durable bounded registry cursor. It recovers due work even
// if a process died between a Firestore commit and Cloud Tasks publication.
func (s *CloudWatchService) CatchUp(ctx context.Context) (WatchQueueReport, error) {
	var result WatchQueueReport
	if s == nil {
		return result, watch.ErrInvalid
	}
	// Pending events are the durable initial registry: recover publication that
	// succeeded but was never consumed, including before the first scope tick.
	q := dal.From(dal.NewCollectionRef(watchChangesCollection, "", watchGlobalRoot())).NewQuery().Where(dal.NewGroupCondition(dal.And, dal.WhereField("state", dal.Equal, "queued"), dal.WhereField("retryAt", dal.LessOrEqual, s.now().UTC()))).OrderBy(dal.Ascending(dal.Field("retryAt"))).Limit(watchQueueBatch).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithData(record.NewIncompleteKey(watchChangesCollection, reflect.String, watchGlobalRoot()), new(WatchChange))
	})
	r, err := s.db.ExecuteQueryToRecordsReader(ctx, q)
	if err != nil {
		return result, err
	}
	var ids []string
	for len(ids) < watchQueueBatch {
		row, e := r.Next()
		if errors.Is(e, dal.ErrNoMoreRecords) || errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			_ = r.Close()
			return result, e
		}
		value, ok := row.Data().(*WatchChange)
		if !ok || value.ID != row.Key().ID {
			_ = r.Close()
			return result, watch.ErrInvalid
		}
		ids = append(ids, value.ID)
	}
	if err = r.Close(); err != nil {
		return result, err
	}
	for _, id := range ids {
		err = s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			var current WatchChange
			if e := tx.Get(ctx, watchChangeRecord(id, &current)); e != nil {
				return e
			}
			if current.State != "queued" || current.RetryAt.After(s.now().UTC()) {
				return nil
			}
			current.State = "pending"
			return tx.Set(ctx, watchChangeRecord(id, &current))
		})
		if err != nil {
			return result, err
		}
		result.Examined++
	}
	if err = s.recoverWatchTicks(ctx); err != nil {
		return result, err
	}
	published, err := s.PublishChanges(ctx, watchQueueBatch)
	result.Published = published.Published
	return result, err
}

// The registry is a second recovery path after terminal-event history is pruned.
// A durable rotating cursor prevents one unavailable project starving others.
func (s *CloudWatchService) recoverWatchTicks(ctx context.Context) error {
	return s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		cursor := struct {
			After string `firestore:"after"`
		}{}
		control := record.NewRecordWithData(watchGlobalControlKey("catchup"), &cursor)
		if err := tx.Get(ctx, control); err != nil && !record.IsNotFound(err) {
			return err
		}
		q := dal.From(dal.NewCollectionRef(watchScopesCollection, "", watchGlobalRoot())).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(watchQueueBatch)
		if cursor.After != "" {
			q = q.Where(dal.Comparison{Left: dal.DocumentID(), Operator: dal.GreaterThen, Right: dal.Constant{Value: cursor.After}})
		}
		reader, err := tx.ExecuteQueryToRecordsReader(ctx, q.SelectIntoRecord(func() record.Record {
			return record.NewRecordWithData(record.NewIncompleteKey(watchScopesCollection, reflect.String, watchGlobalRoot()), new(watchActiveScope))
		}))
		if err != nil {
			return err
		}
		var rows []watchActiveScope
		for len(rows) < watchQueueBatch {
			row, e := reader.Next()
			if errors.Is(e, dal.ErrNoMoreRecords) || errors.Is(e, io.EOF) {
				break
			}
			if e != nil {
				_ = reader.Close()
				return e
			}
			active, ok := row.Data().(*watchActiveScope)
			if !ok {
				_ = reader.Close()
				return watch.ErrInvalid
			}
			cursor.After = row.Key().ID.(string)
			rows = append(rows, *active)
		}
		if err = reader.Close(); err != nil {
			return err
		}
		// Buffer every Firestore read before the first recovery write.
		var recoveries []WatchChange
		for _, active := range rows {
			if !active.Enabled || active.NextTick.After(s.now().UTC()) {
				continue
			}
			scope := WatchCloudScope{SpaceID: active.SpaceID, ProjectID: active.ProjectID, Environment: active.Environment}
			if scope.Validate() != nil || active.Generation < 1 || !detectiveID(active.TickID) {
				return watch.ErrInvalid
			}
			var tick WatchChange
			err := tx.Get(ctx, watchChangeRecord(active.TickID, &tick))
			if err != nil && !record.IsNotFound(err) {
				return err
			}
			if err == nil && tick.State != "done" {
				continue
			}
			recoveries = append(recoveries, WatchChange{ID: active.TickID, SpaceID: scope.SpaceID, ProjectID: scope.ProjectID, Environment: scope.Environment, Kind: "tick", ResourceID: "coordinator", Revision: strconv.FormatInt(active.Generation, 10), Generation: active.Generation, State: "pending", NotBefore: active.NextTick, CreatedAt: s.now().UTC()})
		}
		if len(rows) < watchQueueBatch {
			cursor.After = ""
		}
		for i := range recoveries {
			if err := tx.Set(ctx, watchChangeRecord(recoveries[i].ID, &recoveries[i])); err != nil {
				return err
			}
		}
		return tx.Set(ctx, control)
	})
}

func recordWatchCatalogChange(ctx context.Context, tx dal.ReadwriteTransaction, request HostedDetectiveAction, result HostedDetectiveResponse, at time.Time) error {
	var kind, id string
	switch request.Type {
	case "save-check":
		kind = "check"
		id = result.Check.ID
	case "save-validator":
		kind = "validator"
		id = result.Validator.ID
	case "save-query-validators":
		kind = "query-validators"
		id = result.QueryValidators.QueryID
	default:
		return nil
	}
	return writeWatchChange(ctx, tx, WatchCloudScope{SpaceID: request.SpaceID, ProjectID: request.Project}, kind, id, strconv.FormatInt(result.Revision, 10), at)
}

// Global Watch coordination is server-owned extension data, never a root collection.
func watchGlobalRoot() *record.Key { return record.NewKeyWithID("ext", "datatug") }
func watchGlobalControlKey(id string) *record.Key {
	return record.NewKeyWithParentAndID(watchGlobalRoot(), "watchControl", id)
}
