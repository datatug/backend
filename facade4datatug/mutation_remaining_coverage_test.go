package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/const4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestRegisteredGitHubArchivePreservesSourceAndOtherProjects(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()
	r, index := m.NewUserExtRecord(testUserID, const4datatug.ExtensionID)
	index.Stores = map[string]*m.StoreBrief{m.GithubStoreID: {Projects: map[string]*m.ProjectBrief{
		"repo@owner@folder": {Title: "Source", Branch: "work", Role: "owner", Access: "private"},
		"other":             {Title: "Other", Branch: "main"},
	}}}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	f := NewFacade(db, nil)
	for _, archived := range []bool{true, true, false, false} {
		if err := f.SetGitHubProjectArchived(ctx, testUserID, "repo@owner@folder", "work", archived); err != nil {
			t.Fatal(err)
		}
		index = readIndex(t, db)
		brief := index.Stores[m.GithubStoreID].Projects["repo@owner@folder"]
		if brief.Archived != archived || brief.Branch != "work" || brief.Title != "Source" || brief.Role != "owner" || brief.Access != "private" || index.Stores[m.GithubStoreID].Projects["other"].Archived {
			t.Fatal("visibility changed source/authority", index)
		}
	}
	if err := f.SetGitHubProjectArchived(ctx, testUserID, "repo@owner@folder", "stale", true); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		actor, id string
		want      error
	}{{"", "repo", ErrUserIDRequired}, {"missing", "repo", ErrProjectNotFound}, {testUserID, "missing", ErrProjectNotFound}} {
		if err := f.SetGitHubProjectArchived(ctx, tc.actor, tc.id, "work", true); !errors.Is(err, tc.want) {
			t.Fatal(tc, err)
		}
	}
	for _, fault := range []string{"get-project", "update-project"} {
		err := NewFacade(lifecycleFaultDB{DB: db, fault: fault}, nil).SetGitHubProjectArchived(ctx, testUserID, "repo@owner@folder", "work", true)
		if !errors.Is(err, errLifecycleFault) {
			t.Fatal(fault, err)
		}
	}
	index.Stores = map[string]*m.StoreBrief{}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(r.Key(), index))
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.SetGitHubProjectArchived(ctx, testUserID, "repo", "", true); !errors.Is(err, ErrProjectNotFound) {
		t.Fatal(err)
	}
}

func TestConnectionCatalogPreservesRawMetadataAndArchivedResolverEntries(t *testing.T) {
	c := ProjectConnectionCatalog{Format: json.RawMessage(`"v1"`), Revision: 7, Extra: map[string]json.RawMessage{"z": json.RawMessage(`9007199254740993`), "a": json.RawMessage(`{"future":true}`), "format": json.RawMessage(`"ignored"`), "connections": json.RawMessage(`null`), "connectionsRevision": json.RawMessage(`0`)}}
	raw, err := json.Marshal(c)
	if err != nil || string(raw) != `{"format":"v1","a":{"future":true},"z":9007199254740993,"connections":[],"connectionsRevision":7}` {
		t.Fatal(string(raw), err)
	}
	db, s, _ := cloudProjectServiceFixture(t)
	ref := mustCreateCloudProject(t, s)
	r, project := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
	if err = db.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	project.Connections = map[string]string{"c": `{"id":"c","future":9007199254740993}`}
	remainingSet(t, db, r)
	remainingArchive(t, db, ref, datatug.ProjectObjectRef{Kind: "connection", ID: "c"})
	read, err := s.ReadProjectConnectionCatalog(context.Background(), "actor", ref.SpaceID, ref.ProjectID)
	if err != nil || len(read.Entries) != 1 || !bytes.Contains(read.Entries[0], []byte(`"archived":true`)) || !bytes.Contains(read.Entries[0], []byte(`9007199254740993`)) {
		t.Fatal(read, err)
	}
	project.Connections["c"] = `null`
	remainingSet(t, db, r)
	if _, err = s.ReadProjectConnectionCatalog(context.Background(), "actor", ref.SpaceID, ref.ProjectID); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatal("invalid archived resolver entry admitted", err)
	}
}

