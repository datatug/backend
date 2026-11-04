package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

var (
	ErrSharedProjectQueryInvalid     = errors.New("invalid shared project query")
	ErrSharedProjectQueryConflict    = errors.New("shared project query conflict")
	ErrSharedProjectQueryUnavailable = errors.New("shared project query unavailable")
	// ErrSharedProjectNotFound reports a missing Space-owned project to a
	// caller proven to be a member of that Space. A caller who is not gets
	// ErrSharedProjectUnauthorized instead, the same denial an existing
	// project gives, so absence is never disclosed outside the Space.
	ErrSharedProjectNotFound = errors.New("shared project not found")
)

const maxSharedProjectQueryList = 200

type SharedProjectQueryReadResult struct {
	Query                 json.RawMessage `json:"query"`
	Revision              string          `json:"revision"`
	SaveSupported         bool            `json:"saveSupported"`
	UnsupportedSaveReason string          `json:"unsupportedSaveReason,omitempty"`
}

func (s *SharedProjectService) ReadSharedProjectSummary(ctx context.Context, actorID, spaceID, projectID string) (json.RawMessage, error) {
	s.drainSpaceAccessBeforeRead(ctx, actorID, spaceID, projectID)
	if s == nil || !validSharedProjectQueryRequest(ctx, actorID, spaceID, projectID) || sharedProjectPortAbsent(s.db) {
		return nil, ErrSharedProjectQueryInvalid
	}
	var result json.RawMessage
	err := s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := s.readProjectAccessAdmittingPrivateOwner(txCtx, tx, actorID, spaceID, projectID, false)
		if err != nil {
			return err
		}
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(spaceID, projectID)
		if err := tx.Get(txCtx, projectRecord); err != nil {
			return err
		}
		if project.Coordination.Validate() != nil {
			return ErrSharedProjectQueryUnavailable
		}
		metadataRecord, metadata := models4datatug.NewSharedEnvironmentMetadataRecord(spaceID, projectID)
		if err = tx.Get(txCtx, metadataRecord); err != nil {
			return err
		}
		scope := dto.EnvironmentScope{StoreID: models4datatug.FirestoreStoreID, ProjectID: projectID, SpaceID: &spaceID}
		environments, err := readHostedEnvironments(txCtx, tx, scope, metadata.EnvironmentOrder)
		if err != nil {
			return err
		}
		environmentList := make([]map[string]any, 0, len(environments))
		for _, environment := range environments {
			body, _ := json.Marshal(environment)
			var fields map[string]any
			// EnvironmentBrief contains only strings and a string-only presentation
			// struct, so the freshly marshaled body is always a valid JSON object.
			_ = json.Unmarshal(body, &fields)
			archived, e := projectObjectArchived(txCtx, tx, spaceID, projectID, datatug.ProjectObjectRef{Kind: "environment", ID: environment.ID})
			if e != nil {
				return e
			}
			if archived {
				fields["archived"] = true
			}
			environmentList = append(environmentList, fields)
		}
		result, err = json.Marshal(struct {
			Coordination              *datatug.WatchCoordination                  `json:"coordination,omitempty"`
			CoordinationByEnvironment map[string]models4datatug.WatchCoordination `json:"coordinationByEnvironment,omitempty"`
			Environments              []map[string]any                            `json:"environments,omitempty"`
			EnvironmentOrder          []string                                    `json:"environmentOrder,omitempty"`
			EnvironmentGeneration     int64                                       `json:"environmentGeneration,omitempty"`
			ID                        string                                      `json:"id"`
			Title                     string                                      `json:"title"`
			Access                    string                                      `json:"access"`
			Storage                   string                                      `json:"storage"`
			DedicatedSpace            bool                                        `json:"dedicatedSpace,omitempty"`
			CloneSource               *models4datatug.CloudProjectCloneSource     `json:"cloneSource,omitempty"`
		}{CloneSource: project.CloneSource, DedicatedSpace: project.DedicatedSpace, Coordination: project.Coordination, CoordinationByEnvironment: project.CoordinationByEnvironment, ID: projectID, Title: project.Title, Access: project.Access, Storage: models4datatug.FirestoreStoreID, Environments: environmentList, EnvironmentOrder: metadata.EnvironmentOrder, EnvironmentGeneration: metadata.EnvironmentGeneration})
		// This concrete envelope contains only strings, integers, and the
		// primitive environment maps produced above; it has no fallible codec.
		if project.CloneSource != nil {
			source, e := copiedProjectManifest(project.CloneFiles)
			if e != nil {
				return e
			}
			var current map[string]json.RawMessage
			// result was just encoded from the concrete summary struct above.
			_ = json.Unmarshal(result, &current)
			for _, key := range []string{"id", "title", "access", "storage", "environments", "environmentOrder", "environmentGeneration", "dedicatedSpace", "cloneSource", "coordination", "coordinationByEnvironment", "archived", "userIDs", "github", "status", "related", "relatedIDs", "created", "cloneFiles", "queryFolders"} {
				delete(source, key)
			}
			for key, value := range current {
				source[key] = value
			}
			for key, kind := range map[string]string{"boards": "board", "cards": "card", "entities": "entity", "dbModels": "data-model", "servers": "server", "dbServers": "server"} {
				var items []map[string]json.RawMessage
				if len(source[key]) == 0 {
					continue
				}
				if json.Unmarshal(source[key], &items) != nil {
					return ErrSharedProjectQueryUnavailable
				}
				for _, item := range items {
					var id string
					if json.Unmarshal(item["id"], &id) != nil {
						return ErrSharedProjectQueryUnavailable
					}
					archived, e := projectObjectArchived(txCtx, tx, spaceID, projectID, datatug.ProjectObjectRef{Kind: kind, ID: id})
					if e != nil {
						return e
					}
					if archived {
						item["archived"] = json.RawMessage(`true`)
					}
				}
				// Header objects were decoded from the valid manifest above. This
				// array is one level shallower; adding a boolean adds no nesting.
				source[key], _ = json.Marshal(items)
			}
			result, err = json.Marshal(source)
		}
		return err
	})
	return result, err
}

