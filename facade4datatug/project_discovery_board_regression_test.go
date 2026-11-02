package facade4datatug

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// This fixture uses a paid shared project, an actually saved query and board,
// and a normal lifecycle archive. No executor or network transport is installed.
func TestAstraR3MeaningDiscoveryLoadsArchivedBoardResourceShard(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	created, err := project.Create(t.Context(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("testdata/query_semantic_model.json")
	if err != nil {
		t.Fatal(err)
	}
	var model datatug.QuerySemanticModel
	if err = json.Unmarshal(data, &model); err != nil {
		t.Fatal(err)
	}
	query := embeddedDemoQueries()[0]
	query.SemanticModel = &model
	save := sharedQuerySaveRequest(created.ProjectID, "save-independent-board-query")
	save.Query = query
	if _, err = project.SaveSharedProjectQuery(t.Context(), "actor", created.SpaceID, save); err != nil {
		t.Fatal(err)
	}
	d, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = d.ConfigurePaidEnvironments(paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: created.SpaceID, ProjectID: created.ProjectID, Name: "prod", Sources: []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "invoices-db", Collection: "Invoice"}}}}}); err != nil {
		t.Fatal(err)
	}
	beforeBoard, err := d.ReadProjectMeanings(t.Context(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || len(beforeBoard.Entities) != 1 {
		t.Fatal(beforeBoard, err)
	}
	selected := map[byte]bool{}
	for _, e := range beforeBoard.Entities {
		selected[projectLifecycleShard(meaningDiscoveryRef(e.MeaningIdentity))] = true
		for _, f := range e.Fields {
			selected[projectLifecycleShard(meaningDiscoveryRef(f.MeaningIdentity))] = true
		}
	}
	request := cloudBoardRequest(CloudProjectRef{SpaceID: created.SpaceID, ProjectID: created.ProjectID}, "save-independent-board")
	request.Environment = "prod"
	request.Board.Rows[0].Cards[0].Widget.Data.(*datatug.SQLWidgetDef).SQL.QueryID = hostedQueryObject(query.FolderPath, query.ID).ID
	var boardRef datatug.ProjectObjectRef
	found := false
	for i := 0; i < 128; i++ {
		boardRef = datatug.ProjectObjectRef{Kind: "board", ID: fmt.Sprintf("independent-board-%d", i)}
		if !selected[projectLifecycleShard(boardRef)] {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("no disjoint board shard")
	}
	request.Board.ID = boardRef.ID
	if _, err = d.SaveProjectBoard(t.Context(), "actor", created.SpaceID, request); err != nil {
		t.Fatal("normal board save", err)
	}
	fullBefore, err := d.ReadProjectMeanings(t.Context(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || len(fullBefore.Entities) != 1 {
		t.Fatal(fullBefore, err)
	}
	boardResource := datatug.MeaningResource{Kind: "board", ID: boardRef.ID, Title: request.Board.Title}
	contains := func(resources []datatug.MeaningResource) bool {
		for _, r := range resources {
			if r == boardResource {
				return true
			}
		}
		return false
	}
	for _, e := range fullBefore.Entities {
		if e.Origin != "query" || !contains(e.Resources) || len(e.Fields) == 0 {
			t.Fatal("positive board entity resource", e)
		}
		for _, f := range e.Fields {
			if !contains(f.Resources) {
				t.Fatal("positive board field resource", f)
			}
		}
	}
	active, err := d.ReadProjectMeaningDiscovery(t.Context(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || !reflect.DeepEqual(active, fullBefore) {
		t.Fatal("active positive", active, err)
	}
	store, err := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: project})
	if err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID}
	review, err := store.ReviewProjectLifecycle(t.Context(), scope, boardRef)
	if err != nil || !review.CanArchive {
		t.Fatal("normal board lifecycle review", review, err)
	}
	if _, err = store.ChangeProjectLifecycle(t.Context(), scope, datatug.ProjectLifecycleWrite{OperationID: "archive-independent-board", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: boardRef, Action: "archive"}}); err != nil {
		t.Fatal(err)
	}
	archived, err := store.ListProjectLifecycle(t.Context(), scope, true)
	if err != nil || len(archived.Items) != 1 || archived.Items[0].Ref != boardRef {
		t.Fatal("persisted board archive control", archived, err)
	}
	if _, err = d.ReadProjectBoard(t.Context(), "actor", created.SpaceID, created.ProjectID, "prod", boardRef.ID); err != nil {
		t.Fatal("archive must retain direct board access", err)
	}
	fullAfter, err := d.ReadProjectMeanings(t.Context(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || !reflect.DeepEqual(fullAfter, fullBefore) {
		t.Fatal("full catalog changed", fullAfter, err)
	}
	active, err = d.ReadProjectMeaningDiscovery(t.Context(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || len(active.Entities) != 1 || active.Entities[0].Origin != "query" {
		t.Fatal("archived usage board must not hide active query-owned entity", active, err)
	}
	if active.Revision != fullBefore.Revision {
		t.Fatal("full-reference revision changed")
	}
	for _, e := range active.Entities {
		if contains(e.Resources) {
			t.Errorf("persisted archived board in shard %c remains in active entity resources", projectLifecycleShard(boardRef))
		}
		for _, f := range e.Fields {
			if contains(f.Resources) {
				t.Errorf("persisted archived board remains in active field resources")
			}
		}
	}
}
