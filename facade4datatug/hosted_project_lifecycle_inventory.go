package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"time"
)

func (p *hostedProjectLifecycleInventory) ReadProjectLifecycleInventory(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (ProjectLifecycleInventoryView, error) {
	out := ProjectLifecycleInventoryView{Snapshot: datatug.ProjectUsageSnapshot{Objects: []datatug.ProjectObjectUsage{}}, Access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{}}
	if ctx == nil || sharedProjectPortAbsent(tx) || p == nil || p.project == nil || sharedProjectPortAbsent(p.mounted) || !validHostedLifecycleScope(scope) || p.registry != hostedLifecycleRegistryDigest() || !sameNativePort(p.project.db, p.mounted.DB()) {
		return out, datatug.ErrProjectUsageIncomplete
	}
	state, err := readProjectLifecycleState(ctx, tx, scope, nil)
	if err != nil {
		return ProjectLifecycleInventoryView{}, err
	}
	parent, project := m.NewSharedProjectRecord(scope.SpaceID, scope.Project)
	if err = tx.Get(ctx, parent); err != nil {
		return ProjectLifecycleInventoryView{}, err
	}
	complete := state.coverage != nil && state.coverage.Verified && state.coverage.Registry == p.registry && state.coverage.Mount == p.mounted.ID() && project.Created != nil && sameStoredInstant(state.coverage.CreatedAt, project.Created.At)
	complete = complete && project.CloneSource == nil && len(project.CloneFiles) == 0 && p.sourcesBound() && project.Coordination == nil && len(project.CoordinationByEnvironment) == 0 && project.GitHub == nil && len(project.UserIDs) == 0 && (project.Storage == "" || project.Storage == m.FirestoreStoreID)
	budget := &projectUsageReadBudget{Documents: 10000, Bytes: 16 << 20}
	work, err := readRetainedWorkInventory(ctx, tx, scope, budget)
	if err != nil {
		return ProjectLifecycleInventoryView{}, err
	}
	if len(work.Items)+len(work.Links)+len(work.Proposals)+len(work.Receipts)+len(work.WatchEvidence)+len(work.Activity) != 0 {
		complete = false
	}
	watchScope := WatchCloudScope{SpaceID: scope.SpaceID, ProjectID: scope.Project, Environment: "lifecycle-inventory"}
	watchReader := &CloudWatchService{db: p.project.db, detective: p.detective, now: p.project.now}
	watchStore, err := watchReader.store(watchScope, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := p.project.meaningAccess(ctx, tx, scope.ActorID, scope.SpaceID, scope.Project, false)
		return err
	})
	if err != nil {
		return ProjectLifecycleInventoryView{}, err
	}
	watchSources, err := readRetainedWatchSources(ctx, tx, watchStore, watchScope, budget)
	if err != nil {
		return ProjectLifecycleInventoryView{}, err
	}
	enrollments, err := readRetainedWatchEnrollments(ctx, tx, watchScope, budget, p.project.now().UTC())
	if err != nil {
		return ProjectLifecycleInventoryView{}, err
	}
	watchEmpty := len(watchSources.Sources)+len(watchSources.Manifests.Manifests)+len(watchSources.Manifests.Bindings)+len(enrollments) == 0
	if !watchEmpty {
		complete = false
	}
	sessionsKnown, err := p.unrelatedHostedSessionSources(ctx, tx, scope, budget)
	if err != nil {
		return ProjectLifecycleInventoryView{}, err
	}
	complete = complete && sessionsKnown
	receiptRows, err := readHostedLifecycleGroup(ctx, tx, scope, "querySaveReceipts", budget)
	if err != nil {
		return ProjectLifecycleInventoryView{}, err
	}
	changeOrigins, err := hostedQueryChangeOrigins(scope, receiptRows)
	if err != nil {
		return ProjectLifecycleInventoryView{}, err
	}
	for _, collection := range hostedLifecycleCollections() {
		if hostedLifecycleSessionCollection(collection) {
			continue
		}
		rows := receiptRows
		if collection != "querySaveReceipts" {
			rows, err = readHostedLifecycleGroup(ctx, tx, scope, collection, budget)
		}
		if err != nil {
			return ProjectLifecycleInventoryView{}, err
		}
		for _, row := range rows {
			if collection == watchChangesCollection {
				object, known := hostedQueryWatchChangeUsage(row, changeOrigins, watchEmpty)
				complete = complete && known
				if known {
					out.Snapshot.Objects = append(out.Snapshot.Objects, object)
				}
				continue
			}
			if collection == projectMeaningsCollection {
				var doc m.DetectiveDocument
				var meanings datatug.ProjectMeaningsDocument
				body, err := json.Marshal(row.raw)
				if err != nil || strictAssetDecode(body, &doc) != nil || doc.Validate(scope.SpaceID, scope.Project, collection, projectMeaningsDocumentID) != nil || row.key.ID != projectMeaningsDocumentID || doc.WorkItemID != "" || len(doc.WorkSubjects) != 0 || strictAssetDecode(doc.Payload, &meanings) != nil || meanings.Validate() != nil {
					return ProjectLifecycleInventoryView{}, datatug.ErrProjectUsageIncomplete
				}
				if len(meanings.Entities) != 0 {
					complete = false
				}
				continue
			}
			if collection != "queries" && collection != "querySaveReceipts" && collection != "boards" && collection != "cards" && collection != projectAssetReceipts {
				complete = false
				continue
			}
			var object datatug.ProjectObjectUsage
			var known bool
			if collection == "queries" || collection == "querySaveReceipts" {
				object, known, err = p.projectHostedQueryUsage(ctx, tx, scope, row, collection)
			} else {
				object, known, err = p.projectHostedAssetUsage(ctx, tx, scope, row, collection)
			}
			if err != nil {
				return ProjectLifecycleInventoryView{}, err
			}
			complete = complete && known
			if object.Ref.Kind == "" {
				continue
			}
			out.Snapshot.Objects = append(out.Snapshot.Objects, object)
			if collection == "queries" || collection == "boards" || collection == "cards" {
				out.Access[object.Ref] = ProjectLifecyclePermissions{CanRead: true, CanManage: true}
			}
		}
	}
	if !boundedLifecycleInventory(out.Snapshot.Objects) {
		return ProjectLifecycleInventoryView{}, datatug.ErrProjectUsageIncomplete
	}
	out.Snapshot.Complete = complete
	if err := ctx.Err(); err != nil {
		return ProjectLifecycleInventoryView{}, err
	}
	return out, nil
}

