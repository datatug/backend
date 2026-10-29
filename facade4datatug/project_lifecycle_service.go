package facade4datatug

import (
	"context"
	"encoding/hex"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type ProjectLifecyclePermissions struct {
	CanRead   bool
	CanManage bool
}
type ProjectLifecycleInventoryView struct {
	Snapshot datatug.ProjectUsageSnapshot
	Access   map[datatug.ProjectObjectRef]ProjectLifecyclePermissions
}

// ProjectLifecycleInventory is supplied only by the owning server composition.
// It must inventory every definition, running acceptance/reservation and retained
// history source, across actors/environments/coordinators, through this SAME
// transaction. Unknown, external, unpaged or unsupported sources leave Complete
// false. All reference-bearing writers must commit PrepareProjectReferenceWrite
// with their write before this port can report Complete. Query/board scans alone
// are insufficient. Access is re-evaluated in the transaction for this actor and
// permission context, while the graph itself always covers the whole project.
//
// The store adds permanent identity-only lifecycle audit indexes without outgoing
// use references; the port must not duplicate reserved project-lifecycle/* IDs.
// There is deliberately no client endpoint for asserting coverage/completeness.
type ProjectLifecycleInventory interface {
	ReadProjectLifecycleInventory(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope) (ProjectLifecycleInventoryView, error)
}

// SharedProjectLifecycleStore persists soft archive/restore and operation
// receipts atomically. Archive/restore preserve definitions and execution history.
// The concrete hosted factory supplies typed single Query/Board/Card deletion;
// custom inventories cannot acquire that capability. Other hosts remain unbound
// until their full inventory and writer participation have been proved.
type SharedProjectLifecycleStore struct {
	project   *SharedProjectService
	inventory ProjectLifecycleInventory
}

var _ datatug.ProjectLifecycleStore = (*SharedProjectLifecycleStore)(nil)

func NewSharedProjectLifecycleStore(project *SharedProjectService, inventory ProjectLifecycleInventory) (*SharedProjectLifecycleStore, error) {
	if project == nil || sharedProjectPortAbsent(project.db) || project.now == nil || sharedProjectPortAbsent(inventory) {
		return nil, datatug.ErrProjectUsageIncomplete
	}
	return &SharedProjectLifecycleStore{project: project, inventory: inventory}, nil
}

func validHostedLifecycleScope(scope datatug.ProjectLifecycleScope) bool {
	return scope.Storage == models4datatug.FirestoreStoreID && scope.Branch == "" &&
		scope.ActorID != "" && len(scope.ActorID) <= 256 && strings.TrimSpace(scope.ActorID) == scope.ActorID && !strings.ContainsAny(scope.ActorID, "\x00\r\n") &&
		models4datatug.ValidateSharedProjectIdentifier(scope.SpaceID) == nil && models4datatug.ValidateSharedProjectIdentifier(scope.Project) == nil &&
		(scope.Environment == "" || detectiveID(scope.Environment))
}

type projectLifecycleOperation struct {
	Version int                           `json:"version"`
	Scope   datatug.ProjectLifecycleScope `json:"scope"`
	Request datatug.ProjectLifecycleWrite `json:"request"`
	Digest  string                        `json:"digest"`
	Result  datatug.ProjectLifecycleAck   `json:"result"`
	At      time.Time                     `json:"at"`
}

func lifecycleRequestDigest(scope datatug.ProjectLifecycleScope, request datatug.ProjectLifecycleWrite) string {
	return projectLifecycleHash(struct {
		Domain  string
		Scope   datatug.ProjectLifecycleScope
		Request datatug.ProjectLifecycleWrite
	}{"project-lifecycle/1", scope, request})
}
func lifecycleReceiptID(actor, operation string) string {
	return models4datatug.DetectiveProjectScopeKey("project-lifecycle/1", actor, operation)
}
func (receipt projectLifecycleOperation) valid(space, project, id string) bool {
	revision, err := hex.DecodeString(strings.TrimPrefix(receipt.Result.Revision, "l1-"))
	return receipt.Version == 1 && validHostedLifecycleScope(receipt.Scope) && receipt.Scope.SpaceID == space && receipt.Scope.Project == project &&
		receipt.Request.Validate() == nil && receipt.Digest == lifecycleRequestDigest(receipt.Scope, receipt.Request) &&
		id == lifecycleReceiptID(receipt.Scope.ActorID, receipt.Request.OperationID) && receipt.Result.OperationID == receipt.Request.OperationID && receipt.Result.Change == receipt.Request.Change &&
		len(receipt.Result.Revision) == 67 && strings.HasPrefix(receipt.Result.Revision, "l1-") && err == nil && len(revision) == 32 && !receipt.At.IsZero() && receipt.At.Location() == time.UTC
}
func lifecycleHistory(object datatug.ProjectObjectRef, digest string) datatug.ProjectObjectUsage {
	return datatug.ProjectObjectUsage{Ref: datatug.ProjectObjectRef{Kind: "snapshot", ID: "project-lifecycle/" + projectLifecycleHash(object)},
		Title: "Lifecycle history", Historical: true, ContentRevision: digest, References: []datatug.ProjectObjectRef{}}
}
func lifecycleHistoryDigest(previous, request string) string {
	// Exclude the acknowledgement, which contains the resulting graph revision.
	return projectLifecycleHash(struct{ Domain, Previous, Request string }{"project-lifecycle-history/1", previous, request})
}
func lifecycleRevision(objects []datatug.ProjectObjectUsage, generation int64) (string, error) {
	graph, err := datatug.ProjectUsageRevision(objects)
	if err != nil {
		return "", err
	}
	return "l1-" + projectLifecycleHash(struct {
		Graph      string
		Generation int64
	}{graph, generation}), nil
}

func (s *SharedProjectLifecycleStore) ready(scope datatug.ProjectLifecycleScope) error {
	if s == nil || s.project == nil || sharedProjectPortAbsent(s.inventory) {
		return datatug.ErrProjectUsageIncomplete
	}
	if !validHostedLifecycleScope(scope) {
		return datatug.ErrProjectLifecycleInvalid
	}
	return nil
}

func (s *SharedProjectLifecycleStore) load(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (projectLifecycleState, ProjectLifecycleInventoryView, map[datatug.ProjectObjectRef]bool, error) {
	state, err := readProjectLifecycleState(ctx, tx, scope, nil)
	if err != nil {
		return state, ProjectLifecycleInventoryView{}, nil, err
	}
	view, err := s.inventory.ReadProjectLifecycleInventory(ctx, tx, scope)
	if err != nil {
		return state, view, nil, err
	}
	favorites, err := readHostedFavoriteReferences(ctx, tx, scope, &projectUsageReadBudget{Documents: 10000, Bytes: 16 << 20})
	if err != nil {
		return state, view, nil, err
	}
	// This family is always private, independent of the actor's project role.
	// No Access entries are added; review exposes only the protected count.
	view.Snapshot.Objects = append(append([]datatug.ProjectObjectUsage(nil), view.Snapshot.Objects...), favorites...)
	if !boundedLifecycleInventory(view.Snapshot.Objects) {
		return state, view, nil, datatug.ErrProjectUsageIncomplete
	}
	// Never mutate a source reader's cached slices/maps while overlaying state.
	view.Snapshot.Objects = append([]datatug.ProjectObjectUsage(nil), view.Snapshot.Objects...)
	access := make(map[datatug.ProjectObjectRef]ProjectLifecyclePermissions, len(view.Access))
	for ref, permission := range view.Access {
		access[ref] = permission
	}
	view.Access = access
	rawArchived := map[datatug.ProjectObjectRef]bool{}
	for i, object := range view.Snapshot.Objects {
		if state.deleted[object.Ref] {
			return state, view, nil, datatug.ErrProjectUsageIncomplete
		}
		rawArchived[object.Ref] = object.Archived
		view.Snapshot.Objects[i].Archived = object.Archived || state.archived[object.Ref]
	}
	for ref := range state.archived {
		if _, found := rawArchived[ref]; !found {
			return state, view, nil, datatug.ErrProjectUsageIncomplete
		}
	}
	for object, digest := range state.history {
		if _, found := rawArchived[object]; !found && !state.deleted[object] {
			return state, view, nil, datatug.ErrProjectUsageIncomplete
		}
		history := lifecycleHistory(object, digest)
		view.Snapshot.Objects = append(view.Snapshot.Objects, history)
		// The index exposes no actor, operation IDs, or receipt count.
		view.Access[history.Ref] = ProjectLifecyclePermissions{CanRead: view.Access[object].CanRead}
	}
	if !boundedLifecycleInventory(view.Snapshot.Objects) {
		return state, view, nil, datatug.ErrProjectUsageIncomplete
	}
	view.Snapshot.Revision, err = lifecycleRevision(view.Snapshot.Objects, state.generation)
	return state, view, rawArchived, err
}

// Charge the worst-case JSON escape expansion before hashing a source graph.
// Source adapters must bound their own reads; this additionally keeps projection
// and response work bounded even if an adapter returns oversized text/edges.
func boundedLifecycleInventory(objects []datatug.ProjectObjectUsage) bool {
	if len(objects) > 10000 {
		return false
	}
	remaining := 4 << 20
	charge := func(value string) bool {
		if len(value) > remaining/6 {
			return false
		}
		remaining -= 6 * len(value)
		return true
	}
	for _, object := range objects {
		remaining -= 128
		if remaining < 0 || !charge(object.Ref.Kind) || !charge(object.Ref.ID) || !charge(object.Title) || !charge(object.ContentRevision) || len(object.References) > 10000 {
			return false
		}
		for _, ref := range object.References {
			remaining -= 32
			if remaining < 0 || !charge(ref.Kind) || !charge(ref.ID) {
				return false
			}
		}
	}
	return true
}

func (s *SharedProjectLifecycleStore) ReviewProjectLifecycle(ctx context.Context, scope datatug.ProjectLifecycleScope, object datatug.ProjectObjectRef) (datatug.ProjectLifecycleReview, error) {
	var out datatug.ProjectLifecycleReview
	if err := s.ready(scope); err != nil {
		return out, err
	}
	if err := object.Validate(); err != nil {
		return out, err
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		writable, err := s.project.meaningAccess(ctx, tx, scope.ActorID, scope.SpaceID, scope.Project, false)
		if err != nil {
			return err
		}
		state, view, rawArchived, err := s.load(ctx, tx, scope)
		if err != nil {
			return err
		}
		permission := view.Access[object]
		if !permission.CanRead {
			return ErrSharedProjectUnauthorized
		}
		out, err = datatug.ReviewProjectLifecycle(view.Snapshot, object, func(ref datatug.ProjectObjectRef) bool { return view.Access[ref].CanRead })
		if err != nil {
			return err
		}
		out.CanDelete = out.CanDelete && s.supportsHostedDelete(object) && state.canDelete(object)
		out.CanRestore = out.CanRestore && state.archived[object] && !rawArchived[object]
		if state.history[object] == "" {
			// First archive introduces its permanent identity-only audit index.
			// Match write-side admission for bytes as well as graph vertices.
			out.CanArchive = out.CanArchive && boundedLifecycleInventory(append(view.Snapshot.Objects, lifecycleHistory(object, strings.Repeat("0", 64))))
		}
		if !writable || !permission.CanManage {
			out.CanArchive, out.CanRestore, out.CanDelete = false, false, false
		}
		return nil
	})
	if err != nil {
		return datatug.ProjectLifecycleReview{}, err
	}
	return out, nil
}

func (s *SharedProjectLifecycleStore) ListProjectLifecycle(ctx context.Context, scope datatug.ProjectLifecycleScope, archived bool) (datatug.ProjectLifecycleCatalog, error) {
	var out datatug.ProjectLifecycleCatalog
	if err := s.ready(scope); err != nil {
		return out, err
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.project.meaningAccess(ctx, tx, scope.ActorID, scope.SpaceID, scope.Project, false); err != nil {
			return err
		}
		_, view, _, err := s.load(ctx, tx, scope)
		if err != nil {
			return err
		}
		out = datatug.ProjectLifecycleCatalog{Revision: view.Snapshot.Revision, Complete: view.Snapshot.Complete, Items: []datatug.ProjectUsageItem{}}
		for _, object := range view.Snapshot.Objects {
			if !validLifecycleDefinition(object.Ref) || object.Archived != archived || !view.Access[object.Ref].CanRead {
				continue
			}
			out.Items = append(out.Items, datatug.ProjectUsageItem{Ref: object.Ref, Title: object.Title, Archived: object.Archived})
		}
		return nil
	})
	if err != nil {
		return datatug.ProjectLifecycleCatalog{}, err
	}
	return out, nil
}