type sharedProjectQueryAccess struct {
	spaceGrantProject         *models4datatug.TeamProjectRef
	CoordinationByEnvironment map[string]models4datatug.WatchCoordination
	builtinDemoCatalogue      bool
	Admission                 *models4datatug.ProjectAdmission
	Demo                      bool
	TemplateCommit            string
	Environments              []string
	EnvironmentSources        map[string][]HostedProjectSourceBinding
	NativeSources             map[string][]string
	CanRun                    bool
	CanSave                   bool
	CanManageAssignments      bool
	// PrivateOwner is set only by readPrivateCloudOwnerAccess: the actor owns
	// a private project created by create_cloud_project, which has no paid
	// admission to verify.
	PrivateOwner bool
	// cloud is set for a protected project created by create_cloud_project.
	cloud *cloudWriteBasis
}

// ReadSharedProjectQuery authorizes the current assigned project contact in
// the same transaction as the query read. Space membership alone grants no
// access. It is the Cloud counterpart of the existing selected-branch query
// reader and deliberately has no GitHub or provider dependency.
func (s *SharedProjectService) ReadSharedProjectQuery(ctx context.Context, actorID, spaceID, projectID, folderPath, queryID string) (*SharedProjectQueryReadResult, error) {
	s.drainSpaceAccessBeforeRead(ctx, actorID, spaceID, projectID)
	if s == nil || !validSharedProjectQueryRequest(ctx, actorID, spaceID, projectID) || validSharedQueryLocation(folderPath, queryID) != nil || sharedProjectPortAbsent(s.db) {
		return nil, ErrSharedProjectQueryInvalid
	}
	var result SharedProjectQueryReadResult
	err := s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access, err := s.readProjectAccessAdmittingPrivateOwner(txCtx, tx, actorID, spaceID, projectID, false)
		if err != nil {
			return err
		}
		recordValue, stored := models4datatug.NewSharedProjectQueryRecord(spaceID, projectID, folderPath, queryID)
		if err := tx.Get(txCtx, recordValue); err != nil {
			return err
		}
		if stored.Validate() != nil || stored.Query.ValidateCreationMetadata() != nil || stored.SpaceID != spaceID || stored.ProjectID != projectID || stored.FolderPath != folderPath || stored.QueryID != queryID {
			return ErrSharedProjectQueryUnavailable
		}
		if err := requireProjectObjectActive(txCtx, tx, spaceID, projectID, hostedQueryObject(folderPath, queryID)); err != nil {
			return err
		}
		queryJSON, err := stored.ReadJSON()
		if err != nil {
			return ErrSharedProjectQueryUnavailable
		}
		result.Query = queryJSON
		result.Revision = stored.Revision
		result.UnsupportedSaveReason = "The current project role or paid service does not allow saving shared queries."
		if stored.CloneReadOnly {
			result.UnsupportedSaveReason = "This copied query retains source metadata outside the supported editor contract."
		}
		if access.CanSave && !stored.CloneReadOnly {
			at := s.now().UTC()
			if at.IsZero() {
				return ErrSharedProjectQueryUnavailable
			}
			if err := s.verifyQueryProjectWriteService(txCtx, tx, access, at); err == nil {
				result.SaveSupported = true
				result.UnsupportedSaveReason = ""
			} else if !errors.Is(err, ErrBusinessServiceEnded) && !errors.Is(err, ErrBusinessServiceUnproved) && !errors.Is(err, ErrPlanEffectUnproved) && !errors.Is(err, ErrSharedProjectUnauthorized) {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// ListSharedProjectQueries returns the bounded current query snapshot for an
// assigned contact. Query bodies are omitted from the folder items, matching
// the existing GitHub folder-tree response; bodies are loaded by revision.
func (s *SharedProjectService) ListSharedProjectQueries(ctx context.Context, actorID, spaceID, projectID string) ([]datatug.QueryDefWithFolderPath, error) {
	s.drainSpaceAccessBeforeRead(ctx, actorID, spaceID, projectID)
	if s == nil || !validSharedProjectQueryRequest(ctx, actorID, spaceID, projectID) || sharedProjectPortAbsent(s.db) {
		return nil, ErrSharedProjectQueryInvalid
	}
	var queries []datatug.QueryDefWithFolderPath
	err := s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := s.readProjectAccessAdmittingPrivateOwner(txCtx, tx, actorID, spaceID, projectID, false)
		if err != nil {
			return err
		}
		projectRecord, _ := models4datatug.NewSharedProjectRecord(spaceID, projectID)
		query := dal.From(dal.NewCollectionRef(models4datatug.SharedProjectQueriesCollection, "", projectRecord.Key())).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(maxSharedProjectQueryList + 1).SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey(models4datatug.SharedProjectQueriesCollection, reflect.String, new(models4datatug.SharedProjectQuery))
		})
		reader, err := tx.ExecuteQueryToRecordsReader(txCtx, query)
		if err != nil {
			return err
		}
		defer func() { _ = reader.Close() }()
		rows := make([]datatug.QueryDefWithFolderPath, 0, maxSharedProjectQueryList)
		for count := 0; count <= maxSharedProjectQueryList; count++ {
			row, err := reader.Next()
			if err != nil {
				if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
					queries = rows
					return nil
				}
				return err
			}
			stored, ok := row.Data().(*models4datatug.SharedProjectQuery)
			if !ok || stored.Validate() != nil || stored.Query.ValidateCreationMetadata() != nil || stored.SpaceID != spaceID || stored.ProjectID != projectID {
				return ErrSharedProjectQueryUnavailable
			}
			archived, err := projectObjectArchived(txCtx, tx, spaceID, projectID, hostedQueryObject(stored.FolderPath, stored.QueryID))
			if err != nil {
				return err
			}
			if !archived {
				rows = append(rows, stored.Query)
			}
		}
		return ErrSharedProjectQueryUnavailable
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(queries, func(i, j int) bool {
		if queries[i].FolderPath != queries[j].FolderPath {
			return queries[i].FolderPath < queries[j].FolderPath
		}
		return queries[i].ID < queries[j].ID
	})
	return queries, nil
}

