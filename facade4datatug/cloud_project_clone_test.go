package facade4datatug

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func cloneSourceFixture() models4datatug.GitHubProjectCloneSource {
	return models4datatug.GitHubProjectCloneSource{Kind: "github-project", RepositoryID: 330379815, Owner: "datatug", Name: "datatug-demo-project", Folder: "demo-project-1", Branch: "main", Commit: template4datatug.CloudDemoProjectCommit, Tree: template4datatug.CloudDemoProjectTree}
}
func demoCloneFilesFixture(t *testing.T) map[string][]byte {
	t.Helper()
	prefixed, err := template4datatug.CloudDemoProjectFiles("demo-project-1")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for name, body := range prefixed {
		files[strings.TrimPrefix(name, "demo-project-1/")] = body
	}
	return files
}

func TestCreateCloudCloneRetainsReaderInputsAndPinnedProvenance(t *testing.T) {
	db, s, _ := cloudProjectServiceFixture(t)
	// These are the server reader's delivered inputs. The real public reader
	// additionally pins meaning-use URIs before delivery; this assertion does
	// not claim those transformed files are original repository bytes.
	files := demoCloneFilesFixture(t)
	command := cloudCommand()
	command.Clone = &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
	ref, err := s.CreateCloudProject(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	if ref.CloneSource == nil || ref.CloneSource.Commit != "28cd85774c2b6823ba4ebaec101666903739bf38" || ref.CloneSource.Tree != "d6817c06088cd7bf358585aabd5619f780084a99" || ref.CloneSource.VersionStatus != "declared" || ref.CloneSource.Version != "0.1.0" {
		t.Fatalf("provenance=%+v", ref.CloneSource)
	}
	r, project := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
	if err = db.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if project.CloneSource == nil || *project.CloneSource != *ref.CloneSource || len(project.CloneFiles) == 0 {
		t.Fatal("clone provenance or source snapshot missing after reload")
	}
	gz, err := gzip.NewReader(bytes.NewReader(project.CloneFiles))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	_ = gz.Close()
	var retained map[string][]byte
	if json.Unmarshal(raw, &retained) != nil || len(retained) != len(files) {
		t.Fatal("source files lost")
	}
	for name, body := range files {
		if !bytes.Equal(retained[name], body) {
			t.Fatalf("delivered pinned input %s changed", name)
		}
	}
	detectiveService, e := NewDetectiveService(s, nil)
	if e != nil {
		t.Fatal(e)
	}
	definitions, e := detectiveService.State(context.Background(), "actor", ref.SpaceID, ref.ProjectID, "")
	if e != nil || len(definitions.Checks) != 4 || len(definitions.Scenarios) != 1 || definitions.Capabilities.CanRun || !definitions.Capabilities.CanWrite {
		t.Fatalf("copied metadata checks=%d scenarios=%d caps=%+v err=%v", len(definitions.Checks), len(definitions.Scenarios), definitions.Capabilities, e)
	}
	boards, e := detectiveService.ListProjectBoards(context.Background(), "actor", ref.SpaceID, ref.ProjectID, "dev")
	if e != nil || len(boards) != 4 {
		t.Fatalf("copied boards=%d %v", len(boards), e)
	}
	for _, board := range boards {
		if _, e = detectiveService.ReadProjectBoard(context.Background(), "actor", ref.SpaceID, ref.ProjectID, "dev", board.ID); e != nil {
			t.Fatalf("copied board %s unavailable: %v", board.ID, e)
		}
	}
	cards, e := detectiveService.ListProjectCards(context.Background(), "actor", ref.SpaceID, ref.ProjectID, "dev")
	if e != nil || len(cards) != 3 {
		t.Fatalf("copied cards=%d %v", len(cards), e)
	}
	for _, card := range cards {
		if _, e = detectiveService.ReadProjectCard(context.Background(), "actor", ref.SpaceID, ref.ProjectID, "dev", card.ID); e != nil {
			t.Fatalf("copied card %s unavailable: %v", card.ID, e)
		}
	}
	environments, e := s.ReadEnvironmentState(context.Background(), "actor", dto.EnvironmentScope{StoreID: models4datatug.FirestoreStoreID, SpaceID: &ref.SpaceID, ProjectID: ref.ProjectID})
	if e != nil || len(environments.Environments) != 5 {
		t.Fatalf("copied environments=%+v %v", environments, e)
	}
	if _, e = detectiveService.State(context.Background(), "stranger", ref.SpaceID, ref.ProjectID, ""); e == nil {
		t.Fatal("clone metadata leaked to stranger")
	}
	catalog, e := s.ReadProjectConnectionCatalog(context.Background(), "actor", ref.SpaceID, ref.ProjectID)
	if e != nil || len(catalog.Entries) < 2 || len(catalog.Format) == 0 {
		t.Fatalf("copied connection catalog=%+v err=%v", catalog, e)
	}
	queries, err := s.ListSharedProjectQueries(context.Background(), "actor", ref.SpaceID, ref.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(queries) < 60 || len(project.Connections) < 2 || len(project.EnvironmentIndex) != 5 {
		t.Fatalf("queries=%d connections=%d environments=%d", len(queries), len(project.Connections), len(project.EnvironmentIndex))
	}
	for _, q := range queries {
		read, e := s.ReadSharedProjectQuery(context.Background(), "actor", ref.SpaceID, ref.ProjectID, q.FolderPath, q.ID)
		if e != nil || len(read.Query) == 0 {
			t.Fatalf("query %s/%s unreadable: %v", q.FolderPath, q.ID, e)
		}
	}
	summary, err := s.ReadSharedProjectSummary(context.Background(), "actor", ref.SpaceID, ref.ProjectID)
	if err != nil || !bytes.Contains(summary, []byte(`"cloneSource"`)) || !bytes.Contains(summary, []byte(`"dataModels"`)) || bytes.Contains(summary, []byte(`"cloneFiles"`)) {
		t.Fatalf("summary=%s err=%v", summary, err)
	}
	replayed, err := s.CreateCloudProject(context.Background(), command)
	if err != nil || replayed.ProjectID != ref.ProjectID {
		t.Fatalf("replay=%+v err=%v", replayed, err)
	}
	changed := command
	changed.Clone = &CloudProjectClone{Source: command.Clone.Source, ReadFiles: command.Clone.ReadFiles}
	changed.Clone.Source.Commit = strings.Repeat("b", 40)
	if _, err = s.CreateCloudProject(context.Background(), changed); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("different pinned source reused command: %v", err)
	}
}

func TestCloudCloneVersionComesFromTopLevelManifest(t *testing.T) {
	files := map[string][]byte{"datatug-project.json": []byte(`{"id":"demo","title":"Demo","version":"1.2.3","dataModels":{"version":99}}`)}
	clone := &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
	prepared, err := prepareCloudClone(context.Background(), clone)
	if err != nil || prepared.source.Version != "1.2.3" || prepared.source.VersionStatus != "declared" {
		t.Fatalf("clone=%+v err=%v", prepared, err)
	}
	files["datatug-project.json"] = []byte(`{"id":"demo","title":"Demo","dataModels":{"version":99}}`)
	prepared, err = prepareCloudClone(context.Background(), clone)
	if err != nil || prepared.source.Version != "" || prepared.source.VersionStatus != "unavailable" {
		t.Fatalf("schema version mistaken for repo version: %+v %v", prepared, err)
	}
	files["datatug-project.json"] = []byte(`{"version":4}`)
	if _, err = prepareCloudClone(context.Background(), clone); !errors.Is(err, ErrSharedProjectInvalid) {
		t.Fatal("numeric or schema version accepted", err)
	}
}

func TestCloudCloneRefusesInvalidSourceAndLeavesNoProject(t *testing.T) {
	db, s, _ := cloudProjectServiceFixture(t)
	command := cloudCommand()
	source := cloneSourceFixture()
	source.Owner = "another-owner"
	called := false
	command.Clone = &CloudProjectClone{Source: source, ReadFiles: func(context.Context) (map[string][]byte, error) { called = true; return nil, nil }}
	if _, err := s.CreateCloudProject(context.Background(), command); !errors.Is(err, ErrSharedProjectInvalid) || called {
		t.Fatalf("invalid source accepted or read: %v called=%v", err, called)
	}
	if recordExists(t, db, cloudSpaceKey("spcmd1")) {
		t.Fatal("failed import created a Space")
	}
	command.Clone.Source = cloneSourceFixture()
	command.Clone.ReadFiles = func(context.Context) (map[string][]byte, error) { return nil, errors.New("source unavailable") }
	if _, err := s.CreateCloudProject(context.Background(), command); err == nil || recordExists(t, db, cloudSpaceKey("spcmd1")) {
		t.Fatal("failed source read left a Space")
	}
}

func TestCloudCloneRejectsMalformedDefinitionsBeforeWrites(t *testing.T) {
	tests := map[string]map[string][]byte{
		"empty":                 {},
		"traversal":             {"../escape": []byte(`{}`)},
		"absolute":              {"/escape": []byte(`{}`)},
		"bad manifest":          {"datatug-project.json": []byte(`[]`)},
		"bad catalog reference": {"datatug-project.json": []byte(`{"connectionCatalog":42}`)},
		"missing catalog":       {"datatug-project.json": []byte(`{"connectionCatalog":"connections/missing.json"}`)},
		"duplicate connection":  {"datatug-project.json": []byte(`{"connectionCatalog":"connections/a.json"}`), "connections/a.json": []byte(`{"connections":[{"id":"same"},{"id":"same"}]}`)},
		"missing connection ID": {"datatug-project.json": []byte(`{"connectionCatalog":"connections/a.json"}`), "connections/a.json": []byte(`{"connections":[{}]}`)},
		"bad query":             {"datatug-project.json": []byte(`{}`), "queries/bad.query.json": []byte(`{"type":"unsupported"}`)},
		"missing query body":    {"datatug-project.json": []byte(`{}`), "queries/bad.query.json": []byte(`{"type":"SQL"}`)},
		"bad query JSON":        {"datatug-project.json": []byte(`{}`), "queries/bad.query.json": []byte(`{`)},
		"bad environment":       {"datatug-project.json": []byte(`{}`), "environments/dev/dev.env.json": []byte(`{"id":"../outside"}`)},
		"bad check":             {"datatug-project.json": []byte(`{}`), "checks/missing.json": []byte(`{"id":"check"}`)},
		"bad scenario":          {"datatug-project.json": []byte(`{}`), "scenarios/missing.json": []byte(`{"id":"scenario"}`)},
		"bad board":             {"datatug-project.json": []byte(`{}`), "boards/b/board.json": []byte(`[]`)},
		"bad card":              {"datatug-project.json": []byte(`{}`), "cards/c/card.json": []byte(`[]`)},
		"bad entity":            {"datatug-project.json": []byte(`{}`), "entities/e/e.entity.json": []byte(`[]`)},
	}
	for name, files := range tests {
		t.Run(name, func(t *testing.T) {
			clone := &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
			if _, err := prepareCloudClone(context.Background(), clone); err == nil {
				t.Fatal("malformed source accepted")
			}
		})
	}
	if result, err := prepareCloudClone(context.Background(), nil); err != nil || result != nil {
		t.Fatal(result, err)
	}
}

func TestCloudClonePreservesEmptyFolderDiscoveryAndBoundsNativeDocuments(t *testing.T) {
	ctx := context.Background()
	minimal := func() map[string][]byte {
		return map[string][]byte{"datatug-project.json": []byte(`{"id":"demo","title":"Demo","access":"public"}`), "queries/reports/empty/.datatug-query-folder.json": []byte(`{"version":1,"name":"empty"}`)}
	}
	t.Run("empty folder", func(t *testing.T) {
		_, project, _ := cloudProjectServiceFixture(t)
		command := cloudCommand()
		files := minimal()
		command.Clone = &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
		ref, err := project.CreateCloudProject(ctx, command)
		if err != nil {
			t.Fatal(err)
		}
		folders, err := project.ListSharedProjectQueryFolders(ctx, "actor", ref.SpaceID, ref.ProjectID)
		if err != nil || len(folders) != 1 || folders[0] != "reports/empty" {
			t.Fatalf("empty folder discovery=%v %v", folders, err)
		}
		store, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: project})
		scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: ref.SpaceID, Project: ref.ProjectID}
		target := datatug.ProjectObjectRef{Kind: "query-folder", ID: "reports"}
		review, err := store.ReviewProjectLifecycle(ctx, scope, target)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = store.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "archive-empty-parent", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: target, Action: "archive"}}); err != nil {
			t.Fatal(err)
		}
		folders, err = project.ListSharedProjectQueryFolders(ctx, "actor", ref.SpaceID, ref.ProjectID)
		if err != nil || len(folders) != 0 {
			t.Fatalf("archived folder remained visible: %v %v", folders, err)
		}
		review, _ = store.ReviewProjectLifecycle(ctx, scope, target)
		if _, err = store.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "restore-empty-parent", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: target, Action: "restore"}}); err != nil {
			t.Fatal(err)
		}
		folders, err = project.ListSharedProjectQueryFolders(ctx, "actor", ref.SpaceID, ref.ProjectID)
		if err != nil || len(folders) != 1 {
			t.Fatalf("restored folder missing: %v %v", folders, err)
		}
	})
	for _, mode := range []string{"opaque metadata", "typed definition", "paired body"} {
		t.Run(mode, func(t *testing.T) {
			db, project, spaces := cloudProjectServiceFixture(t)
			files := minimal()
			metadata := `{"type":"SQL","text":"select 1"}`
			switch mode {
			case "opaque metadata":
				metadata = `{"type":"SQL","text":"select 1","future":"` + strings.Repeat("x", models4datatug.MaxSharedProjectQueryBytes) + `"}`
			case "typed definition":
				metadata = `{"type":"SQL","text":"` + strings.Repeat("x", 300<<10) + `"}`
			case "paired body":
				files["queries/large.query.sql"] = []byte(strings.Repeat("x", models4datatug.MaxSharedProjectQueryBytes))
			}
			files["queries/large.query.json"] = []byte(metadata)
			command := cloudCommand()
			command.Clone = &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
			if _, err := project.CreateCloudProject(ctx, command); err == nil {
				t.Fatal("oversized native query accepted")
			}
			if recordExists(t, db, cloudSpaceKey(spaces.CloudProjectSpaceID("actor", command.CommandID))) {
				t.Fatal("oversized source published Space")
			}
		})
	}
}

