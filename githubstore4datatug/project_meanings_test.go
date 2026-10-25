package githubstore4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func githubMeaningWrite(revision string) datatug.ProjectMeaningWrite {
	return datatug.ProjectMeaningWrite{OperationID: "add-person", IfMatch: revision, Change: datatug.ProjectMeaningAction{Action: "add-entity", ConceptID: "person", Name: "Person", Description: "A person"}}
}
func TestGitHubMeaningsDurableCASReplayAndScope(t *testing.T) {
	ctx := context.Background()
	client := &queryFake{snapshotFake: newSnapshotFake(t)}
	repo := &queryRepository{client: client}
	snapshot, err := OpenProjectSnapshot(ctx, client, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	_, catalog, err := snapshot.ProjectMeanings(ctx, "repo@owner@demo-project-1", true)
	if err != nil {
		t.Fatal(err)
	}
	if !catalog.Writable || !catalog.ReferencesComplete || catalog.Scope.Branch != "work" || catalog.Scope.Project != "repo@owner@demo-project-1" {
		t.Fatalf("scope %+v", catalog)
	}
	request := githubMeaningWrite(catalog.Revision)
	admissions := 0
	first, err := repo.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "work", request, func() error { admissions++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if first.Receipt != request.OperationID || len(first.Catalog.Entities) == 0 || admissions != 1 || client.createCount != 1 {
		t.Fatalf("ack %+v admissions %d commits %d", first, admissions, client.createCount)
	}
	// A fresh adapter proves the blob receipt after process restart; no second CAS.
	restarted := &queryRepository{client: client}
	replay, err := restarted.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "work", request, func() error { t.Fatal("replay attempted commit"); return nil })
	if err != nil || replay.Receipt != first.Receipt || client.createCount != 1 {
		t.Fatalf("replay %+v %v", replay, err)
	}
	if _, err := restarted.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "other-branch", request, func() error { return nil }); !errors.Is(err, datatug.ErrMeaningConflict) {
		t.Fatalf("copied branch receipt replayed across scope: %v", err)
	}
	changed := request
	changed.Change.Name = "Changed"
	if _, err := repo.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "work", changed, func() error { return nil }); !errors.Is(err, datatug.ErrMeaningOperationConflict) {
		t.Fatalf("operation reused %v", err)
	}
	stale := request
	stale.OperationID = "another-person"
	if _, err := repo.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "work", stale, func() error { return nil }); !errors.Is(err, datatug.ErrMeaningConflict) {
		t.Fatalf("stale accepted %v", err)
	}
	if _, err := repo.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "foreign-project", "work", request, func() error { return nil }); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf("foreign manifest %v", err)
	}
}
func TestGitHubMeaningsQuerySaveValidatesCanonicalTargetsAndDeleteReferences(t *testing.T) {
	ctx := context.Background()
	client := &queryFake{snapshotFake: newSnapshotFake(t)}
	repo := &queryRepository{client: client}
	identity := datatug.MeaningIdentity{DocumentID: "project", ConceptID: "person"}
	doc := datatug.ProjectMeaningsDocument{Version: 1, Entities: []datatug.MeaningEntity{{MeaningIdentity: identity, Origin: "project", Name: "Person", Description: "Person", Fields: []datatug.MeaningField{{MeaningIdentity: datatug.MeaningIdentity{DocumentID: "project", ConceptID: "person-name"}, Name: "Name", Description: "Person name"}}}}}
	encoded, _ := json.Marshal(doc)
	addSnapshotFile(t, client.snapshotFake, "datatug-meanings.json", string(encoded))
	body, err := os.ReadFile("testdata/query_semantic_model.json")
	if err != nil {
		t.Fatal(err)
	}
	var model datatug.QuerySemanticModel
	if err = json.Unmarshal(body, &model); err != nil {
		t.Fatal(err)
	}
	scope := datatug.MeaningScope{Storage: "github.com", Project: "repo@owner@datatug", Branch: "work"}
	model.Meaning.Concepts[0].MeaningRef = &datatug.MeaningReference{MeaningIdentity: identity, Scope: scope}
	model.Meaning.Concepts[1].MeaningRef = &datatug.MeaningReference{MeaningIdentity: doc.Entities[0].Fields[0].MeaningIdentity, Scope: scope}
	request := queryRequest()
	request.ExpectedBranchHead = createCommittedHead
	request.Query.ID = "new-person"
	request.Query.Title = "New person"
	request.Query.SemanticModel = &model
	if _, err := repo.PrepareQuerySave(ctx, "demo-project-1", "datatug-demo-project", "work", request); err != nil {
		t.Fatalf("canonical query save %v", err)
	}
	model.Meaning.Concepts[1].MeaningRef.Scope.Project = "other-project"
	if _, err := repo.PrepareQuerySave(ctx, "demo-project-1", "datatug-demo-project", "work", request); !errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		t.Fatalf("foreign reference %v", err)
	}
	model.Meaning.Concepts[1].MeaningRef.Scope = scope
	model.Meaning.Concepts[1].MeaningRef.ConceptID = "missing"
	if _, err := repo.PrepareQuerySave(ctx, "demo-project-1", "datatug-demo-project", "work", request); !errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		t.Fatalf("missing target %v", err)
	}
	model.Meaning.Concepts[1].MeaningRef.ConceptID = "person-name"
	queryBody, _ := json.Marshal(request.Query.QueryDef)
	addSnapshotFile(t, client.snapshotFake, "queries/deep/person/new-person.query.json", string(queryBody))
	snapshot, err := OpenProjectSnapshot(ctx, client, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	_, catalog, err := snapshot.ProjectMeanings(ctx, scope.Project, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"delete-field", "delete-entity"} {
		write := datatug.ProjectMeaningWrite{OperationID: "guard-" + action, IfMatch: catalog.Revision, Change: datatug.ProjectMeaningAction{Action: action, Entity: identity, Field: doc.Entities[0].Fields[0].MeaningIdentity}}
		if _, err := repo.ChangeMeanings(ctx, "demo-project-1", scope.Project, "datatug-demo-project", "work", write, func() error { return nil }); !errors.Is(err, datatug.ErrMeaningReferenced) {
			t.Fatalf("%s accepted %v", action, err)
		}
	}
}
func TestGitHubMeaningsAdmissionAndCorruptOrIncompleteSnapshot(t *testing.T) {
	ctx := context.Background()
	client := &queryFake{snapshotFake: newSnapshotFake(t)}
	repo := &queryRepository{client: client}
	snapshot, err := OpenProjectSnapshot(ctx, client, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	_, catalog, err := snapshot.ProjectMeanings(ctx, "repo@owner@demo-project-1", true)
	if err != nil {
		t.Fatal(err)
	}
	fault := errors.New("authority revoked")
	if _, err := repo.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "work", githubMeaningWrite(catalog.Revision), func() error { return fault }); !errors.Is(err, fault) || client.createCount != 0 {
		t.Fatalf("revoked authority %v", err)
	}
	client.createdError = fault
	if _, err := repo.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "work", githubMeaningWrite(catalog.Revision), func() error { return nil }); !errors.Is(err, fault) {
		t.Fatal(err)
	}
	for _, body := range []string{`{}`, `{"version":9}`, `{"version":1,"entities":[],"unknown":1}`, strings.Repeat("x", maxProjectAssetBytes+1)} {
		f := newSnapshotFake(t)
		addSnapshotFile(t, f, "datatug-meanings.json", body)
		snap, err := OpenProjectSnapshot(ctx, f, "demo-project-1", "work")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := snap.ProjectMeanings(ctx, "repo@owner@demo-project-1", true); err == nil {
			t.Fatal("invalid definition accepted")
		}
	}
	f := newSnapshotFake(t)
	addSnapshotFile(t, f, "queries/broken.query.json", "{")
	snap, err := OpenProjectSnapshot(ctx, f, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := snap.ProjectMeanings(ctx, "repo@owner@demo-project-1", true); err == nil {
		t.Fatal("broken scan marked complete")
	}
}

