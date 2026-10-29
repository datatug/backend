package facade4datatug

import (
	"context"
	"encoding/hex"
	"reflect"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
)

const nativeSemanticReceipts = "nativeSemanticMappingReceipts"

type nativeSemanticReceipt struct {
	Version                                    int
	Actor, Space, Project, Environment, Digest string
	Response                                   dto.SaveEntityResponse
}

func (s *DetectiveService) AddNativeSemanticMapping(ctx context.Context, actor string, request models4datatug.NativeSemanticMappingRequest) (dto.SaveEntityResponse, error) {
	var out dto.SaveEntityResponse
	if !detectiveID(request.OperationID) || !detectiveID(request.EntityID) || !detectiveID(request.FieldID) || !semanticEntityRevision(request.IfMatch) {
		return out, ErrDetectiveInvalid
	}
	read, err := s.prepareNativeSemantic(ctx, actor, request.NativeSemanticScope, request.Selection.SchemaToken)
	if err != nil {
		return out, err
	}
	_, value, err := semanticSelect(ctx, actor, request.NativeSemanticScope, read, request.Selection)
	if err != nil {
		return out, err
	}
	// semanticSelect already admitted the exact existing column and its
	// nonnull value through the owning schema-typed row scanner.
	// This closed request projection contains only strings, int64, nested
	// structs and a slice of string-only bindings (including Scope's two
	// strings). It has no custom codec, interface, time, map or raw JSON.
	// JSON encoding therefore cannot fail; retain its exact normalized bytes.
	digest, _ := semanticDigest(struct {
		Actor   string
		Request models4datatug.NativeSemanticMappingRequest
	}{actor, request})
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		// Strict current full pin/context check precedes even exact success receipt.
		if e := s.fenceNativeSemantic(ctx, tx, actor, request.NativeSemanticScope, read, true); e != nil {
			return e
		}
		id := models4datatug.DetectiveProjectScopeKey("semantic-mapping", actor, request.OperationID)
		rr, doc, e := readDetectiveDocument(ctx, tx, request.SpaceID, request.ProjectID, nativeSemanticReceipts, id)
		if e != nil {
			return e
		}
		if rr.Exists() {
			var receipt nativeSemanticReceipt
			if strictAssetDecode(doc.Payload, &receipt) != nil || receipt.Version != 1 || receipt.Actor != actor || receipt.Space != request.SpaceID || receipt.Project != request.ProjectID || receipt.Environment != request.Environment || receipt.Digest != digest {
				return dto.ErrOperationConflict
			}
			revision, e := dto.ProjectAssetRevision("entity", &receipt.Response.Entity)
			if e != nil || receipt.Response.Entity.Validate() != nil || revision != receipt.Response.Revision || receipt.Response.Receipt != request.OperationID {
				return ErrDetectiveUnavailable
			}
			out = receipt.Response
			return nil
		}
		return withAssetItemsStore(tx, request.SpaceID, request.ProjectID, func(store *dalgostore.ProjectStore) error {
			current, e := loadProjectAsset(ctx, store, "entity", request.EntityID)
			if e != nil {
				return e
			}
			if current.revision != request.IfMatch {
				return dto.ErrAssetRevisionConflict
			}
			// loadProjectAsset already normalized a fresh Core-decoded private
			// entity through the canonical codec. It is not shared with the earlier
			// LoadEntities projection or the persisted assetDocument bytes.
			// Only this owned entity's selected field is changed below.
			next := *current.entity
			var field *datatug.EntityField
			for _, f := range next.Fields {
				if f != nil && f.ID == request.FieldID {
					field = f
				}
			}
			if field == nil || field.Type != string(value.Type) {
				return ErrDetectiveInvalid
			}
			target := datatug.PhysicalRef{Source: request.SourceID, Collection: request.Selection.Collection, Column: request.Selection.Column}
			// prepareNativeSemantic loaded canonical entities through Core's typed
			// asset decoder and Entity/EntityFields validation before returning.
			for _, entity := range read.entities {
				for _, f := range entity.Fields {
					for _, m := range f.Mappings {
						if reflect.DeepEqual(m, target) {
							return dto.ErrAssetRevisionConflict
						}
					}
				}
			}
			field.Mappings = append(field.Mappings, target)
			if next.Validate() != nil {
				return ErrDetectiveInvalid
			}
			_, revision, e := projectAssetJSON("entity", &next)
			if e != nil {
				return e
			}
			response := dto.SaveEntityResponse{Entity: next, Revision: revision, Receipt: request.OperationID}
			receipt := nativeSemanticReceipt{Version: 1, Actor: actor, Space: request.SpaceID, Project: request.ProjectID, Environment: request.Environment, Digest: digest, Response: response}
			if _, e = boundedJSONValue(receipt, models4datatug.MaxDetectiveRecordBytes, ErrDetectiveCapacity); e != nil {
				return e
			}
			at := s.now().UTC()
			if at.IsZero() {
				return ErrDetectiveUnavailable
			}
			persistReferences, e := prepareUnprojectedProjectWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: request.SpaceID, Project: request.ProjectID}, at)
			if e != nil {
				return e
			}
			// Core performs final capacity reads before its first write. No reads follow.
			if e = store.SaveEntity(ctx, &next); e != nil {
				return e
			}
			if e = persistReferences(); e != nil {
				return e
			}
			if e = writeDetectiveDocument(ctx, tx, rr, doc, request.SpaceID, request.ProjectID, nativeSemanticReceipts, id, 1, receipt, at); e != nil {
				return e
			}
			out = response
			return nil
		})
	})
	if err != nil {
		return dto.SaveEntityResponse{}, assetFailure(err)
	}
	return out, nil
}

func semanticEntityRevision(value string) bool {
	if !strings.HasPrefix(value, "entity1-") || len(value) != 72 {
		return false
	}
	_, err := hex.DecodeString(value[8:])
	return err == nil && strings.ToLower(value) == value
}
