package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

// Compare the two actual ordinary-reader service contracts over identical stored
// source; the uppercase ID case must not become new disclosure authority.
func TestAstraR3ViewerHeaderAuthorityMatchesExistingSummary(t *testing.T) {
	const id = "mysql/mysql:private-host:3306"
	for _, header := range []string{"servers", "dbServers"} {
		for _, idKey := range []string{"id", "ID"} {
			t.Run(header+"/"+idKey, func(t *testing.T) {
				db, service := sharedProjectQueryServiceFixture(t)
				created, err := service.Create(t.Context(), sharedCommand())
				if err != nil {
					t.Fatal(err)
				}
				files := map[string][]byte{
					"datatug-project.json":                            []byte(`{"id":"demo","title":"Demo","access":"public","` + header + `":[{"` + idKey + `":"` + id + `"}]}`),
					"dbs/mysql/mysql:private-host:3306.dbserver.json": []byte(`{"id":"mysql:private-host:3306","server":{"driver":"mysql","host":"private-host","port":3306},"password":"never-release"}`),
				}
				prepared, err := prepareCloudClone(t.Context(), &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }})
				if err != nil {
					t.Fatal(err)
				}
				err = db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					r, p := models4datatug.NewSharedLinkedProjectRecord(created.SpaceID, created.ProjectID)
					if e := tx.Get(ctx, r); e != nil {
						return e
					}
					p.CloneSource, p.CloneFiles = prepared.source, prepared.archive
					return tx.Set(ctx, r)
				})
				if err != nil {
					t.Fatal(err)
				}
				addProjectMember(t, db, CloudProjectRef{SpaceID: created.SpaceID, ProjectID: created.ProjectID}, "reader-contact", "reader", "viewer")
				summary, summaryErr := service.ReadSharedProjectSummary(t.Context(), "reader", created.SpaceID, created.ProjectID)
				rows, discoveryErr := service.ReadProjectServerDiscoveryRefs(t.Context(), "reader", created.SpaceID, created.ProjectID)
				if idKey == "id" {
					if summaryErr != nil || !strings.Contains(string(summary), id) || discoveryErr != nil || len(rows) != 1 || rows[0].ID != id {
						t.Fatalf("canonical positive: summary=%s error=%v refs=%+v error=%v", summary, summaryErr, rows, discoveryErr)
					}
				} else {
					if !errors.Is(summaryErr, ErrSharedProjectQueryUnavailable) || strings.Contains(string(summary), id) {
						t.Fatalf("existing summary control: %s %v", summary, summaryErr)
					}
					if !errors.Is(discoveryErr, dto.ErrUnsupportedCapability) || rows != nil {
						t.Errorf("summary refused noncanonical header, but viewer discovery returned refs=%+v error=%v; want explicit unsupported and nil output", rows, discoveryErr)
					}
				}
				manager, managerErr := service.ReadProjectServerDiscoveryRefs(t.Context(), "actor", created.SpaceID, created.ProjectID)
				if managerErr != nil || len(manager) != 1 || manager[0].ID != id {
					t.Fatal("existing source manager positive", manager, managerErr)
				}
				stranger, strangerErr := service.ReadProjectServerDiscoveryRefs(t.Context(), "stranger", created.SpaceID, created.ProjectID)
				if !errors.Is(strangerErr, ErrSharedProjectUnauthorized) || stranger != nil {
					t.Fatal("foreign actor control", stranger, strangerErr)
				}
			})
		}
	}
}

