package facade4datatug

import (
	"context"
	"errors"
	"io"
	"reflect"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/incidents"
)

type ShippingSourceOperationOpenRequest struct {
	SpaceID     string                       `json:"spaceID"`
	ProjectID   string                       `json:"projectId"`
	Environment string                       `json:"environment"`
	Reference   incidents.SourceOperationRef `json:"reference"`
}
type ShippingSourceOperationOpenResponse struct {
	Reference incidents.SourceOperationRef   `json:"reference"`
	Receipt   models4datatug.ShippingReceipt `json:"receipt"`
}
type ShippingSourceOperationSummary struct {
	Reference  incidents.SourceOperationRef `json:"reference"`
	Action     string                       `json:"action"`
	Outcome    string                       `json:"outcome"`
	AcceptedAt time.Time                    `json:"acceptedAt"`
}
type ShippingSourceOperationsResponse struct {
	Operations []ShippingSourceOperationSummary `json:"operations"`
}

// This metadata-only authority check deliberately does not reopen every blob in
// discovery. Historical receipts need today's publication and native rights,
// but their immutable result never has to equal today's source pointer.
type shippingOperationAuthority struct {
	Access      sharedProjectQueryAccess
	Publication models4datatug.ShippingPublication
	Source      shippingSource
}

func (s *DetectiveService) shippingOperationAccess(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string) (shippingOperationAuthority, error) {
	var out shippingOperationAuthority
	if s.shippingSessions == nil || s.shippingSessions.options.ActiveAccount == nil || s.shippingAccountDB == nil || !sameNativePort(s.shippingAccountDB, s.shippingSessions.options.Mounted.DB()) {
		return out, ErrDetectiveUnavailable
	}
	// Reuse the native host's existing provider/native-account checker with
	// this exact owning reader. It must not start a nested readonly transaction.
	reader := &nativeSessionAccountReadTransaction{ReadTransaction: tx}
	accountCtx := dal.NewContextWithTransaction(ctx, reader)
	accountCtx = context.WithValue(accountCtx, sessionNativeAuthorizationKey{}, sessionNativeAuthorization{Actor: actor, Database: s.shippingAccountDB, Reader: reader})
	if err := s.shippingSessions.RequireActiveAccount(accountCtx, actor); err != nil {
		return out, err
	}
	access, err := s.detectiveExecutionAccess(ctx, tx, actor, space, project)
	if err != nil {
		return out, err
	}
	if !s.shippingSQL || !shippingNativeEnvironment(access, environment) {
		return out, ErrDetectiveUnauthorized
	}
	if err = s.shippingAccess(ctx, tx, actor, space, project, false); err != nil {
		return out, err
	}
	r, err := shippingGet(ctx, tx, shippingKey(space, project, "shippingPublications", environment), &out.Publication)
	if err != nil {
		return out, err
	}
	if !r.Exists() || !shippingValidPublication(out.Publication, environment) || !out.Publication.Enabled {
		return out, ErrDetectiveUnauthorized
	}
	r, out.Source, err = shippingLoadSource(ctx, tx, models4datatug.ShippingAction{SpaceID: space, ProjectID: project})
	if err != nil {
		return out, err
	}
	if !r.Exists() {
		return out, ErrDetectiveUnavailable
	}
	out.Access = access
	return out, nil
}
func shippingOperationReference(space, project string, receipt models4datatug.ShippingReceipt) (incidents.SourceOperationRef, error) {
	ref := incidents.SourceOperationRef{StoreID: models4datatug.FirestoreStoreID, SpaceID: space, ProjectID: project, SourceID: models4datatug.ShippingSourceID, ReceiptActorID: receipt.ActorID, OperationID: receipt.OperationID, RequestSHA256: receipt.RequestSHA256, Result: incidents.SourceOperationResult{Generation: receipt.Revision.Generation, Revision: receipt.Revision.Revision, SHA256: receipt.Revision.SHA256}}
	if ref.Validate() != nil || !shippingValidRevision(receipt.Revision) || !detectiveID(receipt.Revision.ActorID) || receipt.AcceptedAt.IsZero() || receipt.AcceptedAt.Location() != time.UTC || receipt.Revision.AcceptedAt.After(receipt.AcceptedAt) {
		return ref, ErrDetectiveUnavailable
	}
	switch receipt.Action {
	case "initialize", "reset", "correct", "replay":
	default:
		return ref, ErrDetectiveUnavailable
	}
	if receipt.Outcome != "applied" && receipt.Outcome != "already-applied" {
		return ref, ErrDetectiveUnavailable
	}
	if receipt.Outcome == "applied" && (receipt.Revision.ActorID != receipt.ActorID || !receipt.Revision.AcceptedAt.Equal(receipt.AcceptedAt)) {
		return ref, ErrDetectiveUnavailable
	}
	return ref, nil
}

