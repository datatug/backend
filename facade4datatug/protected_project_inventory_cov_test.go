// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type mockInventoryReader struct {
	rows     []record.Record
	idx      int
	nextErr  error
	closeErr error
}

func (m *mockInventoryReader) Cursor() (string, error) {
	return "", nil
}

func (m *mockInventoryReader) Next() (record.Record, error) {
	if m.nextErr != nil {
		return nil, m.nextErr
	}
	if m.idx >= len(m.rows) {
		return nil, dal.ErrNoMoreRecords
	}
	r := m.rows[m.idx]
	m.idx++
	return r, nil
}

func (m *mockInventoryReader) Close() error {
	return m.closeErr
}

type mockInventoryExecutor struct {
	dal.DB
	openErr error
	reader  dal.RecordsReader
}

func newMockInventoryExecutor(reader dal.RecordsReader, openErr error) *mockInventoryExecutor {
	return &mockInventoryExecutor{
		DB:      sneatcoretesting.NewMemoryDB(),
		openErr: openErr,
		reader:  reader,
	}
}

func (m *mockInventoryExecutor) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	if m.openErr != nil {
		return nil, m.openErr
	}
	return m.reader, nil
}

func TestDALProtectedProjectInventory_ConstructorAndPreconditions(t *testing.T) {
	if _, err := NewDALProtectedProjectInventory(nil); !errors.Is(err, ErrProtectedProjectInventory) {
		t.Fatalf("expected ErrProtectedProjectInventory on nil query, got %v", err)
	}

	db := sneatcoretesting.NewMemoryDB()
	inv, err := NewDALProtectedProjectInventory(db)
	if err != nil {
		t.Fatal(err)
	}

	var nilInv *DALProtectedProjectInventory
	if _, err := nilInv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
		t.Fatalf("expected ErrProtectedProjectInventory on nil inv, got %v", err)
	}

	var nilCtx context.Context
	if _, err := inv.CompleteProtectedProjectBasis(nilCtx, "live", "datatug", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
		t.Fatalf("expected ErrProtectedProjectInventory on nil ctx, got %v", err)
	}

	if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "invalid-mode", "datatug", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
		t.Fatalf("expected ErrProtectedProjectInventory on invalid mode, got %v", err)
	}

	if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "invalid/product", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
		t.Fatalf("expected ErrProtectedProjectInventory on invalid product, got %v", err)
	}

	if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "invalid/payer"); !errors.Is(err, ErrProtectedProjectInventory) {
		t.Fatalf("expected ErrProtectedProjectInventory on invalid payer, got %v", err)
	}
}

func TestDALProtectedProjectInventory_SpaceValidation(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	badKey := record.NewKeyWithID("spaces", "invalid/space/id")
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(ctx, record.NewRecordWithData(badKey, new(struct{})))
	}); err != nil {
		t.Fatal(err)
	}

	inv, err := NewDALProtectedProjectInventory(db)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
		t.Fatalf("expected ErrProtectedProjectInventory on invalid space id, got %v", err)
	}
}

type queryRoutingExecutor struct {
	dal.DB
	spacesReader     dal.RecordsReader
	projectsReader   dal.RecordsReader
	admissionsReader dal.RecordsReader
}

func newQueryRoutingExecutor(spaces, projects, admissions dal.RecordsReader) *queryRoutingExecutor {
	return &queryRoutingExecutor{
		DB:               sneatcoretesting.NewMemoryDB(),
		spacesReader:     spaces,
		projectsReader:   projects,
		admissionsReader: admissions,
	}
}

func (q *queryRoutingExecutor) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	str := query.String()
	if strings.Contains(str, "spaces") {
		return q.spacesReader, nil
	}
	if strings.Contains(str, models4datatug.ProjectAdmissionCollection) {
		return q.admissionsReader, nil
	}
	if strings.Contains(str, sharedProjectCollection) {
		return q.projectsReader, nil
	}
	return nil, errors.New("unknown collection")
}

