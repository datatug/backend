package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

const sessionInputEvidenceCollection = "detectiveSessionInputEvidence"

type sessionInputEvidence struct {
	Actor             string                            `json:"actor"`
	CaseID            string                            `json:"caseId"`
	NativeRunID       string                            `json:"nativeRunId"`
	NativeOperationID string                            `json:"nativeOperationId"`
	Reference         apicontract.SessionInputReference `json:"reference"`
}

// deliverHandoff persists selected input evidence after the native CaseRunLink.
// It rechecks both authorities and has its own deterministic receipt. Killing
// this phase cannot cause another source execution or create a CaseRunLink.
func (s *HostedSessionDetectiveService) deliverHandoff(ctx context.Context, actor string, scope SessionOperationScope, owner *sessioncontext.DetectiveOwner, p sessioncontext.Principal, id sessioncontext.DetectiveIdentity) error {
	handoff, version, err := owner.ReadHandoff(ctx, p, id)
	if errors.Is(err, sessioncontext.ErrNotFound) {
		return nil
	}
	if err != nil {
		if isSessionContentDenied(err) {
			return owner.Fence(ctx, p, id, "contentrevoked")
		}
		return err
	}
	if handoff.State != "pending" && handoff.State != "blocked" {
		return nil
	}
	if handoff.ErrorCode == "native_link_unavailable" || handoff.ErrorCode == "content_unavailable" {
		return nil
	}
	repo, service, _, _, err := s.owner(ctx, actor, scope)
	if err != nil {
		return err
	}
	pin, err := service.ReadDetectiveDispatch(ctx, p, id.SessionID, id.RunID)
	if err != nil {
		return err
	}
	receiptID := "evidence-" + id.NativeOperationID[len("session-"):]
	err = s.options.Detective.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := s.options.Detective.detectiveExecutionAccess(ctx, tx, actor, id.NativeSpaceID, id.NativeProjectID)
		if err != nil {
			return err
		}
		if !access.CanSave {
			return ErrDetectiveUnauthorized
		}
		r, a := models4datatug.NewDetectiveRunAcceptanceRecord(id.NativeSpaceID, id.NativeProjectID, actor, id.NativeOperationID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		if !a.Completed || a.SessionFence == nil || a.SessionFence.Identity != id || a.RunID != handoff.DetectiveRunID {
			return ErrDetectiveConflict
		}
		var current detective.Case
		if err := readDetectiveTyped(ctx, tx, id.NativeSpaceID, id.NativeProjectID, models4datatug.DetectiveCasesCollection, handoff.CaseID, &current); err != nil {
			return err
		}
		if current.Status != "active" {
			return ErrDetectiveUnauthorized
		}
		reader, err := repo.ReaderInTransaction(tx)
		if err != nil {
			return err
		}
		var currentHandoff sessioncontext.EvidenceHandoff
		currentVersion, err := reader.Load(ctx, sessioncontext.Outbox, id.RunID, &currentHandoff)
		if err != nil {
			return err
		}
		if currentVersion != version || currentHandoff != handoff || currentHandoff.SessionID != id.SessionID || currentHandoff.RunID != id.RunID || currentHandoff.InputSnapshotID != pin.Reference.InputSnapshotID || currentHandoff.CaseID != pin.Dispatch.CaseID || currentHandoff.DetectiveRunID != a.RunID || (currentHandoff.State != "pending" && currentHandoff.State != "blocked") || currentHandoff.ErrorCode == "content_unavailable" || currentHandoff.ErrorCode == "native_link_unavailable" || currentHandoff.ErrorCode == "redacted" {
			return sessioncontext.ErrReadOnly
		}
		// Dispatch fencing rejects already-settled runs. Evidence is metadata-only
		// and follows a durable CaseRunLink; recheck its session lifetime here.
		var session sessioncontext.Session
		if _, err := reader.Load(ctx, sessioncontext.Sessions, id.SessionID, &session); err != nil {
			return err
		}
		if session.ID != id.SessionID || session.Owner != actor || session.DatabaseID != p.DatabaseID || session.ProjectID != p.ProjectID || session.State != "active" || session.NativeFenceGeneration != a.SessionFence.SessionGeneration {
			return sessioncontext.ErrReadOnly
		}
		var redaction sessioncontext.SessionRedaction
		if _, err := reader.Load(ctx, sessioncontext.Redactions, id.SessionID, &redaction); err == nil {
			return sessioncontext.ErrReadOnly
		} else if !errors.Is(err, sessioncontext.ErrNotFound) {
			return err
		}
		linked, err := hasDetectiveCaseRunLink(ctx, tx, id.NativeSpaceID, id.NativeProjectID, handoff.CaseID, handoff.DetectiveRunID)
		if err != nil || !linked {
			return ErrDetectiveConflict
		}
		evidence := sessionInputEvidence{actor, handoff.CaseID, handoff.DetectiveRunID, id.NativeOperationID, pin.Reference}
		record, doc, err := readDetectiveDocument(ctx, tx, id.NativeSpaceID, id.NativeProjectID, sessionInputEvidenceCollection, receiptID)
		if err != nil {
			return err
		}
		if record.Exists() {
			var saved sessionInputEvidence
			if json.Unmarshal(doc.Payload, &saved) != nil || !reflect.DeepEqual(saved, evidence) {
				return ErrDetectiveConflict
			}
			return nil
		}
		return writeDetectiveDocument(ctx, tx, record, doc, id.NativeSpaceID, id.NativeProjectID, sessionInputEvidenceCollection, receiptID, 1, evidence, s.options.Detective.now().UTC())
	})
	if err != nil {
		if isSessionContentDenied(err) || errors.Is(err, sessioncontext.ErrReadOnly) {
			return owner.SettleHandoff(ctx, p, id, version, false, "")
		}
		return err
	}
	return owner.SettleHandoff(ctx, p, id, version, true, receiptID)
}

