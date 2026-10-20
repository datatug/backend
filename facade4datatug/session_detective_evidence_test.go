package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

func setupPendingHandoff(t *testing.T) (hostedSessionFixture, *sessioncontext.DetectiveOwner, sessioncontext.Principal, sessioncontext.AcceptedDetectiveOperation) {
	t.Helper()
	f := newHostedSessionFixture(t)
	f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: sessionInputEvidenceCollection, write: true, err: errors.New("pause handoff")}
	status, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
	if err != nil || !status.Status.Done {
		t.Fatalf("pending=%+v err=%v", status, err)
	}
	f.detective.project.db = f.db
	owner, p, accepted, err := f.bridge.resolveOperation(f.ctx, "actor", f.scope, f.request.OpID)
	if err != nil {
		t.Fatal(err)
	}
	return f, owner, p, accepted
}

type readwriteOnlyFaultDB struct {
	dal.DB
	collection string
	err        error
}

func (db readwriteOnlyFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, detectivePersistenceFaultTx{
			ReadwriteTransaction: tx,
			fault:                detectivePersistenceFaultDB{collection: db.collection, err: db.err},
		})
	}, options...)
}

func TestHostedSessionDetectiveEvidence_DeliverHandoff_EdgeCases(t *testing.T) {
	// 1. owner.ReadHandoff returns ErrNotFound (line 32-34)
	t.Run("read_handoff_not_found", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		id := accepted.Identity
		id.RunID = "missing-run-id"
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, id); err != nil {
			t.Fatalf("expected nil when handoff not found, got %v", err)
		}
	})

	// 1b. owner.ReadHandoff returns ErrInvalid (line 39)
	t.Run("read_handoff_invalid_identity_error", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		id := accepted.Identity
		id.NativeStoreID = "invalid store id with spaces"
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, id); !errors.Is(err, sessioncontext.ErrInvalid) {
			t.Fatalf("expected ErrInvalid on invalid store id, got %v", err)
		}
	})

	// 2. owner.ReadHandoff returns content denied error -> fences (line 36-38)
	t.Run("read_handoff_content_denied", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		if err := owner.Fence(f.ctx, p, accepted.Identity, "canceled"); err != nil {
			t.Fatal(err)
		}
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err != nil {
			t.Fatalf("expected nil from fence on content denied, got %v", err)
		}
	})

	// 3. handoff.ErrorCode == native_link_unavailable (line 44-46)
	t.Run("handoff_error_code_unavailable", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		repo, _, _, _, _ := f.bridge.owner(f.ctx, "actor", f.scope)
		_ = repo.Transact(f.ctx, func(tx sessioncontext.Transaction) error {
			var handoff sessioncontext.EvidenceHandoff
			v, err := tx.Load(f.ctx, sessioncontext.Outbox, accepted.Identity.RunID, &handoff)
			if err != nil {
				return err
			}
			handoff.ErrorCode = "native_link_unavailable"
			return tx.Save(f.ctx, sessioncontext.Outbox, accepted.Identity.RunID, handoff, v, "actor", accepted.Identity.SessionID)
		})
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err != nil {
			t.Fatalf("expected nil on handoff error code unavailable, got %v", err)
		}
	})

	// 4. s.owner returns error (line 48-50)
	t.Run("owner_error", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		badScope := f.scope
		badScope.Storage = "invalid-storage"
		if err := f.bridge.deliverHandoff(f.ctx, "actor", badScope, owner, p, accepted.Identity); err == nil {
			t.Fatal("expected error on invalid scope")
		}
	})

	// 5. ReadDetectiveDispatch error (line 52-54)
	t.Run("read_dispatch_error", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		repo, _, _, _, _ := f.bridge.owner(f.ctx, "actor", f.scope)
		_ = repo.Transact(f.ctx, func(tx sessioncontext.Transaction) error {
			var work sessioncontext.AcceptedDetectiveWork
			_, _ = tx.Load(f.ctx, sessioncontext.DetectiveWork, accepted.Identity.RunID, &work)
			return tx.Save(f.ctx, sessioncontext.Inputs, work.InputSnapshotID, nil, 1, "actor", accepted.Identity.SessionID)
		})
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err == nil {
			t.Fatal("expected error on missing input in ReadDetectiveDispatch")
		}
	})

	// 6. !access.CanSave -> ErrDetectiveUnauthorized -> settled failed (line 61-63, 124-126)
	t.Run("cannot_save_unauthorized", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		projectRef := projectFixtureRef(f.scope.SpaceID, f.scope.ProjectID)
		contactRef := contactFixtureRef(f.scope.SpaceID, "owner-contact")
		_ = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(string(projectRef.SpaceID), projectRef.ItemRef.ItemID)
			contactKeyRecord, _ := models4datatug.NewProjectContactLinkageRecord(contactRef)
			contactValue := new(projectContactFixture)
			contactRecord := record.NewRecordWithData(contactKeyRecord.Key(), contactValue)
			_ = tx.Get(ctx, projectRecord)
			_ = tx.Get(ctx, contactRecord)
			projectCommand := contract4linkage.RelationshipItemRolesCommand{
				ItemRef: contactRef.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{string(models4datatug.ProjectRoleViewer)}},
				Remove: &contract4linkage.RolesCommand{RolesOfItem: []string{string(models4datatug.ProjectRoleOwner)}},
			}
			contactCommand := contract4linkage.RelationshipItemRolesCommand{
				ItemRef: projectRef.ItemRef, Add: &contract4linkage.RolesCommand{RolesToItem: []string{string(models4datatug.ProjectRoleViewer)}},
				Remove: &contract4linkage.RolesCommand{RolesToItem: []string{string(models4datatug.ProjectRoleOwner)}},
			}
			_, _ = project.ApplyDirectedRelationshipAndID(sharedTestTime.Add(time.Second), "downgrade", projectRef.SpaceID, projectCommand)
			_, _ = contactValue.ApplyDirectedRelationshipAndID(sharedTestTime.Add(time.Second), "downgrade", contactRef.SpaceID, contactCommand)
			_ = tx.Set(ctx, projectRecord)
			return tx.Set(ctx, contactRecord)
		})
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err != nil {
			t.Fatalf("expected nil when handoff is settled failed, got %v", err)
		}
	})

	// 7. Acceptance completed = false -> ErrDetectiveConflict (line 68-70)
	t.Run("acceptance_not_completed", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		r, a := models4datatug.NewDetectiveRunAcceptanceRecord(accepted.Identity.NativeSpaceID, accepted.Identity.NativeProjectID, "actor", accepted.Identity.NativeOperationID)
		_ = f.db.Get(f.ctx, r)
		a.Completed = false
		_ = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, r)
		})
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("expected ErrDetectiveConflict on !a.Completed, got %v", err)
		}
	})

	// 8. Case status != active -> ErrDetectiveUnauthorized -> settled failed (line 75-77, 124-126)
	t.Run("case_not_active", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		_ = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, doc, _ := readDetectiveDocument(ctx, tx, f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveCasesCollection, "case")
			var c detective.Case
			_ = json.Unmarshal(doc.Payload, &c)
			c.Status = "archived"
			payload, _ := json.Marshal(c)
			doc.Payload = payload
			return tx.Set(ctx, r)
		})
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err != nil {
			t.Fatalf("expected nil when handoff is settled failed on archived case, got %v", err)
		}
	})

	// 9. Session not active -> ErrReadOnly settled (line 96-98, 124-126)
	t.Run("session_not_active", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		repo, _, _, _, _ := f.bridge.owner(f.ctx, "actor", f.scope)
		_ = repo.Transact(f.ctx, func(tx sessioncontext.Transaction) error {
			var sess sessioncontext.Session
			v, err := tx.Load(f.ctx, sessioncontext.Sessions, accepted.Identity.SessionID, &sess)
			if err != nil {
				return err
			}
			sess.State = "stopped"
			sess.Version = v + 1
			return tx.Save(f.ctx, sessioncontext.Sessions, accepted.Identity.SessionID, sess, v, "actor", accepted.Identity.SessionID)
		})
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err != nil {
			t.Fatalf("expected nil when handoff is settled after session not active, got %v", err)
		}
	})

	// 10. Evidence receipt already exists with matching payload -> return nil (line 114, 119)
	t.Run("evidence_already_exists_matching", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err != nil {
			t.Fatal(err)
		}
		repo, _, _, _, _ := f.bridge.owner(f.ctx, "actor", f.scope)
		_ = repo.Transact(f.ctx, func(tx sessioncontext.Transaction) error {
			var handoff sessioncontext.EvidenceHandoff
			v, err := tx.Load(f.ctx, sessioncontext.Outbox, accepted.Identity.RunID, &handoff)
			if err != nil {
				return err
			}
			handoff.State = "pending"
			return tx.Save(f.ctx, sessioncontext.Outbox, accepted.Identity.RunID, handoff, v, "actor", accepted.Identity.SessionID)
		})
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err != nil {
			t.Fatalf("expected nil on already-existing matching evidence, got %v", err)
		}
	})

	// 11. Evidence receipt exists with corrupt payload -> return ErrDetectiveConflict (line 116-118)
	t.Run("evidence_already_exists_mismatched", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		receiptID := "evidence-" + accepted.Identity.NativeOperationID[len("session-"):]
		rec, doc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, sessionInputEvidenceCollection, receiptID)
		doc.Version = 1
		doc.SpaceID = f.scope.SpaceID
		doc.ProjectID = f.scope.ProjectID
		doc.Kind = sessionInputEvidenceCollection
		doc.ID = receiptID
		doc.Revision = 1
		doc.Payload = []byte(`{"actor":"mismatched"}`)
		doc.UpdatedAt = time.Now().UTC()
		_ = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, rec)
		})
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("expected ErrDetectiveConflict on mismatched evidence, got %v", err)
		}
	})

	// 12. tx.Get on acceptance record fails -> returns err (line 65-67)
	t.Run("acceptance_get_error", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		r, _ := models4datatug.NewDetectiveRunAcceptanceRecord(accepted.Identity.NativeSpaceID, accepted.Identity.NativeProjectID, "actor", accepted.Identity.NativeOperationID)
		_ = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, r.Key())
		})
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err == nil {
			t.Fatal("expected error on missing acceptance record")
		}
	})

	// 13. Case not found in transaction -> returns err (line 72-74)
	t.Run("case_not_found", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		_ = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, _, _ := readDetectiveDocument(ctx, tx, f.scope.SpaceID, f.scope.ProjectID, models4datatug.DetectiveCasesCollection, "case")
			return tx.Delete(ctx, r.Key())
		})
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err == nil {
			t.Fatal("expected error on deleted case")
		}
	})

	// 14. Outbox load error in transaction -> returns err (line 84-86)
	t.Run("outbox_load_error", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: sessioncontext.Outbox, err: errors.New("outbox read fault")}
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err == nil {
			t.Fatal("expected error on outbox load fault")
		}
	})

	// 15. Sessions load error in transaction -> returns err (line 93-95)
	t.Run("sessions_load_error", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: sessioncontext.Sessions, err: errors.New("sessions read fault")}
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err == nil {
			t.Fatal("expected error on sessions load fault")
		}
	})

	// 16. Redaction exists -> ErrReadOnly settled (line 100-101, 124-126)
	t.Run("redaction_exists_settled", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		repo, _, _, _, _ := f.bridge.owner(f.ctx, "actor", f.scope)
		f.detective.project.db = sessionHandoffPauseDB{DB: f.db, before: func() {
			_ = repo.Transact(f.ctx, func(tx sessioncontext.Transaction) error {
				marker := sessioncontext.SessionRedaction{
					SessionID: accepted.Identity.SessionID,
					Owner:     "actor",
				}
				return tx.Save(f.ctx, sessioncontext.Redactions, accepted.Identity.SessionID, marker, 0, "actor", accepted.Identity.SessionID)
			})
		}}
		_ = f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity)
	})

	// 17. Redactions load unexpected error -> returns err (line 102-104)
	t.Run("redactions_load_error", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: sessioncontext.Redactions, err: errors.New("redactions read fault")}
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err == nil {
			t.Fatal("expected error on redactions load fault")
		}
	})

	// 18. detectiveExecutionAccess error in transaction -> returns err (line 58-60)
	t.Run("execution_access_error", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		f.detective.project.db = readwriteOnlyFaultDB{DB: f.db, collection: models4datatug.DetectiveDemoCollection, err: errors.New("admissions read fault")}
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err == nil {
			t.Fatal("expected error on admissions read fault")
		}
	})

	// 19. Evidence document read error -> returns err (line 111-113)
	t.Run("evidence_doc_read_error", func(t *testing.T) {
		f, owner, p, accepted := setupPendingHandoff(t)
		f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: sessionInputEvidenceCollection, err: errors.New("read fault")}
		if err := f.bridge.deliverHandoff(f.ctx, "actor", f.scope, owner, p, accepted.Identity); err == nil {
			t.Fatal("expected error on evidence document read error")
		}
	})
}