func TestDALProtectedProjectInventory_ProjectDataEdgeCases(t *testing.T) {
	spaceKey := record.NewKeyWithID("spaces", "space-one")
	spaceRow := record.NewRecordWithData(spaceKey, new(struct{}))

	rootSpace := record.NewKeyWithID("spaces", "space-one")
	ext := record.NewKeyWithParentAndID(rootSpace, "ext", "datatug")
	projKey := record.NewKeyWithParentAndID(ext, "projects", "project-one")

	t.Run("duplicate project record", func(t *testing.T) {
		router := newQueryRoutingExecutor(
			&mockInventoryReader{rows: []record.Record{spaceRow}},
			&mockInventoryReader{rows: []record.Record{
				record.NewRecordWithData(projKey, &models4datatug.Project{Access: models4datatug.AccessProtected}),
				record.NewRecordWithData(projKey, &models4datatug.Project{Access: models4datatug.AccessProtected}),
			}},
			&mockInventoryReader{},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
			t.Fatalf("expected ErrProtectedProjectInventory on duplicate project, got %v", err)
		}
	})

	t.Run("nil project data", func(t *testing.T) {
		router := newQueryRoutingExecutor(
			&mockInventoryReader{rows: []record.Record{spaceRow}},
			&mockInventoryReader{rows: []record.Record{
				record.NewRecordWithData(projKey, nil),
			}},
			&mockInventoryReader{},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
			t.Fatalf("expected ErrProtectedProjectInventory on nil project data, got %v", err)
		}
	})

	t.Run("public project skipped from admission check", func(t *testing.T) {
		router := newQueryRoutingExecutor(
			&mockInventoryReader{rows: []record.Record{spaceRow}},
			&mockInventoryReader{rows: []record.Record{
				record.NewRecordWithData(projKey, &models4datatug.Project{Access: "open"}),
			}},
			&mockInventoryReader{},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		basis, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one")
		if err != nil || basis.Allocated != 0 {
			t.Fatalf("expected success on public project, got %+v, %v", basis, err)
		}
	})
}

func TestDALProtectedProjectInventory_AdmissionEdgeCases(t *testing.T) {
	spaceKey := record.NewKeyWithID("spaces", "space-one")
	spaceRow := record.NewRecordWithData(spaceKey, new(struct{}))

	rootSpace := record.NewKeyWithID("spaces", "space-one")
	ext := record.NewKeyWithParentAndID(rootSpace, "ext", "datatug")
	projKey := record.NewKeyWithParentAndID(ext, "projects", "project-one")
	admKey := record.NewKeyWithParentAndID(ext, models4datatug.ProjectAdmissionCollection, "project-one")

	validAdmission := &models4datatug.ProjectAdmission{
		Version: 1, Mode: "live", Product: "datatug", PayerID: "payer-one", ActorID: "actor-one",
		SpaceID: "space-one", ProjectID: "project-one", CommandID: "command-one", RequestDigest: "request-one",
		LimitsVersion: "limits-one", ProfileVersion: "profile-one", QuotaBasisDigest: "basis-one",
		ProtectedProjectsLimit: 5, ProtectedUsersLimit: 5, QuotaRevision: 1, SubscriptionID: "subscription-one",
		OwnerGeneration: 1, CreatedAt: time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC),
	}

	t.Run("unrelated admission collection skipped", func(t *testing.T) {
		otherExt := record.NewKeyWithParentAndID(rootSpace, "ext", "other-extension")
		unrelatedAdmKey := record.NewKeyWithParentAndID(otherExt, models4datatug.ProjectAdmissionCollection, "project-one")
		router := newQueryRoutingExecutor(
			&mockInventoryReader{rows: []record.Record{spaceRow}},
			&mockInventoryReader{},
			&mockInventoryReader{rows: []record.Record{
				record.NewRecordWithData(unrelatedAdmKey, validAdmission),
			}},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		basis, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one")
		if err != nil || basis.Allocated != 0 {
			t.Fatalf("expected success skipping unrelated admission, got %+v, %v", basis, err)
		}
	})

	t.Run("malformed owned admission path", func(t *testing.T) {
		malformedAdmKey := record.NewKeyWithParentAndID(ext, models4datatug.ProjectAdmissionCollection, "../invalid")
		router := newQueryRoutingExecutor(
			&mockInventoryReader{rows: []record.Record{spaceRow}},
			&mockInventoryReader{},
			&mockInventoryReader{rows: []record.Record{
				record.NewRecordWithData(malformedAdmKey, validAdmission),
			}},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
			t.Fatalf("expected ErrProtectedProjectInventory on malformed admission path, got %v", err)
		}
	})

	t.Run("admission space missing", func(t *testing.T) {
		router := newQueryRoutingExecutor(
			&mockInventoryReader{rows: []record.Record{}},
			&mockInventoryReader{},
			&mockInventoryReader{rows: []record.Record{
				record.NewRecordWithData(admKey, validAdmission),
			}},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
			t.Fatalf("expected ErrProtectedProjectInventory on admission missing space, got %v", err)
		}
	})

	t.Run("invalid admission data or validation failure", func(t *testing.T) {
		invalidAdmission := *validAdmission
		invalidAdmission.SpaceID = "different-space"
		router := newQueryRoutingExecutor(
			&mockInventoryReader{rows: []record.Record{spaceRow}},
			&mockInventoryReader{},
			&mockInventoryReader{rows: []record.Record{
				record.NewRecordWithData(admKey, &invalidAdmission),
			}},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
			t.Fatalf("expected ErrProtectedProjectInventory on invalid admission, got %v", err)
		}
	})

	t.Run("admission matching project has wrong access", func(t *testing.T) {
		router := newQueryRoutingExecutor(
			&mockInventoryReader{rows: []record.Record{spaceRow}},
			&mockInventoryReader{rows: []record.Record{
				record.NewRecordWithData(projKey, &models4datatug.Project{Access: "open"}),
			}},
			&mockInventoryReader{rows: []record.Record{
				record.NewRecordWithData(admKey, validAdmission),
			}},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
			t.Fatalf("expected ErrProtectedProjectInventory when project is not protected, got %v", err)
		}
	})
}

func TestDALProtectedProjectInventory_SortingSameSpace(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	seedInventorySpace(t, db, "space-one")
	seedInventoryProject(t, db, "space-one", "project-b", true, models4datatug.ProjectAdmission{
		Version: 1, Mode: "live", Product: "datatug", PayerID: "payer-one", ActorID: "actor-one",
		SpaceID: "space-one", ProjectID: "project-b", CommandID: "command-b", RequestDigest: "request-b",
		LimitsVersion: "limits-one", ProfileVersion: "profile-one", QuotaBasisDigest: "basis-b",
		ProtectedProjectsLimit: 5, ProtectedUsersLimit: 5, QuotaRevision: 1, SubscriptionID: "subscription-one",
		OwnerGeneration: 1, CreatedAt: time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC),
	})
	seedInventoryProject(t, db, "space-one", "project-a", true, models4datatug.ProjectAdmission{
		Version: 1, Mode: "live", Product: "datatug", PayerID: "payer-one", ActorID: "actor-one",
		SpaceID: "space-one", ProjectID: "project-a", CommandID: "command-a", RequestDigest: "request-a",
		LimitsVersion: "limits-one", ProfileVersion: "profile-one", QuotaBasisDigest: "basis-a",
		ProtectedProjectsLimit: 5, ProtectedUsersLimit: 5, QuotaRevision: 1, SubscriptionID: "subscription-one",
		OwnerGeneration: 1, CreatedAt: time.Date(2026, 10, 7, 12, 1, 0, 0, time.UTC),
	})
	inv, _ := NewDALProtectedProjectInventory(db)
	basis, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one")
	if err != nil || basis.Allocated != 2 {
		t.Fatalf("expected 2 allocated, got %+v, %v", basis, err)
	}
}

