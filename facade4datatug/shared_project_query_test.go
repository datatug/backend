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
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

func sharedQuerySaveRequest(projectID, operationID string) dto.SaveQueryRequest {
	return dto.SaveQueryRequest{
		ProjectRef:  dto.ProjectRef{StoreID: models4datatug.FirestoreStoreID, ProjectID: projectID},
		OperationID: operationID, IfNoneMatch: true,
		Query: datatug.QueryDefWithFolderPath{FolderPath: "~", QueryDef: datatug.QueryDef{
			ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: "customers", Title: "Customers"}},
			Type:        datatug.QueryTypeSQL, Text: "SELECT CustomerId FROM chinook.Customer", ConnectionID: "chinook-sqlite",
		}},
	}
}

func sharedProjectQueryOwnerLinks() *PaidProjectOwnerLinksOptions {
	return &PaidProjectOwnerLinksOptions{
		Roles: ProjectRoleCatalog{Version: "query-roles-v1", Roles: []string{"viewer", "contributor", "owner"}, OwnerRole: "owner"},
		Owner: projectContactFixturePort{}, Contacts: projectContactFixturePort{},
	}
}

func sharedProjectQueryServiceFixture(t *testing.T) (dal.DB, *SharedProjectService) {
	t.Helper()
	db, _, options := paidCreateFixture(t)
	options.ContactLinks = sharedProjectQueryOwnerLinks()
	service, err := NewPaidSharedProjectService(db, &sharedCounterIDs{}, &sharedAuthority{}, func() time.Time { return sharedTestTime }, options)
	if err != nil {
		t.Fatal(err)
	}
	return db, service
}

func TestSharedProjectQuerySaveReadAndReplayUseSameAtomicRevision(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	empty, err := service.ListSharedProjectQueries(context.Background(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty project query list = %+v, %v", empty, err)
	}
	request := sharedQuerySaveRequest(created.ProjectID, "save-customer-query")
	data, err := os.ReadFile("testdata/query_semantic_model.json")
	if err != nil {
		t.Fatal(err)
	}
	var model datatug.QuerySemanticModel
	if err = json.Unmarshal(data, &model); err != nil {
		t.Fatal(err)
	}
	request.Query.SemanticModel = &model
	first, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request)
	if err != nil {
		t.Fatalf("save query: %v", err)
	}
	if first.Query.Text != request.Query.Text || first.Revision == "" || first.BranchHead != "" {
		t.Fatalf("save response = %+v", first)
	}
	replay, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request)
	if err != nil || replay == nil || replay.Revision != first.Revision || !reflect.DeepEqual(replay.Query, first.Query) {
		t.Fatalf("idempotent replay = %+v, %v; first %+v", replay, err, first)
	}
	storedRecord, stored := models4datatug.NewSharedProjectQueryRecord(created.SpaceID, created.ProjectID, "~", "customers")
	if err := db.Get(context.Background(), storedRecord); err != nil || stored.Validate() != nil || !reflect.DeepEqual(stored.Query, first.Query) || stored.Revision != first.Revision {
		t.Fatalf("stored query = %+v, err=%v", stored, err)
	}
	read, err := service.ReadSharedProjectQuery(context.Background(), "actor", created.SpaceID, created.ProjectID, "~", "customers")
	if err != nil || read == nil || read.Revision != first.Revision || !read.SaveSupported {
		t.Fatalf("read query = %+v, %v", read, err)
	}
	listed, err := service.ListSharedProjectQueries(context.Background(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || len(listed) != 1 || listed[0].ID != "customers" || listed[0].Text != request.Query.Text {
		t.Fatalf("listed query = %+v, %v", listed, err)
	}
	update := request
	update.OperationID, update.IfNoneMatch, update.IfMatch = "update-customer-query", false, first.Revision
	update.Query.Text += " LIMIT 1"
	updated, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, update)
	if err != nil || updated == nil || updated.Revision == first.Revision || updated.Query.Text != update.Query.Text {
		t.Fatalf("query update = %+v, %v", updated, err)
	}
	oldReplay, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request)
	if err != nil || oldReplay == nil || oldReplay.Revision != first.Revision {
		t.Fatalf("original operation receipt changed after later update: %+v, %v", oldReplay, err)
	}
	capabilities, err := service.SharedProjectQueryCapabilities(context.Background(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || !capabilities.QueryRead || !capabilities.QuerySave || !capabilities.SemanticModel || capabilities.Branches || capabilities.BranchMerge || capabilities.PullCurrent || capabilities.PushCurrent {
		t.Fatalf("Cloud capabilities = %+v, %v", capabilities, err)
	}
	changed := request
	changed.Query.Text += " LIMIT 1"
	if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, changed); !errors.Is(err, dto.ErrOperationConflict) {
		t.Fatalf("reused operation with changed payload = %v", err)
	}
	stale := request
	stale.OperationID, stale.IfNoneMatch, stale.IfMatch = "save-stale", false, "q1-stale"
	if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, stale); !errors.Is(err, dto.ErrQueryRevisionConflict) {
		t.Fatalf("stale query update = %v", err)
	}
}