func TestCopiedNativeServerUsesQualifiedVisibilityIdentityAndPreservesReads(t *testing.T) {
	_, project, _ := cloudProjectServiceFixture(t)
	body := []byte(`{"id":"warehouse","title":"Warehouse","dbms":"postgres","host":"localhost"}`)
	files := map[string][]byte{"datatug-project.json": []byte(`{"id":"demo","title":"Demo","access":"public","dbServers":[{"id":"postgres/warehouse","title":"Warehouse"}]}`), "dbs/postgres/warehouse.dbserver.json": body}
	command := cloudCommand()
	command.Clone = &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
	ctx := context.Background()
	ref, err := project.CreateCloudProject(ctx, command)
	if err != nil {
		t.Fatal(err)
	}
	store, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: project})
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: ref.SpaceID, Project: ref.ProjectID}
	server := datatug.ProjectObjectRef{Kind: "server", ID: "postgres/warehouse"}
	review, err := store.ReviewProjectLifecycle(ctx, scope, server)
	if err != nil || !review.CanArchive {
		t.Fatalf("valid server rejected catalog: %+v %v", review, err)
	}
	if _, err = store.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "hide-server", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: server, Action: "archive"}}); err != nil {
		t.Fatal(err)
	}
	summary, err := project.ReadSharedProjectSummary(ctx, "actor", ref.SpaceID, ref.ProjectID)
	if err != nil || !bytes.Contains(summary, []byte(`"postgres/warehouse"`)) || !bytes.Contains(summary, []byte(`"archived":true`)) {
		t.Fatalf("normal summary lost archived server: %s %v", summary, err)
	}
	r, p := models4datatug.NewSharedProjectRecord(ref.SpaceID, ref.ProjectID)
	if err = project.db.Get(ctx, r); err != nil {
		t.Fatal(err)
	}
	retained, err := copiedProjectFiles(p.CloneFiles)
	if err != nil || !bytes.Equal(retained["dbs/postgres/warehouse.dbserver.json"], body) {
		t.Fatal("archive changed source definition", err)
	}
	review, _ = store.ReviewProjectLifecycle(ctx, scope, server)
	if _, err = store.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "restore-server", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: server, Action: "restore"}}); err != nil {
		t.Fatal(err)
	}
}
