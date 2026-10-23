package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func newSessionNativeExecutionFixture(t *testing.T) (hostedSessionFixture, *sessionNativeExecution) {
	t.Helper()
	f := newHostedSessionFixture(t)
	repo, _, owner, p, _ := f.bridge.owner(f.ctx, "actor", f.scope)
	pinHostedOperationWithoutClaim(t, f)
	acc, _ := owner.ResolveOperation(f.ctx, p, f.request.OpID)
	fence, pinned, _, _ := owner.ClaimDispatchOnce(f.ctx, p, acc.Identity)
	exec := &sessionNativeExecution{repo: repo, owner: owner, principal: p, fence: fence, pin: pinned}
	return f, exec
}

type timeWarpExecutor struct {
	delegate  HostedDetectiveQueryExecutor
	onExecute func()
}

func (e *timeWarpExecutor) ExecuteSavedQuery(ctx context.Context, execution HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	if e.onExecute != nil {
		e.onExecute()
	}
	return e.delegate.ExecuteSavedQuery(ctx, execution)
}

func TestDetectiveRun_NativeAndFinalizeCoverage(t *testing.T) {
	// 1. validateAction error on runAction (line 110)
	f1, exec1 := newSessionNativeExecutionFixture(t)
	_, err := f1.detective.Action(f1.ctx, "foreign-actor", exec1.action())
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on foreign actor, got %v", err)
	}

	// 2. matchesAcceptance error on runAction (line 150)
	f2, exec2 := newSessionNativeExecutionFixture(t)
	action2 := exec2.action()
	at := time.Now().UTC()
	_ = f2.db.RunReadwriteTransaction(f2.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAcc, acc := models4datatug.NewDetectiveRunAcceptanceRecord(action2.SpaceID, action2.Project, "actor", action2.OperationID)
		*acc = models4datatug.DetectiveRunAcceptance{
			Version: 1, SpaceID: action2.SpaceID, ProjectID: action2.Project, ActorID: "actor",
			OperationID: action2.OperationID, RunID: "run-id", Generation: 1,
			LeaseUntil: at.Add(detectiveRunLease),
		}
		return tx.Insert(txCtx, rAcc)
	})
	_, err = f2.detective.Action(f2.ctx, "actor", action2)
	if err == nil {
		t.Fatal("expected error on matchesAcceptance mismatch")
	}

	// 3. receipt.MatchesReplay mismatch in runAction (line 155)
	f3, exec3 := newSessionNativeExecutionFixture(t)
	action3 := exec3.action()
	digest3, _ := models4datatug.DetectiveRequestDigest(action3.SpaceID, action3.Project, "actor", action3.Type, action3.ActionRequest)
	_ = f3.db.RunReadwriteTransaction(f3.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rRec, rec := models4datatug.NewDetectiveReceiptRecord(action3.SpaceID, action3.Project, "actor", action3.OperationID)
		*rec = models4datatug.DetectiveReceipt{
			Version: 1, SpaceID: action3.SpaceID, ProjectID: action3.Project, ActorID: "actor",
			OperationID: action3.OperationID, Action: "other-action", RequestDigest: digest3,
		}
		return tx.Insert(txCtx, rRec)
	})
	_, err = f3.detective.Action(f3.ctx, "actor", action3)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on replay mismatch, got %v", err)
	}

	// 4. acceptance conflict in runAction (non-native, line 173)
	f4, _ := newSessionNativeExecutionFixture(t)
	opID4 := "non-native-accept-conflict"
	action4 := HostedDetectiveAction{
		Storage: "firestore", SpaceID: f4.scope.SpaceID, OperationID: opID4,
		ActionRequest: detective.ActionRequest{Project: f4.scope.ProjectID, Type: "run-check", CheckID: "validate-invoice", Environment: "demo"},
	}
	digest4, _ := models4datatug.DetectiveRequestDigest(action4.SpaceID, action4.Project, "actor", action4.Type, action4.ActionRequest)
	_ = f4.db.RunReadwriteTransaction(f4.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAcc, acc := models4datatug.NewDetectiveRunAcceptanceRecord(action4.SpaceID, action4.Project, "actor", opID4)
		*acc = models4datatug.DetectiveRunAcceptance{
			Version: 2, // version != 1 triggers line 173!
			SpaceID: action4.SpaceID, ProjectID: action4.Project, ActorID: "actor",
			OperationID: opID4, RequestDigest: digest4, RunID: "run-id",
		}
		return tx.Insert(txCtx, rAcc)
	})
	_, err = f4.detective.Action(f4.ctx, "actor", action4)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on bad acceptance version, got %v", err)
	}

	// 5. CheckFenceWithReader error in runAction (line 205)
	f5, exec5 := newSessionNativeExecutionFixture(t)
	exec5.fence.Generation = 9999
	_, err = f5.detective.Action(f5.ctx, "actor", exec5.action())
	if err == nil {
		t.Fatal("expected error on mismatched fence generation in Action")
	}

	// 6. catalog error in runAction with sessionNative (line 209)
	f6, exec6 := newSessionNativeExecutionFixture(t)
	exec6.pin.Definition.Check.ID = "invalid check id"
	_, err = f6.detective.Action(f6.ctx, "actor", exec6.action())
	if err == nil {
		t.Fatal("expected error on invalid check in pin definition")
	}

	// 7. Case context digest mismatch in runAction (line 213)
	f7, exec7 := newSessionNativeExecutionFixture(t)
	_ = f7.db.RunReadwriteTransaction(f7.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rCase, docCase := models4datatug.NewDetectiveDocumentRecord(f7.scope.SpaceID, f7.scope.ProjectID, models4datatug.DetectiveCasesCollection, "case")
		_ = tx.Get(txCtx, rCase)
		var c detective.Case
		_ = json.Unmarshal(docCase.Payload, &c)
		strVal := apicontract.NewStringValue("different-context-value")
		c.Context["invoice_id"] = detective.InputValue{Scalar: &strVal}
		return writeDetectiveDocument(txCtx, tx, rCase, docCase, f7.scope.SpaceID, f7.scope.ProjectID, models4datatug.DetectiveCasesCollection, "case", c.Version, c, time.Now().UTC())
	})
	_, err = f7.detective.Action(f7.ctx, "actor", exec7.action())
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on changed case context digest, got %v", err)
	}

	// 8. len(encoded) > maxSessionProducedRunBytes in runAction (line 391)
	f8, exec8 := newSessionNativeExecutionFixture(t)
	// Base size of run is larger than pending due to evaluation steps.
	// We want pending <= maxSessionProducedRunBytes, but run > maxSessionProducedRunBytes.
	basePending, _ := json.Marshal(exec8.pin.Definition.Check)
	exec8.pin.Definition.Check.Title = strings.Repeat("a", maxSessionProducedRunBytes-len(basePending)-5000)
	resp8, err := f8.detective.Action(f8.ctx, "actor", exec8.action())
	if err != nil {
		t.Fatalf("expected Action to handle oversized produced run, got %v", err)
	}
	if resp8.Run == nil || resp8.Run.ExecutionStatus != "error" {
		t.Fatalf("expected error run from oversized produced budget, got %+v", resp8.Run)
	}

	// 9. persistSessionProduced error in runAction (line 394)
	f9, exec9 := newSessionNativeExecutionFixture(t)
	origExec9 := f9.detective.execute
	f9.detective.execute = &timeWarpExecutor{
		delegate: origExec9,
		onExecute: func() {
			action := exec9.action()
			_ = f9.db.RunReadwriteTransaction(f9.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
				rAcc, acc := models4datatug.NewDetectiveRunAcceptanceRecord(action.SpaceID, action.Project, "actor", action.OperationID)
				_ = tx.Get(txCtx, rAcc)
				acc.Completed = true
				return tx.Set(txCtx, rAcc)
			})
		},
	}
	_, err = f9.detective.Action(f9.ctx, "actor", exec9.action())
	if err == nil || !strings.Contains(err.Error(), "native produced checkpoint") {
		t.Fatalf("expected native produced checkpoint error, got %v", err)
	}

	// 10. reader error in runAction (line 202)
	f10, exec10 := newSessionNativeExecutionFixture(t)
	exec10.repo = &sessioncontext.DALRepository{} // db == nil causes ReaderInTransaction to return error
	_, err = f10.detective.Action(f10.ctx, "actor", exec10.action())
	if err == nil {
		t.Fatal("expected error on invalid repo in Action")
	}

	// 11. detectiveExecutionAccess error in runAction (line 131)
	_, err = f1.detective.Action(f1.ctx, "actor", HostedDetectiveAction{
		Storage: "firestore", SpaceID: "nonexistent-space", OperationID: "missing-space-op",
		ActionRequest: detective.ActionRequest{Project: f1.scope.ProjectID, Type: "run-check", CheckID: "validate-invoice", Environment: "demo"},
	})
	if err == nil {
		t.Fatal("expected error on nonexistent space in runAction")
	}
}