func TestSharedProjectQueryReadUsesAssignedContactRoleNotSpaceMembership(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	request := sharedQuerySaveRequest(created.ProjectID, "save-for-viewer")
	if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err != nil {
		t.Fatal(err)
	}
	projectRef := projectFixtureRef(created.SpaceID, created.ProjectID)
	viewer := contactFixtureRef(created.SpaceID, "assigned-viewer")
	seedProjectContact(t, db, viewer, "viewer-user", true)
	linkActivityContact(t, db, projectRef, viewer, string(models4datatug.ProjectRoleViewer))
	read, err := service.ReadSharedProjectQuery(context.Background(), "viewer-user", created.SpaceID, created.ProjectID, "~", "customers")
	if err != nil || read == nil || read.Revision == "" || read.SaveSupported {
		t.Fatalf("assigned viewer read = %+v, %v", read, err)
	}
	if _, err := service.SaveSharedProjectQuery(context.Background(), "viewer-user", created.SpaceID, request); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("viewer saved a shared query: %v", err)
	}
	if _, err := service.ReadSharedProjectQuery(context.Background(), "space-member-without-project-role", created.SpaceID, created.ProjectID, "~", "customers"); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("Space member without project role read query: %v", err)
	}
	if listed, err := service.ListSharedProjectQueries(context.Background(), "viewer-user", created.SpaceID, created.ProjectID); err != nil || len(listed) != 1 {
		t.Fatalf("assigned viewer list = %+v, %v", listed, err)
	}
	capabilities, err := service.SharedProjectQueryCapabilities(context.Background(), "viewer-user", created.SpaceID, created.ProjectID)
	if err != nil || !capabilities.QueryRead || capabilities.QuerySave {
		t.Fatalf("assigned viewer capabilities = %+v, %v", capabilities, err)
	}
	if _, err := service.ReadSharedProjectQuery(context.Background(), "viewer-user", created.SpaceID, created.ProjectID, "../private", "secret"); !errors.Is(err, ErrSharedProjectQueryInvalid) {
		t.Fatalf("path traversal query location accepted: %v", err)
	}
}

func TestSharedProjectQueryListOrdersByFolderAndQueryID(t *testing.T) {
	_, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ folder, id string }{
		{"reports", "zeta"}, {"reports", "alpha"}, {"~", "root"},
	} {
		request := sharedQuerySaveRequest(created.ProjectID, "save-"+item.id)
		request.Query.FolderPath = item.folder
		request.Query.ID = item.id
		if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err != nil {
			t.Fatalf("save %s/%s: %v", item.folder, item.id, err)
		}
	}
	queries, err := service.ListSharedProjectQueries(context.Background(), "actor", created.SpaceID, created.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(queries))
	for i, query := range queries {
		got[i] = query.FolderPath + "/" + query.ID
	}
	want := []string{"reports/alpha", "reports/zeta", "~/root"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("query order=%v, want %v", got, want)
	}
}

