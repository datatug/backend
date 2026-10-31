package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

type visibilityRowsTx struct {
	dal.ReadTransaction
	reader dal.RecordsReader
	err    error
}

func (tx visibilityRowsTx) ExecuteQueryToRecordsReader(context.Context, dal.Query) (dal.RecordsReader, error) {
	return tx.reader, tx.err
}
func TestCloudVisibilityBoundedCollectionFailures(t *testing.T) {
	sentinel := errors.New("collection read failed")
	parent := record.NewKeyWithID("projects", "project")
	row := func(value any) record.Record {
		return record.NewRecordWithData(record.NewKeyWithParentAndID(parent, "queries", "q"), value)
	}
	for _, mode := range []string{"query", "next", "wrong row", "unencodable row", "byte limit", "row limit", "visitor"} {
		t.Run(mode, func(t *testing.T) {
			reader := &lifecycleScriptedRecordsReader{}
			tx := visibilityRowsTx{reader: reader}
			visit := func(hostedLifecycleRow) error { return nil }
			want := error(datatug.ErrProjectUsageIncomplete)
			switch mode {
			case "query":
				tx.err = sentinel
				want = sentinel
			case "next":
				reader.nextErr = sentinel
				want = sentinel
			case "wrong row":
				reader.rows = []record.Record{row(new(string))}
			case "unencodable row":
				v := map[string]any{"bad": func() {}}
				reader.rows = []record.Record{row(&v)}
				want = nil
			case "byte limit":
				v := map[string]any{"body": strings.Repeat("x", (16<<20)+1)}
				reader.rows = []record.Record{row(&v)}
			case "row limit":
				v := map[string]any{}
				reader.rows = make([]record.Record, 10001)
				for i := range reader.rows {
					reader.rows[i] = row(&v)
				}
			case "visitor":
				v := map[string]any{}
				reader.rows = []record.Record{row(&v)}
				visit = func(hostedLifecycleRow) error { return sentinel }
				want = sentinel
			}
			err := readVisibilityRows(context.Background(), tx, parent, "queries", visit)
			if err == nil || want != nil && !errors.Is(err, want) {
				t.Fatal(err)
			}
			if mode != "query" && !reader.closed {
				t.Fatal("failed reader was not closed")
			}
		})
	}
}
func TestCloudVisibilityRejectsMalformedCurrentDefinitions(t *testing.T) {
	for _, mode := range []string{"foreign actor", "project read", "github binding", "folder path", "native query", "asset envelope", "asset identity", "asset header", "clone archive", "server JSON", "server identity", "connection JSON", "connection identity", "meanings", "definition JSON", "definition identity", "query validator identity"} {
		t.Run(mode, func(t *testing.T) {
			db, service, _ := cloudProjectServiceFixture(t)
			ref := mustCreateCloudProject(t, service)
			ctx := context.Background()
			root, project := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
			scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: ref.SpaceID, Project: ref.ProjectID}
			if err := db.Get(ctx, root); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "foreign actor":
				scope.ActorID = "stranger"
			case "project read":
				gets := 0
				service.db = visibilityGuardReadDB{DB: db, wrap: func(tx dal.ReadTransaction) dal.ReadTransaction {
					return visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool {
						if key.String() == root.Key().String() {
							gets++
							return gets == 2
						}
						return false
					}, err: errors.New("project unreadable")}
				}}
			case "github binding":
				project.Storage = m.GithubStoreID
			case "folder path":
				project.QueryFolders = map[string]string{"../escape": "Escape"}
			case "native query":
				r, _ := m.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, "~", "q")
				r = record.NewRecordWithData(r.Key(), &map[string]any{"spaceID": "other"})
				if err := cloudVisibilitySet(ctx, db, r); err != nil {
					t.Fatal(err)
				}
			case "asset envelope":
				if err := cloudVisibilitySet(ctx, db, record.NewRecordWithData(record.NewKeyWithParentAndID(root.Key(), "boards", "b"), &cloudCloneAssetDocument{Content: []byte(`{`)})); err != nil {
					t.Fatal(err)
				}
			case "asset identity", "asset header":
				body := []byte(`{"id":"other"}`)
				if mode == "asset header" {
					body = []byte(`[]`)
				}
				if err := cloudVisibilitySet(ctx, db, record.NewRecordWithData(record.NewKeyWithParentAndID(root.Key(), "boards", "b"), &cloudCloneAssetDocument{Content: body})); err != nil {
					t.Fatal(err)
				}
			case "clone archive":
				project.CloneSource = &m.CloudProjectCloneSource{}
				project.CloneFiles = []byte("bad archive")
			case "server JSON", "server identity":
				project.CloneSource = &m.CloudProjectCloneSource{}
				body := []byte(`[]`)
				if mode == "server identity" {
					body = []byte(`{"id":"other"}`)
				}
				raw, _ := json.Marshal(map[string][]byte{"dbs/postgres/warehouse.dbserver.json": body})
				project.CloneFiles = cloneArchiveBytes(t, raw)
			case "connection JSON":
				project.Connections = map[string]string{"c": "[]"}
			case "connection identity":
				project.Connections = map[string]string{"../outside": `{}`}
			case "meanings":
				r, doc := m.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, projectMeaningsCollection, "catalog")
				doc.Version = 999
				if err := cloudVisibilitySet(ctx, db, r); err != nil {
					t.Fatal(err)
				}
			case "definition JSON", "definition identity", "query validator identity":
				collection, id := m.DetectiveChecksCollection, "c"
				body := []byte(`[]`)
				if mode == "definition identity" {
					body = []byte(`{"id":"other"}`)
				}
				if mode == "query validator identity" {
					collection = m.DetectiveQueryValidatorsCollection
					id = "wrong-hash"
					body = []byte(`{"queryId":"q"}`)
				}
				r, doc := m.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, collection, id)
				if err := prepareDetectiveDocument(doc, ref.SpaceID, ref.ProjectID, collection, id, 1, json.RawMessage(body), sharedTestTime, time.Time{}); err != nil {
					t.Fatal(err)
				}
				if err := cloudVisibilitySet(ctx, db, r); err != nil {
					t.Fatal(err)
				}
			}
			if mode != "foreign actor" && mode != "project read" {
				if err := cloudVisibilitySet(ctx, db, root); err != nil {
					t.Fatal(err)
				}
			}
			store, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: service})
			if _, err := store.ListProjectLifecycle(ctx, scope, false); err == nil {
				t.Fatal("malformed current definition published")
			}
		})
	}
}
func TestCloudVisibilityCurrentSourceIdentityAndTitles(t *testing.T) {
	db, service, _ := cloudProjectServiceFixture(t)
	ref := mustCreateCloudProject(t, service)
	ctx := context.Background()
	r, p := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
	if err := db.Get(ctx, r); err != nil {
		t.Fatal(err)
	}
	p.QueryFolders = map[string]string{"reports/empty": "Empty"}
	p.Connections = map[string]string{"title": `{"title":"Title"}`, "label": `{"label":"Label"}`, "id": `{}`}
	if err := cloudVisibilitySet(ctx, db, r); err != nil {
		t.Fatal(err)
	}
	validator := detective.QueryValidators{QueryID: "reports/orders", Version: 1, Validators: []detective.Validator{{ID: "v", Scope: "row", Kind: "non-null", Severity: "error", Field: "id"}}}
	rv, doc := m.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, m.DetectiveQueryValidatorsCollection, queryDocumentID(validator.QueryID))
	if err := prepareDetectiveDocument(doc, ref.SpaceID, ref.ProjectID, m.DetectiveQueryValidatorsCollection, queryDocumentID(validator.QueryID), 1, validator, sharedTestTime, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := cloudVisibilitySet(ctx, db, rv); err != nil {
		t.Fatal(err)
	}
	meaning := datatug.ProjectMeaningsDocument{Version: 1, Entities: []datatug.MeaningEntity{{MeaningIdentity: datatug.MeaningIdentity{DocumentID: "project", ConceptID: "person"}, Name: "Person", Description: "Person", Origin: "project", Fields: []datatug.MeaningField{{MeaningIdentity: datatug.MeaningIdentity{DocumentID: "project", ConceptID: "person-name"}, Name: "Name", Description: "Name"}}}}}
	rm, md := m.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, projectMeaningsCollection, projectMeaningsDocumentID)
	if err := prepareDetectiveDocument(md, ref.SpaceID, ref.ProjectID, projectMeaningsCollection, projectMeaningsDocumentID, 1, meaning, sharedTestTime, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := cloudVisibilitySet(ctx, db, rm); err != nil {
		t.Fatal(err)
	}
	store, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: service})
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: ref.SpaceID, Project: ref.ProjectID}
	catalog, err := store.ListProjectLifecycle(ctx, scope, false)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[datatug.ProjectObjectRef]string{}
	for _, item := range catalog.Items {
		titles[item.Ref] = item.Title
	}
	for _, expected := range []struct{ kind, id, title string }{{"query-folder", "reports", "reports"}, {"query-folder", "reports/empty", "Empty"}, {"connection", "title", "Title"}, {"connection", "label", "Label"}, {"connection", "id", "id"}, {"query-validator", validator.QueryID, "Validators for " + validator.QueryID}, {"meaning", "project/person", "Person"}, {"meaning", "project/person-name", "Name"}} {
		if titles[datatug.ProjectObjectRef{Kind: expected.kind, ID: expected.id}] != expected.title {
			t.Fatal(fmt.Sprintf("source target %+v missing from %+v", expected, titles))
		}
	}
}

