package facade4datatug

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func TestOrdinaryHostedMeaningDiscoveryPreservesFullCatalog(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	shared, err := service.Create(t.Context(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	created := CloudProjectRef{SpaceID: shared.SpaceID, ProjectID: shared.ProjectID}
	ctx := t.Context()
	full, err := service.ReadProjectMeanings(ctx, "actor", created.SpaceID, created.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"active", "hidden"} {
		ack, err := service.ChangeProjectMeanings(ctx, "actor", created.SpaceID, created.ProjectID, meaningWrite("create-"+id, full.Revision, id, id))
		if err != nil {
			t.Fatal(err)
		}
		full = ack.Catalog
	}
	entity := datatug.MeaningIdentity{DocumentID: "project", ConceptID: "active"}
	for _, field := range []string{"hidden-field", "visible-field"} {
		ack, err := service.ChangeProjectMeanings(ctx, "actor", created.SpaceID, created.ProjectID, datatug.ProjectMeaningWrite{OperationID: "create-" + field, IfMatch: full.Revision, Change: datatug.ProjectMeaningAction{Action: "add-field", Entity: entity, ConceptID: field, Name: field, Description: "Retained field"}})
		if err != nil {
			t.Fatal(err)
		}
		full = ack.Catalog
	}
	store, err := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: service})
	if err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID}
	for _, id := range []string{"project/hidden", "project/hidden-field"} {
		ref := datatug.ProjectObjectRef{Kind: "meaning", ID: id}
		review, err := store.ReviewProjectLifecycle(ctx, scope, ref)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = store.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "archive-" + strings.TrimPrefix(id, "project/"), ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "archive"}}); err != nil {
			t.Fatal(err)
		}
	}
	addProjectMember(t, db, created, "reader-contact", "reader", "viewer")
	readerScope := scope
	readerScope.ActorID = "reader"
	readerReview, err := store.ReviewProjectLifecycle(ctx, readerScope, datatug.ProjectObjectRef{Kind: "meaning", ID: "project/hidden"})
	if err != nil || readerReview.CanArchive || readerReview.CanRestore {
		t.Fatalf("ordinary reader acquired lifecycle management: %+v %v", readerReview, err)
	}
	for _, actor := range []string{"actor", "reader"} {
		before, err := service.ReadProjectMeanings(ctx, actor, created.SpaceID, created.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		discovery, err := service.ReadProjectMeaningDiscovery(ctx, actor, created.SpaceID, created.ProjectID)
		if err != nil || len(discovery.Entities) != 1 || discovery.Entities[0].ConceptID != "active" || len(discovery.Entities[0].Fields) != 1 || discovery.Entities[0].Fields[0].ConceptID != "visible-field" {
			t.Fatalf("discovery %+v %v", discovery, err)
		}
		want := before
		want.Entities = discovery.Entities
		if !reflect.DeepEqual(want, discovery) {
			t.Fatal("projection changed full revision, scope or capability flags")
		}
		after, err := service.ReadProjectMeanings(ctx, actor, created.SpaceID, created.ProjectID)
		if err != nil || !reflect.DeepEqual(before, after) || len(after.Entities) != 2 {
			t.Fatal("display filtering changed saved-reference catalog", err)
		}
	}
	if _, err := service.ReadProjectMeaningDiscovery(ctx, "stranger", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("unlinked actor admitted", err)
	}
	detective := &DetectiveService{project: service}
	if catalog, err := detective.ReadProjectMeaningDiscovery(ctx, "reader", created.SpaceID, created.ProjectID); err != nil || len(catalog.Entities) != 1 {
		t.Fatal("bound Detective facade lost ordinary projection", catalog, err)
	}
	var absent *DetectiveService
	if catalog, err := absent.ReadProjectMeaningDiscovery(ctx, "reader", created.SpaceID, created.ProjectID); err == nil || catalog.Version != 0 {
		t.Fatal("missing Detective facade acquired discovery")
	}
}

type discoveryCancelAfterSessionDB struct {
	dal.DB
	cancel context.CancelFunc
}

func (db discoveryCancelAfterSessionDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	err := db.DB.RunReadonlyTransaction(ctx, worker, options...)
	db.cancel()
	return err
}