// readShippingSourceOperation is also the Incident reference authorization seam.
// All selected bytes are verified by the existing immutable revision owner.
func (s *DetectiveService) readShippingSourceOperation(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, ref incidents.SourceOperationRef) (ShippingSourceOperationOpenResponse, shippingOperationAuthority, error) {
	var out ShippingSourceOperationOpenResponse
	var authority shippingOperationAuthority
	if ref.Validate() != nil || ref.StoreID != models4datatug.FirestoreStoreID || ref.SpaceID != space || ref.ProjectID != project || ref.SourceID != models4datatug.ShippingSourceID {
		return out, authority, ErrDetectiveInvalid
	}
	if ref.ReceiptActorID != actor {
		return out, authority, ErrDetectiveUnauthorized
	}
	var err error
	authority, err = s.shippingOperationAccess(ctx, tx, actor, space, project, environment)
	if err != nil {
		return out, authority, err
	}
	var receipt models4datatug.ShippingReceipt
	r, err := shippingGet(ctx, tx, shippingKey(space, project, "shippingActionReceipts", shippingHash([]byte(actor+"\x00"+ref.OperationID))), &receipt)
	if err != nil {
		return out, authority, err
	}
	actual, e := shippingOperationReference(space, project, receipt)
	if !r.Exists() || e != nil || actual != ref {
		return out, authority, ErrDetectiveUnavailable
	}
	meta, _, err := shippingLoadRevision(ctx, tx, space, project, receipt.Revision.ShippingPointer)
	if err != nil {
		return out, authority, err
	}
	if !reflect.DeepEqual(meta, receipt.Revision) {
		return out, authority, ErrDetectiveUnavailable
	}
	return ShippingSourceOperationOpenResponse{ref, receipt}, authority, nil
}
func (s *DetectiveService) OpenShippingSourceOperation(ctx context.Context, actor string, request ShippingSourceOperationOpenRequest) (ShippingSourceOperationOpenResponse, error) {
	var out ShippingSourceOperationOpenResponse
	if shippingScope(s, actor, request.SpaceID, request.ProjectID, models4datatug.ShippingSourceID) != nil || !detectiveID(request.Environment) {
		return out, ErrDetectiveInvalid
	}
	var before shippingOperationAuthority
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		out, before, e = s.readShippingSourceOperation(ctx, tx, actor, request.SpaceID, request.ProjectID, request.Environment, request.Reference)
		return e
	})
	if err != nil {
		return ShippingSourceOperationOpenResponse{}, err
	}
	// Reopen under fresh rights and compare the exact receipt, metadata and
	// contemporary authority. Stable historical opens survive an earlier reset;
	// source/rights/receipt movement during this open does not leak a stale DTO.
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		after, authority, e := s.readShippingSourceOperation(ctx, tx, actor, request.SpaceID, request.ProjectID, request.Environment, request.Reference)
		if e != nil {
			return e
		}
		if !reflect.DeepEqual(out, after) || !reflect.DeepEqual(before, authority) {
			return ErrDetectiveConflict
		}
		return ctx.Err()
	})
	if err != nil {
		return ShippingSourceOperationOpenResponse{}, err
	}
	if err = ctx.Err(); err != nil {
		return ShippingSourceOperationOpenResponse{}, err
	}
	return out, nil
}
func (s *DetectiveService) readShippingSourceOperations(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string) (out ShippingSourceOperationsResponse, authority shippingOperationAuthority, err error) {
	out.Operations = []ShippingSourceOperationSummary{}
	authority, err = s.shippingOperationAccess(ctx, tx, actor, space, project, environment)
	if err != nil {
		return out, authority, err
	}
	err = func() (err error) {
		const collection = "shippingActionReceipts"
		const limit = models4datatug.ShippingMaxGenerations * models4datatug.ShippingMaxReceipts
		parent := shippingKey(space, project, collection, "anchor").Parent()
		query := dal.From(dal.NewCollectionRef(collection, "", parent)).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(limit + 1).SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey(collection, reflect.String, new(models4datatug.ShippingReceipt))
		})
		reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, reader.Close(), ctx.Err()) }()
		metadata := map[models4datatug.ShippingPointer]models4datatug.ShippingRevision{}
		for count := 0; ; count++ {
			row, e := reader.Next()
			if errors.Is(e, dal.ErrNoMoreRecords) || errors.Is(e, io.EOF) {
				return nil
			}
			if e != nil {
				return e
			}
			if count >= limit {
				return ErrDetectiveCapacity
			}
			receipt, ok := row.Data().(*models4datatug.ShippingReceipt)
			if !ok {
				return ErrDetectiveUnavailable
			}
			ref, e := shippingOperationReference(space, project, *receipt)
			if e != nil || !reflect.DeepEqual(row.Key(), shippingKey(space, project, collection, shippingHash([]byte(receipt.ActorID+"\x00"+receipt.OperationID)))) {
				return ErrDetectiveUnavailable
			}
			if receipt.ActorID != actor {
				continue
			}
			meta, found := metadata[receipt.Revision.ShippingPointer]
			if !found {
				var value models4datatug.ShippingRevision
				mr, e := shippingGet(ctx, tx, shippingRevisionKey(space, project, receipt.Revision.Generation, "shippingRevisions", receipt.Revision.Revision), &value)
				if e != nil {
					return e
				}
				if !mr.Exists() || !shippingValidRevision(value) {
					return ErrDetectiveUnavailable
				}
				meta = value
				metadata[receipt.Revision.ShippingPointer] = meta
			}
			if !reflect.DeepEqual(meta, receipt.Revision) {
				return ErrDetectiveUnavailable
			}
			out.Operations = append(out.Operations, ShippingSourceOperationSummary{ref, receipt.Action, receipt.Outcome, receipt.AcceptedAt})
		}
	}()
	return out, authority, err
}
func (s *DetectiveService) ShippingSourceOperations(ctx context.Context, actor, space, project, environment string) (ShippingSourceOperationsResponse, error) {
	var out ShippingSourceOperationsResponse
	if shippingScope(s, actor, space, project, models4datatug.ShippingSourceID) != nil || !detectiveID(environment) {
		return out, ErrDetectiveInvalid
	}
	var before shippingOperationAuthority
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		out, before, e = s.readShippingSourceOperations(ctx, tx, actor, space, project, environment)
		return e
	})
	if err != nil {
		return ShippingSourceOperationsResponse{}, err
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		after, authority, e := s.readShippingSourceOperations(ctx, tx, actor, space, project, environment)
		if e != nil {
			return e
		}
		if !reflect.DeepEqual(out, after) || !reflect.DeepEqual(before, authority) {
			return ErrDetectiveConflict
		}
		return ctx.Err()
	})
	if err != nil {
		return ShippingSourceOperationsResponse{}, err
	}
	if err = ctx.Err(); err != nil {
		return ShippingSourceOperationsResponse{}, err
	}
	return out, nil
}
