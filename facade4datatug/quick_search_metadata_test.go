package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
	"strings"
	"testing"
	"time"
)

func TestQuickSearchHostedPreviewCurrentMetadataAndCheckAdmission(t *testing.T) {
	s, r, space := assetFixture(t)
	ctx := context.Background()
	s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: r.ProjectID, Name: "demo", Sources: immutableDemoAssetSources()}}}
	if _, e := s.SaveProjectBoard(ctx, "actor", space, r); e != nil {
		t.Fatal(e)
	}
	entity := datatug.Entity{}
	entity.ID = "customer"
	entity.Title = "Customers"
	entity.Tables = datatug.TableKeys{datatug.NewTableKey("Customers", "dbo", "demo", nil)}
	er := dto.SaveEntityRequest{AssetWriteCondition: r.AssetWriteCondition, Entity: entity}
	er.OperationID = "save-customer"
	if _, e := s.SaveProjectEntity(ctx, "actor", space, er); e != nil {
		t.Fatal(e)
	}
	q := embeddedDemoQueries()[0]
	q.CreatedAt = s.now().UTC().Format(time.RFC3339Nano)
	for _, folder := range []string{"~", q.FolderPath} {
		rec, stored := models4datatug.NewSharedProjectQueryRecord(space, r.ProjectID, folder, q.ID)
		stored.Query = q
		stored.Query.FolderPath = folder
		stored.Version = 1
		stored.SpaceID = space
		stored.ProjectID = r.ProjectID
		stored.FolderPath = folder
		stored.QueryID = q.ID
		stored.Revision = models4datatug.SharedProjectQueryRevision(stored.Query)
		stored.UpdatedAt = s.now().UTC()
		if e := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, rec) }); e != nil {
			t.Fatal(e)
		}
	}
	check := detective.Check{ID: "customer", Title: "Customers", Steps: []detective.Step{{ID: "read", Kind: "query", QueryID: "customers"}}}
	rec, stored := models4datatug.NewDetectiveDocumentRecord(space, r.ProjectID, models4datatug.DetectiveChecksCollection, check.ID)
	if e := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return writeDetectiveDocument(ctx, tx, rec, stored, space, r.ProjectID, models4datatug.DetectiveChecksCollection, check.ID, 1, check, s.now().UTC())
	}); e != nil {
		t.Fatal(e)
	}
	for _, env := range []string{"demo", ""} {
		out, e := s.ReadQuickSearchMetadata(ctx, "actor", space, r.ProjectID, env)
		if e != nil {
			t.Fatal(e)
		}
		raw, _ := json.Marshal(out)
		if strings.Contains(string(raw), "queryId") {
			t.Fatal("check definition escaped")
		}
		if env != "" {
			found := false
			for _, d := range out.Documents {
				if d.Kind == "check" {
					found = true
					if s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, d) != nil {
						t.Fatal(d)
					}
					d.Name = "forged"
					if s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, d) == nil {
						t.Fatal("forged check admitted")
					}
				}
			}
			if !found {
				t.Fatal(out)
			}
		}
	}
	if _, e := s.ReadQuickSearchMetadata(ctx, "actor", space, r.ProjectID, "revoked"); e == nil {
		t.Fatal("revoked environment")
	}
	if _, e := s.ReadQuickSearchMetadata(ctx, "outsider", space, r.ProjectID, "demo"); e == nil {
		t.Fatal("outsider")
	}
	var missing *DetectiveService
	if _, e := missing.ReadQuickSearchMetadata(ctx, "actor", space, r.ProjectID, "demo"); e == nil {
		t.Fatal("nil service")
	}
	d := qs.NamedDocument("check", "missing", "Missing", nil, qs.Reference{ObjectID: "missing", EnvironmentID: "demo"})
	if s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, d) == nil {
		t.Fatal("missing check")
	}
}

type metadataReadFailDB struct {
	dal.DB
	// failCollection makes that category's source read fail. failAfterCollection
	// denies the next readonly transaction after that category ran; this keeps
	// final authority denial tied to the check phase rather than a global call
	// index that optional pre-reads can shift.
	failCollection      string
	failAfterCollection string
	seenAfter           bool
	firedCollection     string
	firedAfter          bool
}