func TestHostedSessionDetectiveEvidence_RedactAcceptedPins_EdgeCases(t *testing.T) {
	// 1. Acceptance not found -> returns nil (line 155-157)
	t.Run("acceptance_not_found", func(t *testing.T) {
		f := newHostedSessionFixture(t)
		pinHostedOperationWithoutClaim(t, f)
		next, err := f.bridge.RedactAcceptedPins(f.ctx, "actor", f.scope, f.request.OpID, "del-op", "", 1)
		if err != nil || next != "" {
			t.Fatalf("expected nil error on acceptance not found, got %v, next=%q", err, next)
		}
	})

	// 2. a.SessionFence == nil -> ErrDetectiveConflict (line 160-162)
	t.Run("fence_nil_conflict", func(t *testing.T) {
		f := newHostedSessionFixture(t)
		pinHostedOperationWithoutClaim(t, f)
		repo, _, owner, p, _ := f.bridge.owner(f.ctx, "actor", f.scope)
		acc, _ := owner.ResolveOperation(f.ctx, p, f.request.OpID)
		fence, pinned, _, _ := owner.ClaimDispatchOnce(f.ctx, p, acc.Identity)
		exec := &sessionNativeExecution{repo: repo, owner: owner, principal: p, fence: fence, pin: pinned}
		if _, err := f.detective.Action(f.ctx, "actor", exec.action()); err != nil {
			t.Fatal(err)
		}
		r, a := models4datatug.NewDetectiveRunAcceptanceRecord(f.scope.SpaceID, f.scope.ProjectID, "actor", sessionNativeOperationID(f.scope, "actor", f.request.OpID))
		_ = f.db.Get(f.ctx, r)
		a.SessionFence = nil
		_ = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, r)
		})
		if _, err := f.bridge.RedactAcceptedPins(f.ctx, "actor", f.scope, f.request.OpID, "del-op", "", 1); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("expected ErrDetectiveConflict on nil fence, got %v", err)
		}
	})

	// 3. tx.Get error on acceptance -> returns err (line 158)
	t.Run("tx_get_error", func(t *testing.T) {
		f := newHostedSessionFixture(t)
		pinHostedOperationWithoutClaim(t, f)
		repo, _, owner, p, _ := f.bridge.owner(f.ctx, "actor", f.scope)
		acc, _ := owner.ResolveOperation(f.ctx, p, f.request.OpID)
		fence, pinned, _, _ := owner.ClaimDispatchOnce(f.ctx, p, acc.Identity)
		exec := &sessionNativeExecution{repo: repo, owner: owner, principal: p, fence: fence, pin: pinned}
		if _, err := f.detective.Action(f.ctx, "actor", exec.action()); err != nil {
			t.Fatal(err)
		}
		f.detective.project.db = detectivePersistenceFaultDB{DB: f.db, collection: models4datatug.DetectiveRunAcceptancesCollection, err: errors.New("db read failure")}
		if _, err := f.bridge.RedactAcceptedPins(f.ctx, "actor", f.scope, f.request.OpID, "del-op", "", 1); err == nil {
			t.Fatal("expected error on tx.Get failure")
		}
	})
}