// SaveSharedProjectQuery applies Core's storage-neutral create/update contract
// to the Space-owned Firestore project. The query, opaque revision, and
// actor/scope/payload-bound operation receipt commit atomically. The caller
// supplies only the authenticated actor and the explicit Space/project scope.
func (s *SharedProjectService) SaveSharedProjectQuery(ctx context.Context, actorID, spaceID string, request dto.SaveQueryRequest) (*dto.SaveQueryResponse, error) {
	request.Query.CreatedAt = "" // Ignore client supplied server metadata.
	scope := SharedProjectQueryOperationScope{ActorID: actorID, StoreID: request.StoreID, SpaceID: spaceID, ProjectID: request.ProjectID, Kind: "query_save"}
	if s == nil || !validSharedProjectQueryRequest(ctx, actorID, spaceID, request.ProjectID) || scope.Validate() != nil || request.Branch != "" || request.ExpectedBranchHead != "" || request.Validate() != nil || validSharedQueryLocation(request.Query.FolderPath, request.Query.ID) != nil || sharedProjectPortAbsent(s.db) {
		return nil, ErrSharedProjectQueryInvalid
	}
	encoded, err := json.Marshal(request.Query)
	if err != nil || len(encoded) > models4datatug.MaxSharedProjectQueryBytes {
		return nil, ErrSharedProjectQueryInvalid
	}
	digest, _ := models4datatug.SharedProjectQueryRequestDigest(spaceID, request)
	var result dto.SaveQueryResponse
	err = s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := s.readProjectAccessAdmittingPrivateOwner(txCtx, tx, actorID, spaceID, request.ProjectID, true)
		if err != nil {
			return err
		}
		// A matching receipt is replayable only while the current paid write
		// authority still proves this actor's project admission.
		observedAt := s.now().UTC()
		if observedAt.IsZero() {
			return ErrSharedProjectQueryUnavailable
		}
		if err := s.verifyQueryProjectWriteService(txCtx, tx, access, observedAt); err != nil {
			return err
		}
		receiptRecord, receipt := models4datatug.NewSharedProjectQuerySaveReceiptRecord(spaceID, request.ProjectID, actorID, request.OperationID)
		if err := tx.Get(txCtx, receiptRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		queryRecord, query := models4datatug.NewSharedProjectQueryRecord(spaceID, request.ProjectID, request.Query.FolderPath, request.Query.ID)
		if receiptRecord.Exists() {
			if receipt.Validate() != nil || receipt.ActorID != actorID || receipt.SpaceID != spaceID || receipt.ProjectID != request.ProjectID || receipt.OperationID != request.OperationID || receipt.Kind != "query_save" || receipt.RequestDigest != digest || !sameQuerySaveContent(receipt.Result.Query, request.Query) {
				return dto.ErrOperationConflict
			}
			result = receipt.Result
			return nil
		}
		if err := guardNativePostmortemWrite(txCtx, tx, actorID, spaceID, request.ProjectID, "query", request.OperationID); err != nil {
			return err
		}
		if err := tx.Get(txCtx, queryRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		queryExists := queryRecord.Exists()
		if queryExists && query.CloneReadOnly {
			return ErrSharedProjectQueryInvalid
		}
		if queryExists && (query.Validate() != nil || query.SpaceID != spaceID || query.ProjectID != request.ProjectID || query.FolderPath != request.Query.FolderPath || query.QueryID != request.Query.ID) {
			return ErrSharedProjectQueryUnavailable
		}
		if request.IfNoneMatch && queryExists || !request.IfNoneMatch && (!queryExists || query.Revision != request.IfMatch) {
			return dto.ErrQueryRevisionConflict
		}
		meaningRecord, meaningStored, meaningDocument, err := readProjectMeanings(txCtx, tx, spaceID, request.ProjectID)
		if err != nil {
			return err
		}
		if err := datatug.ValidateProjectMeaningReferences(request.Query.SemanticModel, meaningDocument, projectMeaningScope(spaceID, request.ProjectID)); err != nil {
			return ErrSharedProjectQueryInvalid
		}
		persisted := request.Query
		if queryExists {
			persisted.CreatedAt = query.Query.CreatedAt
		} else {
			persisted.CreatedAt = observedAt.Format(time.RFC3339Nano)
		}
		revision := models4datatug.SharedProjectQueryRevision(persisted)
		acceptedAt := s.now().UTC()
		if acceptedAt.IsZero() {
			return ErrSharedProjectQueryUnavailable
		}
		// Paid write authority is re-read after the remaining receipt/query reads
		// and immediately before the atomic mutation.
		if err := s.verifyQueryProjectWriteService(txCtx, tx, access, acceptedAt); err != nil {
			return err
		}
		queryID := persisted.ID
		if persisted.FolderPath != datatug.RootSharedFolderName {
			queryID = persisted.FolderPath + "/" + queryID
		}
		persistReferences, err := s.prepareDefinitionWrite(txCtx, tx, datatug.ProjectLifecycleScope{ActorID: actorID, Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: request.ProjectID}, datatug.ProjectObjectRef{Kind: "query", ID: queryID}, &persisted, acceptedAt)
		if err != nil {
			return err
		}
		cloneDefinition := query.CloneDefinition
		*query = models4datatug.SharedProjectQuery{
			Version: 1, SpaceID: spaceID, ProjectID: request.ProjectID,
			FolderPath: request.Query.FolderPath, QueryID: request.Query.ID,
			Query: persisted, Revision: revision, UpdatedAt: s.now().UTC(),
			CloneDefinition: cloneDefinition,
		}
		result = dto.SaveQueryResponse{Query: persisted, Revision: revision}
		*receipt = models4datatug.SharedProjectQuerySaveReceipt{
			Version: 1, ActorID: actorID, SpaceID: spaceID, ProjectID: request.ProjectID,
			OperationID: request.OperationID, Kind: "query_save", RequestDigest: digest,
			Result: result, CreatedAtUTC: acceptedAt,
		}
		// A write fence serializes new query references with concurrent catalog
		// deletions, including a previously absent catalog document.
		if err := persistReferences(); err != nil {
			return err
		}
		if err := writeDetectiveDocument(txCtx, tx, meaningRecord, meaningStored, spaceID, request.ProjectID, projectMeaningsCollection, projectMeaningsDocumentID, meaningStored.Revision+1, meaningDocument, acceptedAt); err != nil {
			return err
		}
		if queryExists {
			if err := tx.Set(txCtx, queryRecord); err != nil {
				return err
			}
		} else if err := tx.Insert(txCtx, queryRecord); err != nil {
			return err
		}
		if err := writeWatchChange(txCtx, tx, WatchCloudScope{SpaceID: spaceID, ProjectID: request.ProjectID}, "query", request.Query.FolderPath+"/"+request.Query.ID, revision, acceptedAt, actorID, request.OperationID); err != nil {
			return err
		}
		return tx.Insert(txCtx, receiptRecord)
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func (s *SharedProjectService) SharedProjectQueryCapabilities(ctx context.Context, actorID, spaceID, projectID string) (dto.ProjectCapabilities, error) {
	s.drainSpaceAccessBeforeRead(ctx, actorID, spaceID, projectID)
	if s == nil || !validSharedProjectQueryRequest(ctx, actorID, spaceID, projectID) || sharedProjectPortAbsent(s.db) {
		return dto.ProjectCapabilities{}, ErrSharedProjectQueryInvalid
	}
	var result dto.ProjectCapabilities
	err := s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		access, err := s.readProjectAccessAdmittingPrivateOwner(txCtx, tx, actorID, spaceID, projectID, false)
		if err != nil {
			return err
		}
		result.QueryRead = access.CanRun
		result.SemanticModel = true
		if !access.CanRun || !access.CanSave {
			return nil
		}
		at := s.now().UTC()
		if at.IsZero() {
			return ErrSharedProjectQueryUnavailable
		}
		if err := s.verifyQueryProjectWriteService(txCtx, tx, access, at); err == nil {
			result.QuerySave = true
		} else if !errors.Is(err, ErrBusinessServiceEnded) && !errors.Is(err, ErrBusinessServiceUnproved) && !errors.Is(err, ErrPlanEffectUnproved) && !errors.Is(err, ErrSharedProjectUnauthorized) {
			return err
		}
		return nil
	})
	return result, err
}

func (s *SharedProjectService) readSharedProjectQueryAccess(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string, requireSave bool) (sharedProjectQueryAccess, error) {
	return s.readSharedProjectQueryAccessWith(ctx, tx, actorID, spaceID, projectID, requireSave, nil)
}

// readSharedProjectQueryAccessWith reuses a project the caller already read in
// this transaction; nil reads it here.
func (s *SharedProjectService) readSharedProjectQueryAccessWith(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string, requireSave bool, loaded *models4datatug.SharedLinkedProject) (sharedProjectQueryAccess, error) {
	var zero sharedProjectQueryAccess
	if s == nil || s.ownerLinks == nil || sharedProjectPortAbsent(s.ownerLinks.contacts) || sharedProjectPortAbsent(tx) || s.now == nil {
		return zero, ErrSharedProjectQueryUnavailable
	}
	if demo, found, err := s.readDemoProjectAccess(ctx, tx, actorID, spaceID, projectID, requireSave); found || err != nil {
		return demo, err
	}
	project := loaded
	if project == nil {
		var projectRecord record.Record
		projectRecord, project = models4datatug.NewSharedLinkedProjectRecord(spaceID, projectID)
		if err := tx.Get(ctx, projectRecord); err != nil {
			if record.IsNotFound(err) {
				return zero, missingSharedProjectError(ctx, tx, actorID, spaceID, err)
			}
			return zero, err
		}
	}
	if project.Access != models4datatug.AccessProtected || len(project.UserIDs) != 0 || project.Storage == models4datatug.GithubStoreID || project.GitHub != nil {
		return zero, ErrSharedProjectUnauthorized
	}
	projectRef := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(spaceID), ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: projectID}}
	if project.IsCloudProject() {
		// Detective, Work, Watch and shipping keep this gate, so they stay
		// unavailable on cloud projects; the gates the spec widens go through
		// readProjectAccessAdmittingPrivateOwner.
		return zero, ErrSharedProjectUnauthorized
	}
	admission, err := readLinkedProjectAdmissionForBusinessMode(ctx, tx, projectRef, project, configuredBusinessMode(s))
	if err != nil {
		return zero, err
	}
	access, _, err := s.resolveActorProjectAccess(ctx, tx, actorID, projectRef, project, admission)
	if err != nil {
		return zero, err
	}
	if access == nil || !access.CanRun || requireSave && !access.CanSave {
		return zero, ErrSharedProjectUnauthorized
	}
	return *access, nil
}

