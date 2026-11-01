package facade4datatug

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

const projectMeaningsCollection = "projectMeanings"
const projectMeaningsDocumentID = "catalog"

// Pure projection ports keep provider failure tests at the storage boundary.
var projectMeaningProjection = datatug.BuildProjectMeaningsCatalog
var projectMeaningBoardSource = datatug.MeaningBoardSourceFromBoard

func projectMeaningScope(space, project string) datatug.MeaningScope {
	return datatug.MeaningScope{Storage: models4datatug.FirestoreStoreID, Project: project, SpaceID: space}
}

// readProjectMeanings also reads a missing document. Every query save shares
// this transaction fence with catalog changes, including the first definition.
func readProjectMeanings(ctx context.Context, tx dal.ReadTransaction, space, project string) (record.Record, *models4datatug.DetectiveDocument, datatug.ProjectMeaningsDocument, error) {
	r, stored, err := readDetectiveDocument(ctx, tx, space, project, projectMeaningsCollection, projectMeaningsDocumentID)
	document := datatug.ProjectMeaningsDocument{Version: 1, Entities: []datatug.MeaningEntity{}}
	if err != nil {
		return r, stored, document, err
	}
	if r.Exists() && (strictAssetDecode(stored.Payload, &document) != nil || document.Validate() != nil) {
		return r, stored, document, ErrSharedProjectQueryUnavailable
	}
	return r, stored, document, nil
}

func (s *SharedProjectService) meaningAccess(ctx context.Context, tx dal.ReadTransaction, actor, space, project string, write bool) (bool, error) {
	access, err := s.readProjectAccessAdmittingPrivateOwner(ctx, tx, actor, space, project, write)
	if err != nil {
		return false, err
	}
	// Demo definitions are immutable, even for a demo owner with query-save rights.
	if access.Demo {
		if write {
			return false, datatug.ErrMeaningReadOnly
		}
		return false, nil
	}
	if !access.CanSave {
		return false, nil
	}
	at := s.now().UTC()
	if at.IsZero() {
		return false, ErrSharedProjectQueryUnavailable
	}
	err = s.verifyQueryProjectWriteService(ctx, tx, access, at)
	if err == nil {
		return true, nil
	}
	if !write && (errors.Is(err, ErrBusinessServiceEnded) || errors.Is(err, ErrBusinessServiceUnproved) || errors.Is(err, ErrPlanEffectUnproved) || errors.Is(err, ErrSharedProjectUnauthorized)) {
		return false, nil
	}
	return false, err
}

func (s *SharedProjectService) ReadProjectMeanings(ctx context.Context, actor, space, project string) (datatug.ProjectMeaningsCatalog, error) {
	return s.readProjectMeanings(ctx, actor, space, project, nil)
}
func (s *DetectiveService) ReadProjectMeanings(ctx context.Context, actor, space, project string) (datatug.ProjectMeaningsCatalog, error) {
	if s == nil {
		return datatug.ProjectMeaningsCatalog{}, ErrSharedProjectQueryUnavailable
	}
	return s.project.readProjectMeanings(ctx, actor, space, project, s)
}
func (s *SharedProjectService) readProjectMeanings(ctx context.Context, actor, space, project string, assets *DetectiveService) (datatug.ProjectMeaningsCatalog, error) {
	return s.readProjectMeaningProjection(ctx, actor, space, project, assets, false)
}

// ReadProjectMeaningDiscovery keeps the full catalog's reference revision and
// capabilities while excluding archived definitions from ordinary browsing.
func (s *SharedProjectService) ReadProjectMeaningDiscovery(ctx context.Context, actor, space, project string) (datatug.ProjectMeaningsCatalog, error) {
	return s.readProjectMeaningProjection(ctx, actor, space, project, nil, true)
}

func (s *DetectiveService) ReadProjectMeaningDiscovery(ctx context.Context, actor, space, project string) (datatug.ProjectMeaningsCatalog, error) {
	if s == nil {
		return datatug.ProjectMeaningsCatalog{}, ErrSharedProjectQueryUnavailable
	}
	return s.project.readProjectMeaningProjection(ctx, actor, space, project, s, true)
}