func TestDALProtectedProjectInventory_Limits(t *testing.T) {
	orig := maxProtectedProjectInventoryRows
	defer func() { maxProtectedProjectInventoryRows = orig }()

	spaceKey := record.NewKeyWithID("spaces", "space-one")
	spaceRow := record.NewRecordWithData(spaceKey, new(struct{}))
	rootSpace := record.NewKeyWithID("spaces", "space-one")
	ext := record.NewKeyWithParentAndID(rootSpace, "ext", "datatug")
	projKey1 := record.NewKeyWithParentAndID(ext, "projects", "project-one")
	projKey2 := record.NewKeyWithParentAndID(ext, "projects", "project-two")

	t.Run("projects exceeding max limit", func(t *testing.T) {
		maxProtectedProjectInventoryRows = 1
		router := newQueryRoutingExecutor(
			&mockInventoryReader{rows: []record.Record{spaceRow}},
			&mockInventoryReader{rows: []record.Record{
				record.NewRecordWithData(projKey1, &models4datatug.Project{Access: models4datatug.AccessProtected}),
				record.NewRecordWithData(projKey2, &models4datatug.Project{Access: models4datatug.AccessProtected}),
			}},
			&mockInventoryReader{},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
			t.Fatalf("expected ErrProtectedProjectInventory on project limit exceeded, got %v", err)
		}
	})

	t.Run("admissions exceeding max remaining capacity", func(t *testing.T) {
		maxProtectedProjectInventoryRows = 1
		admKey := record.NewKeyWithParentAndID(ext, models4datatug.ProjectAdmissionCollection, "project-one")
		validAdmission := &models4datatug.ProjectAdmission{
			Version: 1, Mode: "live", Product: "datatug", PayerID: "payer-one", ActorID: "actor-one",
			SpaceID: "space-one", ProjectID: "project-one", CommandID: "command-one", RequestDigest: "request-one",
			LimitsVersion: "limits-one", ProfileVersion: "profile-one", QuotaBasisDigest: "basis-one",
			ProtectedProjectsLimit: 5, ProtectedUsersLimit: 5, QuotaRevision: 1, SubscriptionID: "subscription-one",
			OwnerGeneration: 1, CreatedAt: time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC),
		}
		router := newQueryRoutingExecutor(
			&mockInventoryReader{rows: []record.Record{spaceRow}},
			&mockInventoryReader{rows: []record.Record{
				record.NewRecordWithData(projKey1, &models4datatug.Project{Access: models4datatug.AccessProtected}),
			}},
			&mockInventoryReader{rows: []record.Record{
				record.NewRecordWithData(admKey, validAdmission),
			}},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); !errors.Is(err, ErrProtectedProjectInventory) {
			t.Fatalf("expected ErrProtectedProjectInventory on admissions capacity limit, got %v", err)
		}
	})
}