func remainingSet(t *testing.T, db dal.DB, r record.Record) {
	t.Helper()
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
}
func remainingArchive(t *testing.T, db dal.DB, ref CloudProjectRef, obj datatug.ProjectObjectRef) {
	t.Helper()
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: ref.SpaceID, Project: ref.ProjectID}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		state, e := readProjectLifecycleState(ctx, tx, scope, nil)
		if e != nil {
			return e
		}
		persist, e := state.prepareArchive(ctx, tx, scope, obj, true, projectLifecycleHash("remaining coverage"), sharedTestTime)
		if e != nil {
			return e
		}
		return persist()
	}); err != nil {
		t.Fatal(err)
	}
}
func remainingCloneBytes(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	raw, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	return cloneArchiveBytes(t, raw)
}

func TestCopiedConnectionCatalogRejectsCorruptRetainedInputs(t *testing.T) {
	for _, mode := range []string{"archive", "manifest", "catalog"} {
		t.Run(mode, func(t *testing.T) {
			db, s, _ := cloudProjectServiceFixture(t)
			ref := remainingCreateClone(t, s)
			r, p := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
			if err := db.Get(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			files := map[string][]byte{"datatug-project.json": []byte(`{"connectionCatalog":"connections.json"}`), "connections.json": []byte(`[]`)}
			if mode == "manifest" {
				files["datatug-project.json"] = []byte(`{"connectionCatalog":[]}`)
			}
			p.CloneFiles = remainingCloneBytes(t, files)
			if mode == "archive" {
				p.CloneFiles = []byte("corrupt")
			}
			remainingSet(t, db, r)
			if _, err := s.ReadProjectConnectionCatalog(context.Background(), "actor", ref.SpaceID, ref.ProjectID); !errors.Is(err, ErrSharedProjectQueryUnavailable) && (mode != "archive" || !errors.Is(err, io.ErrUnexpectedEOF)) {
				t.Fatal(mode, err)
			}
		})
	}
}

func TestGitHubSessionInventoryUsesCurrentSourceAuthorityWithoutWorkGrant(t *testing.T) {
	db, s, access := githubVisibilityAccessFixture(t)
	ctx := context.Background()
	mount := migrationTestMount{db}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.GithubStoreID, Project: "repo@owner@datatug", Branch: "work"}
	selected := SessionOperationScope{Storage: scope.Storage, Project: scope.Project, SpaceID: access.SpaceID, ProjectID: access.SharedProjectID}
	repo, err := SessionNativeRepository(mount, selected)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := sessioncontext.NewService(repo, func(context.Context, sessioncontext.Access) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	principal := sessioncontext.Principal{Actor: "actor", DatabaseID: mount.ID(), ProjectID: access.SharedProjectID}
	if _, err = sessions.Execute(ctx, principal, sessioncontext.Command{OpID: "create-private-session", Action: "createSession", SessionID: "private-session", BagID: "bag", DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, Title: "Owned private", Scope: &sessioncontext.Scope{EnvironmentID: "demo", IdentityDomain: "source"}}); err != nil {
		t.Fatal(err)
	}
	source := ProjectVisibilityInventoryFunc(func(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
		_, err := s.ReadGitHubVisibilityAccess(ctx, tx, scope.ActorID, access.SpaceID, access.SharedProjectID, access.Binding)
		return ProjectVisibilityTargets{SpaceID: access.SpaceID, ProjectID: access.SharedProjectID}, err
	})
	work, err := NewWorkService(s, mount, func(context.Context, string, string, string) ([]m.WorkEnvironment, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	detective, err := NewDetectiveService(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Supplying the real native services proves that source-only Session
	// authority does not admit their runtime inventories.
	inv := NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: s, Mounted: mount, GitHub: source, Work: work, Detective: detective})
	err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		out, e := inv.ReadProjectVisibility(ctx, tx, scope)
		if e != nil {
			return e
		}
		want := visibilitySessionID(t, mount, selected, "private-session")
		if len(out.Objects) != 1 || out.Objects[0].Ref != (datatug.ProjectObjectRef{Kind: "session", ID: want}) {
			t.Fatal("source permission changed native runtime inventory", out)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Faults are injected only at the owning persistence boundary, after real access
// admission. Every failure must leave the real retained records unchanged.
type remainingFaultDB struct {
	dal.DB
	match  func(*record.Key) bool
	insert bool
}
type remainingFaultRW struct {
	dal.ReadwriteTransaction
	owner remainingFaultDB
}

func (d remainingFaultDB) RunReadonlyTransaction(ctx context.Context, fn dal.ROTxWorker, o ...dal.TransactionOption) error {
	return d.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return fn(ctx, visibilityGetFaultTx{ReadTransaction: tx, match: d.match, err: errLifecycleFault})
	}, o...)
}
func (d remainingFaultDB) RunReadwriteTransaction(ctx context.Context, fn dal.RWTxWorker, o ...dal.TransactionOption) error {
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return fn(ctx, remainingFaultRW{tx, d}) }, o...)
}
func (tx remainingFaultRW) Get(ctx context.Context, r record.Record) error {
	if !tx.owner.insert && tx.owner.match(r.Key()) {
		return errLifecycleFault
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx remainingFaultRW) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	if tx.owner.insert && tx.owner.match(r.Key()) {
		return errLifecycleFault
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, o...)
}