// missingSharedProjectError classifies a project read that found nothing. A
// member of the Space learns the project is gone; anyone else gets the same
// denial an existing project gives them. Both keep the original not-found
// error in the chain for callers that test record.IsNotFound (a caller that
// replaces ErrSharedProjectUnauthorized with its own denial drops it). A
// storage failure while proving membership is returned as is: it does not
// depend on whether the project exists, and stays retryable.
func missingSharedProjectError(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID string, notFound error) error {
	if _, err := nativeDirectoryMember(ctx, tx, spaceID, actorID); err != nil {
		var denied *SpaceAccessError
		if errors.As(err, &denied) || record.IsNotFound(err) {
			return errors.Join(ErrSharedProjectUnauthorized, notFound)
		}
		return err
	}
	return errors.Join(ErrSharedProjectNotFound, notFound)
}

// resolveActorProjectAccess finds the actor's single current project contact
// and the permissions of its assigned roles. It returns nil access when the
// actor holds no role, and the roles it holds otherwise.
func (s *SharedProjectService) resolveActorProjectAccess(ctx context.Context, tx dal.ReadTransaction, actorID string, projectRef contract4linkage.RelationshipEntityRef, project *models4datatug.SharedLinkedProject, admission *models4datatug.ProjectAdmission) (*sharedProjectQueryAccess, []string, error) {
	if managedSpaceProject(project) {
		access, roles, err := s.nativeSpaceProjectAccess(ctx, tx, actorID, projectRef, project, false)
		return &access, roles, err
	}
	rolesByContact, err := readProjectContactRoles(projectRef.SpaceID, project.WithRelatedAndIDs, s.ownerLinks.catalog)
	if err != nil {
		return nil, nil, err
	}
	permissions := make(map[string]models4datatug.ProjectRoleDefinition)
	for _, definition := range models4datatug.ProjectRoleCatalog().Roles {
		permissions[string(definition.ID)] = definition
	}
	var access *sharedProjectQueryAccess
	var accessRoles []string
	for contactRef, roles := range rolesByContact {
		if contactRef.SpaceID != projectRef.SpaceID || len(roles) == 0 {
			continue
		}
		state, err := s.ownerLinks.contacts.ReadCurrentProjectContact(ctx, sharedProjectReadTransaction{tx}, contactRef)
		if err != nil {
			return nil, nil, keepTxAbort(ErrSharedProjectQueryUnavailable, err)
		}
		if state.Ref != contactRef || !state.Exists || !state.Active || state.UserID != actorID {
			continue
		}
		contactRecord, contactGraph := models4datatug.NewProjectContactLinkageRecord(contactRef)
		if err := tx.Get(ctx, contactRecord); err != nil || contactGraph.Validate() != nil {
			return nil, nil, keepTxAbort(ErrSharedProjectQueryUnavailable, err)
		}
		edge, err := graphItem(*contactGraph, contactRef.SpaceID, projectRef)
		if err != nil || !reflect.DeepEqual(rolesOf(edge, false), roles) {
			return nil, nil, ErrSharedProjectConflict
		}
		current := sharedProjectQueryAccess{Admission: admission, CoordinationByEnvironment: project.CoordinationByEnvironment}
		for _, role := range roles {
			permission, ok := permissions[role]
			if !ok {
				return nil, nil, ErrSharedProjectUnauthorized
			}
			current.CanRun = current.CanRun || permission.CanRunQueries
			current.CanSave = current.CanSave || permission.CanSaveShared
			current.CanManageAssignments = current.CanManageAssignments || permission.CanManageAssignments
		}
		if access != nil {
			return nil, nil, ErrSharedProjectUnauthorized
		}
		access, accessRoles = &current, roles
	}
	return access, accessRoles, nil
}

