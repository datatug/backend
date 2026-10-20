package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
)

type customQueryExecutor struct {
	fn func(context.Context, HostedSavedQueryExecution) (HostedSavedQueryResult, error)
}

func (e *customQueryExecutor) ExecuteSavedQuery(ctx context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	if e.fn != nil {
		return e.fn(ctx, request)
	}
	return HostedSavedQueryResult{}, ErrDetectiveUnavailable
}

func setupQueryRunTest(t *testing.T) (*DetectiveService, string, string, string) {
	t.Helper()
	db, project := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	service, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "query-run-test-demo"})
	if err != nil {
		t.Fatal(err)
	}
	_ = db
	return service, ref.SpaceID, ref.ProjectID, "detective/invoice-list"
}

func TestRunSavedQuery_PreconditionsAndValidation(t *testing.T) {
	service, spaceID, projectID, queryID := setupQueryRunTest(t)
	ctx := context.Background()
	validReq := HostedQueryRunRequest{
		Storage:     "firestore",
		SpaceID:     spaceID,
		Project:     projectID,
		OperationID: "valid-op-1",
		QueryID:     queryID,
		Environment: "demo",
	}

	var nilS *DetectiveService
	if _, err := nilS.RunSavedQuery(ctx, "actor", validReq); err != ErrDetectiveUnavailable {
		t.Fatalf("expected ErrDetectiveUnavailable, got %v", err)
	}

	execBackup := service.execute
	service.execute = nil
	if _, err := service.RunSavedQuery(ctx, "actor", validReq); err != ErrDetectiveUnavailable {
		t.Fatalf("expected ErrDetectiveUnavailable, got %v", err)
	}
	service.execute = execBackup

	// Bad storage
	badStorage := validReq
	badStorage.Storage = "s3"
	if _, err := service.RunSavedQuery(ctx, "actor", badStorage); err != ErrDetectiveInvalid {
		t.Fatalf("expected ErrDetectiveInvalid, got %v", err)
	}

	// Bad space/project scope
	badScope := validReq
	badScope.Project = ""
	if _, err := service.RunSavedQuery(ctx, "actor", badScope); err != ErrDetectiveInvalid {
		t.Fatalf("expected ErrDetectiveInvalid, got %v", err)
	}

	// Bad operation ID
	badOp := validReq
	badOp.OperationID = "invalid op ID with spaces"
	if _, err := service.RunSavedQuery(ctx, "actor", badOp); err != ErrDetectiveInvalid {
		t.Fatalf("expected ErrDetectiveInvalid, got %v", err)
	}

	// Bad query ID
	badQuery := validReq
	badQuery.QueryID = "/invalid/query/leading/slash"
	if _, err := service.RunSavedQuery(ctx, "actor", badQuery); err != ErrDetectiveInvalid {
		t.Fatalf("expected ErrDetectiveInvalid, got %v", err)
	}

	// Empty environment
	badEnv := validReq
	badEnv.Environment = ""
	if _, err := service.RunSavedQuery(ctx, "actor", badEnv); err != ErrDetectiveInvalid {
		t.Fatalf("expected ErrDetectiveInvalid, got %v", err)
	}

	// Bad input validation
	badInput := validReq
	badInput.Inputs = map[string]apicontract.TypedValueOrSet{
		"inv": {Scalar: &apicontract.TypedValue{Type: "unknown_type_xyz"}},
	}
	if _, err := service.RunSavedQuery(ctx, "actor", badInput); err != ErrDetectiveInvalid {
		t.Fatalf("expected ErrDetectiveInvalid, got %v", err)
	}

	// Zero time
	nowBackup := service.now
	service.now = func() time.Time { return time.Time{} }
	if _, err := service.RunSavedQuery(ctx, "actor", validReq); err != ErrDetectiveUnavailable {
		t.Fatalf("expected ErrDetectiveUnavailable on zero time, got %v", err)
	}
	service.now = nowBackup
}

