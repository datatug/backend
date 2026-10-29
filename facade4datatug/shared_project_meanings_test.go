package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func meaningFixture(t *testing.T) (dal.DB, *SharedProjectService, string, string, datatug.ProjectMeaningsCatalog) {
	t.Helper()
	db, s := sharedProjectQueryServiceFixture(t)
	created, err := s.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.ReadProjectMeanings(context.Background(), "actor", created.SpaceID, created.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Writable || !c.ReferencesComplete || len(c.Entities) != 0 || c.Revision == "" {
		t.Fatalf("empty catalog: %+v", c)
	}
	return db, s, created.SpaceID, created.ProjectID, c
}
func meaningWrite(id, revision, concept, name string) datatug.ProjectMeaningWrite {
	return datatug.ProjectMeaningWrite{OperationID: id, IfMatch: revision, Change: datatug.ProjectMeaningAction{Action: "add-entity", ConceptID: concept, Name: name, Description: name + " definition"}}
}

func TestProjectMeaningsReplayAfterArchiveLeavesCatalogAndFenceUnchanged(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	catalog, err := f.project.ReadProjectMeanings(f.ctx, f.scope.ActorID, f.scope.SpaceID, f.scope.Project)
	if err != nil {
		t.Fatal(err)
	}
	request := meaningWrite("replay-after-archive", catalog.Revision, "person", "Person")
	first, err := f.project.ChangeProjectMeanings(f.ctx, f.scope.ActorID, f.scope.SpaceID, f.scope.Project, request)
	if err != nil {
		t.Fatal(err)
	}
	f.change(f.query, "archive", "unrelated-query-archive")
	before := map[string]*models4datatug.DetectiveDocument{}
	for collection, id := range map[string]string{projectLifecycleCollection: "control", projectMeaningsCollection: projectMeaningsDocumentID} {
		r, doc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, collection, id)
		if err = f.db.Get(f.ctx, r); err != nil {
			t.Fatal(err)
		}
		before[collection] = doc
	}
	replay, err := f.project.ChangeProjectMeanings(f.ctx, f.scope.ActorID, f.scope.SpaceID, f.scope.Project, request)
	if err != nil || replay.Receipt != first.Receipt || !reflect.DeepEqual(replay.Catalog, first.Catalog) {
		t.Fatalf("retained success not replayable after archive: %+v %v", replay, err)
	}
	for collection, id := range map[string]string{projectLifecycleCollection: "control", projectMeaningsCollection: projectMeaningsDocumentID} {
		r, doc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.Project, collection, id)
		if err = f.db.Get(f.ctx, r); err != nil || !reflect.DeepEqual(doc, before[collection]) {
			t.Fatalf("replay rewrote %s: %v", collection, err)
		}
	}
}
func TestProjectMeaningsDurableScopedRevisionReplay(t *testing.T) {
	_, s, space, project, c := meaningFixture(t)
	ctx := context.Background()
	req := meaningWrite("add-person", c.Revision, "person", "Person")
	first, err := s.ChangeProjectMeanings(ctx, "actor", space, project, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.Receipt != req.OperationID || len(first.Catalog.Entities) != 1 || first.Catalog.Revision == c.Revision {
		t.Fatalf("ack: %+v", first)
	}
	restarted := *s
	loaded, err := restarted.ReadProjectMeanings(ctx, "actor", space, project)
	if err != nil || !reflect.DeepEqual(loaded, first.Catalog) {
		t.Fatalf("durable reopen: %+v %v", loaded, err)
	}
	replay, err := restarted.ChangeProjectMeanings(ctx, "actor", space, project, req)
	if err != nil || replay.Receipt != first.Receipt || !reflect.DeepEqual(replay.Catalog, loaded) {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	conflicting := req
	conflicting.Change.Name = "Changed"
	if _, err = s.ChangeProjectMeanings(ctx, "actor", space, project, conflicting); !errors.Is(err, datatug.ErrMeaningOperationConflict) {
		t.Fatalf("operation reuse accepted: %v", err)
	}
	stale := meaningWrite("stale-person", c.Revision, "other", "Other")
	if _, err = s.ChangeProjectMeanings(ctx, "actor", space, project, stale); !errors.Is(err, datatug.ErrMeaningConflict) {
		t.Fatalf("stale revision accepted: %v", err)
	}
	for _, scope := range [][3]string{{"stranger", space, project}, {"actor", "foreign", project}, {"actor", space, "foreign"}} {
		if _, err = s.ReadProjectMeanings(ctx, scope[0], scope[1], scope[2]); err == nil {
			t.Fatalf("foreign scope accepted: %v", scope)
		}
	}
}
func TestProjectMeaningsQueryReferencesGuardFieldAndEntityDeletion(t *testing.T) {
	_, s, space, project, c := meaningFixture(t)
	ctx := context.Background()
	added, err := s.ChangeProjectMeanings(ctx, "actor", space, project, meaningWrite("add-person", c.Revision, "person", "Person"))
	if err != nil {
		t.Fatal(err)
	}
	entity := datatug.MeaningIdentity{DocumentID: "project", ConceptID: "person"}
	field := datatug.MeaningIdentity{DocumentID: "project", ConceptID: "person-name"}
	added, err = s.ChangeProjectMeanings(ctx, "actor", space, project, datatug.ProjectMeaningWrite{OperationID: "add-person-name", IfMatch: added.Catalog.Revision, Change: datatug.ProjectMeaningAction{Action: "add-field", Entity: entity, ConceptID: field.ConceptID, Name: "Name", Description: "Person name"}})
	if err != nil {
		t.Fatal(err)
	}
	bytes, err := os.ReadFile("testdata/query_semantic_model.json")
	if err != nil {
		t.Fatal(err)
	}
	var model datatug.QuerySemanticModel
	if err = json.Unmarshal(bytes, &model); err != nil {
		t.Fatal(err)
	}
	scope := projectMeaningScope(space, project)
	model.Meaning.Concepts[0].MeaningRef = &datatug.MeaningReference{MeaningIdentity: entity, Scope: scope}
	model.Meaning.Concepts[1].MeaningRef = &datatug.MeaningReference{MeaningIdentity: field, Scope: scope}
	q := sharedQuerySaveRequest(project, "save-meaning-query")
	q.Query.SemanticModel = &model
	saved, err := s.SaveSharedProjectQuery(ctx, "actor", space, q)
	if err != nil {
		t.Fatal(err)
	}
	c, err = s.ReadProjectMeanings(ctx, "actor", space, project)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"delete-field", "delete-entity"} {
		_, err = s.ChangeProjectMeanings(ctx, "actor", space, project, datatug.ProjectMeaningWrite{OperationID: "guard-" + action, IfMatch: c.Revision, Change: datatug.ProjectMeaningAction{Action: action, Entity: entity, Field: field}})
		if !errors.Is(err, datatug.ErrMeaningReferenced) {
			t.Fatalf("referenced %s deletion accepted: %v", action, err)
		}
	}
	// A query update must validate exact project identity before it can replace a reference.
	model.Meaning.Concepts[1].MeaningRef.Scope.Project = "other-project"
	q.OperationID = "foreign-meaning-query"
	q.IfNoneMatch = false
	q.IfMatch = saved.Revision
	if _, err = s.SaveSharedProjectQuery(ctx, "actor", space, q); !errors.Is(err, ErrSharedProjectQueryInvalid) {
		t.Fatalf("foreign reference accepted: %v", err)
	}
	model.Meaning.Concepts[1].MeaningRef.Scope = scope
	model.Meaning.Concepts[1].MeaningRef.ConceptID = "missing"
	if _, err = s.SaveSharedProjectQuery(ctx, "actor", space, q); !errors.Is(err, ErrSharedProjectQueryInvalid) {
		t.Fatalf("missing field accepted: %v", err)
	}
	// Removing a current query reference is not proof about retained history.
	q.Query.SemanticModel = nil
	q.OperationID = "unlink-meaning-query"
	if _, err = s.SaveSharedProjectQuery(ctx, "actor", space, q); err != nil {
		t.Fatal(err)
	}
	c, err = s.ReadProjectMeanings(ctx, "actor", space, project)
	if err != nil {
		t.Fatal(err)
	}
	if c.LifecycleComplete {
		t.Fatal("narrow query catalog claimed complete lifecycle coverage")
	}
	_, err = s.ChangeProjectMeanings(ctx, "actor", space, project, datatug.ProjectMeaningWrite{OperationID: "delete-person", IfMatch: c.Revision, Change: datatug.ProjectMeaningAction{Action: "delete-entity", Entity: entity}})
	if !errors.Is(err, datatug.ErrProjectObjectReferenced) {
		t.Fatalf("entity implicitly deleted its fields: %v", err)
	}
	_, err = s.ChangeProjectMeanings(ctx, "actor", space, project, datatug.ProjectMeaningWrite{OperationID: "delete-person-field", IfMatch: c.Revision, Change: datatug.ProjectMeaningAction{Action: "delete-field", Entity: entity, Field: field}})
	if !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatalf("unknown retained usage permitted deletion: %v", err)
	}
	retained, err := s.ReadProjectMeanings(ctx, "actor", space, project)
	if err != nil || len(retained.Entities) != 1 || len(retained.Entities[0].Fields) != 1 {
		t.Fatalf("refusal changed meanings: %+v %v", retained, err)
	}
}
func TestProjectMeaningsIncompleteScanAndAtomicFailure(t *testing.T) {
	db, s, space, project, c := meaningFixture(t)
	ctx := context.Background()
	added, err := s.ChangeProjectMeanings(ctx, "actor", space, project, meaningWrite("add-person", c.Revision, "person", "Person"))
	if err != nil {
		t.Fatal(err)
	}
	base := s.db
	s.db = assetOrderDB{DB: base, failCollection: projectMeaningsCollection, failWrite: true}
	_, err = s.ChangeProjectMeanings(ctx, "actor", space, project, meaningWrite("failed-person", added.Catalog.Revision, "other", "Other"))
	if err == nil {
		t.Fatal("failed storage acknowledged")
	}
	s.db = base
	after, err := s.ReadProjectMeanings(ctx, "actor", space, project)
	if err != nil || !reflect.DeepEqual(after, added.Catalog) {
		t.Fatalf("mutation survived rollback %+v %v", after, err)
	}
	// A capped query list is never declared complete or used to allow deletion.
	err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i <= maxSharedProjectQueryList; i++ {
			id := "query" + strconv.Itoa(i)
			r, v := models4datatug.NewSharedProjectQueryRecord(space, project, "~", id)
			q := sharedQuerySaveRequest(project, "unused").Query
			q.ID = id
			*v = models4datatug.SharedProjectQuery{Version: 1, SpaceID: space, ProjectID: project, FolderPath: "~", QueryID: id, Query: q, Revision: models4datatug.SharedProjectQueryRevision(q), UpdatedAt: sharedTestTime}
			if err := tx.Insert(ctx, r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReadProjectMeanings(ctx, "actor", space, project); !errors.Is(err, datatug.ErrMeaningIncomplete) {
		t.Fatalf("incomplete scan accepted: %v", err)
	}
	if _, err = s.ChangeProjectMeanings(ctx, "actor", space, project, datatug.ProjectMeaningWrite{OperationID: "delete-person", IfMatch: after.Revision, Change: datatug.ProjectMeaningAction{Action: "delete-entity", Entity: after.Entities[0].MeaningIdentity}}); !errors.Is(err, datatug.ErrMeaningIncomplete) {
		t.Fatalf("incomplete delete accepted: %v", err)
	}
}
func TestProjectMeaningsDemoReadOnly(t *testing.T) {
	s, request, space := assetFixture(t)
	ctx := context.Background()
	catalog, err := s.project.ReadProjectMeanings(ctx, "actor", space, request.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Writable {
		t.Fatal("demo catalog writable")
	}
	if _, err = s.project.ChangeProjectMeanings(ctx, "actor", space, request.ProjectID, meaningWrite("add-person", catalog.Revision, "person", "Person")); !errors.Is(err, datatug.ErrMeaningReadOnly) {
		t.Fatalf("demo write accepted: %v", err)
	}
}

func TestProjectMeaningsProviderFailureBoundaries(t *testing.T) {
	db, s, space, project, c := meaningFixture(t)
	ctx := context.Background()
	fault := errors.New("source unavailable")
	for _, service := range []*SharedProjectService{nil, {}} {
		if _, err := service.ReadProjectMeanings(ctx, "actor", space, project); err == nil {
			t.Fatal("invalid service read")
		}
		if _, err := service.ChangeProjectMeanings(ctx, "actor", space, project, meaningWrite("add-person", c.Revision, "person", "Person")); err == nil {
			t.Fatal("invalid service write")
		}
	}
	if _, err := s.ChangeProjectMeanings(ctx, "stranger", space, project, meaningWrite("add-person", c.Revision, "person", "Person")); err == nil {
		t.Fatal("unauthorized write")
	}
	viewer := contactFixtureRef(space, "assigned-viewer")
	seedProjectContact(t, db, viewer, "viewer-user", true)
	linkActivityContact(t, db, projectFixtureRef(space, project), viewer, string(models4datatug.ProjectRoleViewer))
	if read, err := s.ReadProjectMeanings(ctx, "viewer-user", space, project); err != nil || read.Writable {
		t.Fatalf("viewer catalog: %+v %v", read, err)
	}
	originalNow := s.now
	s.now = func() time.Time { return time.Time{} }
	if _, err := s.ReadProjectMeanings(ctx, "actor", space, project); err == nil {
		t.Fatal("zero acceptance clock")
	}
	s.now = originalNow
	paid := s.paid
	s.paid = nil
	if read, err := s.ReadProjectMeanings(ctx, "actor", space, project); err != nil || read.Writable {
		t.Fatalf("expired service read %+v %v", read, err)
	}
	if _, err := s.ChangeProjectMeanings(ctx, "actor", space, project, meaningWrite("add-person", c.Revision, "person", "Person")); err == nil {
		t.Fatal("expired service write")
	}
	s.paid = paid
	// A provider error remains an error rather than quietly becoming read-only.
	s.db = detectivePersistenceFaultDB{DB: db, collection: projectMeaningsCollection, err: fault}
	if _, err := s.ReadProjectMeanings(ctx, "actor", space, project); !errors.Is(err, fault) {
		t.Fatal(err)
	}
	if _, err := s.ChangeProjectMeanings(ctx, "actor", space, project, meaningWrite("add-person", c.Revision, "person", "Person")); !errors.Is(err, fault) {
		t.Fatal(err)
	}
	q := sharedQuerySaveRequest(project, "catalog-read-fault")
	if _, err := s.SaveSharedProjectQuery(ctx, "actor", space, q); !errors.Is(err, fault) {
		t.Fatal(err)
	}
	s.db = detectivePersistenceFaultDB{DB: db, collection: projectMeaningsCollection, write: true, err: fault}
	if _, err := s.SaveSharedProjectQuery(ctx, "actor", space, q); !errors.Is(err, fault) {
		t.Fatalf("query catalog fence failure: %v", err)
	}
	s.db = db
	r, stored := models4datatug.NewDetectiveDocumentRecord(space, project, projectMeaningsCollection, projectMeaningsDocumentID)
	*stored = models4datatug.DetectiveDocument{Version: 1, SpaceID: space, ProjectID: project, Kind: projectMeaningsCollection, ID: projectMeaningsDocumentID, Revision: 1, Payload: []byte(`{"version":9}`), UpdatedAt: sharedTestTime}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Insert(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadProjectMeanings(ctx, "actor", space, project); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatal(err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, r.Key()) }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeProjectMeanings(ctx, "actor", space, project, datatug.ProjectMeaningWrite{OperationID: "invalid-change", IfMatch: c.Revision, Change: datatug.ProjectMeaningAction{Action: "unknown"}}); !errors.Is(err, ErrSharedProjectQueryInvalid) {
		t.Fatal(err)
	}
	// Pure provider projection failures before/after apply cannot acknowledge or persist a write.
	originalProjection := projectMeaningProjection
	defer func() { projectMeaningProjection = originalProjection }()
	for _, failAt := range []int{1, 2} {
		calls := 0
		projectMeaningProjection = func(d datatug.ProjectMeaningsDocument, q []datatug.MeaningQuerySource, b []datatug.MeaningBoardSource, sc datatug.MeaningScope, w, complete bool) (datatug.ProjectMeaningsCatalog, error) {
			calls++
			if calls == failAt {
				return datatug.ProjectMeaningsCatalog{}, fault
			}
			return originalProjection(d, q, b, sc, w, complete)
		}
		if _, err := s.ChangeProjectMeanings(ctx, "actor", space, project, meaningWrite("projection-failure", c.Revision, "person", "Person")); !errors.Is(err, fault) {
			t.Fatal(err)
		}
	}
	projectMeaningProjection = originalProjection
	clockReads := 0
	s.now = func() time.Time {
		clockReads++
		if clockReads == 1 {
			return sharedTestTime
		}
		return sharedTestTime.AddDate(100, 0, 0)
	}
	if _, err := s.ChangeProjectMeanings(ctx, "actor", space, project, meaningWrite("expired-during-scan", c.Revision, "person", "Person")); err == nil {
		t.Fatal("expired grant survived complete scan")
	}
	s.now = originalNow
	s.paid.Owner = failingPaidOwner{err: fault}
	if _, err := s.ReadProjectMeanings(ctx, "actor", space, project); !errors.Is(err, fault) {
		t.Fatalf("paid provider error: %v", err)
	}
}

type failingPaidOwner struct{ err error }

func (p failingPaidOwner) ReadOwner(context.Context, dal.ReadTransaction, string, string, string) (PlanOwnerFence, error) {
	return PlanOwnerFence{}, p.err
}

type meaningScanTx struct {
	dal.ReadTransaction
	calls     int
	failBoard bool
}

func (tx *meaningScanTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	tx.calls++
	if tx.failBoard && tx.calls == 2 {
		return nil, errors.New("board scan failed")
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}
func TestProjectMeaningSourceScanFailureAndBoardProvenance(t *testing.T) {
	db, s, space, project, _ := meaningFixture(t)
	ctx := context.Background()
	fault := errors.New("query scan failed")
	for _, wrapper := range []sharedQueryReadFaultDB{{DB: db, listQueryErr: fault}, {DB: db, listNextErr: fault}, {DB: db, corruptList: true}, {DB: db, invalidListType: true}} {
		q := sharedQuerySaveRequest(project, "source-fixture")
		q.Query.FolderPath = "folder"
		// One successful seed is enough; replay preserves the same operation.
		if _, err := s.SaveSharedProjectQuery(ctx, "actor", space, q); err != nil {
			t.Fatal(err)
		}
		s.db = wrapper
		if _, err := s.ReadProjectMeanings(ctx, "actor", space, project); err == nil {
			t.Fatal("failed scan marked complete")
		}
		s.db = db
	}
	err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, _, err := scanProjectMeaningSources(ctx, &meaningScanTx{ReadTransaction: tx, failBoard: true}, space, project)
		if err == nil {
			t.Fatal("failed board scan complete")
		}
		_, _, err = scanProjectMeaningSources(ctx, mockListTx{reader: failReader{err: dal.ErrNoMoreRecords}}, space, strings.Repeat("x", 129))
		if err == nil {
			t.Fatal("invalid store scope")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	board := datatug.Board{ProjItemBrief: datatug.ProjItemBrief{ID: "board", Title: "Board"}, Rows: datatug.BoardRows{}}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		st, err := assetItemsStore(tx, space, project)
		if err != nil {
			return err
		}
		return st.SaveBoard(ctx, &board)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadProjectMeanings(ctx, "actor", space, project); err != nil {
		t.Fatal(err)
	}
	original := projectMeaningBoardSource
	projectMeaningBoardSource = func(datatug.Board) (datatug.MeaningBoardSource, error) { return datatug.MeaningBoardSource{}, fault }
	defer func() { projectMeaningBoardSource = original }()
	if _, err := s.ReadProjectMeanings(ctx, "actor", space, project); !errors.Is(err, datatug.ErrMeaningIncomplete) {
		t.Fatal(err)
	}
}
func TestProjectMeaningCapacityAdmission(t *testing.T) {
	db, s, space, project, _ := meaningFixture(t)
	ctx := context.Background()
	doc := datatug.ProjectMeaningsDocument{Version: 1, Entities: []datatug.MeaningEntity{}}
	for i := 0; ; i++ {
		next := append(append([]datatug.MeaningEntity{}, doc.Entities...), datatug.MeaningEntity{MeaningIdentity: datatug.MeaningIdentity{DocumentID: "project", ConceptID: "entity" + strconv.Itoa(i)}, Origin: "project", Name: "Entity", Description: strings.Repeat("x", 4096), Fields: []datatug.MeaningField{}})
		body, _ := json.Marshal(datatug.ProjectMeaningsDocument{Version: 1, Entities: next})
		if len(body) > models4datatug.MaxDetectiveRecordBytes {
			break
		}
		doc.Entities = next
	}
	err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, d, _, err := readProjectMeanings(ctx, tx, space, project)
		if err != nil {
			return err
		}
		return writeDetectiveDocument(ctx, tx, r, d, space, project, projectMeaningsCollection, projectMeaningsDocumentID, 1, doc, sharedTestTime)
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.ReadProjectMeanings(ctx, "actor", space, project)
	if err != nil {
		t.Fatal(err)
	}
	req := meaningWrite("capacity-guard", c.Revision, "overflow", "Overflow")
	req.Change.Description = strings.Repeat("x", 4096)
	if _, err := s.ChangeProjectMeanings(ctx, "actor", space, project, req); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatal(err)
	}
}

func TestProjectMeaningsHideEntireBoardUnlessAllSourcesAdmitted(t *testing.T) {
	s, request, space := assetFixture(t)
	ctx := context.Background()
	bytes, err := os.ReadFile("testdata/query_semantic_model.json")
	if err != nil {
		t.Fatal(err)
	}
	var model datatug.QuerySemanticModel
	if err = json.Unmarshal(bytes, &model); err != nil {
		t.Fatal(err)
	}
	query := embeddedDemoQueries()[0]
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, value := models4datatug.NewSharedProjectQueryRecord(space, request.ProjectID, query.FolderPath, query.ID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		value.Query.SemanticModel = &model
		value.Revision = models4datatug.SharedProjectQueryRevision(value.Query)
		return tx.Set(ctx, r)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveProjectBoard(ctx, "actor", space, request); err != nil {
		t.Fatal(err)
	}
	catalog, err := s.ReadProjectMeanings(ctx, "actor", space, request.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entity := range catalog.Entities {
		for _, resource := range entity.Resources {
			if resource.Kind == "board" && resource.ID == request.Board.ID {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("admitted board missing from semantic projection")
	}
	request.Board.Rows[0].Cards = append(request.Board.Rows[0].Cards, datatug.BoardCard{ID: "blocked", Widget: &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: "blocked"}}}})
	request.Board.Title = "Confidential mixed-source board"
	// Seed the persisted historical board directly: source authority is rechecked
	// at read time, so a later missing/revoked query hides its whole metadata.
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		store, err := assetItemsStore(tx, space, request.ProjectID)
		if err != nil {
			return err
		}
		return store.SaveBoard(ctx, &request.Board)
	})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err = s.ReadProjectMeanings(ctx, "actor", space, request.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if !catalog.ReferencesComplete {
		t.Fatal("complete internal scan was lost")
	}
	for _, entity := range catalog.Entities {
		for _, resource := range entity.Resources {
			if resource.Kind == "board" {
				t.Fatalf("denied board metadata leaked: %+v", resource)
			}
		}
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if s.project.meaningBoardFilter(ctx, tx, "stranger", space, request.ProjectID, s)(&request.Board) {
			t.Fatal("foreign actor saw board")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeProjectMeanings(ctx, "actor", space, request.ProjectID, meaningWrite("demo-write", catalog.Revision, "person", "Person")); !errors.Is(err, datatug.ErrMeaningReadOnly) {
		t.Fatal(err)
	}
	var absent *DetectiveService
	if _, err := absent.ReadProjectMeanings(ctx, "actor", space, request.ProjectID); err == nil {
		t.Fatal("nil service read")
	}
	if _, err := absent.ChangeProjectMeanings(ctx, "actor", space, request.ProjectID, datatug.ProjectMeaningWrite{}); err == nil {
		t.Fatal("nil service write")
	}
}
