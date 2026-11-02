package facade4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func TestCloudVisibilityServerMetadataUsesExistingReaderBoundary(t *testing.T) {
	const id = "mysql/mysql:private-host:3306"
	for _, layout := range []string{"flat", "nested"} {
		for _, listed := range []bool{false, true} {
			name := layout + "/unlisted"
			if listed {
				name = layout + "/listed"
			}
			t.Run(name, func(t *testing.T) {
				db, s := sharedProjectQueryServiceFixture(t)
				created, err := s.Create(t.Context(), sharedCommand())
				if err != nil {
					t.Fatal(err)
				}
				headers := ""
				if listed {
					headers = `,"servers":[{"id":"` + id + `"}]`
				}
				filename := "dbs/mysql/mysql:private-host:3306.dbserver.json"
				if layout == "nested" {
					filename = "dbs/mysql/mysql:private-host:3306/.datatug-dbserver.json"
				}
				files := map[string][]byte{"datatug-project.json": []byte(`{"id":"demo","title":"Demo","access":"public"` + headers + `}`), filename: []byte(`{"id":"mysql:private-host:3306","title":"owner-private-label","server":{"driver":"mysql","host":"private-host","port":3306}}`)}
				prepared, err := prepareCloudClone(t.Context(), &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }})
				if err != nil {
					t.Fatal(err)
				}
				if err = db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					r, p := models4datatug.NewSharedLinkedProjectRecord(created.SpaceID, created.ProjectID)
					if e := tx.Get(ctx, r); e != nil {
						return e
					}
					p.CloneSource, p.CloneFiles = prepared.source, prepared.archive
					return tx.Set(ctx, r)
				}); err != nil {
					t.Fatal(err)
				}
				addProjectMember(t, db, CloudProjectRef{SpaceID: created.SpaceID, ProjectID: created.ProjectID}, "reader-contact", "reader", "viewer")
				store, err := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: s})
				if err != nil {
					t.Fatal(err)
				}
				scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID}
				ref := datatug.ProjectObjectRef{Kind: "server", ID: id}
				owner, err := store.ListProjectLifecycle(t.Context(), scope, false)
				if err != nil || len(owner.Items) != 1 || owner.Items[0].Ref != ref || owner.Items[0].Title != "owner-private-label" {
					t.Fatal("source-manager catalog control", owner, err)
				}
				review, err := store.ReviewProjectLifecycle(t.Context(), scope, ref)
				if err != nil || !review.CanArchive {
					t.Fatal("source-manager review control", review, err)
				}
				summary, err := s.ReadSharedProjectSummary(t.Context(), "reader", created.SpaceID, created.ProjectID)
				if err != nil || strings.Contains(string(summary), id) != listed {
					t.Fatal("existing summary control", string(summary), err)
				}
				scope.ActorID = "reader"
				catalog, listErr := store.ListProjectLifecycle(t.Context(), scope, false)
				readerReview, reviewErr := store.ReviewProjectLifecycle(t.Context(), scope, ref)
				if listed {
					if listErr != nil || len(catalog.Items) != 1 || catalog.Items[0].Ref != ref || catalog.Items[0].Title != id || reviewErr != nil || readerReview.Target.Ref != ref || readerReview.Target.Title != id || readerReview.CanArchive || readerReview.CanRestore {
						t.Fatal("listed reader metadata or permissions", catalog, listErr, readerReview, reviewErr)
					}
				} else if !errors.Is(listErr, dto.ErrUnsupportedCapability) || len(catalog.Items) != 0 || !errors.Is(reviewErr, dto.ErrUnsupportedCapability) || readerReview.Target.Ref.Kind != "" {
					t.Fatal("unlisted native metadata escaped through lifecycle", catalog, listErr, readerReview, reviewErr)
				}
				scope.ActorID = "stranger"
				catalog, err = store.ListProjectLifecycle(t.Context(), scope, false)
				if !errors.Is(err, ErrSharedProjectUnauthorized) || len(catalog.Items) != 0 {
					t.Fatal("stranger catalog control", catalog, err)
				}
			})
		}
	}
}

func TestCloudVisibilityRejectsDuplicateNativeServerLayouts(t *testing.T) {
	db, s := sharedProjectQueryServiceFixture(t)
	created, err := s.Create(t.Context(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"id":"mysql:duplicate:3306","server":{"driver":"mysql","host":"duplicate","port":3306}}`
	files := map[string][]byte{"datatug-project.json": []byte(`{"id":"demo","title":"Demo","access":"public"}`), "dbs/mysql/mysql:duplicate:3306.dbserver.json": []byte(body), "dbs/mysql/mysql:duplicate:3306/.datatug-dbserver.json": []byte(body)}
	prepared, err := prepareCloudClone(t.Context(), &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, p := models4datatug.NewSharedLinkedProjectRecord(created.SpaceID, created.ProjectID)
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		p.CloneSource, p.CloneFiles = prepared.source, prepared.archive
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	store, err := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: s})
	if err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID}
	catalog, err := store.ListProjectLifecycle(t.Context(), scope, false)
	if !errors.Is(err, datatug.ErrProjectUsageIncomplete) || len(catalog.Items) != 0 {
		t.Fatal("ambiguous native layout produced an unstable catalog", catalog, err)
	}
}

func TestCloudVisibilityRetainsSupportedDualLayoutDataModel(t *testing.T) {
	db, s := sharedProjectQueryServiceFixture(t)
	created, err := s.Create(t.Context(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	// Core's model store explicitly supports agreeing flat and nested files.
	const body = `{"id":"owned-model","title":"Owned model"}`
	files := map[string][]byte{"datatug-project.json": []byte(`{"id":"demo","title":"Demo","access":"public"}`), "dbmodels/owned-model.dbmodel.json": []byte(body), "dbmodels/owned-model/owned-model.dbmodel.json": []byte(body)}
	prepared, err := prepareCloudClone(t.Context(), &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, p := models4datatug.NewSharedLinkedProjectRecord(created.SpaceID, created.ProjectID)
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		p.CloneSource, p.CloneFiles = prepared.source, prepared.archive
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	store, err := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: s})
	if err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID}
	catalog, err := store.ListProjectLifecycle(t.Context(), scope, false)
	ref := datatug.ProjectObjectRef{Kind: "data-model", ID: "owned-model"}
	if err != nil || len(catalog.Items) != 1 || catalog.Items[0].Ref != ref || catalog.Items[0].Title != "Owned model" {
		t.Fatal("supported data-model layout lost lifecycle availability", catalog, err)
	}
}