func TestOrdinaryHostedDiscoveryRefusesLateSessionCancellation(t *testing.T) {
	for _, kind := range []string{"server", "meaning"} {
		t.Run(kind, func(t *testing.T) {
			db, service, _ := cloudProjectServiceFixture(t)
			created := mustCreateCloudProject(t, service)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			service.db = discoveryCancelAfterSessionDB{DB: db, cancel: cancel}
			if kind == "server" {
				rows, err := service.ReadProjectServerDiscoveryRefs(ctx, "actor", created.SpaceID, created.ProjectID)
				if !errors.Is(err, context.Canceled) || rows != nil {
					t.Fatal("late cancel released server refs", rows, err)
				}
			} else {
				catalog, err := service.ReadProjectMeaningDiscovery(ctx, "actor", created.SpaceID, created.ProjectID)
				if !errors.Is(err, context.Canceled) || catalog.Version != 0 {
					t.Fatal("late cancel released meanings", catalog, err)
				}
			}
		})
	}
}

func TestOrdinaryHostedMeaningDiscoveryRefusesArchiveReadFailure(t *testing.T) {
	db, service, _ := cloudProjectServiceFixture(t)
	created := mustCreateCloudProject(t, service)
	service.db = visibilityGuardReadDB{DB: db, wrap: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool { return key.Collection() == projectLifecycleCollection }, err: errors.New("archive unavailable")}
	}}
	if _, err := service.ReadProjectMeanings(t.Context(), "actor", created.SpaceID, created.ProjectID); err != nil {
		t.Fatal("full reference source must stay independently readable", err)
	}
	if catalog, err := service.ReadProjectMeaningDiscovery(t.Context(), "actor", created.SpaceID, created.ProjectID); err == nil || catalog.Version != 0 {
		t.Fatal("missing archive state released partial Meaning discovery", catalog, err)
	}
}

func TestOrdinaryHostedServerDiscoveryFailurePublishesNoPartialData(t *testing.T) {
	for _, mode := range []string{"project-read", "unsupported-storage", "invalid-source", "missing-source", "unreadable-source", "invalid-native", "archive-read"} {
		t.Run(mode, func(t *testing.T) {
			db, service, _ := cloudProjectServiceFixture(t)
			files := map[string][]byte{"datatug-project.json": []byte(`{"id":"demo","title":"Demo","access":"public"}`), "dbs/postgres/warehouse.dbserver.json": []byte(`{"id":"warehouse"}`)}
			command := cloudCommand()
			command.Clone = &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
			created, err := service.CreateCloudProject(t.Context(), command)
			if err != nil {
				t.Fatal(err)
			}
			r, p := models4datatug.NewSharedLinkedProjectRecord(created.SpaceID, created.ProjectID)
			if err := db.Get(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "project-read":
				reads := 0
				service.db = sharedQueryReadFaultDB{DB: db, projectKey: r.Key().String(), projectReads: &reads, projectErr: errors.New("project read unavailable")}
			case "archive-read":
				service.db = visibilityGuardReadDB{DB: db, wrap: func(tx dal.ReadTransaction) dal.ReadTransaction {
					return visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool { return key.Collection() == projectLifecycleCollection }, err: errors.New("archive read unavailable")}
				}}
			default:
				switch mode {
				case "unsupported-storage":
					p.Storage = ""
				case "invalid-source":
					p.CloneSource.Tree = ""
				case "missing-source":
					p.CloneFiles = nil
				case "unreadable-source":
					p.CloneFiles = []byte("invalid gzip")
				case "invalid-native":
					files["dbs/postgres/warehouse.dbserver.json"] = []byte(`{"id":"foreign"}`)
					raw, err := json.Marshal(files)
					if err != nil {
						t.Fatal(err)
					}
					var buffer bytes.Buffer
					writer := gzip.NewWriter(&buffer)
					if _, err := writer.Write(raw); err != nil {
						t.Fatal(err)
					}
					if err := writer.Close(); err != nil {
						t.Fatal(err)
					}
					p.CloneFiles = buffer.Bytes()
				}
				if err := db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := service.ReadProjectServerDiscoveryRefs(t.Context(), "actor", created.SpaceID, created.ProjectID)
			if err == nil || rows != nil {
				t.Fatal("failed source released partial identities", rows, err)
			}
		})
	}
	var absent *SharedProjectService
	if rows, err := absent.ReadProjectServerDiscoveryRefs(t.Context(), "actor", "space", "project"); err == nil || rows != nil {
		t.Fatal("missing service admitted")
	}
}