func (s *SharedProjectService) verifyQueryProjectWriteService(ctx context.Context, tx dal.ReadTransaction, access sharedProjectQueryAccess, at time.Time) error {
	if access.spaceGrantProject != nil {
		ref := nativeProjectSpaceRef(*access.spaceGrantProject)
		r, p := models4datatug.NewSharedLinkedProjectRecord(string(ref.SpaceID), ref.ItemRef.ItemID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		_, err := s.spaceAccessFunding(ctx, tx, ref, p)
		return err
	}
	if access.Demo || access.PrivateOwner {
		return nil // Current owner/contact authority was checked in this transaction.
	}
	if access.cloud != nil {
		return s.verifyCloudProjectWrite(ctx, tx, access, at)
	}
	return s.verifyCurrentProjectService(ctx, tx, access.Admission, at)
}

func validSharedProjectQueryRequest(ctx context.Context, actorID, spaceID, projectID string) bool {
	return ctx != nil && actorID != "" && models4datatug.ValidateSharedProjectIdentifier(spaceID) == nil && models4datatug.ValidateSharedProjectIdentifier(projectID) == nil
}

func validSharedQueryLocation(folderPath, queryID string) error {
	if folderPath == "~" {
		folderPath = ""
	}
	if !validSharedQueryPathSegment(queryID) || strings.ContainsAny(folderPath, "\\") {
		return ErrSharedProjectQueryInvalid
	}
	if folderPath != "" {
		for _, segment := range strings.Split(folderPath, "/") {
			if !validSharedQueryPathSegment(segment) {
				return ErrSharedProjectQueryInvalid
			}
		}
	}
	return nil
}

func validSharedQueryPathSegment(segment string) bool {
	if segment == "" {
		return false
	}
	for _, char := range segment {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-' {
			continue
		}
		return false
	}
	return true
}

// SharedProjectQueryOperationScope records the full immutable receipt scope in
// one value for audit and exact replay checks.
type SharedProjectQueryOperationScope struct {
	ActorID, StoreID, SpaceID, ProjectID, Kind string
}

func (s SharedProjectQueryOperationScope) Validate() error {
	if s.ActorID == "" || s.StoreID != models4datatug.FirestoreStoreID || models4datatug.ValidateSharedProjectIdentifier(s.SpaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(s.ProjectID) != nil || s.Kind != "query_save" {
		return fmt.Errorf("invalid shared project query operation scope")
	}
	return nil
}

// sameQuerySaveContent excludes immutable server metadata from retry intent.
func sameQuerySaveContent(a, b datatug.QueryDefWithFolderPath) bool {
	a.CreatedAt, b.CreatedAt = "", ""
	return reflect.DeepEqual(a, b)
}
