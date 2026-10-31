package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
)

const projectAssetReceipts = "projectAssetReceipts"

type sharedAssetReceipt struct {
	Version                                          int `json:"version"`
	Actor, Space, Project, Environment, Kind, Digest string
	Board                                            *dto.SaveBoardResponse  `json:"board,omitempty"`
	Entity                                           *dto.SaveEntityResponse `json:"entity,omitempty"`
	Card                                             *dto.SaveCardResponse   `json:"card,omitempty"`
}

func assetRequestScope(s *DetectiveService, actor, space, project, environment string) error {
	if s == nil || s.project == nil || sharedProjectPortAbsent(s.project.db) {
		return ErrDetectiveUnavailable
	}
	if detectiveScope(actor, space, project) != nil || !detectiveID(environment) {
		return ErrDetectiveInvalid
	}
	return nil
}
func assetItemsStore(tx dal.ReadSession, space, project string) (*dalgostore.ProjectStore, error) {
	r, _ := models4datatug.NewSharedProjectRecord(space, project)
	return dalgostore.NewProjectItemsStore(tx, project, r.Key())
}
func assetFailure(err error) error {
	switch {
	case errors.Is(err, dalgostore.ErrAssetInvalid):
		return ErrDetectiveInvalid
	case errors.Is(err, dalgostore.ErrAssetLimit):
		return ErrDetectiveCapacity
	case record.IsNotFound(err):
		return ErrDetectiveUnauthorized
	default:
		return err
	}
}
func (s *DetectiveService) ReadProjectBoard(ctx context.Context, actor, space, project, environment, id string) (dto.SaveBoardResponse, error) {
	var out dto.SaveBoardResponse
	if err := assetRequestScope(s, actor, space, project, environment); err != nil {
		return out, err
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.assetAccess(ctx, tx, actor, space, project, environment, false)
		if err != nil {
			return err
		}
		return withAssetItemsStore(tx, space, project, func(store *dalgostore.ProjectStore) error {
			loaded, err := loadProjectAsset(ctx, store, "board", id)
			board := loaded.board
			if err != nil {
				return err
			}
			if err = s.admitBoard(ctx, tx, actor, space, project, environment, board, access); err != nil {
				return err
			}
			out = dto.SaveBoardResponse{Board: *board, Revision: loaded.revision}
			return nil
		})
	})
	if err != nil {
		return dto.SaveBoardResponse{}, assetFailure(err)
	}
	return out, nil
}
func (s *DetectiveService) ListProjectBoards(ctx context.Context, actor, space, project, environment string) ([]datatug.ProjBoardBrief, error) {
	out := []datatug.ProjBoardBrief{}
	if err := assetRequestScope(s, actor, space, project, environment); err != nil {
		return nil, err
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.assetAccess(ctx, tx, actor, space, project, environment, false)
		if err != nil {
			return err
		}
		return withAssetItemsStore(tx, space, project, func(store *dalgostore.ProjectStore) error {
			boards, err := store.LoadBoards(ctx)
			if err != nil {
				return err
			}
			for _, board := range boards {
				archived, err := projectObjectArchived(ctx, tx, space, project, datatug.ProjectObjectRef{Kind: "board", ID: board.ID})
				if err != nil {
					return err
				}
				if archived {
					continue
				}
				if err = s.admitBoard(ctx, tx, actor, space, project, environment, board, access); err != nil {
					return err
				}
				out = append(out, datatug.ProjBoardBrief{ProjItemBrief: board.ProjItemBrief, Parameters: board.Parameters, RequiredParams: board.RequiredParams, UpdatedAt: board.UpdatedAt})
			}
			return nil
		})
	})
	if err != nil {
		return nil, assetFailure(err)
	}
	return out, nil
}
func (s *DetectiveService) ReadProjectCard(ctx context.Context, actor, space, project, environment, id string) (dto.SaveCardResponse, error) {
	var out dto.SaveCardResponse
	if err := assetRequestScope(s, actor, space, project, environment); err != nil {
		return out, err
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.assetAccess(ctx, tx, actor, space, project, environment, false)
		if err != nil {
			return err
		}
		return withAssetItemsStore(tx, space, project, func(store *dalgostore.ProjectStore) error {
			loaded, err := loadProjectAsset(ctx, store, "card", id)
			if err != nil {
				return err
			}
			if err = s.admitCard(ctx, tx, actor, space, project, environment, loaded.card, access); err != nil {
				return err
			}
			out = dto.SaveCardResponse{Card: *loaded.card, Revision: loaded.revision}
			return nil
		})
	})
	if err != nil {
		return dto.SaveCardResponse{}, assetFailure(err)
	}
	return out, nil
}
func (s *DetectiveService) ListProjectCards(ctx context.Context, actor, space, project, environment string) ([]datatug.CardBrief, error) {
	out := []datatug.CardBrief{}
	if err := assetRequestScope(s, actor, space, project, environment); err != nil {
		return nil, err
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.assetAccess(ctx, tx, actor, space, project, environment, false)
		if err != nil {
			return err
		}
		return withAssetItemsStore(tx, space, project, func(store *dalgostore.ProjectStore) error {
			cards, err := store.LoadCards(ctx)
			if err != nil {
				return err
			}
			for _, card := range cards {
				archived, err := projectObjectArchived(ctx, tx, space, project, datatug.ProjectObjectRef{Kind: "card", ID: card.ID})
				if err != nil {
					return err
				}
				if archived {
					continue
				}
				if err = s.admitCard(ctx, tx, actor, space, project, environment, card, access); err != nil {
					// Cell matching reads this list on every grid: a card the actor
					// cannot admit (a query or source no longer visible, a definition
					// that no longer validates) is left out instead of hiding all cards.
					if errors.Is(err, ErrDetectiveInvalid) || errors.Is(err, ErrDetectiveUnauthorized) {
						continue
					}
					return err
				}
				out = append(out, card.Brief())
			}
			return nil
		})
	})
	if err != nil {
		return nil, assetFailure(err)
	}
	return out, nil
}
func (s *DetectiveService) ReadProjectEntity(ctx context.Context, actor, space, project, environment, id string) (dto.SaveEntityResponse, error) {
	var out dto.SaveEntityResponse
	if err := assetRequestScope(s, actor, space, project, environment); err != nil {
		return out, err
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.assetAccess(ctx, tx, actor, space, project, environment, false); err != nil {
			return err
		}
		return withAssetItemsStore(tx, space, project, func(store *dalgostore.ProjectStore) error {
			loaded, err := loadProjectAsset(ctx, store, "entity", id)
			entity := loaded.entity
			if err != nil {
				return err
			}
			out = dto.SaveEntityResponse{Entity: *entity, Revision: loaded.revision}
			return nil
		})
	})
	if err != nil {
		return dto.SaveEntityResponse{}, assetFailure(err)
	}
	return out, nil
}
func (s *DetectiveService) ListProjectEntities(ctx context.Context, actor, space, project, environment string) ([]datatug.ProjEntityBrief, error) {
	out := []datatug.ProjEntityBrief{}
	if err := assetRequestScope(s, actor, space, project, environment); err != nil {
		return nil, err
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.assetAccess(ctx, tx, actor, space, project, environment, false); err != nil {
			return err
		}
		return withAssetItemsStore(tx, space, project, func(store *dalgostore.ProjectStore) error {
			entities, err := store.LoadEntities(ctx)
			if err != nil {
				return err
			}
			for _, entity := range entities {
				archived, err := projectObjectArchived(ctx, tx, space, project, datatug.ProjectObjectRef{Kind: "entity", ID: entity.ID})
				if err != nil {
					return err
				}
				if archived {
					continue
				}
				out = append(out, datatug.ProjEntityBrief{ProjItemBrief: entity.ProjItemBrief})
			}
			return nil
		})
	})
	if err != nil {
		return nil, assetFailure(err)
	}
	return out, nil
}
func (s *DetectiveService) SaveProjectBoard(ctx context.Context, actor, space string, request dto.SaveBoardRequest) (dto.SaveBoardResponse, error) {
	var response dto.SaveBoardResponse
	if request.StoreID != models4datatug.FirestoreStoreID || request.Validate() != nil {
		return response, ErrDetectiveInvalid
	}
	err := s.saveProjectAsset(ctx, actor, space, request.AssetWriteCondition, "board", &request.Board, &response, nil, nil)
	if err != nil {
		return dto.SaveBoardResponse{}, err
	}
	return response, nil
}
func (s *DetectiveService) SaveProjectCard(ctx context.Context, actor, space string, request dto.SaveCardRequest) (dto.SaveCardResponse, error) {
	var response dto.SaveCardResponse
	if request.StoreID != models4datatug.FirestoreStoreID || request.Validate() != nil {
		return response, ErrDetectiveInvalid
	}
	err := s.saveProjectAsset(ctx, actor, space, request.AssetWriteCondition, "card", &request.Card, nil, nil, &response)
	if err != nil {
		return dto.SaveCardResponse{}, err
	}
	return response, nil
}
func (s *DetectiveService) SaveProjectEntity(ctx context.Context, actor, space string, request dto.SaveEntityRequest) (dto.SaveEntityResponse, error) {
	var response dto.SaveEntityResponse
	if request.StoreID != models4datatug.FirestoreStoreID || request.Validate() != nil {
		return response, ErrDetectiveInvalid
	}
	err := s.saveProjectAsset(ctx, actor, space, request.AssetWriteCondition, "entity", &request.Entity, nil, &response, nil)
	if err != nil {
		return dto.SaveEntityResponse{}, err
	}
	return response, nil
}
func (s *DetectiveService) saveProjectAsset(ctx context.Context, actor, space string, condition dto.AssetWriteCondition, kind string, asset any, boardResponse *dto.SaveBoardResponse, entityResponse *dto.SaveEntityResponse, cardResponse *dto.SaveCardResponse) error {
	if err := assetRequestScope(s, actor, space, condition.ProjectID, condition.Environment); err != nil {
		return err
	}
	body, revision, err := projectAssetJSON(kind, asset)

	if err != nil || len(body) > dalgostore.MaxProjectAssetBytes {
		return ErrDetectiveInvalid
	}

	payload, _ := json.Marshal(struct {
		Condition dto.AssetWriteCondition
		Kind      string
		Asset     any
	}{condition, kind, asset})
	digest := sha256.Sum256(payload)
	digestString := hex.EncodeToString(digest[:])
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := s.assetAccess(ctx, tx, actor, space, condition.ProjectID, condition.Environment, true)
		if err != nil {
			return err
		}
		if entity, ok := asset.(*datatug.Entity); ok {
			_, native, readErr := readNativeEntityDefinition(ctx, tx, space, condition.ProjectID, entity.ID)
			if readErr != nil && !record.IsNotFound(readErr) {
				return readErr
			}
			if readErr == nil && (native.CloneReadOnly || len(native.CloneDefinition) > 0) {
				return ErrProjectAssetReadOnly
			}
		}
		if board, ok := asset.(*datatug.Board); ok {
			if err = s.admitBoard(ctx, tx, actor, space, condition.ProjectID, condition.Environment, board, access); err != nil {
				return err
			}
		}
		if card, ok := asset.(*datatug.Card); ok {
			if err = s.admitCard(ctx, tx, actor, space, condition.ProjectID, condition.Environment, card, access); err != nil {
				return err
			}
		}
		receiptID := models4datatug.DetectiveProjectScopeKey("asset-operation", actor, condition.OperationID)
		rr, doc, err := readDetectiveDocument(ctx, tx, space, condition.ProjectID, projectAssetReceipts, receiptID)
		if err != nil {
			return err
		}
		if rr.Exists() {
			var receipt sharedAssetReceipt
			if strictAssetDecode(doc.Payload, &receipt) != nil || receipt.Version != 1 || receipt.Actor != actor || receipt.Space != space || receipt.Project != condition.ProjectID || receipt.Environment != condition.Environment || receipt.Kind != kind || receipt.Digest != digestString {
				return dto.ErrOperationConflict
			}
			if boardResponse != nil {
				if receipt.Board == nil || receipt.Board.Board.Validate() != nil || receipt.Board.Receipt != condition.OperationID {
					return ErrDetectiveUnavailable
				}
				revision, revisionErr := dto.ProjectAssetRevision("board", &receipt.Board.Board)
				if revisionErr != nil || revision != receipt.Board.Revision {
					return ErrDetectiveUnavailable
				}
				*boardResponse = *receipt.Board
			} else if cardResponse != nil {
				if receipt.Card == nil || receipt.Card.Card.Validate() != nil || receipt.Card.Receipt != condition.OperationID {
					return ErrDetectiveUnavailable
				}
				revision, revisionErr := dto.ProjectAssetRevision("card", &receipt.Card.Card)
				if revisionErr != nil || revision != receipt.Card.Revision {
					return ErrDetectiveUnavailable
				}
				*cardResponse = *receipt.Card
			} else {
				if receipt.Entity == nil || receipt.Entity.Entity.Validate() != nil || receipt.Entity.Receipt != condition.OperationID {
					return ErrDetectiveUnavailable
				}
				revision, revisionErr := dto.ProjectAssetRevision("entity", &receipt.Entity.Entity)
				if revisionErr != nil || revision != receipt.Entity.Revision {
					return ErrDetectiveUnavailable
				}
				*entityResponse = *receipt.Entity
			}
			return nil
		}
		return withAssetItemsStore(tx, space, condition.ProjectID, func(store *dalgostore.ProjectStore) error {

			var id string
			switch value := asset.(type) {
			case *datatug.Board:
				id = value.ID
			case *datatug.Entity:
				id = value.ID
			case *datatug.Card:
				id = value.ID
			}
			current, readErr := loadProjectAsset(ctx, store, kind, id)
			exists := readErr == nil
			if readErr != nil && !record.IsNotFound(readErr) {
				return readErr
			}
			if condition.IfNoneMatch && exists || !condition.IfNoneMatch && (!exists || current.revision != condition.IfMatch) {
				return dto.ErrAssetRevisionConflict
			}

			at := s.now().UTC()
			if at.IsZero() {
				return ErrDetectiveUnavailable
			}
			// Card persistence stamps CreatedAt. Finalize it before computing the
			// response/receipt revision, retaining the original request digest above.
			if card, ok := asset.(*datatug.Card); ok {
				datatug.StampCardCreatedAt(card, current.card, at)
				if _, revision, err = projectAssetJSON(kind, card); err != nil {
					return err
				}
			}
			// The store's own bounded capacity reads also occur before its only write.
			// Receipt encoding is completed before that write so no later read is needed.
			receipt := sharedAssetReceipt{Version: 1, Actor: actor, Space: space, Project: condition.ProjectID, Environment: condition.Environment, Kind: kind, Digest: digestString}
			switch value := asset.(type) {
			case *datatug.Board:
				receipt.Board = &dto.SaveBoardResponse{Board: *value, Revision: revision, Receipt: condition.OperationID}
			case *datatug.Entity:
				receipt.Entity = &dto.SaveEntityResponse{Entity: *value, Revision: revision, Receipt: condition.OperationID}
			case *datatug.Card:
				receipt.Card = &dto.SaveCardResponse{Card: *value, Revision: revision, Receipt: condition.OperationID}
			}
			encoded, err := detectiveJSON(receipt)
			if err != nil || len(encoded) > models4datatug.MaxDetectiveRecordBytes {
				return ErrDetectiveCapacity
			}
			persistReferences, err := s.project.prepareDefinitionWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: space, Project: condition.ProjectID, Environment: condition.Environment}, datatug.ProjectObjectRef{Kind: kind, ID: id}, asset, at)
			if err != nil {
				return err
			}
			// All rights/source/receipt/condition reads have completed. Core performs
			// its capacity admission before writing; no read follows that first write.
			switch value := asset.(type) {
			case *datatug.Board:
				err = store.SaveBoard(ctx, value)
			case *datatug.Entity:
				err = store.SaveEntity(ctx, value)
			case *datatug.Card:
				err = store.SaveCard(ctx, value)
			}
			if err != nil {
				return err
			}
			// Save performs its own capacity reads before its physical write. The
			// prepared fence is write-only, so it can now share the same commit.
			if err = persistReferences(); err != nil {
				return err
			}
			if err = writeDetectiveDocument(ctx, tx, rr, doc, space, condition.ProjectID, projectAssetReceipts, receiptID, 1, receipt, at); err != nil {
				return err
			}
			switch {
			case boardResponse != nil:
				*boardResponse = *receipt.Board
			case cardResponse != nil:
				*cardResponse = *receipt.Card
			default:
				*entityResponse = *receipt.Entity
			}
			return nil
		})
	})
	if err != nil {
		return assetFailure(err)
	}
	return nil
}