func (s *SharedProjectService) readProjectMeaningProjection(ctx context.Context, actor, space, project string, assets *DetectiveService, discovery bool) (datatug.ProjectMeaningsCatalog, error) {
	var out datatug.ProjectMeaningsCatalog
	if s == nil || !validSharedProjectQueryRequest(ctx, actor, space, project) || sharedProjectPortAbsent(s.db) {
		return out, ErrSharedProjectQueryInvalid
	}
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		writable, err := s.meaningAccess(ctx, tx, actor, space, project, false)
		if err != nil {
			return err
		}
		_, _, doc, err := readProjectMeanings(ctx, tx, space, project)
		if err != nil {
			return err
		}
		queries, boards, err := scanProjectMeaningSources(ctx, tx, space, project, s.meaningBoardFilter(ctx, tx, actor, space, project, assets))
		if err != nil {
			return err
		}
		out, err = projectMeaningProjection(doc, queries, boards, projectMeaningScope(space, project), writable, true)
		if err == nil && discovery {
			shards := map[byte]bool{}
			for _, entity := range out.Entities {
				shards[projectLifecycleShard(meaningDiscoveryRef(entity.MeaningIdentity))] = true
				for _, resource := range entity.Resources {
					shards[projectLifecycleShard(datatug.ProjectObjectRef{Kind: resource.Kind, ID: resource.ID})] = true
				}
				for _, field := range entity.Fields {
					shards[projectLifecycleShard(meaningDiscoveryRef(field.MeaningIdentity))] = true
					for _, resource := range field.Resources {
						shards[projectLifecycleShard(datatug.ProjectObjectRef{Kind: resource.Kind, ID: resource.ID})] = true
					}
				}
			}
			state, stateErr := readProjectLifecycleState(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: space, Project: project}, shards)
			if stateErr != nil {
				return stateErr
			}
			out = ProjectMeaningDiscoveryProjection(out, state.archived)
		}
		return err
	})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return datatug.ProjectMeaningsCatalog{}, err
	}
	return out, err
}

func (s *SharedProjectService) ChangeProjectMeanings(ctx context.Context, actor, space, project string, request datatug.ProjectMeaningWrite) (datatug.ProjectMeaningAck, error) {
	return s.changeProjectMeanings(ctx, actor, space, project, request, nil)
}
func (s *DetectiveService) ChangeProjectMeanings(ctx context.Context, actor, space, project string, request datatug.ProjectMeaningWrite) (datatug.ProjectMeaningAck, error) {
	if s == nil {
		return datatug.ProjectMeaningAck{}, ErrSharedProjectQueryUnavailable
	}
	return s.project.changeProjectMeanings(ctx, actor, space, project, request, s)
}
func (s *SharedProjectService) changeProjectMeanings(ctx context.Context, actor, space, project string, request datatug.ProjectMeaningWrite, assets *DetectiveService) (datatug.ProjectMeaningAck, error) {
	var out datatug.ProjectMeaningAck
	if s == nil || !validSharedProjectQueryRequest(ctx, actor, space, project) || sharedProjectPortAbsent(s.db) || len(request.OperationID) < 8 || len(request.OperationID) > 128 {
		return out, ErrSharedProjectQueryInvalid
	}
	// Pure receipts are project-local; namespace operation IDs by authenticated actor.
	operationID := request.OperationID
	request.OperationID = MeaningActorOperationID(actor, request.OperationID)
	err := s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		writable, err := s.meaningAccess(ctx, tx, actor, space, project, true)
		if err != nil {
			return err
		}
		r, stored, doc, err := readProjectMeanings(ctx, tx, space, project)
		if err != nil {
			return err
		}
		queries, boards, err := scanProjectMeaningSources(ctx, tx, space, project, s.meaningBoardFilter(ctx, tx, actor, space, project, assets))
		if err != nil {
			return err
		}
		catalog, err := projectMeaningProjection(doc, queries, boards, projectMeaningScope(space, project), writable, true)
		if err != nil {
			return err
		}
		next, ack, err := datatug.ApplyProjectMeaningChange(doc, catalog, request)
		if err != nil {
			if errors.Is(err, datatug.ErrProjectUsageIncomplete) || errors.Is(err, datatug.ErrProjectObjectReferenced) || errors.Is(err, datatug.ErrMeaningConflict) || errors.Is(err, datatug.ErrMeaningReferenced) || errors.Is(err, datatug.ErrMeaningIncomplete) || errors.Is(err, datatug.ErrMeaningOperationConflict) || errors.Is(err, datatug.ErrMeaningReadOnly) {
				return err
			}
			return ErrSharedProjectQueryInvalid
		}
		ack.Catalog, err = projectMeaningProjection(next, queries, boards, projectMeaningScope(space, project), writable, true)
		if err != nil {
			return err
		}
		// Capacity is checked before the first write; receipts and definitions commit together.
		encoded, err := detectiveJSON(next)
		if err != nil || len(encoded) > models4datatug.MaxDetectiveRecordBytes {
			return ErrDetectiveCapacity
		}
		// A long complete scan cannot extend an expiring paid write grant.
		if _, err = s.meaningAccess(ctx, tx, actor, space, project, true); err != nil {
			return err
		}
		// Core has verified the actor-scoped receipt and exact request digest.
		// A lost-response retry acknowledges retained success without new writes.
		if _, replay := doc.Receipts[request.OperationID]; replay {
			ack.Receipt = operationID
			out = ack
			return nil
		}
		persistReferences, err := prepareUnprojectedProjectWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: space, Project: project}, s.now().UTC())
		if err != nil {
			return err
		}
		if err = persistReferences(); err != nil {
			return err
		}
		if err = writeDetectiveDocument(ctx, tx, r, stored, space, project, projectMeaningsCollection, projectMeaningsDocumentID, stored.Revision+1, next, s.now().UTC()); err != nil {
			return err
		}
		ack.Receipt = operationID
		out = ack
		return nil
	})
	return out, err
}

