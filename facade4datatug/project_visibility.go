package facade4datatug

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// ProjectVisibilityInventory enumerates current, readable definitions only.
// Each owning adapter rechecks its source ACL in the supplied transaction.
// It does not assert retained-reference completeness or grant deletion.
type ProjectVisibilityInventory interface {
	ReadProjectVisibility(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error)
}

// ProjectVisibilityPreparer obtains immutable provider inputs before opening the
// metadata transaction. Inventory must still recheck current DataTug authority
// in the supplied transaction and bind prepared inputs to the exact scope.
type ProjectVisibilityPreparer interface {
	PrepareProjectVisibility(context.Context, datatug.ProjectLifecycleScope) (context.Context, error)
}

type ProjectVisibilityTargets struct {
	SpaceID, ProjectID, SourceRevision string
	Objects                            []datatug.ProjectObjectUsage
	Access                             map[datatug.ProjectObjectRef]ProjectLifecyclePermissions
}
type ProjectVisibilityInventoryFunc func(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error)

func (f ProjectVisibilityInventoryFunc) ReadProjectVisibility(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
	return f(ctx, tx, scope)
}

type projectVisibilityOwnerContextKey struct{}

// ResolvedProjectVisibilityOwner is a source routing hint supplied only after
// the main inventory resolves its immutable provider binding. Owning adapters
// must still perform their ordinary current-actor ACL checks in the transaction.
func ResolvedProjectVisibilityOwner(ctx context.Context) (space, project string, ok bool) {
	scope, ok := ctx.Value(projectVisibilityOwnerContextKey{}).(datatug.ProjectLifecycleScope)
	return scope.SpaceID, scope.Project, ok
}

// ProjectVisibilityLegacyRestorer reverses an existing source-owned archive
// through its owning transition/CAS. It may not grant source access or remove
// references. Preparation performs only authorized reads; Apply writes in the
// same transaction as the visibility receipt after every read has completed.
type ProjectVisibilityLegacyRestorer interface {
	PrepareProjectVisibilityRestore(context.Context, dal.ReadwriteTransaction, datatug.ProjectLifecycleScope, datatug.ProjectObjectRef) (PreparedProjectVisibilityRestore, error)
}
type PreparedProjectVisibilityRestore struct {
	Target datatug.ProjectObjectUsage
	Apply  func() error
}
type ProjectVisibilityOptions struct {
	Project    *SharedProjectService
	GitHub     ProjectVisibilityInventory
	Additional ProjectVisibilityInventory
	// Delete remains optional and must retain its complete inventory/writer fences.
	Delete datatug.ProjectLifecycleStore
}
type ProjectVisibilityStore struct{ options ProjectVisibilityOptions }

var _ datatug.ProjectLifecycleStore = (*ProjectVisibilityStore)(nil)