// The inventory keeps each failure's cause, so logs show it.
var (
	errCause0 = errors.New("open error")
	errCause1 = errors.New("close error")
	errCause2 = errors.New("next failure")
)

func TestExecuteCompleteInventoryQuery_Errors(t *testing.T) {
	t.Run("query open error", func(t *testing.T) {
		exec := newMockInventoryExecutor(nil, errCause0)
		q := dal.From(dal.NewRootCollectionRef("spaces", "")).NewQuery().SelectIntoRecord(nil)
		if _, err := executeCompleteInventoryQuery(context.Background(), exec, q); !errors.Is(err, ErrProtectedProjectInventory) || !errors.Is(err, errCause0) {
			t.Fatalf("expected ErrProtectedProjectInventory with its cause on open error, got %v", err)
		}
	})

	t.Run("reader close error", func(t *testing.T) {
		reader := &mockInventoryReader{closeErr: errCause1}
		exec := newMockInventoryExecutor(reader, nil)
		q := dal.From(dal.NewRootCollectionRef("spaces", "")).NewQuery().SelectIntoRecord(nil)
		if _, err := executeCompleteInventoryQuery(context.Background(), exec, q); !errors.Is(err, ErrProtectedProjectInventory) || !errors.Is(err, errCause1) {
			t.Fatalf("expected ErrProtectedProjectInventory with its cause on close error, got %v", err)
		}
	})

	t.Run("context cancelled error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		reader := &mockInventoryReader{rows: []record.Record{record.NewRecordWithData(record.NewKeyWithID("spaces", "s"), new(struct{}))}}
		exec := newMockInventoryExecutor(reader, nil)
		q := dal.From(dal.NewRootCollectionRef("spaces", "")).NewQuery().SelectIntoRecord(nil)
		if _, err := executeCompleteInventoryQuery(ctx, exec, q); !errors.Is(err, ErrProtectedProjectInventory) || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected ErrProtectedProjectInventory with its cause on cancelled ctx, got %v", err)
		}
	})

	t.Run("reader next unexpected error", func(t *testing.T) {
		reader := &mockInventoryReader{nextErr: errCause2}
		exec := newMockInventoryExecutor(reader, nil)
		q := dal.From(dal.NewRootCollectionRef("spaces", "")).NewQuery().SelectIntoRecord(nil)
		if _, err := executeCompleteInventoryQuery(context.Background(), exec, q); !errors.Is(err, ErrProtectedProjectInventory) || !errors.Is(err, errCause2) {
			t.Fatalf("expected ErrProtectedProjectInventory with its cause on next error, got %v", err)
		}
	})

	t.Run("reader row absent or nil key", func(t *testing.T) {
		reader := &mockInventoryReader{rows: []record.Record{nil}}
		exec := newMockInventoryExecutor(reader, nil)
		q := dal.From(dal.NewRootCollectionRef("spaces", "")).NewQuery().SelectIntoRecord(nil)
		if _, err := executeCompleteInventoryQuery(context.Background(), exec, q); !errors.Is(err, ErrProtectedProjectInventory) {
			t.Fatalf("expected ErrProtectedProjectInventory on absent row, got %v", err)
		}
	})
}

