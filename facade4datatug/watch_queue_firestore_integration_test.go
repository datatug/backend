//go:build integration

package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2firestore"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
	"google.golang.org/api/option"
)

func watchQueueFixture(t *testing.T) (*CloudWatchService, context.Context, *firestore.Client, *time.Time, *[]string, WatchCloudScope) {
	t.Helper()
	host, project := os.Getenv("FIRESTORE_EMULATOR_HOST"), os.Getenv("GCLOUD_PROJECT")
	hostname, _, err := net.SplitHostPort(host)
	if err != nil || (hostname != "127.0.0.1" && hostname != "localhost") || !strings.HasPrefix(project, "demo-") {
		t.Fatal("owned loopback emulator and demo GCLOUD_PROJECT required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	client, err := firestore.NewClientWithDatabase(ctx, project, "cloud", option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	at := time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC)
	queued := []string{}
	scope := WatchCloudScope{SpaceID: fmt.Sprintf("watch-queue-%d", time.Now().UnixNano()), ProjectID: "project", Environment: "training"}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, e := client.Collection("spaces").Doc(scope.SpaceID).Collection("ext").Doc("datatug").Collection("projects").Doc(scope.ProjectID).Collection("environments").Doc(scope.Environment).Delete(cleanup); e != nil {
			t.Error(e)
		}
		if _, e := client.Collection("spaces").Doc(scope.SpaceID).Collection("ext").Doc("datatug").Collection("projects").Doc(scope.ProjectID).Delete(cleanup); e != nil {
			t.Error(e)
		}
		for _, root := range []string{watchChangesCollection, watchScopesCollection} {
			rows, e := client.Doc("ext/datatug").Collection(root).Where("spaceID", "==", scope.SpaceID).Documents(cleanup).GetAll()
			if e != nil {
				t.Error(e)
				continue
			}
			for _, row := range rows {
				if _, e = row.Ref.Delete(cleanup); e != nil {
					t.Error(e)
				}
			}
		}
	})
	projectRow, _ := models4datatug.NewSharedProjectRecord(scope.SpaceID, scope.ProjectID)
	db := dalgo2firestore.NewDatabase("sneat", client)
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, projectRow) }); err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		store, err := dalgostore.NewProjectItemsStore(tx, scope.ProjectID, projectRow.Key())
		if err != nil {
			return err
		}
		// Queue scope is routing metadata; tick persistence must resolve a real
		// current environment through the same store as the production scheduler.
		environment := new(datatug.Environment)
		environment.ID, environment.Title = scope.Environment, "Training"
		return store.SaveEnvironment(ctx, environment)
	}); err != nil {
		t.Fatal(err)
	}
	service := &CloudWatchService{projectUIBase: func(WatchCloudScope) string { return "https://datatug.app/space/test/store/firestore/project/test" }, db: db, detective: &DetectiveService{}, now: func() time.Time { return at }, enqueue: func(_ context.Context, id string, _ time.Duration) error { queued = append(queued, id); return nil }}
	return service, ctx, client, &at, &queued, scope
}
func queueChange(t *testing.T, s *CloudWatchService, ctx context.Context, scope WatchCloudScope, id string) WatchChange {
	t.Helper()
	if err := s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return writeWatchChange(ctx, tx, scope, "watch", id, "1", s.now())
	}); err != nil {
		t.Fatal(err)
	}
	var change WatchChange
	key := watchHash([]string{scope.SpaceID, scope.ProjectID, scope.Environment, "watch", id, "1"})
	if err := s.db.Get(ctx, watchChangeRecord(key, &change)); err != nil {
		t.Fatal(err)
	}
	return change
}
func TestWatchQueueCoalescesEditsAndRejectsStaleTickAcknowledgement(t *testing.T) {
	s, ctx, client, at, _, scope := watchQueueFixture(t)
	for i := range 100 {
		event := queueChange(t, s, ctx, scope, fmt.Sprintf("edit-%d", i))
		if _, err := s.finishWatchChange(ctx, event, scope, 0, at.Add(24*time.Hour), true, false); err != nil {
			t.Fatal(err)
		}
	}
	var active watchActiveScope
	if err := s.db.Get(ctx, watchScopeRecord(scope, &active)); err != nil {
		t.Fatal(err)
	}
	if active.Generation != 1 || !active.Enabled {
		t.Fatalf("100 edits created independent scheduling chains: %+v", active)
	}
	rows, err := client.Doc("ext/datatug").Collection(watchChangesCollection).Where("spaceID", "==", scope.SpaceID).Where("kind", "==", "tick").Documents(ctx).GetAll()
	if err != nil || len(rows) != 1 {
		t.Fatalf("future logical ticks=%d error=%v", len(rows), err)
	}
	var old WatchChange
	if err = s.db.Get(ctx, watchChangeRecord(active.TickID, &old)); err != nil {
		t.Fatal(err)
	}
	urgent := queueChange(t, s, ctx, scope, "accepted-result")
	if _, err = s.finishWatchChange(ctx, urgent, scope, 1, at.Add(time.Second), true, false); err != nil {
		t.Fatal(err)
	}
	if _, err = s.finishWatchChange(ctx, old, scope, 1, at.Add(48*time.Hour), true, false); err != nil {
		t.Fatal(err)
	}
	var current watchActiveScope
	if err = s.db.Get(ctx, watchScopeRecord(scope, &current)); err != nil {
		t.Fatal(err)
	}
	if current.Generation != 2 || !current.NextTick.Equal(at.Add(time.Second)) {
		t.Fatalf("stale acknowledgement replaced urgent tick: %+v", current)
	}
}
func TestWatchQueueRecoversPublishedInitialEventWithoutConsumer(t *testing.T) {
	s, ctx, client, at, queued, scope := watchQueueFixture(t)
	event := queueChange(t, s, ctx, scope, "initial")
	if _, err := s.PublishChanges(ctx, 20); err != nil {
		t.Fatal(err)
	}
	if len(*queued) != 1 || (*queued)[0] != event.ID {
		t.Fatalf("first publication=%v", *queued)
	}
	*at = at.Add(30 * 24 * time.Hour)
	if _, err := s.CatchUp(ctx); err != nil {
		t.Fatal(err)
	}
	if len(*queued) != 2 || (*queued)[1] != event.ID {
		t.Fatalf("lost initial event was not retried with same identity: %v", *queued)
	}
	snapshot, err := client.Doc("ext/datatug").Collection(watchChangesCollection).Doc(event.ID).Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := snapshot.Data()["expiresAt"]; exists {
		t.Fatal("unprocessed event has TTL and can be lost during outage")
	}
	if _, err = s.finishWatchChange(ctx, event, scope, 0, time.Time{}, false, false); err != nil {
		t.Fatal(err)
	}
	snapshot, err = client.Doc("ext/datatug").Collection(watchChangesCollection).Doc(event.ID).Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	expiry, ok := snapshot.Data()["expiresAt"].(time.Time)
	if !ok || !expiry.Equal(at.Add(7*24*time.Hour)) {
		t.Fatalf("terminal event retention=%v", snapshot.Data()["expiresAt"])
	}
}