// The ordinary shared-query read policy authorizes the complete project rather
// than a caller-selected environment. The +1 bounded scan must reach EOF;
// overflow, malformed storage and unsupported widget sources fail closed.
func scanProjectMeaningSources(ctx context.Context, tx dal.ReadTransaction, space, project string, boardFilters ...func(*datatug.Board) bool) ([]datatug.MeaningQuerySource, []datatug.MeaningBoardSource, error) {
	projectRecord, _ := models4datatug.NewSharedProjectRecord(space, project)
	query := dal.From(dal.NewCollectionRef(models4datatug.SharedProjectQueriesCollection, "", projectRecord.Key())).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(maxSharedProjectQueryList + 1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(models4datatug.SharedProjectQueriesCollection, reflect.String, new(models4datatug.SharedProjectQuery))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = reader.Close() }()
	queries := []datatug.MeaningQuerySource{}
	for {
		row, err := reader.Next()
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		if len(queries) >= maxSharedProjectQueryList {
			return nil, nil, datatug.ErrMeaningIncomplete
		}
		stored, ok := row.Data().(*models4datatug.SharedProjectQuery)
		if !ok || stored.Validate() != nil || stored.SpaceID != space || stored.ProjectID != project {
			return nil, nil, ErrSharedProjectQueryUnavailable
		}
		id := stored.Query.ID
		if folder := strings.Trim(stored.Query.FolderPath, "/"); folder != "" && folder != "~" {
			id = folder + "/" + id
		}
		queries = append(queries, datatug.MeaningQuerySource{ID: id, Title: stored.Query.Title, SemanticModel: stored.Query.SemanticModel})
	}
	store, err := assetItemsStore(tx, space, project)
	if err != nil {
		return nil, nil, err
	}
	values, err := store.LoadBoards(ctx)
	if err != nil {
		return nil, nil, datatug.ErrMeaningIncomplete
	}
	boards := make([]datatug.MeaningBoardSource, 0, len(values))
	for _, b := range values {
		source, err := projectMeaningBoardSource(*b)
		if err != nil {
			return nil, nil, datatug.ErrMeaningIncomplete
		}
		if len(boardFilters) > 0 && boardFilters[0](b) {
			boards = append(boards, source)
		}
	}
	return queries, boards, nil
}

// Board metadata has the same disclosure boundary as ListProjectBoards: every
// referenced query must be admitted in one actual environment. Internal query
// scanning remains complete even when an entire board is hidden from display.
func (s *SharedProjectService) meaningBoardFilter(ctx context.Context, tx dal.ReadTransaction, actor, space, project string, assets *DetectiveService) func(*datatug.Board) bool {
	if assets == nil {
		assets = &DetectiveService{project: s, now: s.now}
	}
	access, err := assets.detectiveAccess(ctx, tx, actor, space, project, false)
	return func(board *datatug.Board) bool {
		if err != nil {
			return false
		}
		for _, environment := range access.Environments {
			if assets.admitBoard(ctx, tx, actor, space, project, environment, board, access) == nil {
				return true
			}
		}
		return false
	}
}
