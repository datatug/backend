package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestWatchEnrollmentReplayPreservesArchivedEnvironmentReferences(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	request := WatchEnrollmentRequest{OperationID: "replay-before-archive", SourceIDs: f.sourceIDs}
	created, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	if err != nil {
		t.Fatal(err)
	}
	// A revoked grant remains retained history. Removing coordination metadata
	// eliminates its active environment edge before this test seeds the archive.
	if _, err = f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: created.Enrollment.ID, ExpectedRevision: created.Enrollment.Revision}, true); err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: f.scope.SpaceID, Project: f.scope.ProjectID}
	var generation int64
	err = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		root, project := models4datatug.NewSharedLinkedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
		if err := tx.Get(ctx, root); err != nil {
			return err
		}
		state, err := readProjectLifecycleState(ctx, tx, scope, nil)
		if err != nil {
			return err
		}
		persist, err := state.prepareArchive(ctx, tx, scope, datatug.ProjectObjectRef{Kind: "environment", ID: f.scope.Environment}, true, projectLifecycleHash("retained-test-history"), f.s.now().UTC())
		if err != nil {
			return err
		}
		project.CoordinationByEnvironment = nil
		if err = tx.Set(ctx, root); err != nil {
			return err
		}
		generation = state.generation + 1
		return persist()
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	if err != nil || result.Token != "" || !result.Enrollment.Revoked {
		t.Fatalf("visibility archive revoked retained replay or renewed revoked authority: %+v %v", result.Enrollment, err)
	}
	err = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		root, project := models4datatug.NewSharedLinkedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
		if err := tx.Get(ctx, root); err != nil {
			return err
		}
		state, err := readProjectLifecycleState(ctx, tx, scope, nil)
		if err != nil {
			return err
		}
		if _, exists := project.CoordinationByEnvironment[f.scope.Environment]; !exists || state.generation <= generation {
			t.Fatal("visibility archive prevented authorized reference repair")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWatchSchedulerRechecksCurrentEnvironmentBeforeTickPersistence(t *testing.T) {
	for _, mode := range []string{"virtual demo", "removed demo environment", "unknown routed environment", "missing creator", "missing creation time", "mismatched project creation"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			ctx := context.Background()
			scope := f.scope
			if mode == "unknown routed environment" {
				scope.Environment = "not-declared"
			}
			now := f.s.now().UTC()
			change := WatchChange{ID: watchHash([]string{"scheduler-target-test", mode}), SpaceID: scope.SpaceID, ProjectID: scope.ProjectID, Environment: scope.Environment, Kind: "query", ResourceID: watchHash("opaque-routing"), Revision: "1", State: "pending", CreatedAt: now, NotBefore: now}
			err := f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				if mode == "removed demo environment" || mode == "missing creator" || mode == "missing creation time" || mode == "mismatched project creation" {
					r, grant := models4datatug.NewDetectiveDemoAdmissionRecord(scope.SpaceID, scope.ProjectID)
					if err := tx.Get(ctx, r); err != nil {
						return err
					}
					switch mode {
					case "removed demo environment":
						grant.Environments = nil
					case "missing creator":
						grant.ActorID = ""
					case "missing creation time":
						grant.CreatedAt = time.Time{}
					case "mismatched project creation":
						grant.CreatedAt = grant.CreatedAt.Add(time.Second)
					}
					if err := tx.Set(ctx, r); err != nil {
						return err
					}
				}
				return tx.Insert(ctx, watchChangeRecord(change.ID, &change))
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.s.finishWatchChange(ctx, change, scope, 0, now, true, false)
			if mode == "virtual demo" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, watch.ErrForbidden) && !errors.Is(err, ErrEnvironmentInvalid) {
				t.Fatalf("routing metadata was accepted as current target authority: %v", err)
			}
			var current WatchChange
			if err = f.s.db.Get(ctx, watchChangeRecord(change.ID, &current)); err != nil {
				t.Fatal(err)
			}
			if mode != "virtual demo" && current.State != "pending" {
				t.Fatal("failed target resolution partially completed the source")
			}
		})
	}
}