func (db *metadataReadFailDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	if db.seenAfter {
		return qs.ErrDenied
	}
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, metadataReadFailTx{ReadTransaction: tx, db: db})
	}, options...)
}

type metadataReadFailTx struct {
	dal.ReadTransaction
	db *metadataReadFailDB
}

func (tx metadataReadFailTx) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	if collection := metadataQueryCollection(query); collection != "" {
		if collection == tx.db.failCollection {
			tx.db.firedCollection = collection
			return nil, qs.ErrDenied
		}
		if collection == tx.db.failAfterCollection {
			tx.db.seenAfter = true
			tx.db.firedAfter = true
		}
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, query)
}

func metadataQueryCollection(query dal.Query) string {
	structured, ok := query.(dal.StructuredQuery)
	if !ok || structured.From() == nil || structured.From().Base() == nil {
		return ""
	}
	return structured.From().Base().Name()
}

type metadataChangingEnvironments struct {
	bindings []HostedProjectEnvironmentBinding
	calls    int
	change   bool
	removeAt int
}

func (p *metadataChangingEnvironments) ReadProjectEnvironments(context.Context, dal.ReadTransaction, string, string) ([]HostedProjectEnvironmentBinding, error) {
	p.calls++
	bindings := append([]HostedProjectEnvironmentBinding{}, p.bindings...)
	if p.change && p.calls > 1 {
		bindings[0].Sources = []HostedProjectSourceBinding{{Origin: "https://demodb.dev/ovdb", Database: "revoked", Collection: "Customer"}}
	}
	if p.calls == p.removeAt {
		bindings[0].Name = "removed"
	}
	return bindings, nil
}
func metadataPaidFixture(t *testing.T) (*DetectiveService, string, string) {
	t.Helper()
	db, project := sharedProjectQueryServiceFixture(t)
	ref, e := project.Create(context.Background(), sharedCommand())
	if e != nil {
		t.Fatal(e)
	}
	contact := contactFixtureRef(ref.SpaceID, "preview-reader")
	seedProjectContact(t, db, contact, "reader", true)
	linkActivityContact(t, db, projectFixtureRef(ref.SpaceID, ref.ProjectID), contact, string(models4datatug.ProjectRoleViewer))
	s, e := NewDetectiveService(project, nil)
	if e != nil {
		t.Fatal(e)
	}
	return s, ref.SpaceID, ref.ProjectID
}
func TestQuickSearchHostedPreviewFinalSourceRecheckAndCapacity(t *testing.T) {
	t.Run("revoked final source", func(t *testing.T) {
		s, space, project := metadataPaidFixture(t)
		s.paidEnvironments = &metadataChangingEnvironments{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: project, Name: "demo", Sources: []HostedProjectSourceBinding{{Origin: "https://demodb.dev/ovdb", Database: "chinook", Collection: "Customer"}}}}, change: true}
		if _, e := s.ReadQuickSearchMetadata(context.Background(), "reader", space, project, "demo"); e == nil {
			t.Fatal("revoked final source admitted")
		}
	})
	t.Run("unavailable category", func(t *testing.T) {
		s, space, project := metadataPaidFixture(t)
		s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: project, Name: "demo", Sources: []HostedProjectSourceBinding{{Origin: "https://demodb.dev/ovdb", Database: "chinook", Collection: "Customer"}}}}}
		fault := &metadataReadFailDB{DB: s.project.db, failCollection: models4datatug.DetectiveChecksCollection}
		s.project.db = fault
		out, e := s.ReadQuickSearchMetadata(context.Background(), "reader", space, project, "demo")
		if e != nil {
			t.Fatal(e)
		}
		if fault.firedCollection != models4datatug.DetectiveChecksCollection {
			t.Fatalf("configured category fault did not fire: %q", fault.firedCollection)
		}
		found := false
		for _, c := range out.SourceCoverage {
			if c.Kind == "check" {
				found = true
				if c.Status != "unavailable" || c.Count != 0 {
					t.Fatalf("failed category = %+v", c)
				}
			}
		}
		if !found {
			t.Fatal("check coverage missing")
		}
	})
	t.Run("final authority denial", func(t *testing.T) {
		s, space, project := metadataPaidFixture(t)
		s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: project, Name: "demo", Sources: []HostedProjectSourceBinding{{Origin: "https://demodb.dev/ovdb", Database: "chinook", Collection: "Customer"}}}}}
		fault := &metadataReadFailDB{DB: s.project.db, failAfterCollection: models4datatug.DetectiveChecksCollection}
		s.project.db = fault
		if _, e := s.ReadQuickSearchMetadata(context.Background(), "reader", space, project, "demo"); !errors.Is(e, qs.ErrDenied) {
			t.Fatalf("final authority denial = %v", e)
		}
		if !fault.firedAfter {
			t.Fatal("configured final-authority fault did not fire")
		}
	})
	s, space, project := metadataPaidFixture(t)
	bindings := []HostedProjectEnvironmentBinding{}
	for i := 0; i < qs.MaxDocuments+1; i++ {
		bindings = append(bindings, HostedProjectEnvironmentBinding{SpaceID: space, ProjectID: project, Name: fmt.Sprintf("env%d", i), Sources: []HostedProjectSourceBinding{{Origin: "https://demodb.dev/ovdb", Database: "chinook", Collection: "Customer"}}})
	}
	s.paidEnvironments = paidEnvironmentFixture{bindings: bindings}
	if _, e := s.ReadQuickSearchMetadata(context.Background(), "reader", space, project, ""); e != qs.ErrCapacity {
		t.Fatal(e)
	}
}
func TestQuickSearchHostedPreviewOmitsQueryWithRevokedSource(t *testing.T) {
	s, space, project := metadataPaidFixture(t)
	request := sharedQuerySaveRequest(project, "save-preview-query")
	request.Query = embeddedDemoQueries()[0]
	if _, e := s.project.SaveSharedProjectQuery(context.Background(), "actor", space, request); e != nil {
		t.Fatal(e)
	}
	s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: project, Name: "demo", Sources: []HostedProjectSourceBinding{{Origin: "https://demodb.dev/ovdb", Database: "foreign", Collection: "Foreign"}}}}}
	out, e := s.ReadQuickSearchMetadata(context.Background(), "reader", space, project, "demo")
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range out.SourceCoverage {
		if c.Kind == "query" && (c.Status != "unavailable" || c.Count != 0) {
			t.Fatal(c)
		}
	}
}
func TestQuickSearchHostedPreviewDropsMalformedCheckCategory(t *testing.T) {
	s, r, space := assetFixture(t)
	rec, doc := models4datatug.NewDetectiveDocumentRecord(space, r.ProjectID, models4datatug.DetectiveChecksCollection, "broken")
	if e := s.project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return writeDetectiveDocument(ctx, tx, rec, doc, space, r.ProjectID, models4datatug.DetectiveChecksCollection, "broken", 1, map[string]string{"title": "broken"}, s.now().UTC())
	}); e != nil {
		t.Fatal(e)
	}
	out, e := s.ReadQuickSearchMetadata(context.Background(), "actor", space, r.ProjectID, "demo")
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range out.SourceCoverage {
		if c.Kind == "check" && (c.Status != "unavailable" || c.Count != 0) {
			t.Fatal(c)
		}
	}
}
func TestQuickSearchPreviewChecksRecheckActualEnvironmentAdmission(t *testing.T) {
	s, space, project := metadataPaidFixture(t)
	provider := &metadataChangingEnvironments{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: project, Name: "demo", Sources: []HostedProjectSourceBinding{{Origin: "https://demodb.dev/ovdb", Database: "chinook", Collection: "Customer"}}}}, removeAt: 4}
	s.paidEnvironments = provider
	out, e := s.ReadQuickSearchMetadata(context.Background(), "reader", space, project, "demo")
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range out.SourceCoverage {
		if c.Kind == "check" && c.Status != "unavailable" {
			t.Fatal(c)
		}
	}
}
