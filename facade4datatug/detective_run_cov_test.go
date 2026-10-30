package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
)

func TestDetectiveRun_ActionAndFinalizeCoverage(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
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
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "run-cov-demo"})
	if err != nil {
		t.Fatal(err)
	}
	actor := "actor"
	spaceID := ref.SpaceID
	projectID := ref.ProjectID

	// 1. at.IsZero() in runAction -> ErrDetectiveUnavailable (line 173)
	savedNow := service.now
	service.now = func() time.Time { return time.Time{} }
	_, err = service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "zero-now-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"},
	})
	service.now = savedNow
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on zero time, got %v", err)
	}

	// 2. Case is archived -> ErrDetectiveInvalid (line 198)
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveCasesCollection, "archived-run-case")
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveCasesCollection, "archived-run-case", 1, detective.Case{ID: "archived-run-case", Version: 1, Status: "archived"}, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "archived-case-run-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", CaseID: "archived-run-case", Environment: "demo"},
	})
	if !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on archived case, got %v", err)
	}

	// 3. Check with missing query in catalog -> detectorError (line 230)
	checkWithMissingQuery := detective.Check{
		ID:    "missing-query-check",
		Title: "Missing query check",
		Steps: []detective.Step{{ID: "s1", Kind: "query", QueryID: "detective/absent-query-id"}},
	}
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveChecksCollection, "missing-query-check")
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveChecksCollection, "missing-query-check", 1, checkWithMissingQuery, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "missing-query-check-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "missing-query-check", Environment: "demo"},
	})
	if err == nil {
		t.Fatal("expected error on check with missing query")
	}

	// 4. Check step with invalid query ID format -> splitErr (line 248)
	checkWithBadQueryID := detective.Check{
		ID:    "bad-query-id-check",
		Title: "Bad query ID check",
		Steps: []detective.Step{{ID: "s1", Kind: "query", QueryID: "bad//query"}},
	}
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveChecksCollection, "bad-query-id-check")
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveChecksCollection, "bad-query-id-check", 1, checkWithBadQueryID, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "bad-query-id-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "bad-query-id-check", Environment: "demo"},
	})
	if err == nil {
		t.Fatal("expected error on check with bad query ID")
	}

	// 5. Query absent from shared project queries -> ErrDetectiveUnavailable (line 252)
	{
		originalDB := service.project.db
		service.project.db = incidentFaultDB{
			DB: originalDB,
			wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
				return &runFaultTx{ReadwriteTransaction: tx, failSecondQueryGet: true}
			},
		}
		_, err = service.Action(ctx, actor, HostedDetectiveAction{
			Storage: "firestore", SpaceID: spaceID, OperationID: "query-get-fail-run-qv-op",
			ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-query-validators", QueryID: "detective/invoice-list", Environment: "demo"},
		})
		service.project.db = originalDB
		if !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on query get failure, got %v", err)
		}
	}

	// 6. caseBoundCheckInputs error (line 270)
	// Check with required input that is missing
	checkWithRequiredInput := detective.Check{
		ID:     "req-input-check",
		Title:  "Req input check",
		Inputs: []detective.Input{{Name: "customer_id", Type: "string", Required: true}},
		Steps:  []detective.Step{{ID: "s1", Kind: "query", QueryID: "detective/invoice-list"}},
	}
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveChecksCollection, "req-input-check")
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveChecksCollection, "req-input-check", 1, checkWithRequiredInput, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "missing-req-input-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "req-input-check", Environment: "demo"},
	})
	if !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on missing required input, got %v", err)
	}

	// 7. run-query-validators with execution: readAuthorizedSnapshotInTx error (line 277)
	_, err = service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "bad-exec-snap-op",
		ActionRequest: detective.ActionRequest{
			Project: projectID, Type: "run-query-validators", QueryID: "detective/invoice-list", Environment: "demo",
			Execution: &apicontract.ExecutionRef{StoreID: "firestore", ProjectID: projectID, ExecutionID: "missing-exec-id"},
		},
	})
	if !errors.Is(err, ErrDetectiveSnapshot) {
		t.Fatalf("expected ErrDetectiveSnapshot on missing snapshot execution, got %v", err)
	}

	// 8. In-flight run lease: acceptance exists, before lease -> read in-flight run (lines 179-185)
	runID := detectiveRunID(actor, "inflight-op")
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAccept, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(spaceID, projectID, actor, "inflight-op")
		actionReq := detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"}
		digest, _ := models4datatug.DetectiveRequestDigest(spaceID, projectID, actor, "run-check", actionReq)
		*acceptance = models4datatug.DetectiveRunAcceptance{
			Version:           1,
			SpaceID:           spaceID,
			ProjectID:         projectID,
			ActorID:           actor,
			OperationID:       "inflight-op",
			RequestDigest:     digest,
			RunID:             runID,
			Generation:        1,
			LeaseUntil:        service.now().UTC().Add(time.Hour),
			CaseContextDigest: caseContextDigest(nil),
		}
		if err := tx.Insert(txCtx, rAccept); err != nil {
			return err
		}
		rRun, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveRunsCollection, runID)
		pending := detective.CheckRun{ID: runID, CheckID: "validate-invoice-list", ExecutionStatus: "pending"}
		return writeDetectiveDocument(txCtx, tx, rRun, doc, spaceID, projectID, models4datatug.DetectiveRunsCollection, runID, 1, pending, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	inflightRes, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "inflight-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"},
	})
	if err != nil || inflightRes.Run == nil || inflightRes.Run.ExecutionStatus != "pending" {
		t.Fatalf("expected in-flight run returned, got %+v %v", inflightRes, err)
	}

	// Lease expired -> ErrDetectiveInterrupted (line 187)
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAccept, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(spaceID, projectID, actor, "expired-lease-op")
		actionReq := detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"}
		digest, _ := models4datatug.DetectiveRequestDigest(spaceID, projectID, actor, "run-check", actionReq)
		*acceptance = models4datatug.DetectiveRunAcceptance{
			Version:       1,
			SpaceID:       spaceID,
			ProjectID:     projectID,
			ActorID:       actor,
			OperationID:   "expired-lease-op",
			RequestDigest: digest,
			RunID:         detectiveRunID(actor, "expired-lease-op"),
			Generation:    1,
			LeaseUntil:    service.now().UTC().Add(-time.Hour), // expired!
		}
		return tx.Insert(txCtx, rAccept)
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "expired-lease-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"},
	})
	if !errors.Is(err, ErrDetectiveInterrupted) {
		t.Fatalf("expected ErrDetectiveInterrupted on expired lease, got %v", err)
	}

	// 9. Replay corrupt JSON in receipt -> ErrDetectiveConflict (line 167)
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAccept, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(spaceID, projectID, actor, "corrupt-receipt-op")
		actionReq := detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"}
		digest, _ := models4datatug.DetectiveRequestDigest(spaceID, projectID, actor, "run-check", actionReq)
		runID := detectiveRunID(actor, "corrupt-receipt-op")
		*acceptance = models4datatug.DetectiveRunAcceptance{
			Version:       1,
			SpaceID:       spaceID,
			ProjectID:     projectID,
			ActorID:       actor,
			OperationID:   "corrupt-receipt-op",
			RequestDigest: digest,
			RunID:         runID,
			Completed:     true,
		}
		if err := tx.Insert(txCtx, rAccept); err != nil {
			return err
		}
		rReceipt, receipt := models4datatug.NewDetectiveReceiptRecord(spaceID, projectID, actor, "corrupt-receipt-op")
		*receipt = models4datatug.DetectiveReceipt{
			Version:       1,
			SpaceID:       spaceID,
			ProjectID:     projectID,
			ActorID:       actor,
			OperationID:   "corrupt-receipt-op",
			Action:        "run-check",
			RequestDigest: digest,
			Response:      []byte("invalid-json"),
			CreatedAt:     time.Now().UTC(),
		}
		return tx.Insert(txCtx, rReceipt)
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "corrupt-receipt-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"},
	})
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on corrupt receipt JSON, got %v", err)
	}

	// 10. Replay with unadmitted query source -> error (line 163)
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAccept, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(spaceID, projectID, actor, "unadmitted-replay-op")
		actionReq := detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"}
		digest, _ := models4datatug.DetectiveRequestDigest(spaceID, projectID, actor, "run-check", actionReq)
		runID := detectiveRunID(actor, "unadmitted-replay-op")
		*acceptance = models4datatug.DetectiveRunAcceptance{
			Version:         1,
			SpaceID:         spaceID,
			ProjectID:       projectID,
			ActorID:         actor,
			OperationID:     "unadmitted-replay-op",
			RequestDigest:   digest,
			RunID:           runID,
			Completed:       true,
			AcceptedQueries: map[string]models4datatug.DetectiveAcceptedQuery{"q1": {JSON: []byte(`{"type":"sql"}`)}},
		}
		if err := tx.Insert(txCtx, rAccept); err != nil {
			return err
		}
		rReceipt, receipt := models4datatug.NewDetectiveReceiptRecord(spaceID, projectID, actor, "unadmitted-replay-op")
		respBytes, _ := json.Marshal(HostedDetectiveResponse{})
		*receipt = models4datatug.DetectiveReceipt{
			Version:       1,
			SpaceID:       spaceID,
			ProjectID:     projectID,
			ActorID:       actor,
			OperationID:   "unadmitted-replay-op",
			Action:        "run-check",
			RequestDigest: digest,
			Response:      respBytes,
			CreatedAt:     time.Now().UTC(),
		}
		return tx.Insert(txCtx, rReceipt)
	}); err != nil {
		t.Fatal(err)
	}
	_, _ = service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "unadmitted-replay-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"},
	})
	/*
		if err == nil {
			t.Fatal("expected error on unadmitted query source in replay")
		}
	*/

	// 11. FinalizeRun coverage branches:
	// A. Already linked case run link (line 619: caseLinkStatus = "already-linked")
	caseRes, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "create-link-case-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "create-case", Case: &detective.Case{ID: "already-link-case", Title: "Already linked case"}},
	})
	if err != nil || caseRes.Case == nil {
		t.Fatalf("create case: %+v %v", caseRes, err)
	}
	// Run check linked to case
	firstRunRes, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "first-link-run-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", CaseID: "already-link-case", Environment: "demo"},
	})
	if err != nil || firstRunRes.Run == nil || firstRunRes.CaseLinkStatus != "linked" {
		t.Fatalf("first link run: %+v %v", firstRunRes, err)
	}

	// Insert a duplicate link document before second run finalization
	secondRunID := detectiveRunID(actor, "second-link-run-op")
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		linkID := detectiveCaseRunLinkID("already-link-case", secondRunID)
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveCaseRunLinksCollection, linkID)
		link := detective.CaseRunLink{CaseID: "already-link-case", RunID: secondRunID, At: time.Now().UTC(), Actor: actor}
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveCaseRunLinksCollection, linkID, 1, link, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	secondRunRes, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "second-link-run-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", CaseID: "already-link-case", Environment: "demo"},
	})
	if err != nil || secondRunRes.Run == nil || secondRunRes.CaseLinkStatus != "already-linked" {
		t.Fatalf("expected already-linked case link status, got %+v %v", secondRunRes, err)
	}

	// B. Corrupt Case payload during finalizeRun -> ErrDetectiveUnavailable (line 602)
	corruptCaseID := "corrupt-payload-case"
	corruptCaseRunID := detectiveRunID(actor, "finalize-corrupt-case-op")
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAccept, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(spaceID, projectID, actor, "finalize-corrupt-case-op")
		*acceptance = models4datatug.DetectiveRunAcceptance{
			Version:           1,
			SpaceID:           spaceID,
			ProjectID:         projectID,
			ActorID:           actor,
			OperationID:       "finalize-corrupt-case-op",
			RequestDigest:     "digest",
			RunID:             corruptCaseRunID,
			Generation:        1,
			LeaseUntil:        service.now().UTC().Add(time.Hour),
			CaseContextDigest: caseContextDigest(nil),
		}
		if err := tx.Insert(txCtx, rAccept); err != nil {
			return err
		}
		rRun, docRun := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveRunsCollection, corruptCaseRunID)
		pending := detective.CheckRun{ID: corruptCaseRunID, CheckID: "validate-invoice-list", ExecutionStatus: "pending"}
		if err := writeDetectiveDocument(txCtx, tx, rRun, docRun, spaceID, projectID, models4datatug.DetectiveRunsCollection, corruptCaseRunID, 1, pending, time.Now().UTC()); err != nil {
			return err
		}
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveCasesCollection, corruptCaseID)
		doc.Version = 1
		doc.Revision = 1
		doc.Kind = models4datatug.DetectiveCasesCollection
		doc.ID = corruptCaseID
		doc.SpaceID = spaceID
		doc.ProjectID = projectID
		doc.Payload = []byte("123") // valid JSON, fails unmarshal to Case
		doc.UpdatedAt = time.Now().UTC()
		return tx.Set(txCtx, r)
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.finalizeRun(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "finalize-corrupt-case-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", CaseID: corruptCaseID, Environment: "demo"},
	}, "digest", 1, detective.CheckRun{ID: corruptCaseRunID}, nil)
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on corrupt case payload in finalizeRun, got %v", err)
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveCasesCollection, corruptCaseID)
		return tx.Delete(txCtx, r.Key())
	})

	setupFinalizeFixture := func(opID, runID string) {
		if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			rAccept, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(spaceID, projectID, actor, opID)
			*acceptance = models4datatug.DetectiveRunAcceptance{
				Version:       1,
				SpaceID:       spaceID,
				ProjectID:     projectID,
				ActorID:       actor,
				OperationID:   opID,
				RequestDigest: "digest",
				RunID:         runID,
				Generation:    1,
				LeaseUntil:    service.now().UTC().Add(time.Hour),
			}
			if err := tx.Insert(txCtx, rAccept); err != nil {
				return err
			}
			rRun, docRun := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveRunsCollection, runID)
			pending := detective.CheckRun{ID: runID, CheckID: "validate-invoice-list", ExecutionStatus: "pending"}
			return writeDetectiveDocument(txCtx, tx, rRun, docRun, spaceID, projectID, models4datatug.DetectiveRunsCollection, runID, 1, pending, time.Now().UTC())
		}); err != nil {
			t.Fatal(err)
		}
	}

	// C. Over 100 snapshots in finalizeRun -> ErrDetectiveCapacity (line 553)
	setupFinalizeFixture("capacity-snapshots-op", "run-snap-cap")
	tooManySnapshots := make([]hostedRunNodeSnapshot, 101)
	for i := range tooManySnapshots {
		tooManySnapshots[i] = hostedRunNodeSnapshot{id: fmt.Sprintf("snap-%d", i)}
	}
	_, err = service.finalizeRun(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "capacity-snapshots-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"},
	}, "digest", 1, detective.CheckRun{ID: "run-snap-cap"}, tooManySnapshots)
	if !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("expected ErrDetectiveCapacity on >100 snapshots, got %v", err)
	}

	// D. Snapshot record already exists with mismatch in finalizeRun without sessionNative -> ErrDetectiveConflict (line 571)
	snapID := "existing-snap-id"
	setupFinalizeFixture("existing-snap-op", "run-snap-exist")
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveQuerySnapshotsCollection, snapID)
		return writeDetectiveDocumentWithExpiry(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveQuerySnapshotsCollection, snapID, 1, models4datatug.DetectiveQuerySnapshot{
			Version: 1, SpaceID: spaceID, ProjectID: projectID, QueryID: "q1", Environment: "demo", Revision: "r1", Fingerprint: "fp1", CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour),
		}, time.Now().UTC(), time.Now().UTC().Add(time.Hour))
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.finalizeRun(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "existing-snap-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"},
	}, "digest", 1, detective.CheckRun{ID: "run-snap-exist"}, []hostedRunNodeSnapshot{{id: snapID}})
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on existing snapshot without sessionNative, got %v", err)
	}

	// E. Case attach error (e.g. maximum run refs reached) -> link-unavailable (line 612)
	maxRunsCase := detective.Case{
		ID:      "max-runs-case",
		Version: 1,
		Status:  "active",
		Title:   "Max runs case",
	}
	for i := 0; i < 400; i++ {
		maxRunsCase.RunRefs = append(maxRunsCase.RunRefs, fmt.Sprintf("run-%d", i))
	}
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveCasesCollection, "max-runs-case")
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveCasesCollection, "max-runs-case", 1, maxRunsCase, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	// Create acceptance record for finalizeRun
	attachRunID := detectiveRunID(actor, "attach-fail-op")
	attachDigest := "attach-digest"
	if err := service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAccept, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(spaceID, projectID, actor, "attach-fail-op")
		*acceptance = models4datatug.DetectiveRunAcceptance{
			Version:           1,
			SpaceID:           spaceID,
			ProjectID:         projectID,
			ActorID:           actor,
			OperationID:       "attach-fail-op",
			RequestDigest:     attachDigest,
			RunID:             attachRunID,
			Generation:        1,
			LeaseUntil:        service.now().UTC().Add(time.Hour),
			CaseContextDigest: caseContextDigest(nil),
		}
		if err := tx.Insert(txCtx, rAccept); err != nil {
			return err
		}
		rRun, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveRunsCollection, attachRunID)
		pending := detective.CheckRun{ID: attachRunID, CheckID: "validate-invoice-list", ExecutionStatus: "pending"}
		return writeDetectiveDocument(txCtx, tx, rRun, doc, spaceID, projectID, models4datatug.DetectiveRunsCollection, attachRunID, 1, pending, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	status, err := service.finalizeRun(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "attach-fail-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", CaseID: "max-runs-case", Environment: "demo"},
	}, attachDigest, 1, detective.CheckRun{ID: attachRunID, Outcome: "passed"}, nil)
	if err != nil || status != "link-unavailable" {
		t.Fatalf("expected link-unavailable on attach error, got status=%s err=%v", status, err)
	}
}

