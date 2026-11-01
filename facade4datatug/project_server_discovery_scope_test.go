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

func TestHostedServerDiscoveryPreservesViewerMetadataBoundary(t *testing.T) {
	const id = "mysql/mysql:private-host:3306"
	for _, tc := range []struct {
		name, headers string
		supported     bool
	}{
		{"servers", `,"servers":[{"id":"` + id + `"}]`, true},
		{"dbServers", `,"dbServers":[{"id":"` + id + `"}]`, true},
		{"both", `,"servers":[{"id":"` + id + `"}],"dbServers":[{"id":"` + id + `"}]`, true},
		{"empty", `,"servers":[]`, false},
		{"absent", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, service := sharedProjectQueryServiceFixture(t)
			created, err := service.Create(t.Context(), sharedCommand())
			if err != nil {
				t.Fatal(err)
			}
			files := map[string][]byte{
				"datatug-project.json":                            []byte(`{"id":"demo","title":"Demo","access":"public"` + tc.headers + `}`),
				"dbs/mysql/mysql:private-host:3306.dbserver.json": []byte(`{"id":"mysql:private-host:3306","server":{"driver":"mysql","host":"private-host","port":3306},"password":"never-release"}`),
			}
			prepared, err := prepareCloudClone(t.Context(), &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }})
			if err != nil {
				t.Fatal(err)
			}
			if err = db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				r, p := models4datatug.NewSharedLinkedProjectRecord(created.SpaceID, created.ProjectID)
				if err := tx.Get(ctx, r); err != nil {
					return err
				}
				p.CloneSource, p.CloneFiles = prepared.source, prepared.archive
				return tx.Set(ctx, r)
			}); err != nil {
				t.Fatal(err)
			}
			addProjectMember(t, db, CloudProjectRef{SpaceID: created.SpaceID, ProjectID: created.ProjectID}, "reader-contact", "reader", "viewer")
			summary, err := service.ReadSharedProjectSummary(t.Context(), "reader", created.SpaceID, created.ProjectID)
			if err != nil || strings.Contains(string(summary), "never-release") || strings.Contains(string(summary), id) != tc.supported {
				t.Fatal("existing summary boundary", string(summary), err)
			}
			rows, err := service.ReadProjectServerDiscoveryRefs(t.Context(), "reader", created.SpaceID, created.ProjectID)
			if tc.supported {
				if err != nil || len(rows) != 1 || rows[0].ID != id {
					t.Fatal("listed viewer metadata", rows, err)
				}
			} else if !errors.Is(err, dto.ErrUnsupportedCapability) || rows != nil {
				t.Fatal("unlisted source must be explicit unsupported, without a partial result", rows, err)
			}
			rows, err = service.ReadProjectServerDiscoveryRefs(t.Context(), "actor", created.SpaceID, created.ProjectID)
			if err != nil || len(rows) != 1 || rows[0].ID != id {
				t.Fatal("existing source manager lost its owning identity", rows, err)
			}
			if rows, err = service.ReadProjectServerDiscoveryRefs(t.Context(), "stranger", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) || rows != nil {
				t.Fatal("unrelated actor admitted", rows, err)
			}
			if !tc.supported {
				return
			}
			store, err := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: service})
			if err != nil {
				t.Fatal(err)
			}
			scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID}
			ref := datatug.ProjectObjectRef{Kind: "server", ID: id}
			review, err := store.ReviewProjectLifecycle(t.Context(), scope, ref)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = store.ChangeProjectLifecycle(t.Context(), scope, datatug.ProjectLifecycleWrite{OperationID: "archive-listed", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "archive"}}); err != nil {
				t.Fatal(err)
			}
			rows, err = service.ReadProjectServerDiscoveryRefs(t.Context(), "reader", created.SpaceID, created.ProjectID)
			if err != nil || rows == nil || len(rows) != 0 {
				t.Fatal("listed viewer archive projection", rows, err)
			}
		})
	}
}