func TestWatchQueueDeletedProjectStopsTicksAndRetainsTerminalHistory(t *testing.T) {
	s, ctx, client, at, _, scope := watchQueueFixture(t)
	first := queueChange(t, s, ctx, scope, "create")
	if _, err := s.finishWatchChange(ctx, first, scope, 0, at.Add(time.Hour), true, false); err != nil {
		t.Fatal(err)
	}
	var active watchActiveScope
	if err := s.db.Get(ctx, watchScopeRecord(scope, &active)); err != nil {
		t.Fatal(err)
	}
	sourceEvents := []string{}
	for _, kind := range []string{"query", "check", "validator", "query-validators"} {
		sourceScope := WatchCloudScope{SpaceID: scope.SpaceID, ProjectID: scope.ProjectID}
		if err := s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return writeWatchChange(ctx, tx, sourceScope, kind, "changed-source", "2", s.now())
		}); err != nil {
			t.Fatal(err)
		}
		sourceEvents = append(sourceEvents, watchHash([]string{scope.SpaceID, scope.ProjectID, "", kind, "changed-source", "2"}))
	}
	if _, err := client.Collection("spaces").Doc(scope.SpaceID).Collection("ext").Doc("datatug").Collection("projects").Doc(scope.ProjectID).Delete(ctx); err != nil {
		t.Fatal(err)
	}
	var tick WatchChange
	if err := s.db.Get(ctx, watchChangeRecord(active.TickID, &tick)); err != nil {
		t.Fatal(err)
	}
	*at = at.Add(time.Hour)
	if _, err := s.ProcessChange(ctx, tick.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Get(ctx, watchScopeRecord(scope, &active)); err != nil {
		t.Fatal(err)
	}
	if active.Enabled || active.TickID != "" {
		t.Fatalf("removed project still recurring: %+v", active)
	}
	if err := s.db.Get(ctx, watchChangeRecord(tick.ID, &tick)); err != nil {
		t.Fatal(err)
	}
	if tick.State != "done" || tick.ExpiresAt == nil {
		t.Fatalf("removed project event not terminal: %+v", tick)
	}
	for _, id := range sourceEvents {
		if _, err := s.ProcessChange(ctx, id); err != nil {
			t.Fatal(err)
		}
		var event WatchChange
		if err := s.db.Get(ctx, watchChangeRecord(id, &event)); err != nil {
			t.Fatal(err)
		}
		if event.State != "done" || event.ExpiresAt == nil {
			t.Fatalf("deleted project source event not terminal: %+v", event)
		}
	}

}