func TestRunSavedQuery_QueryRecordNotFoundAndCorrupt(t *testing.T) {
	service, spaceID, projectID, queryID := setupQueryRunTest(t)
	ctx := context.Background()

	// Query ID not found in project
	req := HostedQueryRunRequest{
		Storage:     "firestore",
		SpaceID:     spaceID,
		Project:     projectID,
		OperationID: "missing-query-op",
		QueryID:     "detective/nonexistent-query",
		Environment: "demo",
	}
	if _, err := service.RunSavedQuery(ctx, "actor", req); err == nil {
		t.Fatal("expected error for nonexistent query")
	}

	// Query record exists but is corrupt (Validate() != nil)
	corruptReq := HostedQueryRunRequest{
		Storage:     "firestore",
		SpaceID:     spaceID,
		Project:     projectID,
		OperationID: "corrupt-query-op",
		QueryID:     queryID,
		Environment: "demo",
	}
	baseDB := service.project.db
	service.project.db = sharedFaultDB{DB: baseDB, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return &corruptQueryTx{ReadwriteTransaction: tx}
	}}
	if _, err := service.RunSavedQuery(ctx, "actor", corruptReq); err != ErrDetectiveUnavailable {
		t.Fatalf("expected ErrDetectiveUnavailable for corrupt query, got %v", err)
	}
	service.project.db = baseDB
}

type corruptQueryTx struct {
	dal.ReadwriteTransaction
}

func (tx *corruptQueryTx) Get(ctx context.Context, r record.Record) error {
	if err := tx.ReadwriteTransaction.Get(ctx, r); err != nil {
		return err
	}
	if q, ok := r.Data().(*models4datatug.SharedProjectQuery); ok && q != nil {
		q.Version = 999
	}
	return nil
}

func TestRunSavedQuery_AcceptanceConflictOnActorMismatch(t *testing.T) {
	service, spaceID, projectID, queryID := setupQueryRunTest(t)
	ctx := context.Background()

	rec, acceptance := models4datatug.NewDetectiveQueryAcceptanceRecord(spaceID, projectID, "actor", "conflict-op")
	*acceptance = models4datatug.DetectiveQueryAcceptance{
		Version:       1,
		ActorID:       "other-actor", // actor mismatch!
		SpaceID:       spaceID,
		ProjectID:     projectID,
		OperationID:   "conflict-op",
		RequestDigest: "fake-digest",
		QueryID:       queryID,
		Revision:      "r1",
		LeaseUntil:    time.Now().Add(10 * time.Minute),
	}
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, rec)
	}); err != nil {
		t.Fatal(err)
	}

	req := HostedQueryRunRequest{
		Storage:     "firestore",
		SpaceID:     spaceID,
		Project:     projectID,
		OperationID: "conflict-op",
		QueryID:     queryID,
		Environment: "demo",
	}
	if _, err := service.RunSavedQuery(ctx, "actor", req); err != ErrDetectiveConflict {
		t.Fatalf("expected ErrDetectiveConflict on mismatched acceptance, got %v", err)
	}
}

func TestRunSavedQuery_FaultInjection(t *testing.T) {
	baseDB, project := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })

	faultDB := sharedFaultDB{DB: baseDB}
	project.db = faultDB
	service, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "fault-demo"})
	if err != nil {
		t.Fatal(err)
	}

	req := HostedQueryRunRequest{
		Storage:     "firestore",
		SpaceID:     ref.SpaceID,
		Project:     ref.ProjectID,
		OperationID: "fault-run-op",
		QueryID:     "detective/invoice-list",
		Environment: "demo",
	}

	// 1. Fail execution access (Get #1)
	project.db = sharedFaultDB{DB: baseDB, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return &sharedFaultTx{ReadwriteTransaction: tx, failGet: 1}
	}}
	if _, err := service.RunSavedQuery(ctx, "actor", req); err == nil {
		t.Fatal("expected error on failed execution access")
	}

	// 2. Fail acceptRecord read
	req.OperationID = "fault-run-op-2"
	project.db = sharedFaultDB{DB: baseDB, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return &queryRecordFaultTx{ReadwriteTransaction: tx, failAcceptGet: true}
	}}
	if _, err := service.RunSavedQuery(ctx, "actor", req); err == nil {
		t.Fatal("expected error on failed acceptRecord get")
	}

	// 3. Fail receiptRecord read
	req.OperationID = "fault-run-op-3"
	project.db = sharedFaultDB{DB: baseDB, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return &queryRecordFaultTx{ReadwriteTransaction: tx, failReceiptGet: true}
	}}
	if _, err := service.RunSavedQuery(ctx, "actor", req); err == nil {
		t.Fatal("expected error on failed receiptRecord get")
	}

	// 4. Fail acceptRecord insert
	req.OperationID = "fault-run-op-4"
	project.db = sharedFaultDB{DB: baseDB, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return &sharedFaultTx{ReadwriteTransaction: tx, failInsert: 1}
	}}
	if _, err := service.RunSavedQuery(ctx, "actor", req); err == nil {
		t.Fatal("expected error on failed acceptRecord insert")
	}

	// 5. Fail writeDetectiveAudit on accept
	req.OperationID = "fault-run-op-5"
	project.db = sharedFaultDB{DB: baseDB, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return &sharedFaultTx{ReadwriteTransaction: tx, failInsert: 2}
	}}
	if _, err := service.RunSavedQuery(ctx, "actor", req); err == nil {
		t.Fatal("expected error on failed audit write")
	}
}