func (s *SharedProjectLifecycleStore) ChangeProjectLifecycle(ctx context.Context, scope datatug.ProjectLifecycleScope, request datatug.ProjectLifecycleWrite) (datatug.ProjectLifecycleAck, error) {
	var out datatug.ProjectLifecycleAck
	if err := s.ready(scope); err != nil {
		return out, err
	}
	if err := request.Validate(); err != nil {
		return out, err
	}
	if request.Change.Action == "delete" && !s.supportsHostedDelete(request.Change.Object) {
		return out, datatug.ErrProjectLifecycleInvalid
	}
	err := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := requireProjectLifecycleWritePermission(s.project.meaningAccess(ctx, tx, scope.ActorID, scope.SpaceID, scope.Project, true)); err != nil {
			return err
		}
		id := lifecycleReceiptID(scope.ActorID, request.OperationID)
		r, doc, err := readDetectiveDocument(ctx, tx, scope.SpaceID, scope.Project, projectLifecycleReceipts, id)
		if err != nil {
			return err
		}
		digest := lifecycleRequestDigest(scope, request)
		if r.Exists() {
			var receipt projectLifecycleOperation
			if strictAssetDecode(doc.Payload, &receipt) != nil || !receipt.valid(scope.SpaceID, scope.Project, id) {
				return datatug.ErrProjectUsageIncomplete
			}
			if receipt.Scope != scope || receipt.Digest != digest {
				return datatug.ErrProjectLifecycleConflict
			}
			out = receipt.Result // receipt recovery never repeats a transition
			return nil
		}
		state, view, rawArchived, err := s.load(ctx, tx, scope)
		if err != nil {
			return err
		}
		permission := view.Access[request.Change.Object]
		if !permission.CanRead || !permission.CanManage {
			return ErrSharedProjectUnauthorized
		}
		if _, err = datatug.PlanProjectLifecycle(view.Snapshot, request); err != nil {
			return err
		}
		if request.Change.Action == "delete" {
			out, err = s.changeHostedDeleteInTransaction(ctx, tx, scope, request, state, view, r, doc, digest)
			return err
		}
		archived := request.Change.Action == "archive"
		for _, object := range view.Snapshot.Objects {
			if object.Ref == request.Change.Object && (archived && object.Archived || !archived && (!state.archived[object.Ref] || rawArchived[object.Ref])) {
				return datatug.ErrProjectLifecycleConflict
			}
		}
		at := s.project.now().UTC()
		if at.IsZero() {
			return datatug.ErrProjectUsageIncomplete
		}
		historyDigest := lifecycleHistoryDigest(state.history[request.Change.Object], digest)
		persist, err := state.prepareArchive(ctx, tx, scope, request.Change.Object, archived, historyDigest, at)
		if err != nil {
			return err
		}
		for i := range view.Snapshot.Objects {
			if view.Snapshot.Objects[i].Ref == request.Change.Object {
				view.Snapshot.Objects[i].Archived = archived
			}
		}
		receipt := projectLifecycleOperation{Version: 1, Scope: scope, Request: request, Digest: digest, At: at}
		history := lifecycleHistory(request.Change.Object, historyDigest)
		if state.history[request.Change.Object] == "" {
			view.Snapshot.Objects = append(view.Snapshot.Objects, history)
		} else {
			for i := range view.Snapshot.Objects {
				if view.Snapshot.Objects[i].Ref == history.Ref {
					view.Snapshot.Objects[i] = history
					break
				}
			}
		}
		if !boundedLifecycleInventory(view.Snapshot.Objects) {
			return datatug.ErrProjectUsageIncomplete
		}
		revision, err := lifecycleRevision(view.Snapshot.Objects, state.generation+1)
		if err != nil {
			return err
		}
		out = datatug.ProjectLifecycleAck{OperationID: request.OperationID, Revision: revision, Change: request.Change}
		receipt.Result = out
		if err = prepareDetectiveDocument(doc, scope.SpaceID, scope.Project, projectLifecycleReceipts, id, 1, receipt, at, time.Time{}); err != nil {
			return err
		}
		// All authority, inventory, dependency, capacity and receipt reads/encoding
		// precede the first write. Failure rolls back metadata and receipt together.
		if err = persist(); err != nil {
			return err
		}
		return tx.Insert(ctx, r)
	})
	if err != nil {
		return datatug.ProjectLifecycleAck{}, err
	}
	return out, nil
}

// Keep the write boundary defensive even if an owning access implementation
// later distinguishes a successful read from writable service authority.
func requireProjectLifecycleWritePermission(writable bool, err error) error {
	if err != nil {
		return err
	}
	if !writable {
		return ErrSharedProjectUnauthorized
	}
	return nil
}