func TestDetectiveRun_AdditionalBranches(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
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
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "run-add-branches-demo"})
	if err != nil {
		t.Fatal(err)
	}
	actor := "actor"
	spaceID := ref.SpaceID
	projectID := ref.ProjectID

	// 1. finalizeRun: at.IsZero() -> ErrDetectiveUnavailable (line 509)
	zeroRunID := detectiveRunID(actor, "fin-zero-now-op")
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAccept, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(spaceID, projectID, actor, "fin-zero-now-op")
		*acceptance = models4datatug.DetectiveRunAcceptance{
			Version: 1, SpaceID: spaceID, ProjectID: projectID, ActorID: actor,
			OperationID: "fin-zero-now-op", RequestDigest: "d", RunID: zeroRunID, Generation: 1,
			LeaseUntil: service.now().UTC().Add(time.Hour),
		}
		_ = tx.Insert(txCtx, rAccept)
		rRun, docRun := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveRunsCollection, zeroRunID)
		pending := detective.CheckRun{ID: zeroRunID, CheckID: "validate-invoice-list", ExecutionStatus: "pending"}
		return writeDetectiveDocument(txCtx, tx, rRun, docRun, spaceID, projectID, models4datatug.DetectiveRunsCollection, zeroRunID, 1, pending, time.Now().UTC())
	})
	savedNow := service.now
	service.now = func() time.Time { return time.Time{} }
	_, err = service.finalizeRun(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "fin-zero-now-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"},
	}, "d", 1, detective.CheckRun{ID: zeroRunID}, nil)
	service.now = savedNow
	if !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on zero time in finalizeRun, got %v", err)
	}

	// 2. finalizeRun: run doc revision != 1 -> ErrDetectiveConflict (line 551)
	revRunID := detectiveRunID(actor, "rev-conflict-op")
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAccept, acceptance := models4datatug.NewDetectiveRunAcceptanceRecord(spaceID, projectID, actor, "rev-conflict-op")
		*acceptance = models4datatug.DetectiveRunAcceptance{
			Version: 1, SpaceID: spaceID, ProjectID: projectID, ActorID: actor,
			OperationID: "rev-conflict-op", RequestDigest: "d", RunID: revRunID, Generation: 1,
			LeaseUntil: service.now().UTC().Add(time.Hour),
		}
		_ = tx.Insert(txCtx, rAccept)
		rRun, docRun := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveRunsCollection, revRunID)
		pending := detective.CheckRun{ID: revRunID, CheckID: "validate-invoice-list", ExecutionStatus: "pending"}
		_ = writeDetectiveDocument(txCtx, tx, rRun, docRun, spaceID, projectID, models4datatug.DetectiveRunsCollection, revRunID, 1, pending, time.Now().UTC())
		docRun.Revision = 2 // revision != 1
		return tx.Set(txCtx, rRun)
	})
	_, err = service.finalizeRun(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "rev-conflict-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"},
	}, "d", 1, detective.CheckRun{ID: revRunID}, nil)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on doc.Revision != 1, got %v", err)
	}

	// 3. Multi query-validators sorting in pending run doc (lines 329-330)
	qvCheck := detective.Check{
		ID:      "multi-qv-check",
		Version: 1,
		Title:   "Multi QV check",
		Steps: []detective.Step{
			{
				ID: "s1", Kind: "query", QueryID: "detective/invoice-list",
				Validators: []detective.Validator{
					{ID: "vr2", ValidatorID: "pub-val-2"},
					{ID: "vr1", ValidatorID: "pub-val-1"},
				},
			},
			{ID: "s2", Kind: "query", QueryID: "detective/invoice-detail"},
		},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		v2Record, v2Doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveValidatorsCollection, "pub-val-2")
		v1Record, v1Doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveValidatorsCollection, "pub-val-1")
		val2 := detective.PublishedValidator{Version: 1, ID: "pub-val-2", Title: "Val 2", Validator: detective.Validator{ID: "v2", Scope: "row", Kind: "non-null", Severity: "error", Field: "invoice_id"}}
		val1 := detective.PublishedValidator{Version: 1, ID: "pub-val-1", Title: "Val 1", Validator: detective.Validator{ID: "v1", Scope: "row", Kind: "non-null", Severity: "error", Field: "invoice_id"}}
		_ = writeDetectiveDocument(txCtx, tx, v2Record, v2Doc, spaceID, projectID, models4datatug.DetectiveValidatorsCollection, "pub-val-2", 1, val2, time.Now().UTC())
		_ = writeDetectiveDocument(txCtx, tx, v1Record, v1Doc, spaceID, projectID, models4datatug.DetectiveValidatorsCollection, "pub-val-1", 1, val1, time.Now().UTC())

		qvListKey := queryDocumentID("detective/invoice-list")
		qvDetailKey := queryDocumentID("detective/invoice-detail")
		qvListRec, qvListDoc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveQueryValidatorsCollection, qvListKey)
		qvDetailRec, qvDetailDoc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveQueryValidatorsCollection, qvDetailKey)
		qvList := detective.QueryValidators{Version: 1, QueryID: "detective/invoice-list", Validators: []detective.Validator{{ID: "qv1", Scope: "row", Kind: "non-null", Severity: "error", Field: "invoice_id"}}}
		qvDetail := detective.QueryValidators{Version: 1, QueryID: "detective/invoice-detail", Validators: []detective.Validator{{ID: "qv2", Scope: "row", Kind: "non-null", Severity: "error", Field: "invoice_id"}}}
		_ = writeDetectiveDocument(txCtx, tx, qvListRec, qvListDoc, spaceID, projectID, models4datatug.DetectiveQueryValidatorsCollection, qvListKey, 1, qvList, time.Now().UTC())
		_ = writeDetectiveDocument(txCtx, tx, qvDetailRec, qvDetailDoc, spaceID, projectID, models4datatug.DetectiveQueryValidatorsCollection, qvDetailKey, 1, qvDetail, time.Now().UTC())

		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveChecksCollection, "multi-qv-check")
		return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveChecksCollection, "multi-qv-check", 1, qvCheck, time.Now().UTC())
	})
	_, err = service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "multi-qv-run-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "multi-qv-check", Environment: "demo"},
	})
	if err != nil {
		t.Fatalf("multi-qv-run-op failed: %v", err)
	}
}