func (p *hostedProjectLifecycleInventory) projectHostedAssetUsage(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, row hostedLifecycleRow, collection string) (datatug.ProjectObjectUsage, bool, error) {
	object := datatug.ProjectObjectUsage{}
	body, err := json.Marshal(row.raw)
	if err != nil {
		return object, false, datatug.ErrProjectUsageIncomplete
	}
	id, ok := row.key.ID.(string)
	if !ok {
		return object, false, datatug.ErrProjectUsageIncomplete
	}
	var value any
	kind, operation := "", ""
	if collection == projectAssetReceipts {
		var doc m.DetectiveDocument
		var receipt sharedAssetReceipt
		if strictAssetDecode(body, &doc) != nil || doc.Validate(scope.SpaceID, scope.Project, collection, id) != nil || doc.Revision != 1 || doc.WorkItemID != "" || len(doc.WorkSubjects) != 0 || strictAssetDecode(doc.Payload, &receipt) != nil || receipt.Version != 1 || receipt.Actor == "" || receipt.Space != scope.SpaceID || receipt.Project != scope.Project || (len(receipt.Digest) != 64 || !shippingHex(receipt.Digest)) {
			return object, false, datatug.ErrProjectUsageIncomplete
		}
		switch receipt.Kind {
		case "board":
			if receipt.Board == nil || receipt.Card != nil || receipt.Entity != nil {
				return object, false, datatug.ErrProjectUsageIncomplete
			}
			value = &receipt.Board.Board
			kind = "board"
			operation = receipt.Board.Receipt
			object.ContentRevision = receipt.Board.Revision
			id = receipt.Board.Board.ID
		case "card":
			if receipt.Card == nil || receipt.Board != nil || receipt.Entity != nil {
				return object, false, datatug.ErrProjectUsageIncomplete
			}
			value = &receipt.Card.Card
			kind = "card"
			operation = receipt.Card.Receipt
			object.ContentRevision = receipt.Card.Revision
			id = receipt.Card.Card.ID
		default:
			return object, false, nil // entity-field replacement is not protected yet
		}
		if !detectiveID(operation) || row.key.ID != m.DetectiveProjectScopeKey("asset-operation", receipt.Actor, operation) {
			return object, false, datatug.ErrProjectUsageIncomplete
		}
		object.Historical = true
		object.Title = "Retained " + kind + " save"
	} else {
		var envelope struct {
			Content   []byte     `json:"content"`
			UpdatedAt *time.Time `json:"updatedAt,omitempty"`
		}
		if strictAssetDecode(body, &envelope) != nil || len(envelope.Content) == 0 {
			return object, false, datatug.ErrProjectUsageIncomplete
		}
		switch collection {
		case "boards":
			value = new(datatug.Board)
			kind = "board"
		case "cards":
			value = new(datatug.Card)
			kind = "card"
		}
		// Core's canonical decoder/validator owns nested widget union handling.
		if normalizeProjectAsset(envelope.Content, value) != nil {
			return object, false, datatug.ErrProjectUsageIncomplete
		}
	}
	var source datatug.ProjectObjectRef
	switch v := value.(type) {
	case *datatug.Board:
		if v.ID != id || v.Validate() != nil {
			return object, false, datatug.ErrProjectUsageIncomplete
		}
		source = datatug.ProjectObjectRef{Kind: kind, ID: id}
		if !object.Historical {
			object.Title = v.Title
		}
	case *datatug.Card:
		if v.ID != id || v.Validate() != nil {
			return object, false, datatug.ErrProjectUsageIncomplete
		}
		source = datatug.ProjectObjectRef{Kind: kind, ID: id}
		if !object.Historical {
			object.Title = v.Title
		}
	}
	// The closed constructors above produce Board or Card values. Revision's
	// owning typed validator also rejects any future unsupported value/kind.
	revision, err := dto.ProjectAssetRevision(kind, value)
	if err != nil || object.Historical && object.ContentRevision != revision {
		return object, false, datatug.ErrProjectUsageIncomplete
	}
	object.ContentRevision = revision
	object.Ref = source
	if object.Historical {
		object.Ref = datatug.ProjectObjectRef{Kind: "snapshot", ID: "asset-save/" + projectLifecycleHash(row.key.String())}
		object.References = []datatug.ProjectObjectRef{source}
	}
	requests, err := projectDefinitionRequests(value)
	if err != nil {
		return object, false, nil
	}
	targets, complete, err := p.resolveDefinitionReferences(ctx, tx, scope, requests)
	object.References = append(object.References, targets...)
	return object, complete, err
}
func (p *hostedProjectLifecycleInventory) projectHostedQueryUsage(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, row hostedLifecycleRow, collection string) (datatug.ProjectObjectUsage, bool, error) {
	var query datatug.QueryDefWithFolderPath
	var object datatug.ProjectObjectUsage
	if collection == "queries" {
		var stored m.SharedProjectQuery
		if decodeHostedLifecycleNative(row.raw, &stored) != nil || stored.Validate() != nil || stored.SpaceID != scope.SpaceID || stored.ProjectID != scope.Project {
			return object, false, datatug.ErrProjectUsageIncomplete
		}
		expected, _ := m.NewSharedProjectQueryRecord(scope.SpaceID, scope.Project, stored.FolderPath, stored.QueryID)
		if row.key.String() != expected.Key().String() {
			return object, false, datatug.ErrProjectUsageIncomplete
		}
		query = stored.Query
		object.ContentRevision = stored.Revision
		object.Title = query.Title
	} else {
		var receipt m.SharedProjectQuerySaveReceipt
		if decodeHostedLifecycleNative(row.raw, &receipt) != nil || receipt.Validate() != nil || receipt.SpaceID != scope.SpaceID || receipt.ProjectID != scope.Project {
			return object, false, datatug.ErrProjectUsageIncomplete
		}
		expected, _ := m.NewSharedProjectQuerySaveReceiptRecord(scope.SpaceID, scope.Project, receipt.ActorID, receipt.OperationID)
		if row.key.String() != expected.Key().String() {
			return object, false, datatug.ErrProjectUsageIncomplete
		}
		query = receipt.Result.Query
		object.ContentRevision = receipt.Result.Revision
		object.Historical = true
		object.Title = "Retained query save"
	}
	ref := datatug.ProjectObjectRef{Kind: "query", ID: query.ID}
	if query.FolderPath != "~" {
		ref.ID = query.FolderPath + "/" + query.ID
	}
	object.Ref = ref
	if object.Historical {
		object.Ref = datatug.ProjectObjectRef{Kind: "snapshot", ID: "query-save/" + projectLifecycleHash(row.key.String())}
		object.References = []datatug.ProjectObjectRef{ref}
	}
	requests, err := datatug.ProjectQueryDependencies(query)
	if err != nil {
		return object, false, nil
	}
	targets, complete, err := p.resolveDefinitionReferences(ctx, tx, scope, requests)
	object.References = append(object.References, targets...)
	return object, complete, err
}