func TestSharedProjectQueryMissingReadsAndCreateConflictsAreExplicit(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ReadSharedProjectQuery(context.Background(), "actor", created.SpaceID, created.ProjectID, "~", "missing"); !record.IsNotFound(err) {
		t.Fatalf("missing saved query error=%v", err)
	}
	if _, err := service.ReadSharedProjectSummary(context.Background(), "actor", created.SpaceID, "missing-project"); !record.IsNotFound(err) {
		t.Fatalf("missing project summary error=%v", err)
	}
	create := sharedQuerySaveRequest(created.ProjectID, "first-create")
	if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, create); err != nil {
		t.Fatal(err)
	}
	duplicateCreate := sharedQuerySaveRequest(created.ProjectID, "second-create")
	if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, duplicateCreate); !errors.Is(err, dto.ErrQueryRevisionConflict) {
		t.Fatalf("If-None-Match creation overwrote existing query: %v", err)
	}
	missingUpdate := sharedQuerySaveRequest(created.ProjectID, "update-missing")
	missingUpdate.IfNoneMatch = false
	missingUpdate.IfMatch = "q1-nonexistent"
	if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, missingUpdate); !errors.Is(err, dto.ErrQueryRevisionConflict) {
		t.Fatalf("If-Match update created a missing query: %v", err)
	}
	queryRecord, _ := models4datatug.NewSharedProjectQueryRecord(created.SpaceID, created.ProjectID, "~", "customers")
	exists, err := db.Exists(context.Background(), queryRecord.Key())
	if err != nil || !exists {
		t.Fatalf("expected original query to remain, exists=%v err=%v", exists, err)
	}
}

func TestSharedProjectQueryPaidWritePathsFailClosedWithoutServerTime(t *testing.T) {
	_, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	request := sharedQuerySaveRequest(created.ProjectID, "save-with-clock")
	if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err != nil {
		t.Fatal(err)
	}
	service.now = func() time.Time { return time.Time{} }
	if _, err := service.ReadSharedProjectQuery(context.Background(), "actor", created.SpaceID, created.ProjectID, "~", "customers"); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatalf("query read with untrusted clock returned %v", err)
	}
	if _, err := service.SharedProjectQueryCapabilities(context.Background(), "actor", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatalf("capabilities with untrusted clock returned %v", err)
	}
	if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatalf("query save with untrusted clock returned %v", err)
	}
}

func TestSharedProjectQuerySummaryProjectsOnlyMetadata(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	summary, err := service.ReadSharedProjectSummary(context.Background(), "actor", created.SpaceID, created.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(summary, &got); err != nil || got["id"] != created.ProjectID || got["storage"] != models4datatug.FirestoreStoreID || got["title"] != "Shared" {
		t.Fatalf("shared project summary=%s err=%v", summary, err)
	}
	if _, err := service.ReadSharedProjectSummary(context.Background(), "unassigned", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("unassigned Space member received project summary: %v", err)
	}
	projectRecord, _ := models4datatug.NewSharedProjectRecord(created.SpaceID, created.ProjectID)
	projectReads := 0
	readFailure := errors.New("project summary read interrupted")
	service.db = sharedQueryReadFaultDB{DB: db, projectKey: projectRecord.Key().String(), projectReads: &projectReads, projectErr: readFailure}
	if _, err := service.ReadSharedProjectSummary(context.Background(), "actor", created.SpaceID, created.ProjectID); !errors.Is(err, readFailure) || projectReads != 2 {
		t.Fatalf("summary did not propagate post-authority project read failure: reads=%d err=%v", projectReads, err)
	}
}

type sharedQueryReadFaultDB struct {
	dal.DB
	queryReadErr    error
	listQueryErr    error
	listNextErr     error
	projectKey      string
	projectReads    *int
	projectErr      error
	corruptRead     bool
	corruptList     bool
	invalidListType bool
}

func (db sharedQueryReadFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, sharedQueryReadFaultTx{ReadTransaction: tx, queryReadErr: db.queryReadErr, listQueryErr: db.listQueryErr, listNextErr: db.listNextErr, projectKey: db.projectKey, projectReads: db.projectReads, projectErr: db.projectErr, corruptRead: db.corruptRead, corruptList: db.corruptList, invalidListType: db.invalidListType})
	}, options...)
}

type sharedQueryReadFaultTx struct {
	dal.ReadTransaction
	queryReadErr    error
	listQueryErr    error
	listNextErr     error
	projectKey      string
	projectReads    *int
	projectErr      error
	corruptRead     bool
	corruptList     bool
	invalidListType bool
}

func (tx sharedQueryReadFaultTx) Get(ctx context.Context, value record.Record) error {
	if tx.projectKey != "" && tx.projectReads != nil && value.Key().String() == tx.projectKey {
		*tx.projectReads++
		if *tx.projectReads == 2 && tx.projectErr != nil {
			return tx.projectErr
		}
	}
	if tx.queryReadErr != nil && value.Key().Collection() == models4datatug.SharedProjectQueriesCollection {
		return tx.queryReadErr
	}
	if err := tx.ReadTransaction.Get(ctx, value); err != nil {
		return err
	}
	if tx.corruptRead && value.Key().Collection() == models4datatug.SharedProjectQueriesCollection {
		if stored, ok := value.Data().(*models4datatug.SharedProjectQuery); ok {
			stored.Revision = "q1-corrupt"
		}
	}
	return nil
}