func TestDetectiveRun_NativeFinalizeRunCoverage(t *testing.T) {
	ctx := context.Background()

	// 1. validateSessionProducedBudget error in finalizeRun (line 509)
	f1, exec1 := newSessionNativeExecutionFixture(t)
	oversizedRun := detective.CheckRun{ID: strings.Repeat("x", maxSessionProducedRunBytes+10)}
	_, err := f1.detective.finalizeRun(ctx, "actor", exec1.action(), "digest", 1, oversizedRun, nil)
	if !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("expected ErrDetectiveCapacity on oversized run, got %v", err)
	}

	// 2. matchesAcceptance error in finalizeRun (line 529)
	f2, exec2 := newSessionNativeExecutionFixture(t)
	act2 := exec2.action()
	digest2, _ := models4datatug.DetectiveRequestDigest(act2.SpaceID, act2.Project, "actor", act2.Type, act2.ActionRequest)
	at := time.Now().UTC()
	_ = f2.db.RunReadwriteTransaction(f2.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAcc, acc := models4datatug.NewDetectiveRunAcceptanceRecord(act2.SpaceID, act2.Project, "actor", act2.OperationID)
		*acc = models4datatug.DetectiveRunAcceptance{
			Version: 1, SpaceID: act2.SpaceID, ProjectID: act2.Project, ActorID: "actor",
			OperationID: act2.OperationID, RequestDigest: digest2, RunID: "run-id", Generation: 1,
			LeaseUntil: at.Add(detectiveRunLease),
			// Nil SessionFence and SessionPin
		}
		return tx.Insert(txCtx, rAcc)
	})
	run2 := detective.CheckRun{ID: "run-id", CheckID: "validate-invoice"}
	_, err = f2.detective.finalizeRun(ctx, "actor", act2, digest2, 1, run2, nil)
	if err == nil {
		t.Fatal("expected error on matchesAcceptance mismatch in finalizeRun")
	}

	// 3. CheckFenceWithReader non-readonly/forbidden error in finalizeRun (line 537)
	f3, exec3 := newSessionNativeExecutionFixture(t)
	exec3.fence.Identity.SessionID = "unknown-session"
	act3 := exec3.action()
	digest3 := exec3.fence.Identity.Digest
	_ = f3.db.RunReadwriteTransaction(f3.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAcc, acc := models4datatug.NewDetectiveRunAcceptanceRecord(act3.SpaceID, act3.Project, "actor", act3.OperationID)
		fence := exec3.fence
		pin := exec3.pin
		*acc = models4datatug.DetectiveRunAcceptance{
			Version: 1, SpaceID: act3.SpaceID, ProjectID: act3.Project, ActorID: "actor",
			OperationID: act3.OperationID, RequestDigest: digest3, RunID: "run-id", Generation: 1,
			LeaseUntil:   at.Add(detectiveRunLease),
			SessionFence: &fence,
			SessionPin:   &pin,
		}
		return tx.Insert(txCtx, rAcc)
	})
	run3 := detective.CheckRun{ID: "run-id", CheckID: "validate-invoice"}
	_, err = f3.detective.finalizeRun(ctx, "actor", act3, digest3, 1, run3, nil)
	if err == nil {
		t.Fatal("expected error on unknown session fence in finalizeRun")
	}

	// 4. reader error in finalizeRun (line 533)
	f4, exec4 := newSessionNativeExecutionFixture(t)
	act4 := exec4.action()
	digest4 := exec4.fence.Identity.Digest
	_ = f4.db.RunReadwriteTransaction(f4.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAcc, acc := models4datatug.NewDetectiveRunAcceptanceRecord(act4.SpaceID, act4.Project, "actor", act4.OperationID)
		fence := exec4.fence
		pin := exec4.pin
		*acc = models4datatug.DetectiveRunAcceptance{
			Version: 1, SpaceID: act4.SpaceID, ProjectID: act4.Project, ActorID: "actor",
			OperationID: act4.OperationID, RequestDigest: digest4, RunID: "run-id", Generation: 1,
			LeaseUntil:   at.Add(detectiveRunLease),
			SessionFence: &fence,
			SessionPin:   &pin,
		}
		return tx.Insert(txCtx, rAcc)
	})
	exec4.repo = &sessioncontext.DALRepository{} // db == nil causes ReaderInTransaction to return error
	run4 := detective.CheckRun{ID: "run-id", CheckID: "validate-invoice"}
	_, err = f4.detective.finalizeRun(ctx, "actor", act4, digest4, 1, run4, nil)
	if err == nil {
		t.Fatal("expected error on invalid repo in finalizeRun")
	}

	// 5. !reflect.DeepEqual(snapshotDoc.Payload, encoded) in finalizeRun (line 582)
	f5, exec5 := newSessionNativeExecutionFixture(t)
	act5 := exec5.action()
	digest5 := exec5.fence.Identity.Digest
	snapID := "mismatch-snapshot-id"
	_ = f5.db.RunReadwriteTransaction(f5.ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAcc, acc := models4datatug.NewDetectiveRunAcceptanceRecord(act5.SpaceID, act5.Project, "actor", act5.OperationID)
		fence := exec5.fence
		pin := exec5.pin
		*acc = models4datatug.DetectiveRunAcceptance{
			Version: 1, SpaceID: act5.SpaceID, ProjectID: act5.Project, ActorID: "actor",
			OperationID: act5.OperationID, RequestDigest: digest5, RunID: "run-id", Generation: 1,
			LeaseUntil:   at.Add(detectiveRunLease),
			SessionFence: &fence,
			SessionPin:   &pin,
		}
		if err := tx.Insert(txCtx, rAcc); err != nil {
			return err
		}

		rRun, docRun := models4datatug.NewDetectiveDocumentRecord(act5.SpaceID, act5.Project, models4datatug.DetectiveRunsCollection, "run-id")
		pending := detective.CheckRun{ID: "run-id", Kind: "check", CheckID: "validate-invoice", ExecutionStatus: "pending"}
		if err := writeDetectiveDocument(txCtx, tx, rRun, docRun, act5.SpaceID, act5.Project, models4datatug.DetectiveRunsCollection, "run-id", 1, pending, at); err != nil {
			return err
		}

		rSnap, docSnap := models4datatug.NewDetectiveDocumentRecord(act5.SpaceID, act5.Project, models4datatug.DetectiveQuerySnapshotsCollection, snapID)
		return writeDetectiveDocumentWithExpiry(txCtx, tx, rSnap, docSnap, act5.SpaceID, act5.Project, models4datatug.DetectiveQuerySnapshotsCollection, snapID, 1, models4datatug.DetectiveQuerySnapshot{Fingerprint: "orig-fp"}, at, at.Add(time.Hour))
	})
	run5 := detective.CheckRun{ID: "run-id", CheckID: "validate-invoice"}
	snapshots5 := []hostedRunNodeSnapshot{
		{id: snapID, data: models4datatug.DetectiveQuerySnapshot{Fingerprint: "different-fp"}},
	}
	_, err = f5.detective.finalizeRun(ctx, "actor", act5, digest5, 1, run5, snapshots5)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on mismatched snapshot payload, got %v", err)
	}
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on mismatched snapshot payload, got %v", err)
	}
}