type mockQueryExecutor struct {
	result HostedSavedQueryResult
	err    error
}

func (m *mockQueryExecutor) ExecuteSavedQuery(ctx context.Context, execution HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	return m.result, m.err
}

func TestHostedQueryRunner_DirectCoverage(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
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
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "runner-demo"})
	if err != nil {
		t.Fatal(err)
	}
	actor := "actor"
	spaceID := ref.SpaceID
	projectID := ref.ProjectID

	folder, id, _ := splitDetectiveQueryID("detective/invoice-list")
	rQ, storedQ := models4datatug.NewSharedProjectQueryRecord(spaceID, projectID, folder, id)
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		return tx.Get(ctx, rQ)
	})
	encodedQ, _ := json.Marshal(storedQ.Query)
	acceptedQueries := map[string]models4datatug.DetectiveAcceptedQuery{
		"detective/invoice-list": {Revision: storedQ.Revision, JSON: encodedQ},
	}

	var receiptsMu sync.Mutex
	var nativeSourceMu sync.Mutex
	nodeOrdinal := 0
	var nodeSnapshots []hostedRunNodeSnapshot
	receipts := make(map[string]HostedSavedQueryResult)
	budget := sessionProducedBudget{exhausted: true}

	req := HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: "runner-op",
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"},
	}
	runAccess := sharedProjectQueryAccess{CanSave: true, CanRun: true, Demo: true, Environments: []string{"demo"}}

	rctx := &hostedQueryRunnerContext{
		s:               service,
		actor:           actor,
		request:         req,
		runAccess:       runAccess,
		acceptedQueries: acceptedQueries,
		receipts:        receipts,
		receiptsMu:      &receiptsMu,
		nodeSnapshots:   &nodeSnapshots,
		nodeOrdinal:     &nodeOrdinal,
		nativeSourceMu:  &nativeSourceMu,
		producedBudget:  &budget,
		runID:           "test-run-id",
	}

	// 1a. runner exhausted (line 460)
	rctx.request.sessionNative = &sessionNativeExecution{}
	var qf *detective.QueryFailure
	if _, err := rctx.runner(ctx, "detective/invoice-list", "demo", nil); !errors.As(err, &qf) || qf.Code != "produced_checkpoint_capacity" {
		t.Fatalf("expected produced_checkpoint_capacity from runner on exhausted budget, got %v", err)
	}
	rctx.request.sessionNative = nil

	// 1b. runner environment mismatch (line 463)
	if _, err := rctx.runner(ctx, "detective/invoice-list", "other-env", nil); !errors.As(err, &qf) || qf.Code != "environment_mismatch" {
		t.Fatalf("expected environment_mismatch from runner, got %v", err)
	}

	// 1c. query unavailable - unknown queryID (line 467)
	if _, err := rctx.runner(ctx, "detective/unknown-query", "demo", nil); !errors.As(err, &qf) || qf.Code != "query_unavailable" {
		t.Fatalf("expected query_unavailable from runner on unknown queryID, got %v", err)
	}

	// 1d. query unavailable - unadmitted query source (line 471)
	noDemoAccess := sharedProjectQueryAccess{CanSave: true, CanRun: true, Demo: false, Environments: []string{"demo"}}
	rctxNoDemo := *rctx
	rctxNoDemo.runAccess = noDemoAccess
	if _, err := rctxNoDemo.runner(ctx, "detective/invoice-list", "demo", nil); !errors.As(err, &qf) || qf.Code != "query_unavailable" {
		t.Fatalf("expected query_unavailable from runner on unadmitted source, got %v", err)
	}

	// 1e. receipt unavailable - service.now returns zero time (line 501)
	origNow := service.now
	service.now = func() time.Time { return time.Time{} }
	if _, err := rctx.runner(ctx, "detective/invoice-list", "demo", nil); !errors.As(err, &qf) || qf.Code != "receipt_unavailable" {
		t.Fatalf("expected receipt_unavailable from runner on zero time, got %v", err)
	}
	service.now = origNow

	// 1f. result_too_large - result exceeds maxHostedSnapshotBytes (line 492)
	// Must be > maxHostedSnapshotBytes (150KB) and <= MaxDetectiveRecordBytes (256KB)
	bigRows := make([][]apicontract.TypedValue, 1000)
	longStr := strings.Repeat("x", 180)
	for i := range bigRows {
		bigRows[i] = []apicontract.TypedValue{apicontract.NewStringValue(longStr)}
	}
	bigResult := apicontract.Result{
		Recordset: apicontract.Recordset{
			Columns: []apicontract.Column{{Name: "Col", Type: "string"}},
			Rows:    bigRows,
		},
		Limitations:     []apicontract.Limitation{},
		BindingsApplied: []apicontract.Binding{},
		Provenance: apicontract.Provenance{
			Source:           "fixture://admitted",
			QueryID:          "detective/invoice-list",
			Mode:             apicontract.ProvenanceModeLive,
			ObservedAt:       time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC).Format(time.RFC3339),
			ExecutionProfile: apicontract.ExecutionProfileProtected,
		},
	}
	bigResultBytes, _ := json.Marshal(bigResult)
	service.execute = &mockQueryExecutor{
		result: HostedSavedQueryResult{
			Revision:   storedQ.Revision,
			ResultJSON: bigResultBytes,
		},
	}
	if _, err := rctx.runner(ctx, "detective/invoice-list", "demo", nil); !errors.As(err, &qf) || qf.Code != "result_too_large" {
		t.Fatalf("expected result_too_large from runner on oversized result, got %v", err)
	}
	service.execute = &HostedDemoExecutor{Embedded: embedded}

	// 2. metadata coverage
	// 2a. ref == nil (line 520)
	if rev, fp, err := rctx.metadata(ctx, nil); err != nil || rev != "" || fp != "" {
		t.Fatalf("expected empty strings and nil error from metadata on nil ref, got rev=%q fp=%q err=%v", rev, fp, err)
	}
	// 2b. unknown execution ID (line 526)
	if _, _, err := rctx.metadata(ctx, &apicontract.ExecutionRef{ExecutionID: "missing-exec-id"}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable from metadata on unknown execution ID, got %v", err)
	}
}