func (tx sharedQueryReadFaultTx) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	if tx.listQueryErr != nil {
		return nil, tx.listQueryErr
	}
	reader, err := tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil || !tx.corruptList && !tx.invalidListType {
		if err == nil && tx.listNextErr != nil {
			return sharedQueryNextErrorReader{RecordsReader: reader, err: tx.listNextErr}, nil
		}
		return reader, err
	}
	var wrapped dal.RecordsReader = sharedQueryCorruptingReader{RecordsReader: reader}
	if tx.invalidListType {
		wrapped = sharedQueryInvalidTypeReader{RecordsReader: wrapped}
	}
	if tx.listNextErr != nil {
		return sharedQueryNextErrorReader{RecordsReader: wrapped, err: tx.listNextErr}, nil
	}
	return wrapped, nil
}

type sharedQueryCorruptingReader struct{ dal.RecordsReader }

func (reader sharedQueryCorruptingReader) Next() (record.Record, error) {
	value, err := reader.RecordsReader.Next()
	if err != nil {
		return value, err
	}
	if stored, ok := value.Data().(*models4datatug.SharedProjectQuery); ok {
		stored.Revision = "q1-corrupt"
	}
	return value, nil
}

type sharedQueryInvalidTypeReader struct{ dal.RecordsReader }

func (reader sharedQueryInvalidTypeReader) Next() (record.Record, error) {
	value, err := reader.RecordsReader.Next()
	if err != nil {
		return value, err
	}
	return record.NewRecordWithData(value.Key(), new(string)), nil
}

type sharedQueryNextErrorReader struct {
	dal.RecordsReader
	err error
}

func (reader sharedQueryNextErrorReader) Next() (record.Record, error) {
	return nil, reader.err
}

type sharedQueryWriteFaultDB struct {
	dal.DB
	collection          string
	err                 error
	setErrCollection    string
	insertErrCollection string
}

func (db sharedQueryWriteFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, sharedQueryWriteFaultTx{ReadwriteTransaction: tx, collection: db.collection, err: db.err, setErrCollection: db.setErrCollection, insertErrCollection: db.insertErrCollection})
	}, options...)
}

type sharedQueryWriteFaultTx struct {
	dal.ReadwriteTransaction
	collection          string
	err                 error
	setErrCollection    string
	insertErrCollection string
}

func (tx sharedQueryWriteFaultTx) Get(ctx context.Context, value record.Record) error {
	if tx.err != nil && value.Key().Collection() == tx.collection {
		return tx.err
	}
	return tx.ReadwriteTransaction.Get(ctx, value)
}

func (tx sharedQueryWriteFaultTx) Set(ctx context.Context, value record.Record) error {
	if tx.setErrCollection != "" && value.Key().Collection() == tx.setErrCollection {
		return errors.New("injected query update failure")
	}
	return tx.ReadwriteTransaction.Set(ctx, value)
}

func (tx sharedQueryWriteFaultTx) Insert(ctx context.Context, value record.Record, options ...dal.InsertOption) error {
	if tx.insertErrCollection != "" && value.Key().Collection() == tx.insertErrCollection {
		return errors.New("injected query create failure")
	}
	return tx.ReadwriteTransaction.Insert(ctx, value, options...)
}