// RedactAcceptedPins is a bounded trusted deletion worker operation. It resumes
// with Core's opaque cursor and never deletes separately owned Case evidence or
// produced native result receipts. A first page still requires content-delete
// authorization; active account ownership alone cannot initiate deletion.
func (s *HostedSessionDetectiveService) RedactAcceptedPins(ctx context.Context, actor string, scope SessionOperationScope, operation, deleteOperation, cursor string, limit int) (string, error) {
	repo, _, owner, p, err := s.owner(ctx, actor, scope)
	if err != nil {
		return "", err
	}
	accepted, err := owner.ResolveOperation(ctx, p, operation)
	if err != nil {
		return "", err
	}
	if accepted.Identity.NativeOperationID != sessionNativeOperationID(scope, actor, operation) {
		return "", sessioncontext.ErrConflict
	}
	next, err := owner.RedactPins(ctx, p, accepted.Identity, deleteOperation, cursor, limit)
	if err != nil {
		return "", err
	}
	// Core installs the irreversible session marker before the native copy is
	// scrubbed. This read ensures a lost acknowledgement cannot recreate pins.
	if err := repo.View(ctx, func(reader sessioncontext.Reader) error {
		var marker sessioncontext.SessionRedaction
		_, err := reader.Load(ctx, sessioncontext.Redactions, accepted.Identity.SessionID, &marker)
		if err != nil {
			return err
		}
		if marker.Owner != actor || marker.Namespace != accepted.Identity.Namespace {
			return sessioncontext.ErrForbidden
		}
		return nil
	}); err != nil {
		return "", err
	}
	err = s.options.Detective.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, a := models4datatug.NewDetectiveRunAcceptanceRecord(scope.SpaceID, scope.ProjectID, actor, accepted.Identity.NativeOperationID)
		if err := tx.Get(ctx, r); err != nil {
			if record.IsNotFound(err) {
				return nil
			}
			return err
		}
		if a.SessionFence == nil || a.SessionFence.Identity != accepted.Identity {
			return ErrDetectiveConflict
		}
		a.SessionPin = nil
		a.SessionPinRedacted = true
		return tx.Set(ctx, r)
	})
	return next, err
}