func TestProtectedProjectInventoryErrorKeepsTheCause(t *testing.T) {
	if err := protectedProjectInventoryError("stage", nil); !errors.Is(err, ErrProtectedProjectInventory) || err.Error() != ErrProtectedProjectInventory.Error()+": stage" {
		t.Fatalf("no cause: %v", err)
	}
	inner := protectedProjectInventoryError("open inventory query", errCause0)
	if !errors.Is(inner, ErrProtectedProjectInventory) || !errors.Is(inner, errCause0) || !strings.Contains(inner.Error(), "open error") {
		t.Fatalf("foreign cause: %v", inner)
	}
	// An inventory failure is annotated, not prefixed with the sentinel twice.
	outer := protectedProjectInventoryError("seed owner quota basis", inner)
	if !errors.Is(outer, errCause0) || strings.Count(outer.Error(), ErrProtectedProjectInventory.Error()) != 1 || !strings.HasPrefix(outer.Error(), "seed owner quota basis: ") {
		t.Fatalf("inventory cause: %v", outer)
	}
}

func TestSharedProjectInventoryPath_Direct(t *testing.T) {
	if _, _, owned, exact := sharedProjectInventoryPath(nil, "projects"); owned || exact {
		t.Fatal("expected false, false for nil key")
	}

	key := record.NewKeyWithID("other", "id")
	if _, _, owned, exact := sharedProjectInventoryPath(key, "projects"); owned || exact {
		t.Fatal("expected false, false for wrong collection")
	}

	// Great-grandparent is ext/datatug
	rootSpace := record.NewKeyWithID("spaces", "space-one")
	ext := record.NewKeyWithParentAndID(rootSpace, "ext", "datatug")
	intermediate := record.NewKeyWithParentAndID(ext, "folders", "f1")
	deepKey := record.NewKeyWithParentAndID(intermediate, "projects", "project-one")
	_, _, owned, exact := sharedProjectInventoryPath(deepKey, "projects")
	if !owned || exact {
		t.Fatalf("expected owned=true, exact=false for deep key, got owned=%v, exact=%v", owned, exact)
	}
}