func TestSharedProjectQueryReadAndListPropagateDALFailures(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	request := sharedQuerySaveRequest(created.ProjectID, "save-before-read-fault")
	if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err != nil {
		t.Fatal(err)
	}
	readFailure := errors.New("query document read unavailable")
	service.db = sharedQueryReadFaultDB{DB: db, queryReadErr: readFailure}
	if _, err := service.ReadSharedProjectQuery(context.Background(), "actor", created.SpaceID, created.ProjectID, "~", "customers"); !errors.Is(err, readFailure) {
		t.Fatalf("query document read error was hidden: %v", err)
	}
	service.db = sharedQueryReadFaultDB{DB: db, listQueryErr: errors.New("query collection scan unavailable")}
	if _, err := service.ListSharedProjectQueries(context.Background(), "actor", created.SpaceID, created.ProjectID); err == nil || !strings.Contains(err.Error(), "query collection scan unavailable") {
		t.Fatalf("query collection execution error was hidden: %v", err)
	}
	service.db = sharedQueryReadFaultDB{DB: db, listNextErr: errors.New("query row read interrupted")}
	if _, err := service.ListSharedProjectQueries(context.Background(), "actor", created.SpaceID, created.ProjectID); err == nil || !strings.Contains(err.Error(), "query row read interrupted") {
		t.Fatalf("query row read error was hidden: %v", err)
	}
	service.db = sharedQueryReadFaultDB{DB: db, corruptRead: true}
	if _, err := service.ReadSharedProjectQuery(context.Background(), "actor", created.SpaceID, created.ProjectID, "~", "customers"); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatalf("corrupt stored revision was returned: %v", err)
	}
	service.db = sharedQueryReadFaultDB{DB: db, corruptList: true}
	if _, err := service.ListSharedProjectQueries(context.Background(), "actor", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatalf("corrupt query row was listed: %v", err)
	}
	service.db = sharedQueryReadFaultDB{DB: db, invalidListType: true}
	if _, err := service.ListSharedProjectQueries(context.Background(), "actor", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatalf("unexpected query document type was listed: %v", err)
	}
}

func TestSharedProjectQueryFailsClosedWhenCurrentContactCannotBeRead(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	request := sharedQuerySaveRequest(created.ProjectID, "save-before-contact-reader-fault")
	if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err != nil {
		t.Fatal(err)
	}
	service.ownerLinks.contacts = businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
		return ProjectContactState{}, errors.New("current contact authority unavailable")
	})
	checks := []struct {
		name string
		call func() error
	}{
		{"summary", func() error {
			_, err := service.ReadSharedProjectSummary(context.Background(), "actor", created.SpaceID, created.ProjectID)
			return err
		}},
		{"query", func() error {
			_, err := service.ReadSharedProjectQuery(context.Background(), "actor", created.SpaceID, created.ProjectID, "~", "customers")
			return err
		}},
		{"list", func() error {
			_, err := service.ListSharedProjectQueries(context.Background(), "actor", created.SpaceID, created.ProjectID)
			return err
		}},
		{"save", func() error {
			_, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request)
			return err
		}},
		{"capabilities", func() error {
			_, err := service.SharedProjectQueryCapabilities(context.Background(), "actor", created.SpaceID, created.ProjectID)
			return err
		}},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if err := check.call(); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
				t.Fatalf("missing current contact proof error=%v", err)
			}
		})
	}
	service.db = db
}

func TestSharedProjectQueryRejectsGitHubProjectsAndMismatchedContactAuthority(t *testing.T) {
	t.Run("GitHub project cannot use Firestore detail route", func(t *testing.T) {
		db, service := sharedProjectQueryServiceFixture(t)
		created, err := service.Create(context.Background(), sharedCommand())
		if err != nil {
			t.Fatal(err)
		}
		projectRecord, project := models4datatug.NewSharedProjectRecord(created.SpaceID, created.ProjectID)
		if err := db.Get(context.Background(), projectRecord); err != nil {
			t.Fatal(err)
		}
		project.Storage = models4datatug.GithubStoreID
		if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, projectRecord)
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := service.ReadSharedProjectQuery(context.Background(), "actor", created.SpaceID, created.ProjectID, "~", "customers"); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("GitHub-backed project was read through Cloud query path: %v", err)
		}
	})
	t.Run("current contact reader must bind the graph contact", func(t *testing.T) {
		_, service := sharedProjectQueryServiceFixture(t)
		created, err := service.Create(context.Background(), sharedCommand())
		if err != nil {
			t.Fatal(err)
		}
		request := sharedQuerySaveRequest(created.ProjectID, "save-before-contact-ref-mismatch")
		if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err != nil {
			t.Fatal(err)
		}
		service.ownerLinks.contacts = businessActivityContactReaderFunc(func(_ context.Context, _ dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
			wrong := ref
			wrong.ItemRef.ItemID = "different-contact"
			return ProjectContactState{Ref: wrong, Exists: true, Active: true, UserID: "actor"}, nil
		})
		if _, err := service.ReadSharedProjectQuery(context.Background(), "actor", created.SpaceID, created.ProjectID, "~", "customers"); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("mismatched current contact proof was accepted: %v", err)
		}
	})
}

