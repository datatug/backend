package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"

	"github.com/datatug/backend/const4datatug"
	"github.com/datatug/backend/models4datatug"
)

// newProjectWithBriefs creates the user's project "p1" through CreateProject (so
// the records have their real shape) plus a second project "p2" whose brief must
// survive every lifecycle call on p1.
func newProjectWithBriefs(t *testing.T) (dal.DB, Facade) {
	t.Helper()
	db := sneatcoretesting.NewMemoryDB()
	ctx := context.Background()
	for _, id := range []string{"p1", "p2"} {
		if _, err := NewFacade(db, fakeIDGenerator{next: id}).CreateProject(ctx, testUserID, models4datatug.FirestoreStoreID, "Project "+id); err != nil {
			t.Fatalf("CreateProject(%s): %v", id, err)
		}
	}
	return db, NewFacade(db, nil)
}

func readIndex(t *testing.T, db dal.DB) *models4datatug.UserExt {
	t.Helper()
	r, ext := models4datatug.NewUserExtRecord(testUserID, const4datatug.ExtensionID)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatalf("read index: %v", err)
	}
	return ext
}

func projectExists(t *testing.T, db dal.DB, id string) bool {
	t.Helper()
	r, _ := models4datatug.NewProjectRecord(id)
	err := db.Get(context.Background(), r)
	if err != nil && !record.IsNotFound(err) {
		t.Fatalf("read project: %v", err)
	}
	return err == nil
}

func TestFacade_DeleteEmptyProject(t *testing.T) {
	db, f := newProjectWithBriefs(t)
	if err := f.DeleteEmptyProject(context.Background(), testUserID, "p1"); err != nil {
		t.Fatalf("DeleteEmptyProject(): %v", err)
	}
	if projectExists(t, db, "p1") {
		t.Error("project p1 still exists")
	}
	projects := readIndex(t, db).Stores[models4datatug.FirestoreStoreID].Projects
	if _, ok := projects["p1"]; ok {
		t.Error("brief of p1 still in the index")
	}
	if projects["p2"] == nil {
		t.Error("brief of p2 was removed with p1")
	}
}

func TestFacade_DeleteEmptyProject_refusesProjectWithContent(t *testing.T) {
	ctx := context.Background()
	t.Run("environments", func(t *testing.T) {
		db, f := newProjectWithBriefs(t)
		key := models4datatug.NewProjectKey("p1")
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Update(ctx, key, []update.Update{update.ByFieldName("environmentOrder", []string{"dev"})})
		}); err != nil {
			t.Fatal(err)
		}
		if err := f.DeleteEmptyProject(ctx, testUserID, "p1"); !errors.Is(err, ErrProjectNotEmpty) {
			t.Fatalf("err = %v, want ErrProjectNotEmpty", err)
		}
		if !projectExists(t, db, "p1") {
			t.Error("a project with environments was deleted")
		}
	})
	t.Run("environment index", func(t *testing.T) {
		db, f := newProjectWithBriefs(t)
		key := models4datatug.NewProjectKey("p1")
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Update(ctx, key, []update.Update{update.ByFieldName("environmentIndex", []map[string]any{{"id": "dev"}})})
		}); err != nil {
			t.Fatal(err)
		}
		if err := f.DeleteEmptyProject(ctx, testUserID, "p1"); !errors.Is(err, ErrProjectNotEmpty) {
			t.Fatalf("err = %v, want ErrProjectNotEmpty", err)
		}
		if !projectExists(t, db, "p1") {
			t.Error("a project with an environment index was deleted")
		}
	})
	// The root query folder stays behind when the last query is removed; emptied, it is no content.
	t.Run("emptied root query folder", func(t *testing.T) {
		db, f := newProjectWithBriefs(t)
		set := func(id string, data map[string]any) {
			docKey := record.NewKeyWithParentAndID(models4datatug.NewProjectKey("p1"), projectQueriesCollection, id)
			if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return tx.Set(ctx, record.NewRecordWithData(docKey, &data))
			}); err != nil {
				t.Fatal(err)
			}
		}
		set("~", map[string]any{"id": "~", "items": []any{}, "folders": []any{}})
		if err := f.DeleteEmptyProject(ctx, testUserID, "p1"); err != nil {
			t.Fatalf("an emptied root folder blocked the delete: %v", err)
		}
		folderRecord := record.NewRecordWithData(record.NewKeyWithParentAndID(models4datatug.NewProjectKey("p1"), projectQueriesCollection, "~"), &map[string]any{})
		if err := db.Get(ctx, folderRecord); !record.IsNotFound(err) {
			t.Errorf("the emptied root folder was left behind: %v", err)
		}
		db, f = newProjectWithBriefs(t)
		for name, data := range map[string]map[string]any{
			"root with a query":     {"items": []any{map[string]any{"id": "q1"}}},
			"root with a subfolder": {"folders": []string{"reports"}},
			"root with odd items":   {"items": "q1"},
		} {
			set("~", data)
			if err := f.DeleteEmptyProject(ctx, testUserID, "p1"); !errors.Is(err, ErrProjectNotEmpty) {
				t.Fatalf("%s: err = %v, want ErrProjectNotEmpty", name, err)
			}
		}
		// A subfolder document is content even when the root folder is empty.
		set("~", map[string]any{"items": nil})
		set("reports", map[string]any{})
		if err := f.DeleteEmptyProject(ctx, testUserID, "p1"); !errors.Is(err, ErrProjectNotEmpty) {
			t.Fatalf("subfolder doc: err = %v, want ErrProjectNotEmpty", err)
		}
	})
	for _, collection := range projectContentCollections {
		t.Run(collection, func(t *testing.T) {
			db, f := newProjectWithBriefs(t)
			put := func(projectID string) {
				docKey := record.NewKeyWithParentAndID(models4datatug.NewProjectKey(projectID), collection, "~")
				if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, record.NewRecordWithData(docKey, &map[string]any{"items": []string{"x"}}))
				}); err != nil {
					t.Fatal(err)
				}
			}
			// Content under another project never makes p1 non-empty.
			put("p2")
			if err := f.DeleteEmptyProject(ctx, testUserID, "p1"); err != nil {
				t.Fatalf("p2's content blocked deleting p1: %v", err)
			}
			if err := f.DeleteEmptyProject(ctx, testUserID, "p2"); !errors.Is(err, ErrProjectNotEmpty) {
				t.Fatalf("err = %v, want ErrProjectNotEmpty", err)
			}
			if !projectExists(t, db, "p2") {
				t.Errorf("a project with %s was deleted", collection)
			}
		})
	}
}