func TestDefinitionMetadataRejectsUnavailableServiceAndInvalidScope(t *testing.T) {
	for _, s := range []*DetectiveService{nil, {}} {
		if _, err := s.definitionMetadataAccess(context.Background(), nil, "actor", "space", "project", false); !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatal(err)
		}
	}
	_, s, _ := cloudProjectServiceFixture(t)
	d, _ := NewDetectiveService(s, nil)
	if _, err := d.definitionMetadataAccess(context.Background(), nil, "", "space", "project", false); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatal(err)
	}
}

func TestProjectDefinitionVisibilityFailsClosedWithoutRevokingDirectAccess(t *testing.T) {
	ctx := context.Background()
	db, s, _ := cloudProjectServiceFixture(t)
	ref := mustCreateCloudProject(t, s)
	//nolint:staticcheck // SA1012: intentionally verifies refusal of an invalid nil context.
	if _, err := projectObjectArchived(nil, nil, "s", "p", datatug.ProjectObjectRef{}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal(err)
	}
	obj := datatug.ProjectObjectRef{Kind: "entity", ID: "entity"}
	entity := &datatug.Entity{}
	entity.ID = "entity"
	entity.Title = "Entity"
	detective, _ := NewDetectiveService(s, nil)
	request := dto.SaveEntityRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: ref.ProjectID}, Environment: "dev", OperationID: "create-entity", IfNoneMatch: true}, Entity: *entity}
	if _, err := detective.SaveProjectEntity(ctx, "actor", ref.SpaceID, request); err != nil {
		t.Fatal(err)
	}
	remainingArchive(t, db, ref, obj)
	if direct, err := detective.ReadProjectEntity(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev", "entity"); err != nil || direct.Entity.ID != "entity" {
		t.Fatal("discovery archive revoked direct definition", direct, err)
	}
	if items, err := detective.ListProjectEntities(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev"); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
	faulty := remainingFaultDB{DB: db, match: func(k *record.Key) bool { return k.Collection() == projectLifecycleCollection }}
	s.db = faulty
	if _, err := detective.ListProjectEntities(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev"); !errors.Is(err, errLifecycleFault) {
		t.Fatal(err)
	}
	if _, err := s.ReadSharedProjectSummary(ctx, "actor", ref.SpaceID, ref.ProjectID); !errors.Is(err, errLifecycleFault) {
		t.Fatal(err)
	}
	s.db = remainingFaultDB{DB: db, match: func(k *record.Key) bool { return k.Collection() == "entities" }}
	request.OperationID = "fault-edit"
	request.IfNoneMatch = false
	request.IfMatch = "unused"
	if _, err := detective.SaveProjectEntity(ctx, "actor", ref.SpaceID, request); !errors.Is(err, errLifecycleFault) {
		t.Fatal(err)
	}
	if err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		faulty := visibilityGetFaultTx{ReadTransaction: tx, match: func(k *record.Key) bool { return k.Collection() == projectLifecycleCollection }, err: errLifecycleFault}
		card := &datatug.Card{}
		card.ID = "card"
		return detective.admitCard(ctx, faulty, "actor", ref.SpaceID, ref.ProjectID, "dev", card, sharedProjectQueryAccess{})
	}); !errors.Is(err, errLifecycleFault) {
		t.Fatal(err)
	}
}