func TestSharedProjectQuerySavePropagatesReceiptAndQueryReadFailures(t *testing.T) {
	for _, collection := range []string{models4datatug.SharedProjectQueryReceiptsCollection, models4datatug.SharedProjectQueriesCollection} {
		t.Run(collection, func(t *testing.T) {
			db, service := sharedProjectQueryServiceFixture(t)
			created, err := service.Create(context.Background(), sharedCommand())
			if err != nil {
				t.Fatal(err)
			}
			request := sharedQuerySaveRequest(created.ProjectID, "save-after-read-fault")
			readFailure := errors.New("temporary read failure from " + collection)
			service.db = sharedQueryWriteFaultDB{DB: db, collection: collection, err: readFailure}
			if result, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); result != nil || !errors.Is(err, readFailure) {
				t.Fatalf("save result=%+v err=%v; want exact DAL failure", result, err)
			}
			service.db = db
			if result, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err != nil || result == nil {
				t.Fatalf("retry after transient read failure result=%+v err=%v", result, err)
			}
		})
	}
}

func TestSharedProjectQueryWriteFailuresLeaveNoPartialQueryOrReceipt(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	original := sharedQuerySaveRequest(created.ProjectID, "save-original")
	first, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, original)
	if err != nil {
		t.Fatal(err)
	}
	update := original
	update.OperationID, update.IfNoneMatch, update.IfMatch = "failed-update", false, first.Revision
	update.Query.Text += " LIMIT 1"
	service.db = sharedQueryWriteFaultDB{DB: db, setErrCollection: models4datatug.SharedProjectQueriesCollection}
	if result, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, update); result != nil || err == nil || !strings.Contains(err.Error(), "injected query update failure") {
		t.Fatalf("failed update result=%+v err=%v", result, err)
	}
	service.db = db
	storedRecord, stored := models4datatug.NewSharedProjectQueryRecord(created.SpaceID, created.ProjectID, "~", "customers")
	if err := db.Get(context.Background(), storedRecord); err != nil || stored.Revision != first.Revision {
		t.Fatalf("failed update changed saved query revision=%q err=%v", stored.Revision, err)
	}
	updateReceipt, _ := models4datatug.NewSharedProjectQuerySaveReceiptRecord(created.SpaceID, created.ProjectID, "actor", update.OperationID)
	if exists, err := db.Exists(context.Background(), updateReceipt.Key()); err != nil || exists {
		t.Fatalf("failed update left receipt exists=%v err=%v", exists, err)
	}

	create := sharedQuerySaveRequest(created.ProjectID, "failed-create")
	create.Query.ID = "second-query"
	service.db = sharedQueryWriteFaultDB{DB: db, insertErrCollection: models4datatug.SharedProjectQueriesCollection}
	if result, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, create); result != nil || err == nil || !strings.Contains(err.Error(), "injected query create failure") {
		t.Fatalf("failed create result=%+v err=%v", result, err)
	}
	service.db = db
	createRecord, _ := models4datatug.NewSharedProjectQueryRecord(created.SpaceID, created.ProjectID, "~", "second-query")
	createReceipt, _ := models4datatug.NewSharedProjectQuerySaveReceiptRecord(created.SpaceID, created.ProjectID, "actor", create.OperationID)
	createExists, createErr := db.Exists(context.Background(), createRecord.Key())
	receiptExists, receiptErr := db.Exists(context.Background(), createReceipt.Key())
	if createErr != nil || receiptErr != nil || createExists || receiptExists {
		t.Fatalf("failed create left query=%v receipt=%v errors=%v/%v", createExists, receiptExists, createErr, receiptErr)
	}
}