func TestDetectiveRun_MoreEdgeBranches(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
	embedded, err := NewHostedEmbeddedDemoExecutor(project.now)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = embedded.Close() }()
	service, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	_ = service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{})
	ref, _ := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "more-edges-demo"})

	// 1. maxHostedQueryBytes in runAction (line 245)
	bigQueryDef := datatug.QueryDefWithFolderPath{
		FolderPath: "detective",
		QueryDef: datatug.QueryDef{
			CreatedAt: "2026-10-01T00:00:00Z", ID: "big-query", Title: "Big Query", Type: datatug.QueryTypeTugQL,
			Text: strings.Repeat("x", maxHostedQueryBytes+10),
		},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, q := models4datatug.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, "detective", "big-query")
		*q = models4datatug.SharedProjectQuery{
			Version: 1, SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, FolderPath: "detective", QueryID: "big-query",
			Query: bigQueryDef, Revision: models4datatug.SharedProjectQueryRevision(bigQueryDef),
			UpdatedAt: time.Now().UTC(),
		}
		return tx.Insert(txCtx, r)
	})
	checkBigQ := detective.Check{
		ID: "check-big-query", Title: "Check Big Q",
		Steps: []detective.Step{{ID: "s1", Kind: "query", QueryID: "detective/big-query"}},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveChecksCollection, "check-big-query")
		return writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveChecksCollection, "check-big-query", 1, checkBigQ, time.Now().UTC())
	})
	_, err = service.Action(ctx, "actor", HostedDetectiveAction{
		Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "big-query-op",
		ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "run-check", CheckID: "check-big-query", Environment: "demo"},
	})
	if !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("expected ErrDetectiveCapacity on big query, got %v", err)
	}

	// 2. caseCohortMatchesInputs mismatch in runAction (line 265)
	caseVal := apicontract.NewStringValue("case-v")
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rCase, docCase := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "cohort-case")
		c := detective.Case{
			ID: "cohort-case", Version: 1, Status: "active",
			Context: map[string]detective.InputValue{"invoice_id": {Scalar: &caseVal}},
		}
		return writeDetectiveDocument(txCtx, tx, rCase, docCase, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "cohort-case", 1, c, time.Now().UTC())
	})
	snapVal := apicontract.NewStringValue("different-v")
	snapInputs := map[string]detective.InputValue{"invoice_id": {Scalar: &snapVal}}
	resultObj := apicontract.Result{
		Recordset: apicontract.Recordset{
			Columns: []apicontract.Column{{Name: "invoice_id", Type: "string"}},
			Rows:    [][]apicontract.TypedValue{{snapVal}},
		},
		Limitations:     []apicontract.Limitation{},
		BindingsApplied: []apicontract.Binding{},
		Provenance: apicontract.Provenance{
			Source: "fixture://admitted", QueryID: "detective/invoice-list", Mode: apicontract.ProvenanceModeLive,
			ObservedAt: time.Now().UTC().Format(time.RFC3339), ExecutionProfile: apicontract.ExecutionProfileProtected,
		},
		Execution: &apicontract.ExecutionRef{StoreID: models4datatug.FirestoreStoreID, ProjectID: ref.ProjectID, ExecutionID: "exec-cohort"},
	}
	resultBytes, _ := json.Marshal(resultObj)
	resultFP := sha256.Sum256(resultBytes)
	fpHex := hex.EncodeToString(resultFP[:])

	rQ, storedQ := models4datatug.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, "detective", "invoice-list")
	_ = service.project.db.Get(ctx, rQ)

	snapDocData := models4datatug.DetectiveQuerySnapshot{
		Version: 1, SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, QueryID: "detective/invoice-list",
		Environment: "demo", Inputs: snapInputs, Fingerprint: fpHex, Revision: storedQ.Revision,
		Result: resultBytes, ActorID: "actor", CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour),
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rSnap, docSnap := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveQuerySnapshotsCollection, "exec-cohort")
		return writeDetectiveDocumentWithExpiry(txCtx, tx, rSnap, docSnap, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveQuerySnapshotsCollection, "exec-cohort", 1, snapDocData, time.Now().UTC(), snapDocData.ExpiresAt)
	})
	_, err = service.Action(ctx, "actor", HostedDetectiveAction{
		Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "cohort-mismatch-op",
		ActionRequest: detective.ActionRequest{
			Project: ref.ProjectID, Type: "run-query-validators", QueryID: "detective/invoice-list",
			CaseID: "cohort-case", Environment: "demo",
			Execution: &apicontract.ExecutionRef{StoreID: models4datatug.FirestoreStoreID, ProjectID: ref.ProjectID, ExecutionID: "exec-cohort"},
		},
	})
	if err == nil {
		t.Fatal("expected error on case cohort mismatch with snapshot inputs")
	}

	// 3. aiConfirmation.accept error in runAction (line 276)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rRec, rec := models4datatug.NewDetectiveReceiptRecord(ref.SpaceID, ref.ProjectID, "actor", "ai-conf-op")
		*rec = models4datatug.DetectiveReceipt{
			Version: 1, SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, ActorID: "actor",
			OperationID: "ai-conf-op", Action: "ai-action",
		}
		return tx.Insert(txCtx, rRec)
	})
	aiConf := &aiRunConfirmation{
		ports:   hostedAIPorts{space: ref.SpaceID, scope: detectiveai.Scope{Actor: "actor", Project: ref.ProjectID}},
		command: detectiveai.Command{OperationID: "ai-conf-op"},
	}
	_, err = service.Action(ctx, "actor", HostedDetectiveAction{
		Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "ai-conf-error-op",
		ActionRequest: detective.ActionRequest{
			Project: ref.ProjectID, Type: "run-check", CheckID: "validate-invoice-list", Environment: "demo",
		},
		aiConfirmation: aiConf,
	})
	if err == nil {
		t.Fatal("expected error on aiConfirmation with existing receipt")
	}

	// 4. admittedHostedQuerySource error in paid runAction (line 248) and finalizeRun (line 545)
	pEnv := &mockHostedProjectEnvironmentProvider{
		fn: func(ctx context.Context, tx dal.ReadTransaction, sID, pID string) ([]HostedProjectEnvironmentBinding, error) {
			return []HostedProjectEnvironmentBinding{
				{SpaceID: sID, ProjectID: pID, Name: "prod", Sources: []HostedProjectSourceBinding{{Origin: "https://db.com", Database: "db", Collection: "col"}}},
			}, nil
		},
	}
	_ = service.ConfigurePaidEnvironments(pEnv)

	paidRef, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	paidQueryDef := datatug.QueryDefWithFolderPath{
		FolderPath: "detective",
		QueryDef: datatug.QueryDef{
			ID: "unadmitted-query", Title: "Unadmitted Query", Type: datatug.QueryTypeTugQL,
			Text: "from: {database: invoices-db, name: Invoice}\n",
		},
	}
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, q := models4datatug.NewSharedProjectQueryRecord(paidRef.SpaceID, paidRef.ProjectID, "detective", "unadmitted-query")
		*q = models4datatug.SharedProjectQuery{
			Version: 1, SpaceID: paidRef.SpaceID, ProjectID: paidRef.ProjectID, FolderPath: "detective", QueryID: "unadmitted-query",
			Query: paidQueryDef, Revision: models4datatug.SharedProjectQueryRevision(paidQueryDef),
			UpdatedAt: time.Now().UTC(),
		}
		if err := tx.Insert(txCtx, r); err != nil {
			return err
		}
		chk := detective.Check{
			ID: "paid-unadmitted-check", Title: "Paid Check",
			Steps: []detective.Step{{ID: "s1", Kind: "query", QueryID: "detective/unadmitted-query"}},
		}
		rChk, docChk := models4datatug.NewDetectiveDocumentRecord(paidRef.SpaceID, paidRef.ProjectID, models4datatug.DetectiveChecksCollection, "paid-unadmitted-check")
		return writeDetectiveDocument(txCtx, tx, rChk, docChk, paidRef.SpaceID, paidRef.ProjectID, models4datatug.DetectiveChecksCollection, "paid-unadmitted-check", 1, chk, time.Now().UTC())
	})
	_, err = service.Action(ctx, "actor", HostedDetectiveAction{
		Storage: "firestore", SpaceID: paidRef.SpaceID, OperationID: "unadmitted-paid-op",
		ActionRequest: detective.ActionRequest{Project: paidRef.ProjectID, Type: "run-check", CheckID: "paid-unadmitted-check", Environment: "prod"},
	})
	if err == nil {
		t.Fatal("expected error on unadmitted query in paid project")
	}

	// 5. admittedHostedQuerySource error on pin.Definition.Queries in finalizeRun (line 545)
	fNative, execNative := newSessionNativeExecutionFixture(t)
	execNative.principal.Executor = false // triggers ErrForbidden in CheckFenceWithReader, setting sessionFenced = true and proceeding to line 545
	execNative.fence.Identity.NativeSpaceID = paidRef.SpaceID
	execNative.fence.Identity.NativeProjectID = paidRef.ProjectID
	paidAction := execNative.action()
	paidAction.SpaceID = paidRef.SpaceID
	paidAction.Project = paidRef.ProjectID
	paidAction.Environment = "prod"
	digestPaid := execNative.fence.Identity.Digest
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rAcc, acc := models4datatug.NewDetectiveRunAcceptanceRecord(paidRef.SpaceID, paidRef.ProjectID, "actor", paidAction.OperationID)
		fence := execNative.fence
		pin := execNative.pin
		*acc = models4datatug.DetectiveRunAcceptance{
			Version: 1, SpaceID: paidRef.SpaceID, ProjectID: paidRef.ProjectID, ActorID: "actor",
			OperationID: paidAction.OperationID, RequestDigest: digestPaid, RunID: "run-id", Generation: 1,
			LeaseUntil:   time.Now().UTC().Add(detectiveRunLease),
			SessionFence: &fence,
			SessionPin:   &pin,
		}
		return tx.Insert(txCtx, rAcc)
	})
	runPaid := detective.CheckRun{ID: "run-id", CheckID: "validate-invoice"}
	_, err = service.finalizeRun(ctx, "actor", paidAction, digestPaid, 1, runPaid, nil)
	if err == nil {
		t.Fatal("expected error on unadmitted pin query in paid finalizeRun")
	}
	_ = fNative
}
