package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"reflect"
)

// This guard captures today's authority and source pointer separately from the
// historical pin. A stable reopen after a reset remains valid; a reset during
// the outside-transaction read forces a fresh request before any payload leaves.
type shippingOriginalFence struct {
	Acceptance json.RawMessage
	Receipt    json.RawMessage
	Snapshot   shippingPinnedRead
	Access     sharedProjectQueryAccess
	Current    models4datatug.ShippingSourcePin
	Query      models4datatug.SharedProjectQuery
	Session    sessioncontext.Session
}

func (s *DetectiveService) captureShippingOriginalFence(ctx context.Context, tx dal.ReadTransaction, actor string, request ShippingEvidenceOpenRequest) (shippingOriginalFence, []byte, error) {
	var out shippingOriginalFence
	snapshot, err := s.openShippingPinnedSnapshot(ctx, tx, actor, request.SpaceID, request.ProjectID, request.Environment, request.Selector.Execution)
	if err != nil {
		return out, nil, err
	}
	if _, available, err := snapshot.decoded.ResolveRowEvidence(request.Selector); err != nil || !available {
		return out, nil, ErrDetectiveSnapshot
	}
	access, err := s.detectiveExecutionAccess(ctx, tx, actor, request.SpaceID, request.ProjectID)
	if err != nil {
		return out, nil, err
	}
	current, err := s.shippingSourceInTx(ctx, tx, request.SpaceID, request.ProjectID, request.Environment, access, nil)
	if err != nil {
		return out, nil, err
	}
	// The owning pinned reader already split this immutable query identity.
	folder, leaf := snapshot.queryFolder, snapshot.queryLeaf
	record, query := models4datatug.NewSharedProjectQueryRecord(request.SpaceID, request.ProjectID, folder, leaf)
	if snapshot.Comparison == nil {
		if err = tx.Get(ctx, record); err != nil {
			return out, nil, err
		}
	}
	scope, err := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", request.ProjectID, request.SpaceID, request.ProjectID)
	if err != nil {
		return out, nil, err
	}
	repo, err := SessionNativeRepository(s.shippingSessions.options.Mounted, scope)
	if err != nil {
		return out, nil, err
	}
	reader, err := repo.ReaderInTransaction(tx)
	if err != nil {
		return out, nil, err
	}
	var session sessioncontext.Session
	if _, err = reader.Load(ctx, sessioncontext.Sessions, snapshot.Pinned.Manifest.Session.ID, &session); err != nil {
		return out, nil, err
	}
	_, blob, err := shippingLoadRevision(ctx, tx, request.SpaceID, request.ProjectID, snapshot.Pinned.SourcePin.Revision.ShippingPointer)
	if err != nil {
		return out, nil, err
	}
	out = shippingOriginalFence{Snapshot: snapshot, Access: access, Current: *current, Query: *query, Session: session}
	proof := snapshot.Pinned
	if proof.CheckRun == nil {
		acceptedRecord, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(request.SpaceID, request.ProjectID, snapshot.ActorID, proof.OperationID)
		if err = tx.Get(ctx, acceptedRecord); err != nil {
			return shippingOriginalFence{}, nil, err
		}
		out.Acceptance, err = json.Marshal(accepted)
		if err != nil {
			return shippingOriginalFence{}, nil, err
		}
	} else {
		acceptedRecord, accepted := models4datatug.NewDetectiveRunAcceptanceRecord(request.SpaceID, request.ProjectID, snapshot.ActorID, proof.OperationID)
		if err = tx.Get(ctx, acceptedRecord); err != nil {
			return shippingOriginalFence{}, nil, err
		}
		out.Acceptance, err = json.Marshal(accepted)
		if err != nil {
			return shippingOriginalFence{}, nil, err
		}
	}
	receiptRecord, receipt := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.ProjectID, snapshot.ActorID, proof.OperationID)
	if err = tx.Get(ctx, receiptRecord); err != nil {
		return shippingOriginalFence{}, nil, err
	}
	out.Receipt, err = json.Marshal(receipt)
	if err != nil {
		return shippingOriginalFence{}, nil, err
	}
	return out, blob, nil
}

func (s *DetectiveService) finishShippingOriginalOpen(ctx context.Context, actor string, request ShippingEvidenceOpenRequest, before shippingOriginalFence, prepared ShippingEvidenceOpenResponse) (ShippingEvidenceOpenResponse, error) {
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		after, _, err := s.captureShippingOriginalFence(ctx, tx, actor, request)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(before, after) {
			return ErrDetectiveConflict
		}
		return ctx.Err()
	})
	if err != nil {
		return ShippingEvidenceOpenResponse{}, err
	}
	if err = ctx.Err(); err != nil {
		return ShippingEvidenceOpenResponse{}, err
	}
	return prepared, nil
}