func NewProjectVisibilityStore(options ProjectVisibilityOptions) (*ProjectVisibilityStore, error) {
	if options.Project == nil || sharedProjectPortAbsent(options.Project.db) || options.Project.now == nil {
		return nil, datatug.ErrProjectUsageIncomplete
	}
	return &ProjectVisibilityStore{options: options}, nil
}
func (s *ProjectVisibilityStore) ready() error {
	if s == nil || s.options.Project == nil || sharedProjectPortAbsent(s.options.Project.db) || s.options.Project.now == nil {
		return datatug.ErrProjectUsageIncomplete
	}
	return nil
}
func (s *ProjectVisibilityStore) prepare(ctx context.Context, scope datatug.ProjectLifecycleScope) (context.Context, error) {
	if scope.Storage == m.FirestoreStoreID {
		if !validHostedLifecycleScope(scope) {
			return nil, datatug.ErrProjectLifecycleInvalid
		}
		return ctx, nil
	}
	if scope.Storage != m.GithubStoreID || scope.ActorID == "" || scope.SpaceID != "" || scope.Project == "" || scope.Branch == "" || len(scope.Branch) > 256 || strings.ContainsAny(scope.Branch, "\x00\r\n") || sharedProjectPortAbsent(s.options.GitHub) {
		return nil, datatug.ErrProjectLifecycleInvalid
	}
	if preparer, ok := s.options.GitHub.(ProjectVisibilityPreparer); ok && !sharedProjectPortAbsent(preparer) {
		prepared, err := preparer.PrepareProjectVisibility(ctx, scope)
		if err != nil {
			return nil, err
		}
		if prepared == nil {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		return prepared, nil
	}
	return ctx, nil
}

func readVisibilityLifecycleState(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, targets ProjectVisibilityTargets) (projectLifecycleState, error) {
	owned := visibilityScope(scope, targets)
	if scope.Storage != m.GithubStoreID {
		return readProjectLifecycleState(ctx, tx, owned, nil)
	}
	prefix := "github-" + projectLifecycleHash(struct{ Project, Branch string }{scope.Project, scope.Branch}) + "-"
	return readProjectLifecycleStateWith(owned, nil, func(id string) (record.Record, *m.DetectiveDocument, error) {
		return readDetectiveDocument(ctx, tx, targets.SpaceID, targets.ProjectID, projectLifecycleCollection, prefix+id)
	})
}

// Operational identities live in the native project across repository branches.
// Session repositories additionally distinguish source storage; keep that same
// distinction in metadata without granting another namespace's session access.
func operationalVisibilityKind(kind string) bool {
	switch kind {
	case "work", "watch", "case", "incident", "session":
		return true
	}
	return false
}
func visibilityMetadataObject(scope datatug.ProjectLifecycleScope, ref datatug.ProjectObjectRef) datatug.ProjectObjectRef {
	if ref.Kind == "session" && scope.Storage == m.GithubStoreID {
		ref.ID = "github.com/" + ref.ID
	}
	return ref
}
func readOperationalVisibilityLifecycleState(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, targets ProjectVisibilityTargets) (projectLifecycleState, error) {
	return readProjectLifecycleState(ctx, tx, visibilityScope(scope, targets), nil)
}

type projectVisibilityMetadata struct{ source, native projectLifecycleState }

func readProjectVisibilityMetadata(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope, targets ProjectVisibilityTargets) (projectVisibilityMetadata, error) {
	source, err := readVisibilityLifecycleState(ctx, tx, scope, targets)
	if err != nil {
		return projectVisibilityMetadata{}, err
	}
	native := source
	if scope.Storage == m.GithubStoreID {
		native, err = readOperationalVisibilityLifecycleState(ctx, tx, scope, targets)
	}
	return projectVisibilityMetadata{source: source, native: native}, err
}
func (state projectVisibilityMetadata) forObject(scope datatug.ProjectLifecycleScope, ref datatug.ProjectObjectRef) projectLifecycleState {
	if scope.Storage == m.GithubStoreID && operationalVisibilityKind(ref.Kind) {
		return state.native
	}
	return state.source
}
func (state *projectVisibilityMetadata) changed(scope datatug.ProjectLifecycleScope, ref datatug.ProjectObjectRef, value projectLifecycleState) {
	if scope.Storage != m.GithubStoreID {
		state.source, state.native = value, value
	} else if operationalVisibilityKind(ref.Kind) {
		state.native = value
	} else {
		state.source = value
	}
}
func visibilityScope(scope datatug.ProjectLifecycleScope, targets ProjectVisibilityTargets) datatug.ProjectLifecycleScope {
	return datatug.ProjectLifecycleScope{ActorID: scope.ActorID, Storage: m.FirestoreStoreID, SpaceID: targets.SpaceID, Project: targets.ProjectID}
}
func visibilityCatalog(scope datatug.ProjectLifecycleScope, targets ProjectVisibilityTargets, state projectVisibilityMetadata) (datatug.ProjectLifecycleCatalog, error) {
	out := datatug.ProjectLifecycleCatalog{ArchiveSupported: true, Items: []datatug.ProjectUsageItem{}}
	seen := map[datatug.ProjectObjectRef]bool{}
	definitions := map[datatug.ProjectObjectRef]string{}
	if len(targets.Objects) > 10000 {
		return out, datatug.ErrProjectUsageIncomplete
	}
	for _, object := range targets.Objects {
		if object.Ref.Validate() != nil || !validLifecycleDefinition(object.Ref) || object.Historical || seen[object.Ref] {
			return out, datatug.ErrProjectUsageIncomplete
		}
		seen[object.Ref] = true
		if !targets.Access[object.Ref].CanRead {
			continue
		}
		stored := visibilityMetadataObject(scope, object.Ref)
		if stored.Validate() != nil {
			return out, datatug.ErrProjectUsageIncomplete
		}
		metadata := state.forObject(scope, object.Ref)
		definitions[object.Ref] = object.ContentRevision
		if metadata.deleted[stored] {
			return out, datatug.ErrProjectUsageIncomplete
		}
		out.Items = append(out.Items, datatug.ProjectUsageItem{Ref: object.Ref, Title: object.Title, Archived: object.Archived || metadata.archived[stored]})
	}
	sort.Slice(out.Items, func(i, j int) bool {
		a, b := out.Items[i].Ref, out.Items[j].Ref
		return a.Kind < b.Kind || a.Kind == b.Kind && a.ID < b.ID
	})
	revisions := make([]string, len(out.Items))
	for i, item := range out.Items {
		revisions[i] = definitions[item.Ref]
	}
	out.Revision = "v1-" + projectLifecycleHash(struct {
		Scope                              datatug.ProjectLifecycleScope
		Space, Project, Source             string
		Items                              []datatug.ProjectUsageItem
		Definitions                        []string
		SourceGeneration, NativeGeneration int64
	}{scope, targets.SpaceID, targets.ProjectID, targets.SourceRevision, out.Items, revisions, state.source.generation, state.native.generation})
	body, err := json.Marshal(out)
	if err != nil || len(body) > 4<<20 {
		return out, datatug.ErrProjectUsageIncomplete
	}
	return out, nil
}
func (s *ProjectVisibilityStore) load(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, projectVisibilityMetadata, datatug.ProjectLifecycleCatalog, error) {
	var targets ProjectVisibilityTargets
	var state projectVisibilityMetadata
	if s.ready() != nil {
		return targets, state, datatug.ProjectLifecycleCatalog{}, datatug.ErrProjectUsageIncomplete
	}
	var err error
	if scope.Storage == m.FirestoreStoreID {
		if !validHostedLifecycleScope(scope) {
			return targets, state, datatug.ProjectLifecycleCatalog{}, datatug.ErrProjectLifecycleInvalid
		}
		targets, err = s.options.Project.readCloudProjectVisibility(ctx, tx, scope)
	} else if scope.Storage == m.GithubStoreID && scope.ActorID != "" && scope.SpaceID == "" && scope.Project != "" && scope.Branch != "" && len(scope.Branch) <= 256 && !strings.ContainsAny(scope.Branch, "\x00\r\n") && !sharedProjectPortAbsent(s.options.GitHub) {
		targets, err = s.options.GitHub.ReadProjectVisibility(ctx, tx, scope)
	} else {
		return targets, state, datatug.ProjectLifecycleCatalog{}, datatug.ErrProjectLifecycleInvalid
	}
	if err != nil {
		return targets, state, datatug.ProjectLifecycleCatalog{}, err
	}
	if m.ValidateSharedProjectIdentifier(targets.SpaceID) != nil || m.ValidateSharedProjectIdentifier(targets.ProjectID) != nil {
		return targets, state, datatug.ProjectLifecycleCatalog{}, datatug.ErrProjectUsageIncomplete
	}
	// A provider may reuse immutable source snapshots; never mutate its slices
	// or capability maps while merging operational targets or preparing restore.
	targets.Objects = append([]datatug.ProjectObjectUsage(nil), targets.Objects...)
	access := make(map[datatug.ProjectObjectRef]ProjectLifecyclePermissions, len(targets.Access))
	for ref, permission := range targets.Access {
		access[ref] = permission
	}
	targets.Access = access
	if !sharedProjectPortAbsent(s.options.Additional) {
		extra, e := s.options.Additional.ReadProjectVisibility(context.WithValue(ctx, projectVisibilityOwnerContextKey{}, visibilityScope(scope, targets)), tx, scope)
		if e != nil {
			return targets, state, datatug.ProjectLifecycleCatalog{}, e
		}
		if extra.SpaceID != targets.SpaceID || extra.ProjectID != targets.ProjectID {
			return targets, state, datatug.ProjectLifecycleCatalog{}, datatug.ErrProjectUsageIncomplete
		}
		// Per-object source revisions below cover additional operational targets.
		// Keep the primary pinned source revision stable during a legacy restore.
		targets.Objects = append(targets.Objects, extra.Objects...)
		for ref, permission := range extra.Access {
			if _, exists := targets.Access[ref]; exists {
				return targets, state, datatug.ProjectLifecycleCatalog{}, datatug.ErrProjectUsageIncomplete
			}
			targets.Access[ref] = permission
		}
	}
	state, err = readProjectVisibilityMetadata(ctx, tx, scope, targets)
	if err != nil {
		return targets, state, datatug.ProjectLifecycleCatalog{}, err
	}
	catalog, err := visibilityCatalog(scope, targets, state)
	return targets, state, catalog, err
}
func (s *ProjectVisibilityStore) ListProjectLifecycle(ctx context.Context, scope datatug.ProjectLifecycleScope, archived bool) (datatug.ProjectLifecycleCatalog, error) {
	var out datatug.ProjectLifecycleCatalog
	if err := s.ready(); err != nil {
		return out, err
	}
	ctx, err := s.prepare(ctx, scope)
	if err != nil {
		return out, err
	}
	err = s.options.Project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, _, catalog, err := s.load(ctx, tx, scope)
		if err != nil {
			return err
		}
		out = catalog
		out.Items = []datatug.ProjectUsageItem{}
		for _, item := range catalog.Items {
			if item.Archived == archived {
				out.Items = append(out.Items, item)
			}
		}
		return nil
	})
	return out, err
}
func (s *ProjectVisibilityStore) ReviewProjectLifecycle(ctx context.Context, scope datatug.ProjectLifecycleScope, ref datatug.ProjectObjectRef) (datatug.ProjectLifecycleReview, error) {
	var out datatug.ProjectLifecycleReview
	if err := s.ready(); err != nil {
		return out, err
	}
	ctx, err := s.prepare(ctx, scope)
	if err != nil {
		return out, err
	}
	err = s.options.Project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		targets, _, catalog, err := s.load(ctx, tx, scope)
		if err != nil {
			return err
		}
		if !targets.Access[ref].CanRead {
			return ErrSharedProjectUnauthorized
		}
		out, err = datatug.ReviewProjectVisibility(catalog, ref)
		for _, source := range targets.Objects {
			if source.Ref == ref && source.Archived {
				restorer, ok := s.options.Additional.(ProjectVisibilityLegacyRestorer)
				out.CanRestore = ok && !sharedProjectPortAbsent(restorer)
			}
		}
		if !targets.Access[ref].CanManage {
			out.CanArchive, out.CanRestore = false, false
		}
		return err
	})
	return out, err
}