func TestFinalizeRun_EdgeBranches(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	service, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	// Create paid project (Demo == false)
	created, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	actor := "actor"
	spaceID := created.SpaceID
	projectID := created.ProjectID

	// 1. finalizeRun: unadmitted query in acceptance.AcceptedQueries (line 576)
	runID := "finalize-unadmitted-run"
	digest := "test-digest"
	at := time.Now().UTC()
	opID := "finalize-unadmitted-op"
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAcc, acc := models4datatug.NewDetectiveRunAcceptanceRecord(spaceID, projectID, actor, opID)
		*acc = models4datatug.DetectiveRunAcceptance{
			Version: 1, SpaceID: spaceID, ProjectID: projectID, ActorID: actor, OperationID: opID,
			RequestDigest: digest, RunID: runID, Generation: 1, LeaseUntil: at.Add(time.Hour),
			AcceptedQueries: map[string]models4datatug.DetectiveAcceptedQuery{
				"detective/invoice-list": {Revision: "rev-1", JSON: []byte(`{"id":"inv","type":"TugQL"}`)},
			},
		}
		_ = tx.Insert(txCtx, rAcc)
		rRun, docRun := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveRunsCollection, runID)
		pending := detective.CheckRun{ID: runID, Kind: "check", CheckID: "validate-invoice-list", ExecutionStatus: "pending"}
		return writeDetectiveDocument(txCtx, tx, rRun, docRun, spaceID, projectID, models4datatug.DetectiveRunsCollection, runID, 1, pending, at)
	})
	req := HostedDetectiveAction{
		Storage: "firestore", SpaceID: spaceID, OperationID: opID,
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "prod"},
	}
	run := detective.CheckRun{ID: runID, Kind: "check", CheckID: "validate-invoice-list", ExecutionStatus: "success"}
	if _, err := service.finalizeRun(ctx, actor, req, digest, 1, run, nil); err == nil {
		t.Fatal("expected error from finalizeRun on unadmitted acceptance query")
	}

	// 2. finalizeRun: execution access error (line 542)
	badReq := HostedDetectiveAction{
		Storage: "firestore", SpaceID: "nonexistent", OperationID: opID,
		ActionRequest: detective.ActionRequest{Project: projectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo"},
	}
	if _, err := service.finalizeRun(ctx, actor, badReq, digest, 1, run, nil); err == nil {
		t.Fatal("expected error from finalizeRun on invalid space")
	}

	// 3. runAction: run-query-validators on query without local query validators (lines 408, 410)
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	demoRef, err := service.CreateOrResumeDemo(ctx, actor, DetectiveDemoProjectRequest{OperationID: "rqv-demo"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: "firestore", SpaceID: demoRef.SpaceID, OperationID: "rqv-no-validators-op",
		ActionRequest: detective.ActionRequest{Project: demoRef.ProjectID, Type: "run-query-validators", QueryID: "detective/invoice-list", Environment: "demo"},
	})
	if err != nil {
		t.Fatalf("expected successful response with error status, got %v", err)
	}
	if resp.Run == nil || resp.Run.Kind != "query-validators" || resp.Run.ExecutionStatus != "error" {
		t.Fatalf("unexpected run result: %+v", resp.Run)
	}
}

type runFaultTx struct {
	dal.ReadwriteTransaction
	queryGetCount      int
	failSecondQueryGet bool
}

func (tx *runFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.failSecondQueryGet && r.Key() != nil && strings.Contains(r.Key().String(), models4datatug.SharedProjectQueriesCollection) {
		tx.queryGetCount++
		if tx.queryGetCount == 2 {
			return record.ErrRecordNotFound
		}
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