func TestCopiedSummaryRejectsMalformedHeadersAndPreservesArchiveAnnotations(t *testing.T) {
	for _, mode := range []string{"archive", "array", "id", "reference", "archived"} {
		t.Run(mode, func(t *testing.T) {
			db, s, _ := cloudProjectServiceFixture(t)
			ref := remainingCreateClone(t, s)
			r, p := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
			if err := db.Get(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			body := `{"dbModels":[{"id":"model","future":9007199254740993,"schemas":[{"id":"s"}]}]}`
			switch mode {
			case "array":
				body = `{"dbModels":{}}`
			case "id":
				body = `{"dbModels":[{"id":123}]}`
			case "reference":
				body = `{"dbModels":[{"id":"../bad"}]}`
			}
			p.CloneFiles = remainingCloneBytes(t, map[string][]byte{"datatug-project.json": []byte(body)})
			if mode == "archive" {
				p.CloneFiles = []byte("bad")
			}
			remainingSet(t, db, r)
			if mode == "archived" {
				remainingArchive(t, db, ref, datatug.ProjectObjectRef{Kind: "data-model", ID: "model"})
				remainingArchive(t, db, ref, datatug.ProjectObjectRef{Kind: "environment", ID: "dev"})
			}
			raw, err := s.ReadSharedProjectSummary(context.Background(), "actor", ref.SpaceID, ref.ProjectID)
			if mode == "archived" {
				if err != nil || !bytes.Contains(raw, []byte(`"schemas":[{"id":"s"}]`)) || !bytes.Contains(raw, []byte(`9007199254740993`)) || bytes.Count(raw, []byte(`"archived":true`)) != 2 {
					t.Fatal(string(raw), err)
				}
			} else if !errors.Is(err, ErrSharedProjectQueryUnavailable) && !errors.Is(err, datatug.ErrProjectUsageIncomplete) && (mode != "archive" || !errors.Is(err, io.ErrUnexpectedEOF)) {
				t.Fatal("corrupt source exposed", mode, string(raw), err)
			}
		})
	}
}

func TestCloudCloneEnvelopeAndCopiedInsertFailuresAreAtomic(t *testing.T) {
	for _, mode := range []string{"envelope", "copied insert"} {
		t.Run(mode, func(t *testing.T) {
			db, s, _ := cloudProjectServiceFixture(t)
			command := cloudCommand()
			files := minimalCloudCloneFiles()
			if mode == "envelope" {
				s.now = func() time.Time { return time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }
			} else {
				files["entities/entity.entity.json"] = []byte(`{"title":"Entity"}`)
				s.db = remainingFaultDB{DB: db, match: func(k *record.Key) bool { return k.Collection() == "entities" }, insert: true}
			}
			command.Clone = &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
			_, err := s.CreateCloudProject(context.Background(), command)
			if mode == "envelope" && !errors.Is(err, ErrSharedProjectInvalid) || mode == "copied insert" && !errors.Is(err, errLifecycleFault) {
				t.Fatal(mode, err)
			}
			r, _ := m.NewSharedProjectRecord("spcmd1", CloudProjectID("actor", "cmd1"))
			if recordExists(t, db, r.Key()) || recordExists(t, db, record.NewKeyWithParentAndID(r.Key(), "environments", "dev")) || recordExists(t, db, cloudSpaceKey("spcmd1")) {
				t.Fatal("failed copy persisted project, earlier environment write, or Space")
			}
		})
	}
}

func remainingCreateClone(t *testing.T, s *SharedProjectService) CloudProjectRef {
	t.Helper()
	command := cloudCommand()
	command.Clone = &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return minimalCloudCloneFiles(), nil }}
	ref, err := s.CreateCloudProject(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestCloneAssetBudgetIncludesJSONEscaping(t *testing.T) {
	files := minimalCloudCloneFiles()
	body := []byte(`{"title":"Budget","parameters":[{"id":"large","type":"string","defaultValue":"` + strings.Repeat("<", 50000) + `"}]}`)
	var board datatug.Board
	if err := json.Unmarshal(body, &board); err != nil {
		t.Fatal(err)
	}
	board.ID = "board"
	if err := board.Validate(); err != nil {
		t.Fatal("fixture does not reach native asset encoding", err)
	}
	files["boards/board.board.json"] = body
	if _, err := prepareCloneFiles(files); !errors.Is(err, ErrSharedProjectInvalid) {
		t.Fatal("expanded native asset escaped storage budget", err)
	}
}

type remainingMutatingDB struct {
	dal.DB
	mutate func(record.Record)
}
type remainingMutatingTx struct {
	dal.ReadTransaction
	mutate func(record.Record)
}

func (d remainingMutatingDB) RunReadonlyTransaction(ctx context.Context, fn dal.ROTxWorker, o ...dal.TransactionOption) error {
	return d.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return fn(ctx, remainingMutatingTx{tx, d.mutate})
	}, o...)
}
func (tx remainingMutatingTx) Get(ctx context.Context, r record.Record) error {
	err := tx.ReadTransaction.Get(ctx, r)
	if err == nil {
		tx.mutate(r)
	}
	return err
}