type meaningClientFault struct {
	*queryFake
	target     string
	at, count  int
	lost, race bool
}

func (f *meaningClientFault) GetBlob(ctx context.Context, oid string) ([]byte, error) {
	if oid == f.target {
		f.count++
		if f.count == f.at {
			return nil, errors.New("blob read failed")
		}
	}
	return f.queryFake.GetBlob(ctx, oid)
}
func (f *meaningClientFault) CreateCommitOnBranch(ctx context.Context, branch, head, message string, changes []githubauth4datatug.GitHubFileChange) (githubauth4datatug.GitHubCommit, error) {
	if f.lost || f.race {
		if f.race {
			changes = nil
		}
		_, err := f.queryFake.CreateCommitOnBranch(ctx, branch, head, message, changes)
		if err != nil {
			return githubauth4datatug.GitHubCommit{}, err
		}
		return githubauth4datatug.GitHubCommit{}, errors.New("provider response lost")
	}
	return f.queryFake.CreateCommitOnBranch(ctx, branch, head, message, changes)
}
func TestGitHubMeaningsLostCommitResponseAndConcurrentCAS(t *testing.T) {
	ctx := context.Background()
	for _, race := range []bool{false, true} {
		client := &meaningClientFault{queryFake: &queryFake{snapshotFake: newSnapshotFake(t)}, lost: !race, race: race}
		repo := &queryRepository{client: client}
		snapshot, err := OpenProjectSnapshot(ctx, client, "demo-project-1", "work")
		if err != nil {
			t.Fatal(err)
		}
		_, catalog, err := snapshot.ProjectMeanings(ctx, "repo@owner@demo-project-1", true)
		if err != nil {
			t.Fatal(err)
		}
		request := githubMeaningWrite(catalog.Revision)
		ack, err := repo.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "work", request, func() error { return nil })
		if race {
			if !errors.Is(err, datatug.ErrMeaningConflict) {
				t.Fatalf("CAS race %v", err)
			}
		} else if err != nil || ack.Receipt != request.OperationID || client.createCount != 1 {
			t.Fatalf("response recovery %+v %v commits %d", ack, err, client.createCount)
		}
	}
}
func TestGitHubMeaningSnapshotFailureBoundaries(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"meaning-read", "board-read", "board-reload", "query-read", "query-reload", "environment", "duplicate", "query-limit"} {
		t.Run(mode, func(t *testing.T) {
			base := newSnapshotFake(t)
			client := &meaningClientFault{queryFake: &queryFake{snapshotFake: base}, at: 1}
			if mode == "meaning-read" {
				addSnapshotFile(t, base, meaningsFile, `{"version":1,"entities":[]}`)
			}
			if mode == "environment" {
				addSnapshotFile(t, base, "environments/bad/bad.env.json", `{}`)
			}
			if mode == "duplicate" {
				addSnapshotFile(t, base, "queries/duplicate.query.json", `{}`)
				addSnapshotFile(t, base, "queries/duplicate.sql.json", `{}`)
			}
			oldLimit := maxListedQueryBytes
			if mode == "query-limit" {
				maxListedQueryBytes = 1
				defer func() { maxListedQueryBytes = oldLimit }()
			}
			for _, entry := range base.tree {
				if mode == "meaning-read" && strings.HasSuffix(entry.Path, meaningsFile) || (mode == "query-read" || mode == "query-reload") && strings.HasSuffix(entry.Path, ".query.json") || (mode == "board-read" || mode == "board-reload") && strings.HasPrefix(entry.Path, "demo-project-1/boards/") && (strings.HasSuffix(entry.Path, ".board.json") || strings.HasSuffix(entry.Path, "/board.json")) {
					client.target = entry.OID
					break
				}
			}
			if mode == "board-reload" || mode == "query-reload" {
				client.at = 2
			}
			snapshot, err := OpenProjectSnapshot(ctx, client, "demo-project-1", "work")
			if err != nil {
				t.Fatal(err)
			}
			if mode == "query-reload" {
				_, catalog, err := snapshot.ProjectMeanings(ctx, "repo@owner@demo-project-1", true)
				if err != nil {
					t.Fatal(err)
				}
				client.count = 0
				if _, err := (&queryRepository{client: client}).ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "work", githubMeaningWrite(catalog.Revision), func() error { return nil }); err == nil {
					t.Fatal("second projection read failed after mutation")
				}
				return
			}
			if _, _, err := snapshot.ProjectMeanings(ctx, "repo@owner@demo-project-1", true); err == nil {
				t.Fatalf("%s failure accepted", mode)
			}
			if mode == "meaning-read" {
				client.count = 0
				request := queryRequest()
				request.Query.ID = "test"
				request.Query.Title = "Test"
				request.ExpectedBranchHead = createCommittedHead
				if _, err := (&queryRepository{client: client}).PrepareQuerySave(ctx, "demo-project-1", "datatug-demo-project", "work", request); err == nil {
					t.Fatal("query save ignored meanings read failure")
				}
			}
		})
	}
	base := newSnapshotFake(t)
	client := &meaningClientFault{queryFake: &queryFake{snapshotFake: base}, at: 1}
	repo := &queryRepository{client: client}
	if _, err := repo.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "", datatug.ProjectMeaningWrite{}, func() error { return nil }); err == nil {
		t.Fatal("missing branch")
	}
	for _, entry := range base.tree {
		if strings.HasSuffix(entry.Path, "datatug-project.json") {
			client.target = entry.OID
			break
		}
	}
	if _, err := repo.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "work", datatug.ProjectMeaningWrite{}, func() error { return nil }); err == nil {
		t.Fatal("unreadable manifest")
	}
	client.target = ""
	addSnapshotFile(t, base, meaningsFile, `{"version":9}`)
	if _, err := repo.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "work", datatug.ProjectMeaningWrite{}, func() error { return nil }); err == nil {
		t.Fatal("corrupt meanings")
	}
	original := gitHubMeaningBoardSource
	defer func() { gitHubMeaningBoardSource = original }()
	gitHubMeaningBoardSource = func(datatug.Board) (datatug.MeaningBoardSource, error) {
		return datatug.MeaningBoardSource{}, errors.New("projection unavailable")
	}
	snapshot, err := OpenProjectSnapshot(ctx, newSnapshotFake(t), "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := snapshot.ProjectMeanings(ctx, "repo@owner@demo-project-1", true); err == nil {
		t.Fatal("failed board projection")
	}
}
func TestGitHubMeaningWriteInputAndCapacity(t *testing.T) {
	ctx := context.Background()
	base := newSnapshotFake(t)
	// A manifest-only project has no query, board or environment dependency.
	filtered := base.tree[:0]
	for _, entry := range base.tree {
		if strings.HasSuffix(entry.Path, "datatug-project.json") {
			filtered = append(filtered, entry)
		}
	}
	base.tree = filtered
	client := &queryFake{snapshotFake: base}
	repo := &queryRepository{client: client}
	snapshot, err := OpenProjectSnapshot(ctx, client, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	_, catalog, err := snapshot.ProjectMeanings(ctx, "repo@owner@demo-project-1", true)
	if err != nil {
		t.Fatal(err)
	}
	request := githubMeaningWrite(catalog.Revision)
	request.Change.Action = "invalid"
	if _, err := repo.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "work", request, func() error { return nil }); !errors.Is(err, facade4datatug.ErrGitHubQueryInvalid) {
		t.Fatal(err)
	}
	request = githubMeaningWrite(catalog.Revision)
	old := maxProjectAssetBytes
	maxProjectAssetBytes = 1
	defer func() { maxProjectAssetBytes = old }()
	if _, err := repo.ChangeMeanings(ctx, "demo-project-1", "repo@owner@demo-project-1", "datatug-demo-project", "work", request, func() error { return nil }); !errors.Is(err, ErrInvalidProjectSnapshot) || client.createCount != 0 {
		t.Fatalf("capacity mutation %v", err)
	}
}