func TestSharedProjectQuerySaveReplayRechecksCurrentPaidAuthority(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	request := sharedQuerySaveRequest(created.ProjectID, "save-before-ended")
	if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err != nil {
		t.Fatal(err)
	}
	paidUpdate(t, db, models4datatug.NewCurrentPlanKey("personal-1"), "status", "ended")
	if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("saved-query replay succeeded after paid authority ended: %v", err)
	}
	capabilities, err := service.SharedProjectQueryCapabilities(context.Background(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || !capabilities.QueryRead || capabilities.QuerySave {
		t.Fatalf("capabilities after paid authority ended = %+v, %v", capabilities, err)
	}
	read, err := service.ReadSharedProjectQuery(context.Background(), "actor", created.SpaceID, created.ProjectID, "~", "customers")
	if err != nil || read == nil || read.SaveSupported {
		t.Fatalf("query read after paid authority ended = %+v, %v", read, err)
	}
}

func TestSharedProjectQueryRejectsInvalidAndOversizedSaveBeforeWrites(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	base := sharedQuerySaveRequest(created.ProjectID, "valid-save")
	invalid := []struct {
		name   string
		mutate func(*dto.SaveQueryRequest)
	}{
		{"other store", func(r *dto.SaveQueryRequest) { r.StoreID = "github.com" }},
		{"branch fields", func(r *dto.SaveQueryRequest) { r.Branch, r.ExpectedBranchHead = "main", strings.Repeat("a", 40) }},
		{"unsafe operation identity", func(r *dto.SaveQueryRequest) { r.OperationID = "../escape" }},
		{"unsafe query folder", func(r *dto.SaveQueryRequest) { r.Query.FolderPath = "../private" }},
		{"unsupported query id", func(r *dto.SaveQueryRequest) { r.Query.ID = "customer@x" }},
		{"unsupported folder segment", func(r *dto.SaveQueryRequest) { r.Query.FolderPath = "reports/archive.v1" }},
		{"oversized query body", func(r *dto.SaveQueryRequest) {
			r.Query.Text = strings.Repeat("x", models4datatug.MaxSharedProjectQueryBytes+1)
		}},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			request := base
			test.mutate(&request)
			if result, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); !errors.Is(err, ErrSharedProjectQueryInvalid) || result != nil {
				t.Fatalf("invalid save result=%+v err=%v", result, err)
			}
		})
	}
	if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		queryRecord, _ := models4datatug.NewSharedProjectQueryRecord(created.SpaceID, created.ProjectID, "~", "customers")
		exists, err := tx.Exists(ctx, queryRecord.Key())
		if err != nil {
			return err
		}
		if exists {
			t.Fatal("invalid save wrote a query")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSharedProjectQueryNilServiceAndInvalidScopeFailClosed(t *testing.T) {
	var missing *SharedProjectService
	ctx := context.Background()
	request := sharedQuerySaveRequest("project", "save-1")
	if _, err := missing.ReadSharedProjectSummary(ctx, "actor", "space", "project"); !errors.Is(err, ErrSharedProjectQueryInvalid) {
		t.Fatalf("nil summary service error=%v", err)
	}
	if _, err := missing.ReadSharedProjectQuery(ctx, "actor", "space", "project", "~", "query"); !errors.Is(err, ErrSharedProjectQueryInvalid) {
		t.Fatalf("nil query service error=%v", err)
	}
	if _, err := missing.ListSharedProjectQueries(ctx, "actor", "space", "project"); !errors.Is(err, ErrSharedProjectQueryInvalid) {
		t.Fatalf("nil list service error=%v", err)
	}
	if _, err := missing.SaveSharedProjectQuery(ctx, "actor", "space", request); !errors.Is(err, ErrSharedProjectQueryInvalid) {
		t.Fatalf("nil save service error=%v", err)
	}
	if _, err := missing.SharedProjectQueryCapabilities(ctx, "actor", "space", "project"); !errors.Is(err, ErrSharedProjectQueryInvalid) {
		t.Fatalf("nil capability service error=%v", err)
	}
	_, service := sharedProjectQueryServiceFixture(t)
	if _, err := service.ReadSharedProjectQuery(ctx, "actor", "space", "project", "", ""); !errors.Is(err, ErrSharedProjectQueryInvalid) {
		t.Fatalf("invalid query location error=%v", err)
	}
}

func TestSharedProjectQueryRejectsMultipleOrNonreciprocalContacts(t *testing.T) {
	t.Run("duplicate current actor", func(t *testing.T) {
		db, service := sharedProjectQueryServiceFixture(t)
		created, err := service.Create(context.Background(), sharedCommand())
		if err != nil {
			t.Fatal(err)
		}
		request := sharedQuerySaveRequest(created.ProjectID, "save-before-contact-ambiguity")
		if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err != nil {
			t.Fatal(err)
		}
		projectRef := projectFixtureRef(created.SpaceID, created.ProjectID)
		second := contactFixtureRef(created.SpaceID, "second-owner-contact")
		seedProjectContact(t, db, second, "actor", true)
		linkActivityContact(t, db, projectRef, second, string(models4datatug.ProjectRoleOwner))
		if _, err := service.ReadSharedProjectQuery(context.Background(), "actor", created.SpaceID, created.ProjectID, "~", "customers"); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("ambiguous actor assignments were accepted: %v", err)
		}
	})

	t.Run("nonreciprocal current role", func(t *testing.T) {
		db, service := sharedProjectQueryServiceFixture(t)
		created, err := service.Create(context.Background(), sharedCommand())
		if err != nil {
			t.Fatal(err)
		}
		request := sharedQuerySaveRequest(created.ProjectID, "save-before-role-tamper")
		if _, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err != nil {
			t.Fatal(err)
		}
		projectRef := projectFixtureRef(created.SpaceID, created.ProjectID)
		contactRef := contactFixtureRef(created.SpaceID, "owner-contact")
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(created.SpaceID, created.ProjectID)
		contactRecord, _ := models4datatug.NewProjectContactLinkageRecord(contactRef)
		if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			if err := tx.Get(ctx, projectRecord); err != nil {
				return err
			}
			command := contract4linkage.RelationshipItemRolesCommand{
				ItemRef: contactRef.ItemRef,
				Add:     &contract4linkage.RolesCommand{RolesOfItem: []string{string(models4datatug.ProjectRoleViewer)}},
			}
			if _, err := project.ApplyDirectedRelationshipAndID(sharedTestTime, "tamper", projectRef.SpaceID, command); err != nil {
				return err
			}
			if err := tx.Get(ctx, contactRecord); err != nil {
				return err
			}
			return tx.Set(ctx, projectRecord)
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := service.ReadSharedProjectQuery(context.Background(), "actor", created.SpaceID, created.ProjectID, "~", "customers"); !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("nonreciprocal role mutation was accepted: %v", err)
		}
	})
}