type queryRecordFaultTx struct {
	dal.ReadwriteTransaction
	failAcceptGet  bool
	failReceiptGet bool
}

func (tx *queryRecordFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.failAcceptGet && r.Key().Collection() == models4datatug.DetectiveQueryAcceptancesCollection {
		return errors.New("accept get failed")
	}
	if tx.failReceiptGet && r.Key().Collection() == models4datatug.DetectiveReceiptsCollection {
		return errors.New("receipt get failed")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func TestRunSavedQuery_FinalizeErrors(t *testing.T) {
	service, spaceID, projectID, queryID := setupQueryRunTest(t)
	ctx := context.Background()

	// 1. Snapshot capacity exceeded
	bigRes := apicontract.Result{
		Recordset: apicontract.Recordset{
			Columns: []apicontract.Column{{Name: "a", Type: "string"}},
			Rows:    [][]apicontract.TypedValue{{apicontract.NewStringValue("")}},
		},
		Limitations:     []apicontract.Limitation{},
		BindingsApplied: []apicontract.Binding{},
		Provenance: apicontract.Provenance{
			Source:           "test",
			QueryID:          queryID,
			Mode:             apicontract.ProvenanceModeLive,
			ObservedAt:       "2026-10-13T12:00:00Z",
			ExecutionProfile: apicontract.ExecutionProfileProtected,
		},
	}
	baseJSON, _ := json.Marshal(bigRes)
	pad := maxHostedSnapshotBytes - 20 - len(baseJSON)
	bigRes.Recordset.Rows[0][0] = apicontract.NewStringValue(strings.Repeat("x", pad))
	raw, _ := json.Marshal(bigRes)
	service.execute = &customQueryExecutor{fn: func(_ context.Context, req HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
		return HostedSavedQueryResult{Revision: req.Revision, ResultJSON: raw}, nil
	}}
	reqCap := HostedQueryRunRequest{
		Storage:     "firestore",
		SpaceID:     spaceID,
		Project:     projectID,
		OperationID: "capacity-test-op",
		QueryID:     queryID,
		Environment: "demo",
	}
	if _, err := service.RunSavedQuery(ctx, "actor", reqCap); err != ErrDetectiveCapacity {
		t.Fatalf("expected ErrDetectiveCapacity, got %v", err)
	}

	// 2. Finalize: snapshot already exists (ErrDetectiveConflict on line 231)
	opID := "preexisting-snap-op"
	execID := hostedQueryExecutionID("actor", opID)
	err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		snapRec, snapDoc, err := readDetectiveDocument(txCtx, tx, spaceID, projectID, models4datatug.DetectiveQuerySnapshotsCollection, execID)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		return writeDetectiveDocumentWithExpiry(txCtx, tx, snapRec, snapDoc, spaceID, projectID, models4datatug.DetectiveQuerySnapshotsCollection, execID, 1, models4datatug.DetectiveQuerySnapshot{}, now, now.Add(time.Hour))
	})
	if err != nil {
		t.Fatal(err)
	}

	// Reset executor to normal valid result
	service.execute = &customQueryExecutor{fn: func(_ context.Context, req HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
		validRes := apicontract.Result{
			Recordset: apicontract.Recordset{
				Columns: []apicontract.Column{{Name: "InvoiceId", Type: "integer"}},
				Rows:    [][]apicontract.TypedValue{{apicontract.NewIntegerValue("7")}},
			},
			Limitations:     []apicontract.Limitation{},
			BindingsApplied: []apicontract.Binding{},
			Provenance: apicontract.Provenance{
				Source:           "test",
				QueryID:          req.QueryID,
				Mode:             apicontract.ProvenanceModeLive,
				ObservedAt:       "2026-10-13T12:00:00Z",
				ExecutionProfile: apicontract.ExecutionProfileProtected,
			},
		}
		b, _ := json.Marshal(validRes)
		return HostedSavedQueryResult{Revision: req.Revision, ResultJSON: b}, nil
	}}

	reqSnap := HostedQueryRunRequest{
		Storage:     "firestore",
		SpaceID:     spaceID,
		Project:     projectID,
		OperationID: opID,
		QueryID:     queryID,
		Environment: "demo",
	}
	if _, err := service.RunSavedQuery(ctx, "actor", reqSnap); err != ErrDetectiveConflict {
		t.Fatalf("expected ErrDetectiveConflict for preexisting snapshot, got %v", err)
	}

	// 3. Finalize: detectiveExecutionAccess fails during finalize
	opID2 := "finalize-fail-access"
	callCount := 0
	service.project.db = sharedFaultDB{DB: service.project.db, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		callCount++
		// Transaction 1 is accept, Transaction 2 is finalize
		if callCount == 2 {
			return &sharedFaultTx{ReadwriteTransaction: tx, failGet: 1}
		}
		return tx
	}}
	reqFinalizeFail := HostedQueryRunRequest{
		Storage:     "firestore",
		SpaceID:     spaceID,
		Project:     projectID,
		OperationID: opID2,
		QueryID:     queryID,
		Environment: "demo",
	}
	if _, err := service.RunSavedQuery(ctx, "actor", reqFinalizeFail); err == nil {
		t.Fatal("expected error on failed execution access during finalize")
	}
}