func TestSharedQueryReadRejectsDeletedIdentityAndUnencodableRetainedDefault(t *testing.T) {
	for _, mode := range []string{"deleted", "unencodable default", "readonly save"} {
		t.Run(mode, func(t *testing.T) {
			db, s, _ := cloudProjectServiceFixture(t)
			ref := mustCreateCloudProject(t, s)
			request := sharedQuerySaveRequest(ref.ProjectID, "seed-query")
			if _, err := s.SaveSharedProjectQuery(context.Background(), "actor", ref.SpaceID, request); err != nil {
				t.Fatal(err)
			}
			if mode == "deleted" {
				remainingSeedDeleted(t, db, ref, hostedQueryObject("~", "customers"))
				if _, err := s.ReadSharedProjectQuery(context.Background(), "actor", ref.SpaceID, ref.ProjectID, "~", "customers"); !errors.Is(err, datatug.ErrProjectObjectReferenced) {
					t.Fatal(err)
				}
				return
			}
			if mode == "readonly save" {
				r, q := m.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, "~", "customers")
				if err := db.Get(context.Background(), r); err != nil {
					t.Fatal(err)
				}
				q.CloneReadOnly = true
				remainingSet(t, db, r)
				request.OperationID = "edit-readonly-query"
				if _, err := s.SaveSharedProjectQuery(context.Background(), "actor", ref.SpaceID, request); !errors.Is(err, ErrSharedProjectQueryInvalid) {
					t.Fatal(err)
				}
				return
			}
			// Firestore can represent NaN. The read boundary must not emit invalid JSON,
			// even when a typed adapter delivers an unencodable persisted number.
			s.db = remainingMutatingDB{DB: db, mutate: func(r record.Record) {
				if q, ok := r.Data().(*m.SharedProjectQuery); ok {
					q.Query.Parameters = datatug.Parameters{{ID: "n", Type: "number", DefaultValue: math.NaN()}}
					q.Revision = m.SharedProjectQueryRevision(q.Query)
					if err := q.Validate(); err != nil {
						t.Fatal("fixture did not reach the JSON read boundary", err)
					}
				}
			}}
			if _, err := s.ReadSharedProjectQuery(context.Background(), "actor", ref.SpaceID, ref.ProjectID, "~", "customers"); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
				t.Fatal(err)
			}
		})
	}
}
func remainingSeedDeleted(t *testing.T, db dal.DB, ref CloudProjectRef, obj datatug.ProjectObjectRef) {
	t.Helper()
	r, d := m.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, projectLifecycleCollection, "archive-"+string(projectLifecycleShard(obj)))
	if err := prepareDetectiveDocument(d, ref.SpaceID, ref.ProjectID, projectLifecycleCollection, r.Key().ID.(string), 1, projectLifecycleBucket{Version: 1, History: []projectLifecycleHistoryIndex{}, Archived: []datatug.ProjectObjectRef{}, Deleted: []datatug.ProjectObjectRef{obj}}, sharedTestTime, time.Time{}); err != nil {
		t.Fatal(err)
	}
	remainingSet(t, db, r)
}