func TestCompleteProtectedProjectBasis_QueryErrors(t *testing.T) {
	spaceKey := record.NewKeyWithID("spaces", "space-one")
	spaceRow := record.NewRecordWithData(spaceKey, new(struct{}))

	t.Run("spaces query error", func(t *testing.T) {
		router := newQueryRoutingExecutor(
			&mockInventoryReader{nextErr: errors.New("spaces error")},
			&mockInventoryReader{},
			&mockInventoryReader{},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); err == nil {
			t.Fatal("expected error on spaces query error")
		}
	})

	t.Run("projects query error", func(t *testing.T) {
		router := newQueryRoutingExecutor(
			&mockInventoryReader{rows: []record.Record{spaceRow}},
			&mockInventoryReader{nextErr: errors.New("projects error")},
			&mockInventoryReader{},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); err == nil {
			t.Fatal("expected error on projects query error")
		}
	})

	t.Run("admissions query error", func(t *testing.T) {
		router := newQueryRoutingExecutor(
			&mockInventoryReader{rows: []record.Record{spaceRow}},
			&mockInventoryReader{rows: []record.Record{}},
			&mockInventoryReader{nextErr: errors.New("admissions error")},
		)
		inv, _ := NewDALProtectedProjectInventory(router)
		if _, err := inv.CompleteProtectedProjectBasis(context.Background(), "live", "datatug", "payer-one"); err == nil {
			t.Fatal("expected error on admissions query error")
		}
	})
}

func TestDedicatedCloudProjects(t *testing.T) {
	row := func(key *record.Key, project *models4datatug.Project) record.Record {
		return record.NewRecordWithData(key, project)
	}
	projectKey := func(space, project string) *record.Key {
		k, _ := models4datatug.NewSharedProjectRecord(space, project)
		return k.Key()
	}
	dedicated := &models4datatug.Project{DedicatedSpace: true, ConnectionCatalog: models4datatug.ConnectionCatalogOwn}
	inventory := func(t *testing.T, reader dal.RecordsReader, openErr error) *DALProtectedProjectInventory {
		t.Helper()
		i, err := NewDALProtectedProjectInventory(newMockInventoryExecutor(reader, openErr))
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	t.Run("sorted, only dedicated cloud projects under DataTug", func(t *testing.T) {
		outside := record.NewKeyWithParentAndID(record.NewKeyWithID("ext", "other"), sharedProjectCollection, "p")
		refs, err := inventory(t, &mockInventoryReader{rows: []record.Record{
			row(projectKey("s2", "p1"), dedicated),
			row(projectKey("s1", "p2"), dedicated),
			row(projectKey("s1", "p1"), dedicated),
			row(projectKey("s3", "shared"), &models4datatug.Project{ConnectionCatalog: models4datatug.ConnectionCatalogOwn}),
			row(projectKey("s3", "legacy"), &models4datatug.Project{DedicatedSpace: true}),
			row(outside, dedicated),
		}}, nil).DedicatedCloudProjects(context.Background())
		want := []CloudProjectRef{{SpaceID: "s1", ProjectID: "p1"}, {SpaceID: "s1", ProjectID: "p2"}, {SpaceID: "s2", ProjectID: "p1"}}
		if err != nil || !slices.Equal(refs, want) {
			t.Fatalf("refs = %+v, err = %v", refs, err)
		}
	})
	t.Run("a malformed DataTug path fails closed", func(t *testing.T) {
		nested := record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithID("orgs", "o"), "ext", "datatug"), sharedProjectCollection, "p")
		_, err := inventory(t, &mockInventoryReader{rows: []record.Record{row(nested, dedicated)}}, nil).DedicatedCloudProjects(context.Background())
		if !errors.Is(err, ErrProtectedProjectInventory) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a read fault keeps its cause", func(t *testing.T) {
		boom := errors.New("boom")
		if _, err := inventory(t, nil, boom).DedicatedCloudProjects(context.Background()); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
}

// A failed owner-quota seed keeps what actually failed, for the logs.
func TestSeedCloudOwnerBasisKeepsTheCause(t *testing.T) {
	boom := errors.New("firestore unavailable")
	inventory, err := NewDALProtectedProjectInventory(newMockInventoryExecutor(nil, boom))
	if err != nil {
		t.Fatal(err)
	}
	s := &SharedProjectService{sharing: &cloudProjectSharing{inventory: inventory}, paid: &PaidSharedProjectOptions{Mode: "live", Product: "datatug"}}
	_, err = s.seedCloudOwnerBasis(context.Background(), "payer1")
	if !errors.Is(err, ErrProtectedProjectInventory) || !errors.Is(err, boom) || !strings.Contains(err.Error(), "seed owner quota basis") {
		t.Fatalf("err = %v", err)
	}
}