func TestGitHubMeaningsLegacyReferenceProjectionPreservesRawAndStrictModernMetadata(t *testing.T) {
	ctx := context.Background()
	client := newSnapshotFake(t)
	snapshot, err := OpenProjectSnapshot(ctx, client, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	original, err := snapshot.ReadFile(ctx, "queries/tracks/tracks_by_title.sql.json")
	if err != nil {
		t.Fatal(err)
	}
	model, err := os.ReadFile("testdata/query_semantic_model.json")
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(original, &fields) != nil {
		t.Fatal("legacy fixture")
	}
	fields["semanticModel"] = model
	legacy, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	oid := testGitBlobOID(legacy)
	client.files[oid] = legacy
	for i, entry := range client.tree {
		if entry.Path == "demo-project-1/queries/tracks/tracks_by_title.sql.json" {
			client.tree[i].OID, client.tree[i].Size = oid, int64(len(legacy))
		}
	}
	snapshot, err = OpenProjectSnapshot(ctx, client, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	queries, err := snapshot.meaningQueries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, query := range queries {
		if query.ID == "tracks/tracks_by_title" {
			found = query.SemanticModel != nil && len(query.SemanticModel.Meaning.Concepts) > 0
		}
	}
	if !found {
		t.Fatal("legacy semantic references disappeared")
	}
	raw, err := snapshot.ReadFile(ctx, "queries/tracks/tracks_by_title.sql.json")
	if err != nil || string(raw) != string(legacy) {
		t.Fatal("legacy bytes changed", err)
	}
	revision, err := snapshot.ReadQueryRevision(ctx, "tracks", "tracks_by_title")
	if err != nil || revision.SaveSupported || !strings.Contains(string(revision.Query), `"widgets"`) || !strings.Contains(string(revision.Query), `"semanticModel"`) {
		t.Fatal("legacy raw read/save policy changed", err)
	}
	addSnapshotFile(t, client, "queries/broken.sql.json", `{"title":"Broken legacy","semanticModel":[]}`)
	broken, err := OpenProjectSnapshot(ctx, client, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = broken.meaningQueries(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatal("malformed legacy semantic authority admitted", err)
	}
	client.tree = client.tree[:len(client.tree)-1]
	addSnapshotFile(t, client, "queries/modern.query.json", `{"id":"modern","title":"Modern","type":"SQL","unknownMetadata":true}`)
	snapshot, err = OpenProjectSnapshot(ctx, client, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = snapshot.meaningQueries(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatal("unknown modern metadata admitted", err)
	}
}

// Legacy "<id>.sql.json" files may carry fields the strict QueryDef wire refuses
// (per-query widgets, a stored id); "<id>.query.json" files may not.
func TestMeaningQueriesLegacyAndStrictDecodingBoundary(t *testing.T) {
	ctx := context.Background()
	open := func(name, body string) (*ProjectSnapshot, error) {
		fake := newSnapshotFake(t)
		addSnapshotFile(t, fake, name, body)
		return OpenProjectSnapshot(ctx, fake, "demo-project-1", "work")
	}
	has := func(queries []datatug.MeaningQuerySource, id string) bool {
		for _, q := range queries {
			if q.ID == id {
				return true
			}
		}
		return false
	}

	snapshot, err := open("queries/legacy/zz.sql.json", `{"id":"stored","title":"Legacy","type":"SQL","widgets":[{"name":"grid"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	queries, err := snapshot.meaningQueries(ctx)
	if err != nil || !has(queries, "legacy/zz") {
		t.Fatalf("legacy .sql.json: %v %+v", err, queries)
	}

	snapshot, err = open("queries/strict/zz.query.json", `{"id":"zz","title":"Strict","type":"SQL","unknownKey":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = snapshot.meaningQueries(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf(".query.json with an unknown key: %v", err)
	}

	snapshot, err = open("queries/legacy/broken.sql.json", `{not json`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = snapshot.meaningQueries(ctx); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf("broken .sql.json: %v", err)
	}
}