func TestSharedProjectQueryListRefusesMoreThanBoundedSnapshot(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i <= maxSharedProjectQueryList; i++ {
			id := "query-" + strconv.Itoa(i)
			query := datatug.QueryDefWithFolderPath{FolderPath: "~", QueryDef: datatug.QueryDef{
				ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: id, Title: id}},
				Type:        datatug.QueryTypeSQL, Text: "SELECT 1",
			}}
			recordValue, stored := models4datatug.NewSharedProjectQueryRecord(created.SpaceID, created.ProjectID, "~", id)
			*stored = models4datatug.SharedProjectQuery{
				Version: 1, SpaceID: created.SpaceID, ProjectID: created.ProjectID,
				FolderPath: "~", QueryID: id, Query: query,
				Revision: models4datatug.SharedProjectQueryRevision(query), UpdatedAt: sharedTestTime,
			}
			if err := tx.Insert(ctx, recordValue); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if listed, err := service.ListSharedProjectQueries(context.Background(), "actor", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectQueryUnavailable) || listed != nil {
		t.Fatalf("oversized query snapshot returned %d records, err=%v", len(listed), err)
	}
}

func TestSharedProjectQuerySaveRollsBackAndReplaysAfterLostResponse(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	request := sharedQuerySaveRequest(created.ProjectID, "save-recoverable")
	service.db = sharedFaultDB{DB: db, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return &sharedFaultTx{ReadwriteTransaction: tx, failInsert: 2}
	}}
	if result, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err == nil || result != nil {
		t.Fatalf("receipt insertion failure result=%+v err=%v", result, err)
	}
	queryRecord, _ := models4datatug.NewSharedProjectQueryRecord(created.SpaceID, created.ProjectID, request.Query.FolderPath, request.Query.ID)
	receiptRecord, _ := models4datatug.NewSharedProjectQuerySaveReceiptRecord(created.SpaceID, created.ProjectID, "actor", request.OperationID)
	queryExists, queryErr := db.Exists(context.Background(), queryRecord.Key())
	receiptExists, receiptErr := db.Exists(context.Background(), receiptRecord.Key())
	if queryErr != nil || receiptErr != nil || queryExists || receiptExists {
		t.Fatalf("failed transaction left query=%v receipt=%v errors=%v/%v", queryExists, receiptExists, queryErr, receiptErr)
	}

	service.db = sharedFaultDB{DB: db, afterCommit: errors.New("response lost after commit")}
	if result, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request); err == nil || result != nil {
		t.Fatalf("lost response was not injected: result=%+v err=%v", result, err)
	}
	service.db = db
	replay, err := service.SaveSharedProjectQuery(context.Background(), "actor", created.SpaceID, request)
	if err != nil || replay == nil || replay.Revision != models4datatug.SharedProjectQueryRevision(request.Query) {
		t.Fatalf("replay after committed response loss=%+v err=%v", replay, err)
	}
}