// withAssetItemsStore keeps scope construction at one explicit failure boundary.
func withAssetItemsStore(tx dal.ReadSession, space, project string, work func(*dalgostore.ProjectStore) error) error {
	store, err := assetItemsStore(tx, space, project)
	if err != nil {
		return err
	}
	return work(store)
}

type loadedProjectAsset struct {
	board    *datatug.Board
	entity   *datatug.Entity
	card     *datatug.Card
	revision string
}

func loadProjectAsset(ctx context.Context, store *dalgostore.ProjectStore, kind, id string) (loaded loadedProjectAsset, err error) {
	var value any
	switch kind {
	case "board":
		loaded.board, err = store.LoadBoard(ctx, id)
		value = loaded.board
	case "entity":
		loaded.entity, err = store.LoadEntity(ctx, id)
		value = loaded.entity
	case "card":
		loaded.card, err = store.LoadCard(ctx, id)
		value = loaded.card
	default:
		return loaded, dto.ErrUnsupportedCapability
	}
	if err != nil {
		return loaded, err
	}
	_, loaded.revision, err = projectAssetJSON(kind, value)
	return loaded, err
}

// projectAssetJSON is the one canonical encoding/revision failure boundary.
func projectAssetJSON(kind string, asset any) (body []byte, revision string, err error) {
	body, err = json.Marshal(asset)
	if err != nil {
		return nil, "", err
	}
	if len(body) > dalgostore.MaxProjectAssetBytes || normalizeProjectAsset(body, asset) != nil {
		return nil, "", ErrDetectiveInvalid
	}
	revision, err = dto.ProjectAssetRevision(kind, asset)
	return body, revision, err
}

// normalizeProjectAsset preserves exact JSON numbers for direct Go callers too.
// The serving request is a private copy; failed decoding never reaches a write.
func normalizeProjectAsset(body []byte, asset any) error {
	switch value := asset.(type) {
	case *datatug.Board:
		return normalizeAssetValue(body, value)
	case *datatug.Entity:
		return normalizeAssetValue(body, value)
	case *datatug.Card:
		return normalizeAssetValue(body, value)
	default:
		return ErrDetectiveInvalid
	}
}

func normalizeAssetValue[T any](body []byte, value *T) error {
	var decoded T
	if err := strictAssetDecode(body, &decoded); err != nil {
		return err
	}
	*value = decoded
	return nil
}

// Resolve a typed hosted asset through the same fixed owning root. Shared
// definition/favorite readers preserve constructor and load errors identically.
func loadHostedProjectAsset(ctx context.Context, tx dal.ReadSession, space, project, kind, id string) (loadedProjectAsset, error) {
	store, err := assetItemsStore(tx, space, project)
	if err != nil {
		return loadedProjectAsset{}, err
	}
	return loadProjectAsset(ctx, store, kind, id)
}
