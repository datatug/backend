package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"testing"
	"time"
)

func TestQuickSearchHostedMetadataExactProjection(t *testing.T) {
	s, r, space := assetFixture(t)
	ctx := context.Background()
	s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: r.ProjectID, Name: "demo", Sources: immutableDemoAssetSources()}}}
	if _, e := s.SaveProjectBoard(ctx, "actor", space, r); e != nil {
		t.Fatal(e)
	}
	board := qs.NamedDocument("dashboard", r.Board.ID, r.Board.Title, nil, qs.Reference{EnvironmentID: "demo", ObjectID: r.Board.ID})
	board.Name = "forged"
	if s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, board) == nil {
		t.Fatal("forged board admitted")
	}
	entity := datatug.Entity{}
	entity.ID = "order"
	entity.Title = "Order"
	entity.Tables = datatug.TableKeys{datatug.NewTableKey("Orders", "dbo", "sales", nil)}
	er := dto.SaveEntityRequest{AssetWriteCondition: r.AssetWriteCondition, Entity: entity}
	er.OperationID = "save-entity"
	if _, e := s.SaveProjectEntity(ctx, "actor", space, er); e != nil {
		t.Fatal(e)
	}
	ed := qs.NamedDocument("entity", "order", "Order", nil, qs.Reference{EnvironmentID: "demo", ObjectID: "order"})
	if e := s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, ed); e != nil {
		t.Fatal(e)
	}
	ed.Name = "forged"
	if s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, ed) == nil {
		t.Fatal("forged entity admitted")
	}
	ed.Reference.ObjectID = "missing"
	if s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, ed) == nil {
		t.Fatal("missing entity admitted")
	}
	env := qs.NamedDocument("environment", "demo", "demo", nil, qs.Reference{EnvironmentID: "demo", ObjectID: "demo"})
	if e := s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, env); e != nil {
		t.Fatal(e)
	}
	env.Name = "forged"
	if s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, env) == nil {
		t.Fatal("forged environment admitted")
	}
	other := qs.NamedDocument("server", "server", "server", nil, qs.Reference{EnvironmentID: "demo", ObjectID: "server"})
	if s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, other) == nil {
		t.Fatal("unsupported metadata admitted")
	}
	other.Reference.EnvironmentID = "revoked"
	if s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, other) == nil {
		t.Fatal("revoked environment admitted")
	}
	q := embeddedDemoQueries()[0]
	q.CreatedAt = "2026-10-01T00:00:00Z"
	for _, folder := range []string{q.FolderPath, "~"} {
		rec, stored := models4datatug.NewSharedProjectQueryRecord(space, r.ProjectID, folder, q.ID)
		stored.Query = q
		stored.Query.FolderPath = folder
		stored.Version = 1
		stored.SpaceID = space
		stored.ProjectID = r.ProjectID
		stored.FolderPath = folder
		stored.QueryID = q.ID
		stored.Revision = models4datatug.SharedProjectQueryRevision(stored.Query)
		stored.UpdatedAt = time.Now().UTC()
		// Template query type embeds Query: serialize through the same stored record shape.
		if e := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, rec) }); e != nil {
			t.Fatal(e)
		}
		refFolder := folder
		if refFolder == "" {
			refFolder = "~"
		}
		id := q.ID
		if folder != "" && folder != "~" {
			id = folder + "/" + id
		}
		d := qs.NamedDocument("query", id, stored.Query.Title, stored.Query.Tags, qs.Reference{EnvironmentID: "demo", ObjectID: q.ID, Folder: refFolder})
		if e := s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, d); e != nil {
			t.Fatal("query", folder, e)
		}
		if folder == "" {
			blank := d
			blank.Reference.Folder = ""
			_ = s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, blank)
		}
		d.Name = "forged"
		if s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, d) == nil {
			t.Fatal("forged query admitted")
		}
		d.Reference.Folder = "missing"
		if s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, d) == nil {
			t.Fatal("missing query admitted")
		}
		d.Reference.Folder = refFolder
		d.Reference.EnvironmentID = "demo"
		s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: r.ProjectID, Name: "demo", Sources: []HostedProjectSourceBinding{{Origin: "https://demodb.dev/ovdb", Database: "other", Collection: "other"}}}}}
		if s.AdmitQuickSearchItem(ctx, "actor", space, r.ProjectID, d) == nil {
			t.Fatal("revoked query source admitted")
		}
		s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: r.ProjectID, Name: "demo", Sources: immutableDemoAssetSources()}}}
	}
}
func TestQuickSearchCurrentAuthorityUnavailableSources(t *testing.T) {
	ctx := context.Background()
	var absent *SharedProjectService
	if _, _, e := absent.ReadQuickSearchAccess(ctx, "actor", "space", "project", false); e == nil {
		t.Fatal("nil service admitted")
	}
	f, _ := paidSharedProjectWithReader(t)
	space, project := string(f.project.SpaceID), f.project.ItemRef.ItemID
	if _, _, e := f.service.ReadQuickSearchAccess(ctx, "actor", space, "missing", false); e == nil {
		t.Fatal("missing project admitted")
	}
	if _, _, e := f.service.ReadQuickSearchAccess(ctx, "actor", space, project, true); e == nil {
		t.Fatal("firestore project admitted as GitHub")
	}
	rec, p := models4datatug.NewSharedLinkedProjectRecord(space, project)
	if e := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if e := tx.Get(ctx, rec); e != nil {
			return e
		}
		p.Storage = models4datatug.GithubStoreID
		return tx.Set(ctx, rec)
	}); e != nil {
		t.Fatal(e)
	}
	if _, _, e := f.service.ReadQuickSearchAccess(ctx, "actor", space, project, false); e == nil {
		t.Fatal("GitHub project admitted as firestore")
	}
	f.service.ownerLinks.contacts = faultContactsPort{err: errors.New("contact unavailable")}
	if _, _, e := f.service.ReadQuickSearchAccess(ctx, "actor", space, project, false); e == nil {
		t.Fatal("unavailable membership admitted")
	}
}