func TestReadAuthorizedSnapshot_Coverage(t *testing.T) {
	service, spaceID, projectID, queryID := setupQueryRunTest(t)
	ctx := context.Background()

	// 1. splitDetectiveQueryID fails when queryID has invalid path
	ref := apicontract.ExecutionRef{
		StoreID:     models4datatug.FirestoreStoreID,
		ProjectID:   projectID,
		ExecutionID: "exec-valid-id",
	}
	if _, _, _, _, err := service.readAuthorizedSnapshot(ctx, "actor", spaceID, projectID, "/invalid/leading/slash", "demo", ref); !errors.Is(err, ErrDetectiveSnapshot) {
		t.Fatalf("expected ErrDetectiveSnapshot on invalid queryID, got %v", err)
	}

	// 2. snapshot with bad fingerprint (line 311)
	req := HostedQueryRunRequest{
		Storage:     "firestore",
		SpaceID:     spaceID,
		Project:     projectID,
		OperationID: "valid-for-snapshot-tamper",
		QueryID:     queryID,
		Environment: "demo",
	}
	res, err := service.RunSavedQuery(ctx, "actor", req)
	if err != nil {
		t.Fatal(err)
	}

	// Read snapshot and corrupt fingerprint
	err = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		snapRec, snapDoc, err := readDetectiveDocument(txCtx, tx, spaceID, projectID, models4datatug.DetectiveQuerySnapshotsCollection, res.Result.Execution.ExecutionID)
		if err != nil {
			return err
		}
		var snap models4datatug.DetectiveQuerySnapshot
		if err := json.Unmarshal(snapDoc.Payload, &snap); err != nil {
			return err
		}
		snap.Fingerprint = "bad-fingerprint-mismatch"
		now := service.now().UTC()
		expiresAt := now.Add(time.Hour)
		snap.CreatedAt = now
		snap.ExpiresAt = expiresAt
		err = writeDetectiveDocumentWithExpiry(txCtx, tx, snapRec, snapDoc, spaceID, projectID, models4datatug.DetectiveQuerySnapshotsCollection, res.Result.Execution.ExecutionID, 1, snap, now, expiresAt)
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Now readAuthorizedSnapshot should fail with ErrDetectiveSnapshot because fingerprint mismatch
	if _, _, _, _, err := service.readAuthorizedSnapshot(ctx, "actor", spaceID, projectID, queryID, "demo", *res.Result.Execution); !errors.Is(err, ErrDetectiveSnapshot) {
		t.Fatalf("expected ErrDetectiveSnapshot on corrupt snapshot fingerprint, got %v", err)
	}
}