func TestWatchQueueStaleMutationCannotReplaceNewerDueTick(t *testing.T) {
	s, ctx, _, at, _, scope := watchQueueFixture(t)
	initial := queueChange(t, s, ctx, scope, "initial-schedule")
	if _, err := s.finishWatchChange(ctx, initial, scope, 0, at.Add(24*time.Hour), true, false); err != nil {
		t.Fatal(err)
	}
	stale := queueChange(t, s, ctx, scope, "old-mutation")
	urgent := queueChange(t, s, ctx, scope, "urgent-mutation")
	if _, err := s.finishWatchChange(ctx, urgent, scope, 1, at.Add(time.Second), true, false); err != nil {
		t.Fatal(err)
	}
	var before watchActiveScope
	if err := s.db.Get(ctx, watchScopeRecord(scope, &before)); err != nil {
		t.Fatal(err)
	}
	*at = at.Add(2 * time.Second)
	if _, err := s.finishWatchChange(ctx, stale, scope, 1, at.Add(48*time.Hour), true, false); err != nil {
		t.Fatal(err)
	}
	var after watchActiveScope
	if err := s.db.Get(ctx, watchScopeRecord(scope, &after)); err != nil {
		t.Fatal(err)
	}
	if after.Generation != before.Generation || after.TickID != before.TickID || !after.NextTick.Equal(before.NextTick) {
		t.Fatalf("stale mutation superseded newer due wakeup: before%+v after%+v", before, after)
	}
}