func TestSourceManagerHostedServerDiscoveryIncludesUnlistedFiles(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	files := map[string][]byte{
		"datatug-project.json":                 []byte(`{"id":"demo","title":"Demo","access":"public","dbServers":[{"id":"postgres/warehouse","title":"Warehouse"}]}`),
		"dbs/postgres/warehouse.dbserver.json": []byte(`{"id":"warehouse","host":"private-host","password":"private-value"}`),
		"dbs/postgres/unlisted.dbserver.json":  []byte(`{"id":"unlisted","host":"another-private-host"}`),
	}
	shared, err := service.Create(t.Context(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	created := CloudProjectRef{SpaceID: shared.SpaceID, ProjectID: shared.ProjectID}
	// Seed the same retained source envelope produced by the real clone
	// preparer on a paid shared project with an admitted ordinary viewer.
	prepared, err := prepareCloudClone(t.Context(), &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, p := models4datatug.NewSharedLinkedProjectRecord(created.SpaceID, created.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		p.CloneSource, p.CloneFiles = prepared.source, prepared.archive
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	addProjectMember(t, db, created, "reader-contact", "reader", "viewer")
	if rows, err := service.ReadProjectServerDiscoveryRefs(t.Context(), "reader", created.SpaceID, created.ProjectID); !errors.Is(err, dto.ErrUnsupportedCapability) || rows != nil {
		t.Fatal("unlisted source identities must not expand viewer metadata", rows, err)
	}
	before, err := service.ReadProjectServerDiscoveryRefs(t.Context(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || len(before) != 2 {
		t.Fatalf("complete owned-file set %+v %v", before, err)
	}
	store, err := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: service})
	if err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID}
	ref := datatug.ProjectObjectRef{Kind: "server", ID: "postgres/warehouse"}
	review, err := store.ReviewProjectLifecycle(t.Context(), scope, ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.ChangeProjectLifecycle(t.Context(), scope, datatug.ProjectLifecycleWrite{OperationID: "archive-warehouse", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "archive"}}); err != nil {
		t.Fatal(err)
	}
	rows, err := service.ReadProjectServerDiscoveryRefs(t.Context(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || !reflect.DeepEqual(rows, []datatug.ProjectObjectRef{{Kind: "server", ID: "postgres/unlisted"}}) {
		t.Fatalf("active identities %+v %v", rows, err)
	}
	body, err := json.Marshal(rows)
	if err != nil || strings.Contains(string(body), "private") || strings.Contains(string(body), "warehouse") {
		t.Fatal("identity-only projection leaked source", string(body), err)
	}
	r, retained := models4datatug.NewSharedProjectRecord(created.SpaceID, created.ProjectID)
	if err = db.Get(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	reopened, err := copiedProjectFiles(retained.CloneFiles)
	if err != nil || !reflect.DeepEqual(files, reopened) {
		t.Fatal("archive projection changed retained source", err)
	}
	if _, err := service.ReadProjectServerDiscoveryRefs(t.Context(), "stranger", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("unlinked actor admitted", err)
	}
}

func TestOrdinaryHostedServerDiscoveryRequiresSourceProof(t *testing.T) {
	db, service, _ := cloudProjectServiceFixture(t)
	created := mustCreateCloudProject(t, service)
	rows, err := service.ReadProjectServerDiscoveryRefs(t.Context(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || rows == nil || len(rows) != 0 {
		t.Fatal("new own project has no native server files", rows, err)
	}
	addProjectMember(t, db, created, "private-viewer", "reader", "viewer")
	if _, err := service.ReadProjectServerDiscoveryRefs(t.Context(), "reader", created.SpaceID, created.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("a role alone must not bypass private project admission", err)
	}
	rec, _ := models4datatug.NewSharedProjectRecord(created.SpaceID, created.ProjectID)
	paidUpdate(t, db, rec.Key(), "connectionCatalog", "")
	rows, err = service.ReadProjectServerDiscoveryRefs(t.Context(), "actor", created.SpaceID, created.ProjectID)
	if err == nil || rows != nil {
		t.Fatal("legacy source absence became an authoritative empty set")
	}
	_, legacy := sharedProjectQueryServiceFixture(t)
	shared, err := legacy.Create(t.Context(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.ReadProjectMeanings(t.Context(), "actor", shared.SpaceID, shared.ProjectID); err != nil {
		t.Fatal("legacy fixture must pass ordinary authorization", err)
	}
	rows, err = legacy.ReadProjectServerDiscoveryRefs(t.Context(), "actor", shared.SpaceID, shared.ProjectID)
	if !errors.Is(err, ErrSharedProjectQueryUnavailable) || rows != nil {
		t.Fatal("unproved legacy source produced authoritative identities", rows, err)
	}
}