func TestFacade_ProjectLifecycle_notFoundAndValidation(t *testing.T) {
	ctx := context.Background()
	db, f := newProjectWithBriefs(t)
	for name, call := range map[string]func(user, project string) error{
		"delete":  func(user, project string) error { return f.DeleteEmptyProject(ctx, user, project) },
		"archive": func(user, project string) error { return f.SetProjectArchived(ctx, user, project, true) },
	} {
		t.Run(name, func(t *testing.T) {
			if err := call("", "p1"); !errors.Is(err, ErrUserIDRequired) {
				t.Errorf("no user: %v", err)
			}
			if err := call(testUserID, ""); !errors.Is(err, ErrProjectIDRequired) {
				t.Errorf("no project: %v", err)
			}
			if err := call(testUserID, "missing"); !errors.Is(err, ErrProjectNotFound) {
				t.Errorf("missing project: %v", err)
			}
			// A project the caller is not a member of reads exactly like a missing one.
			if err := call("someone-else", "p1"); !errors.Is(err, ErrProjectNotFound) {
				t.Errorf("foreign project: %v", err)
			}
		})
	}
	if !projectExists(t, db, "p1") {
		t.Error("a refused call changed the project")
	}
}

func TestFacade_SetProjectArchived(t *testing.T) {
	ctx := context.Background()
	db, f := newProjectWithBriefs(t)
	if err := f.SetProjectArchived(ctx, testUserID, "p1", true); err != nil {
		t.Fatalf("archive: %v", err)
	}
	r, project := models4datatug.NewProjectRecord("p1")
	if err := db.Get(ctx, r); err != nil {
		t.Fatal(err)
	}
	if project.Archived == nil || project.Archived.At.IsZero() {
		t.Error("project not stamped as archived")
	}
	projects := readIndex(t, db).Stores[models4datatug.FirestoreStoreID].Projects
	if !projects["p1"].Archived || projects["p2"].Archived {
		t.Errorf("briefs archived = p1:%v p2:%v, want true, false", projects["p1"].Archived, projects["p2"].Archived)
	}
	if projects["p1"].Title != "Project p1" {
		t.Errorf("archiving changed the brief title to %q", projects["p1"].Title)
	}

	if err := f.SetProjectArchived(ctx, testUserID, "p1", false); err != nil {
		t.Fatalf("unarchive: %v", err)
	}
	r, project = models4datatug.NewProjectRecord("p1")
	if err := db.Get(ctx, r); err != nil {
		t.Fatal(err)
	}
	if project.Archived != nil {
		t.Error("project still stamped as archived")
	}
	if readIndex(t, db).Stores[models4datatug.FirestoreStoreID].Projects["p1"].Archived {
		t.Error("brief still archived")
	}
}