func TestWorkActiveDiscoveryPropagatesCurrentVisibilityReadFailure(t *testing.T) {
	f := newWorkTestFixture(t)
	f.create("task")
	f.s.project.db = remainingFaultDB{DB: f.db, match: func(k *record.Key) bool { return k.Collection() == projectLifecycleCollection }}
	if _, err := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{}); !errors.Is(err, errLifecycleFault) {
		t.Fatal(err)
	}
}

func TestWatchEnrollmentReplayPropagatesRepairReferenceReadFailure(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	request := WatchEnrollmentRequest{OperationID: "retained-repair-read-failure", SourceIDs: f.sourceIDs}
	if _, err := f.s.EnrollRunner(ctx, "actor", f.scope, request); err != nil {
		t.Fatal(err)
	}
	r, p := m.NewSharedLinkedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
	if err := f.s.db.Get(ctx, r); err != nil {
		t.Fatal(err)
	}
	p.CoordinationByEnvironment = nil
	remainingSet(t, f.s.db, r)
	base := f.s.db
	enrollmentRead := false
	enrollmentCollection := watchEnrollmentKey(f.scope, "probe").Collection()
	f.s.db = remainingFaultDB{DB: base, match: func(key *record.Key) bool {
		if key.Collection() == enrollmentCollection {
			enrollmentRead = true
		}
		return enrollmentRead && key.Collection() == projectLifecycleCollection
	}}
	if _, err := f.s.EnrollRunner(ctx, "actor", f.scope, request); !errors.Is(err, errLifecycleFault) {
		t.Fatal("repair visibility failure was ignored", err)
	}
	if err := base.Get(ctx, r); err != nil {
		t.Fatal(err)
	}
	if len(p.CoordinationByEnvironment) != 0 {
		t.Fatal("failed repair published new coordination")
	}

}

func TestProtectedCloudDefinitionMetadataRechecksWriteServiceAfterContactAdmission(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	if _, err := f.join(cloudFriend, f.invite(cloudOwner, "contributor")); err != nil {
		t.Fatal(err)
	}
	s, err := NewDetectiveService(f.service, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	check := func(write bool) error {
		return f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			access, e := s.definitionMetadataAccess(ctx, tx, cloudFriend, cloudSpace, cloudProject, write)
			if e == nil && (!access.CanSave || access.PrivateOwner || access.cloud == nil) {
				t.Fatal("protected contact was misclassified as private owner", access)
			}
			return e
		})
	}
	if err = check(true); err != nil {
		t.Fatal("current admitted paid contributor cannot manage metadata", err)
	}
	f.now = f.now.Add(48 * time.Hour)
	if err = check(false); err != nil {
		t.Fatal("service expiry revoked retained metadata read", err)
	}
	if err = check(true); err == nil {
		t.Fatal("current contact proof bypassed expired protected write service")
	}
}