func TestWatchQueueConcurrentUrgentMutationCanShortenNewerFutureTick(t *testing.T) {
	s, ctx, _, at, _, scope := watchQueueFixture(t)
	initial := queueChange(t, s, ctx, scope, "initial-schedule")
	if _, err := s.finishWatchChange(ctx, initial, scope, 0, at.Add(time.Hour), true, false); err != nil {
		t.Fatal(err)
	}
	old := queueChange(t, s, ctx, scope, "slow-completion")
	urgent := queueChange(t, s, ctx, scope, "urgent-completion")
	*at = at.Add(2 * time.Hour)
	if _, err := s.finishWatchChange(ctx, old, scope, 1, at.Add(48*time.Hour), true, false); err != nil {
		t.Fatal(err)
	}
	var before watchActiveScope
	if err := s.db.Get(ctx, watchScopeRecord(scope, &before)); err != nil {
		t.Fatal(err)
	}
	next := at.Add(time.Second)
	if _, err := s.finishWatchChange(ctx, urgent, scope, 1, next, true, false); err != nil {
		t.Fatal(err)
	}
	var after watchActiveScope
	if err := s.db.Get(ctx, watchScopeRecord(scope, &after)); err != nil {
		t.Fatal(err)
	}
	if after.Generation <= before.Generation || !after.NextTick.Equal(next) {
		t.Fatalf("new urgent work did not shorten newer far-future tick: before%+v after%+v", before, after)
	}
}

func TestWatchQueueCurrentEnvironmentRevocationIsAtomic(t *testing.T) {
	for _, mode := range []string{"removed-environment", "missing-detective"} {
		t.Run(mode, func(t *testing.T) {
			s, ctx, client, at, queued, scope := watchQueueFixture(t)
			initial := queueChange(t, s, ctx, scope, "initial-schedule")
			if _, err := s.finishWatchChange(ctx, initial, scope, 0, at.Add(time.Hour), true, false); err != nil {
				t.Fatal(err)
			}
			var before watchActiveScope
			if err := s.db.Get(ctx, watchScopeRecord(scope, &before)); err != nil {
				t.Fatal(err)
			}
			control, controlBefore := models4datatug.NewDetectiveDocumentRecord(scope.SpaceID, scope.ProjectID, projectLifecycleCollection, "control")
			if err := s.db.Get(ctx, control); err != nil {
				t.Fatal(err)
			}
			urgent := queueChange(t, s, ctx, scope, "urgent-after-revocation")
			queuedBefore := len(*queued)
			if mode == "removed-environment" {
				if _, err := client.Collection("spaces").Doc(scope.SpaceID).Collection("ext").Doc("datatug").Collection("projects").Doc(scope.ProjectID).Collection("environments").Doc(scope.Environment).Delete(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				s.detective = nil
			}
			if _, err := s.finishWatchChange(ctx, urgent, scope, before.Generation, at.Add(time.Second), true, false); !errors.Is(err, watch.ErrForbidden) {
				t.Fatalf("revoked current authority accepted: %v", err)
			}
			var after watchActiveScope
			if err := s.db.Get(ctx, watchScopeRecord(scope, &after)); err != nil {
				t.Fatal(err)
			}
			var retained WatchChange
			if err := s.db.Get(ctx, watchChangeRecord(urgent.ID, &retained)); err != nil {
				t.Fatal(err)
			}
			control, controlAfter := models4datatug.NewDetectiveDocumentRecord(scope.SpaceID, scope.ProjectID, projectLifecycleCollection, "control")
			if err := s.db.Get(ctx, control); err != nil {
				t.Fatal(err)
			}
			ticks, err := client.Doc("ext/datatug").Collection(watchChangesCollection).Where("spaceID", "==", scope.SpaceID).Where("kind", "==", "tick").Documents(ctx).GetAll()
			if err != nil {
				t.Fatal(err)
			}
			if after != before || !reflect.DeepEqual(retained, urgent) || !reflect.DeepEqual(controlAfter, controlBefore) || len(ticks) != 1 || len(*queued) != queuedBefore {
				t.Fatalf("refusal changed durable queue, generation, reference fence or publication: before=%+v after=%+v event=%+v ticks=%d queued=%d", before, after, retained, len(ticks), len(*queued))
			}
		})
	}
}