type projectVisibilityReceipt struct {
	Version int                           `json:"version"`
	Scope   datatug.ProjectLifecycleScope `json:"scope"`
	Digest  string                        `json:"digest"`
	Result  datatug.ProjectLifecycleAck   `json:"result"`
}

const projectVisibilityReceipts = "projectVisibilityReceipts"

func (s *ProjectVisibilityStore) ChangeProjectLifecycle(ctx context.Context, scope datatug.ProjectLifecycleScope, write datatug.ProjectLifecycleWrite) (datatug.ProjectLifecycleAck, error) {
	var out datatug.ProjectLifecycleAck
	if err := s.ready(); err != nil {
		return out, err
	}
	if write.Validate() != nil {
		return out, datatug.ErrProjectLifecycleInvalid
	}
	if write.Change.Action == "delete" {
		if !sharedProjectPortAbsent(s.options.Delete) {
			return s.options.Delete.ChangeProjectLifecycle(ctx, scope, write)
		}
		return out, datatug.ErrProjectUsageIncomplete
	}
	ctx, err := s.prepare(ctx, scope)
	if err != nil {
		return out, err
	}
	err = s.options.Project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		targets, state, catalog, err := s.load(ctx, tx, scope)
		if err != nil {
			return err
		}
		permission := targets.Access[write.Change.Object]
		if !permission.CanRead || !permission.CanManage {
			return ErrSharedProjectUnauthorized
		}
		ownedScope := visibilityScope(scope, targets)
		id := lifecycleReceiptID(scope.ActorID, write.OperationID)
		r, doc, err := readDetectiveDocument(ctx, tx, targets.SpaceID, targets.ProjectID, projectVisibilityReceipts, id)
		if err != nil {
			return err
		}
		digest := lifecycleRequestDigest(scope, write)
		if r.Exists() {
			var receipt projectVisibilityReceipt
			if strictAssetDecode(doc.Payload, &receipt) != nil || receipt.Version != 1 || receipt.Scope != scope || receipt.Digest != digest || receipt.Result.Change != write.Change || receipt.Result.OperationID != write.OperationID || (!strings.HasPrefix(receipt.Result.Revision, "v1-") || len(receipt.Result.Revision) != 67 || !shippingHex(strings.TrimPrefix(receipt.Result.Revision, "v1-"))) {
				return datatug.ErrProjectLifecycleConflict
			}
			out = receipt.Result
			return nil
		}

		if _, err = datatug.PlanProjectVisibility(catalog, write); err != nil {
			return err
		}
		archived := write.Change.Action == "archive"
		for _, item := range catalog.Items {
			if item.Ref == write.Change.Object && item.Archived == archived {
				return datatug.ErrProjectLifecycleConflict
			}
		}
		var legacyApply func() error
		for i, source := range targets.Objects {
			if source.Ref != write.Change.Object || !source.Archived || write.Change.Action != "restore" {
				continue
			}
			restorer, ok := s.options.Additional.(ProjectVisibilityLegacyRestorer)
			if !ok || sharedProjectPortAbsent(restorer) {
				return datatug.ErrProjectUsageIncomplete
			}
			prepared, e := restorer.PrepareProjectVisibilityRestore(context.WithValue(ctx, projectVisibilityOwnerContextKey{}, ownedScope), tx, scope, source.Ref)
			if e != nil {
				return e
			}
			if prepared.Apply == nil || prepared.Target.Ref != source.Ref || prepared.Target.Archived || prepared.Target.Historical || prepared.Target.ContentRevision == "" || prepared.Target.Title != source.Title {
				return datatug.ErrProjectUsageIncomplete
			}
			targets.Objects[i] = prepared.Target
			legacyApply = prepared.Apply
		}
		at := s.options.Project.now().UTC()
		if at.IsZero() {
			return datatug.ErrProjectUsageIncomplete
		}
		stored := visibilityMetadataObject(scope, write.Change.Object)
		metadata := state.forObject(scope, write.Change.Object)
		persist, err := metadata.prepareArchive(ctx, tx, ownedScope, stored, archived, lifecycleHistoryDigest(metadata.history[stored], digest), at)
		if err != nil {
			return err
		}
		metadata.archived[stored] = archived
		metadata.generation++
		state.changed(scope, write.Change.Object, metadata)
		after, err := visibilityCatalog(scope, targets, state)
		if err != nil {
			return err
		}
		out = datatug.ProjectLifecycleAck{OperationID: write.OperationID, Revision: after.Revision, Change: write.Change}
		receipt := projectVisibilityReceipt{Version: 1, Scope: scope, Digest: digest, Result: out}
		if err = prepareDetectiveDocument(doc, targets.SpaceID, targets.ProjectID, projectVisibilityReceipts, id, 1, receipt, at, time.Time{}); err != nil {
			return err
		}
		if legacyApply != nil {
			if err = legacyApply(); err != nil {
				return err
			}
		}
		if err = persist(); err != nil {
			return err
		}
		return tx.Insert(ctx, r)
	})
	return out, err
}