// A member whose index has no brief for the project (another member's project,
// or an index written before the project) still archives or deletes it.
func TestFacade_ProjectLifecycle_withoutBrief(t *testing.T) {
	ctx := context.Background()
	db, f := newProjectWithBriefs(t)
	key := models4datatug.NewProjectKey("p1")
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, key, []update.Update{update.ByFieldName("userIDs", []string{testUserID, "member2"})})
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.SetProjectArchived(ctx, "member2", "p1", true); err != nil {
		t.Fatalf("archive by a member with no index: %v", err)
	}
	if err := f.DeleteEmptyProject(ctx, "member2", "p1"); err != nil {
		t.Fatalf("delete by a member with no index: %v", err)
	}
	if projectExists(t, db, "p1") {
		t.Error("project p1 still exists")
	}
	if !hasBrief(readIndex(t, db), true, "p1") {
		t.Error("the owner's brief should stay until the owner's own index is cleaned")
	}
	if hasBrief(&models4datatug.UserExt{}, true, "p1") || hasBrief(nil, false, "p1") {
		t.Error("hasBrief reported a brief that does not exist")
	}
}

// lifecycleFaultDB injects one failure into the read-write transaction it runs.
type lifecycleFaultDB struct {
	dal.DB
	fault string // "get-project", "get-index", "query", "next", "delete", "update-project", "update-index"
}

type lifecycleFaultTx struct {
	dal.ReadwriteTransaction
	fault   string
	gets    int
	updates int
}

var errLifecycleFault = errors.New("injected fault")

func (d lifecycleFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &lifecycleFaultTx{ReadwriteTransaction: tx, fault: d.fault})
	}, options...)
}

func (t *lifecycleFaultTx) Get(ctx context.Context, r record.Record) error {
	t.gets++
	if (t.fault == "get-project" && t.gets == 1) || (t.fault == "get-index" && t.gets == 2) {
		return errLifecycleFault
	}
	return t.ReadwriteTransaction.Get(ctx, r)
}

func (t *lifecycleFaultTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if t.fault == "query" {
		return nil, errLifecycleFault
	}
	reader, err := t.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
	if t.fault == "next" {
		return lifecycleFaultReader{reader}, err
	}
	return reader, err
}

type lifecycleFaultReader struct{ dal.RecordsReader }

func (lifecycleFaultReader) Next() (record.Record, error) { return nil, errLifecycleFault }

func (t *lifecycleFaultTx) Delete(ctx context.Context, key *record.Key) error {
	if t.fault == "delete" || (t.fault == "delete-folder" && key.Collection() == projectQueriesCollection) {
		return errLifecycleFault
	}
	return t.ReadwriteTransaction.Delete(ctx, key)
}

func (t *lifecycleFaultTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	t.updates++
	if (t.fault == "update-project" && t.updates == 1) || (t.fault == "update-index" && t.updates == 2) ||
		(t.fault == "update-index-after-delete" && t.updates == 1) {
		return errLifecycleFault
	}
	return t.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

func TestFacade_ProjectLifecycle_faults(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		fault   string
		archive bool
	}{
		{fault: "get-project"}, {fault: "get-index"}, {fault: "query"}, {fault: "next"}, {fault: "delete"},
		{fault: "update-index-after-delete"}, {fault: "delete-folder"},
		{fault: "get-project", archive: true}, {fault: "get-index", archive: true},
		{fault: "update-project", archive: true}, {fault: "update-index", archive: true},
	} {
		name := tc.fault
		if tc.archive {
			name = "archive/" + name
		}
		t.Run(name, func(t *testing.T) {
			db, _ := newProjectWithBriefs(t)
			if tc.fault == "delete-folder" {
				folderKey := record.NewKeyWithParentAndID(models4datatug.NewProjectKey("p1"), projectQueriesCollection, "~")
				if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, record.NewRecordWithData(folderKey, &map[string]any{"items": []any{}}))
				}); err != nil {
					t.Fatal(err)
				}
			}
			f := NewFacade(lifecycleFaultDB{DB: db, fault: tc.fault}, nil)
			var err error
			if tc.archive {
				err = f.SetProjectArchived(ctx, testUserID, "p1", true)
			} else {
				err = f.DeleteEmptyProject(ctx, testUserID, "p1")
			}
			if !errors.Is(err, errLifecycleFault) {
				t.Fatalf("err = %v, want the injected fault", err)
			}
			// The transaction rolls back: the project and its brief are as before.
			if !projectExists(t, db, "p1") {
				t.Error("project deleted despite the fault")
			}
			brief := readIndex(t, db).Stores[models4datatug.FirestoreStoreID].Projects["p1"]
			if brief == nil || brief.Archived {
				t.Errorf("brief changed despite the fault: %+v", brief)
			}
		})
	}
}

// A root folder document whose data is not a field map is never taken for empty.
func TestIsEmptyRootQueryFolder_unexpectedData(t *testing.T) {
	key := record.NewKeyWithParentAndID(models4datatug.NewProjectKey("p1"), projectQueriesCollection, rootQueryFolderID)
	if isEmptyRootQueryFolder(projectQueriesCollection, record.NewRecordWithData(key, "not a map")) {
		t.Error("non-map data read as an empty folder")
	}
	var nilMap *map[string]any
	if isEmptyRootQueryFolder(projectQueriesCollection, record.NewRecordWithData(key, nilMap)) {
		t.Error("nil data read as an empty folder")
	}
}