type searchAdmissionReadDB struct {
	dal.DB
	after func(record.Record) error
}

func (db searchAdmissionReadDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, searchAdmissionReadTx{tx, db.after})
	}, options...)
}

type searchAdmissionReadTx struct {
	dal.ReadTransaction
	after func(record.Record) error
}

func (tx searchAdmissionReadTx) Get(ctx context.Context, r record.Record) error {
	if e := tx.ReadTransaction.Get(ctx, r); e != nil {
		return e
	}
	return tx.after(r)
}

func TestQuickSearchAuthorityRechecksCurrentContactAndReciprocalGraph(t *testing.T) {
	for _, mode := range []string{"contact-error", "graph-read-error", "graph-mismatch", "roles-changed"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := paidSharedProjectWithReader(t)
			ctx := context.Background()
			space, project := string(f.project.SpaceID), f.project.ItemRef.ItemID
			reads := 0
			f.service.ownerLinks.contacts = businessActivityContactReaderFunc(func(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
				state, e := (projectContactFixturePort{}).ReadCurrentProjectContact(ctx, tx, ref)
				if state.UserID == "actor" {
					reads++
					if reads == 2 && mode == "contact-error" {
						return ProjectContactState{}, errors.New("current contact unavailable")
					}
				}
				return state, e
			})
			graphReads := 0
			f.service.db = searchAdmissionReadDB{DB: f.db, after: func(r record.Record) error {
				graph, ok := r.Data().(*contract4linkage.WithRelatedAndIDs)
				if !ok {
					return nil
				}
				graphReads++
				if graphReads == 1 && mode == "roles-changed" {
					f.service.ownerLinks.catalog.roles = map[string]struct{}{}
				}
				if graphReads == 2 {
					if mode == "graph-read-error" {
						return errors.New("graph unavailable")
					}
					if mode == "graph-mismatch" {
						*graph = emptyProjectLinkage()
					}
				}
				return nil
			}}
			if _, _, e := f.service.ReadQuickSearchAccess(ctx, "actor", space, project, false); e == nil {
				t.Fatalf("%s admitted, contact reads %d graph reads %d", mode, reads, graphReads)
			}
		})
	}
}

func TestQuickSearchGitHubReceiptIsCurrentAuthority(t *testing.T) {
	ctx := context.Background()
	db, s, _ := querySaveFixture(t)
	created, e := s.CreateGitHubProject(ctx, githubCommand(), githubRepo())
	if e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.ReadQuickSearchAccess(ctx, "actor", created.SpaceID, created.SharedProjectID, true); e != nil {
		t.Fatal(e)
	}
	if _, _, e = s.ReadQuickSearchAccess(ctx, "actor", created.SpaceID, created.SharedProjectID, false); e == nil {
		t.Fatal("GitHub locator admitted as hosted Firestore")
	}
	receiptReads := 0
	s.db = searchAdmissionReadDB{DB: db, after: func(r record.Record) error {
		if receipt, ok := r.Data().(*models4datatug.SharedProjectCreateReceipt); ok {
			receiptReads++
			if receiptReads > 1 {
				receipt.GitHub = nil
			}
		}
		return nil
	}}
	if _, _, e = s.ReadQuickSearchAccess(ctx, "actor", created.SpaceID, created.SharedProjectID, true); e == nil {
		t.Fatal("missing current receipt admitted")
	}
}