// Exercise saved-query ingestion and persisted lifecycle storage, not a manually
// constructed archive map. Choose disjoint shards deterministically.
func TestAstraR3MeaningDiscoveryLoadsArchivedOwningQueryShard(t *testing.T) {
	_, service, space, project, _ := meaningFixture(t)
	data, err := os.ReadFile("testdata/query_semantic_model.json")
	if err != nil {
		t.Fatal(err)
	}
	var model datatug.QuerySemanticModel
	if err = json.Unmarshal(data, &model); err != nil {
		t.Fatal(err)
	}
	request := sharedQuerySaveRequest(project, "save-independent-discovery-query")
	request.Query.SemanticModel = &model
	var queryRef datatug.ProjectObjectRef
	found := false
	for i := 0; i < 128; i++ {
		request.Query.ID = fmt.Sprintf("independent-discovery-%d", i)
		queryRef = hostedQueryObject(request.Query.FolderPath, request.Query.ID)
		preview, e := datatug.BuildProjectMeaningsCatalog(datatug.ProjectMeaningsDocument{Version: 1}, []datatug.MeaningQuerySource{{ID: queryRef.ID, Title: request.Query.Title, SemanticModel: &model}}, nil, projectMeaningScope(space, project), true, true)
		if e != nil {
			t.Fatal(e)
		}
		if len(preview.Entities) == 0 {
			t.Fatal("missing semantic fixture")
		}
		found = true
		for _, entity := range preview.Entities {
			if projectLifecycleShard(meaningDiscoveryRef(entity.MeaningIdentity)) == projectLifecycleShard(queryRef) {
				found = false
			}
			for _, field := range entity.Fields {
				if projectLifecycleShard(meaningDiscoveryRef(field.MeaningIdentity)) == projectLifecycleShard(queryRef) {
					found = false
				}
			}
		}
		if found {
			break
		}
	}
	if !found {
		t.Fatal("no disjoint-shard fixture")
	}
	if _, err = service.SaveSharedProjectQuery(t.Context(), "actor", space, request); err != nil {
		t.Fatal(err)
	}
	fullBefore, err := service.ReadProjectMeanings(t.Context(), "actor", space, project)
	if err != nil || len(fullBefore.Entities) != 1 {
		t.Fatal(fullBefore, err)
	}
	active, err := service.ReadProjectMeaningDiscovery(t.Context(), "actor", space, project)
	if err != nil || !reflect.DeepEqual(active, fullBefore) {
		t.Fatal("active positive", active, err)
	}
	for _, e := range fullBefore.Entities {
		if e.Origin != "query" || projectLifecycleShard(meaningDiscoveryRef(e.MeaningIdentity)) == projectLifecycleShard(queryRef) {
			t.Fatal("actual source differs from chosen query fixture", e)
		}
		for _, f := range e.Fields {
			if projectLifecycleShard(meaningDiscoveryRef(f.MeaningIdentity)) == projectLifecycleShard(queryRef) {
				t.Fatal("actual field shard overlaps")
			}
		}
	}
	store, err := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: service})
	if err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: space, Project: project}
	review, err := store.ReviewProjectLifecycle(t.Context(), scope, queryRef)
	if err != nil || !review.CanArchive {
		t.Fatal(review, err)
	}
	if _, err = store.ChangeProjectLifecycle(t.Context(), scope, datatug.ProjectLifecycleWrite{OperationID: "archive-independent-query", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: queryRef, Action: "archive"}}); err != nil {
		t.Fatal(err)
	}
	archived, err := store.ListProjectLifecycle(t.Context(), scope, true)
	if err != nil || len(archived.Items) != 1 || archived.Items[0].Ref != queryRef {
		t.Fatal("persisted archive control", archived, err)
	}
	if _, err = service.ReadSharedProjectQuery(t.Context(), "actor", space, project, request.Query.FolderPath, request.Query.ID); err != nil {
		t.Fatal("archive must retain direct query access", err)
	}
	fullAfter, err := service.ReadProjectMeanings(t.Context(), "actor", space, project)
	if err != nil || !reflect.DeepEqual(fullAfter, fullBefore) {
		t.Fatal("full reference catalog changed", fullAfter, err)
	}
	active, err = service.ReadProjectMeaningDiscovery(t.Context(), "actor", space, project)
	if err != nil || len(active.Entities) != 0 {
		t.Fatalf("archived query shard %c was absent from meaning/field shards: discovery retained %d entity, err=%v", projectLifecycleShard(queryRef), len(active.Entities), err)
	}
}