func cloudVisibilitySet(ctx context.Context, db dal.DB, r record.Record) error {
	return db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) })
}

type cloudVisibilitySelectedRowsTx struct {
	dal.ReadTransaction
	queries int
	row     record.Record
}

func (tx *cloudVisibilitySelectedRowsTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	tx.queries++
	if tx.queries == 2 {
		return &lifecycleScriptedRecordsReader{rows: []record.Record{tx.row}}, nil
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}
func TestCloudVisibilityRejectsUnusableNativeKeysAndLongQueryPaths(t *testing.T) {
	for _, mode := range []string{"numeric key", "invalid key", "folder length", "query path length"} {
		t.Run(mode, func(t *testing.T) {
			db, service, _ := cloudProjectServiceFixture(t)
			ref := mustCreateCloudProject(t, service)
			ctx := context.Background()
			root, p := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
			if err := db.Get(ctx, root); err != nil {
				t.Fatal(err)
			}
			if mode == "numeric key" || mode == "invalid key" {
				var id any = 42
				if mode == "invalid key" {
					id = "../outside"
				}
				data := map[string]any{"content": []byte(`{}`)}
				row := record.NewRecordWithData(record.NewKeyWithParentAndID(root.Key(), "boards", id), &data)
				service.db = visibilityGuardReadDB{DB: db, wrap: func(tx dal.ReadTransaction) dal.ReadTransaction {
					return &cloudVisibilitySelectedRowsTx{ReadTransaction: tx, row: row}
				}}
			} else if mode == "folder length" {
				p.QueryFolders = map[string]string{strings.Repeat("a", 600): "Long"}
				if err := cloudVisibilitySet(ctx, db, root); err != nil {
					t.Fatal(err)
				}
			} else {
				q := sharedQuerySaveRequest(ref.ProjectID, "native-long-query").Query
				q.FolderPath = strings.Repeat("a", 600)
				r, native := m.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, q.FolderPath, q.ID)
				*native = m.SharedProjectQuery{Version: 1, SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, FolderPath: q.FolderPath, QueryID: q.ID, Query: q, Revision: m.SharedProjectQueryRevision(q), UpdatedAt: sharedTestTime}
				if err := cloudVisibilitySet(ctx, db, r); err != nil {
					t.Fatal(err)
				}
			}
			store, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: service})
			scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: ref.SpaceID, Project: ref.ProjectID}
			if _, err := store.ListProjectLifecycle(ctx, scope, false); err == nil {
				t.Fatal("unusable native identity published")
			}
		})
	}
}
