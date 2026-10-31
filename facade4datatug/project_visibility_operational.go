package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// OperationalProjectVisibilityOptions supplies owning runtime services. Nil
// services mean that provider is not mounted; they never imply a source grant.
type OperationalProjectVisibilityOptions struct {
	Project   *SharedProjectService
	Detective *DetectiveService
	Work      *WorkService
	Watch     *CloudWatchService
	Mounted   sessioncontext.MountedDatabase
	GitHub    ProjectVisibilityInventory
}
type operationalProjectVisibilityInventory struct {
	options OperationalProjectVisibilityOptions
}

type operationalSessionLister interface {
	ListSessions(context.Context, sessioncontext.Principal, string, int) (sessioncontext.Page[sessioncontext.Session], error)
}

// Keep owning repository/service construction injectable so a failed native
// mount can be tested without weakening the public inventory's authority gate.
var operationalSessionRepository = SessionNativeRepository
var operationalSessionReader = func(repo *sessioncontext.DALRepository, tx dal.ReadTransaction) (sessioncontext.Reader, error) {
	return repo.ReaderInTransaction(tx)
}
var operationalSessionService = func(repo sessioncontext.Repository, authorize sessioncontext.Authorizer) (operationalSessionLister, error) {
	return sessioncontext.NewService(repo, authorize)
}

type operationalWatchLister interface {
	ListDefinitionsInTransaction(context.Context, dal.ReadTransaction, watch.Actor) ([]watch.Definition, error)
}

var operationalWatchStore = func(service *CloudWatchService, scope WatchCloudScope, authorize func(context.Context, dal.ReadTransaction) error) (operationalWatchLister, error) {
	return service.store(scope, authorize)
}
var operationalIncidentItems = (*HostedIncidentStore).projectVisibilityItems

func NewOperationalProjectVisibilityInventory(options OperationalProjectVisibilityOptions) ProjectVisibilityInventory {
	return &operationalProjectVisibilityInventory{options: options}
}

func (s *operationalProjectVisibilityInventory) ReadProjectVisibility(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
	out := ProjectVisibilityTargets{SpaceID: scope.SpaceID, ProjectID: scope.Project, Access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{}, Objects: []datatug.ProjectObjectUsage{}}
	if space, project, ok := ResolvedProjectVisibilityOwner(ctx); ok {
		out.SpaceID, out.ProjectID = space, project
	} else if scope.Storage == m.GithubStoreID {
		if sharedProjectPortAbsent(s.options.GitHub) {
			return out, datatug.ErrProjectUsageIncomplete
		}
		source, err := s.options.GitHub.ReadProjectVisibility(ctx, tx, scope)
		if err != nil {
			return out, err
		}
		out.SpaceID, out.ProjectID = source.SpaceID, source.ProjectID
	}
	if s.options.Project == nil || tx == nil {
		return out, datatug.ErrProjectUsageIncomplete
	}
	// This is the runtime boundary used by mounted session/Work routes. Private
	// native source ownership alone does not grant runtime project membership.
	runtimeAccess := true
	access, err := s.options.Project.readSharedProjectQueryAccess(ctx, tx, scope.ActorID, out.SpaceID, out.ProjectID, false)
	if err != nil {
		if errors.Is(err, ErrSharedProjectUnauthorized) || errors.Is(err, ErrDetectiveUnauthorized) || record.IsNotFound(err) {
			// The owning GitHub Session API admits private, actor-owned sessions
			// using current registered source read authority. This does not admit
			// Work, Watch or Detective operations through the native Cloud gate.
			if scope.Storage != m.GithubStoreID || s.options.Mounted == nil {
				out.SourceRevision = projectLifecycleHash(out.Objects)
				return out, nil
			}
			if sharedProjectPortAbsent(s.options.GitHub) {
				return out, datatug.ErrProjectUsageIncomplete
			}
			source, sourceErr := s.options.GitHub.ReadProjectVisibility(ctx, tx, scope)
			if sourceErr != nil {
				return out, sourceErr
			}
			if source.SpaceID != out.SpaceID || source.ProjectID != out.ProjectID {
				return out, datatug.ErrProjectUsageIncomplete
			}
			runtimeAccess = false
		} else {
			return out, err
		}
	}
	add := func(kind, id, title, revision string, manage bool, archived ...bool) error {
		ref := datatug.ProjectObjectRef{Kind: kind, ID: id}
		if ref.Validate() != nil || len(title) > 1024 || len(out.Objects) >= 10000 {
			return datatug.ErrProjectUsageIncomplete
		}
		if _, exists := out.Access[ref]; exists {
			return datatug.ErrProjectUsageIncomplete
		}
		out.Objects = append(out.Objects, datatug.ProjectObjectUsage{Ref: ref, Title: title, ContentRevision: revision, Archived: len(archived) > 0 && archived[0]})
		out.Access[ref] = ProjectLifecyclePermissions{CanRead: true, CanManage: manage}
		return nil
	}
	if work := s.options.Work; runtimeAccess && work != nil {
		current, e := work.access(ctx, tx, scope.ActorID, out.SpaceID, out.ProjectID)
		if e != nil {
			return out, e
		}
		work.applyWriteCapability(ctx, tx, &current)
		e = listDetectiveDocumentsWithID(ctx, tx, out.SpaceID, out.ProjectID, m.WorkItemsCollection, "", 5001, func(id string, raw []byte) error {
			var item m.WorkItem
			if json.Unmarshal(raw, &item) != nil || item.SpaceID != out.SpaceID || item.ProjectID != out.ProjectID || item.ID != id {
				return datatug.ErrProjectUsageIncomplete
			}
			capabilities := current.capabilities(scope.ActorID, &item)
			// Work's owning access admits project-wide reads; its per-item
			// capabilities narrow editing, not visibility.
			return add("work", item.ID, item.Title, strconv.FormatInt(item.Version, 10), capabilities.CanEdit, item.Lifecycle == "archived")
		})
		if e != nil {
			return out, e
		}
	}

	if service := s.options.Detective; runtimeAccess && service != nil {
		current, e := service.detectiveAccess(ctx, tx, scope.ActorID, out.SpaceID, out.ProjectID, false)
		if e != nil {
			return out, e
		}
		manage := current.CanSave && (current.Demo || service.project.verifyQueryProjectWriteService(ctx, tx, current, service.now().UTC()) == nil)
		e = listDetectiveDocumentsWithID(ctx, tx, out.SpaceID, out.ProjectID, m.DetectiveCasesCollection, "", detectiveCatalogLimit, func(id string, raw []byte) error {
			var item detective.Case
			if json.Unmarshal(raw, &item) != nil || item.ID != id {
				return datatug.ErrProjectUsageIncomplete
			}
			if item.WorkItemID != "" {
				return nil
			}
			return add("case", item.ID, item.Title, strconv.FormatInt(item.Version, 10), manage, item.Status == "archived")
		})
		if e != nil {
			return out, e
		}
		if store, ok := service.incidentStore.(*HostedIncidentStore); ok {
			for _, environment := range current.Environments {
				if scope.Environment != "" && environment != scope.Environment {
					continue
				}
				items, e := operationalIncidentItems(store, ctx, tx, scope.ActorID, out.SpaceID, out.ProjectID, environment)
				if e != nil {
					return out, e
				}
				for _, item := range items {
					if e = add("incident", item.Ref.StoreID+"/"+item.Ref.IncidentID, item.Title, strconv.FormatUint(item.LastSeq, 10), manage); e != nil {
						return out, e
					}
				}
			}
		}
	}
	if mounted := s.options.Mounted; mounted != nil {
		if !sameNativePort(s.options.Project.db, mounted.DB()) {
			return out, datatug.ErrProjectUsageIncomplete
		}
		selected := SessionOperationScope{Storage: scope.Storage, Project: scope.Project, SpaceID: out.SpaceID, ProjectID: out.ProjectID}
		repo, e := operationalSessionRepository(mounted, selected)
		if e != nil {
			return out, e
		}
		reader, e := operationalSessionReader(repo, tx)
		if e != nil {
			return out, e
		}
		principal := sessioncontext.Principal{Actor: scope.ActorID, DatabaseID: mounted.ID(), ProjectID: out.ProjectID}
		service, e := operationalSessionService(workReadContext{reader}, func(_ context.Context, request sessioncontext.Access) error {
			if request.Principal != principal || request.Action != "list" {
				return sessioncontext.ErrForbidden
			}
			return nil
		})
		if e != nil {
			return out, e
		}
		cursor := ""
		for {
			page, e := service.ListSessions(ctx, principal, cursor, 100)
			if e != nil {
				return out, e
			}
			for _, item := range page.Items {
				id, identityErr := sessioncontext.SessionLifecycleID(repo.NativeNamespace(), item.ID)
				if identityErr != nil {
					return out, identityErr
				}
				if e = add("session", id, item.Title, strconv.FormatInt(item.Version, 10), true, item.State == "archived"); e != nil {
					return out, e
				}
			}
			if !page.HasMore {
				break
			}
			if page.NextCursor == "" || page.NextCursor == cursor {
				return out, datatug.ErrProjectUsageIncomplete
			}
			cursor = page.NextCursor
		}
	}
	if service := s.options.Watch; runtimeAccess && service != nil {
		for _, environment := range access.Environments {
			if scope.Environment != "" && environment != scope.Environment {
				continue
			}
			selected := WatchCloudScope{SpaceID: out.SpaceID, ProjectID: out.ProjectID, Environment: environment}
			_, current, e := service.currentUser(ctx, tx, scope.ActorID, selected, false)
			if errors.Is(e, watch.ErrForbidden) || errors.Is(e, watch.ErrInvalid) {
				continue
			}
			if e != nil {
				return out, e
			}
			store, e := operationalWatchStore(service, selected, func(ctx context.Context, tx dal.ReadTransaction) error {
				_, _, err := service.currentUser(ctx, tx, scope.ActorID, selected, false)
				return err
			})
			if e != nil {
				return out, e
			}
			actor := watch.Actor{Scope: selected.Scope(), ID: scope.ActorID, SharedEditor: current.CanSave}
			definitions, e := store.ListDefinitionsInTransaction(ctx, tx, actor)
			if e != nil {
				return out, e
			}
			for _, definition := range definitions {
				manage := definition.Owner == scope.ActorID || definition.Visibility == "shared" && current.CanSave
				if e = add("watch", environment+"/"+definition.ID, definition.Title, strconv.FormatInt(definition.Version, 10), manage); e != nil {
					return out, e
				}
			}
		}
	}
	out.SourceRevision = projectLifecycleHash(out.Objects)
	return out, nil
}

// ActiveProjectSessions projects discovery after the session service has
// admitted this actor. It does not change session state, scopes or fences.
func (s *SharedProjectService) ActiveProjectSessions(ctx context.Context, scope datatug.ProjectLifecycleScope, selected SessionOperationScope, sessions []sessioncontext.Session) ([]sessioncontext.Session, error) {
	namespace, err := s.visibilitySessionNamespace(scope, selected)
	if err != nil {
		return nil, err
	}
	visible := make([]sessioncontext.Session, 0, len(sessions))
	err = s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		state, err := readOperationalVisibilityLifecycleState(ctx, tx, scope, ProjectVisibilityTargets{SpaceID: selected.SpaceID, ProjectID: selected.ProjectID})
		if err != nil {
			return err
		}
		for _, item := range sessions {
			if item.Owner != scope.ActorID || item.DatabaseID != namespace.DatabaseID || item.ProjectID != namespace.ProjectID {
				return sessioncontext.ErrForbidden
			}
			id, e := sessioncontext.SessionLifecycleID(namespace, item.ID)
			if e != nil {
				return e
			}
			ref := visibilityMetadataObject(scope, datatug.ProjectObjectRef{Kind: "session", ID: id})
			if item.State != "archived" && !state.archived[ref] && !state.deleted[ref] {
				visible = append(visible, item)
			}
		}
		return nil
	})
	return visible, err
}

func (s *CloudWatchService) activeProjectWatchDefinitions(ctx context.Context, actor watch.Actor, definitions []watch.Definition) ([]watch.Definition, error) {
	scope := WatchCloudScope{SpaceID: actor.Scope.Namespace, ProjectID: actor.Scope.Project, Environment: actor.Scope.Environment}
	visible := make([]watch.Definition, 0, len(definitions))
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, _, err := s.currentUser(ctx, tx, actor.ID, scope, false); err != nil {
			return err
		}
		state, err := readProjectLifecycleState(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor.ID, Storage: m.FirestoreStoreID, SpaceID: scope.SpaceID, Project: scope.ProjectID}, nil)
		if err != nil {
			return err
		}
		for _, item := range definitions {
			ref := datatug.ProjectObjectRef{Kind: "watch", ID: scope.Environment + "/" + item.ID}
			if !state.archived[ref] && !state.deleted[ref] {
				visible = append(visible, item)
			}
		}
		return nil
	})
	return visible, err
}

// projectVisibilityItems is a narrow owning Incidentius projection of current
// incident headers. Fact/event/evidence history is never enumerated to establish
// target membership. Title and identity are already public in IncidentView.
func (s *HostedIncidentStore) projectVisibilityItems(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string) ([]incidents.Incident, error) {
	scope := hostedIncidentScope{actor: actor, space: space, project: project, environment: environment}
	if err := s.authorize(ctx, tx, scope, false); err != nil {
		return nil, err
	}
	expected := s.projectRef(scope)
	items := []incidents.Incident{}
	count := 0
	err := listDetectiveDocumentsWithID(ctx, tx, space, project, m.DetectiveIncidentRecordsCollection, "", hostedIncidentListMaxIncidents+1, func(id string, raw []byte) error {
		count++
		if count > hostedIncidentListMaxIncidents {
			return datatug.ErrProjectUsageIncomplete
		}
		var item incidents.Incident
		if json.Unmarshal(raw, &item) != nil || item.Validate() != nil || item.Ref.StoreID != s.scopedStoreID(scope) || item.Ref.IncidentID != id || len(item.Projects) != 1 || item.Projects[0].ValidateFactScope() != nil || item.Projects[0].StoreID != expected.StoreID || item.Projects[0].ProjectID != expected.ProjectID {
			return datatug.ErrProjectUsageIncomplete
		}
		if item.Projects[0].Environment != environment || item.WorkItemID != "" {
			return nil
		}
		items = append(items, item)
		// Every appended item has already passed the count bound above.
		return nil
	})
	return items, err
}

func (s *SharedProjectService) activeProjectIncidentViews(ctx context.Context, actor, space, project string, items []incidents.IncidentView) ([]incidents.IncidentView, error) {
	visible := make([]incidents.IncidentView, 0, len(items))
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		state, err := readProjectLifecycleState(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: m.FirestoreStoreID, SpaceID: space, Project: project}, nil)
		if err != nil {
			return err
		}
		for _, item := range items {
			ref := datatug.ProjectObjectRef{Kind: "incident", ID: item.Ref.StoreID + "/" + item.Ref.IncidentID}
			if item.WorkItemID != "" {
				ref = datatug.ProjectObjectRef{Kind: "work", ID: item.WorkItemID}
			}
			if !state.archived[ref] && !state.deleted[ref] {
				visible = append(visible, item)
			}
		}
		return nil
	})
	return visible, err
}

// selected is the server-attested operation scope returned by the owning API
// resolver. Rebuild its private parent and mount digest before reading flags.
func (s *SharedProjectService) visibilitySessionNamespace(source datatug.ProjectLifecycleScope, selected SessionOperationScope) (sessioncontext.NativeNamespace, error) {
	if s == nil || sharedProjectPortAbsent(s.db) || source.ActorID == "" || selected.DatabaseID == "" || selected.NamespaceID == "" || selected.Storage != source.Storage || selected.Project != source.Project ||
		(source.Storage == m.FirestoreStoreID && (source.SpaceID != selected.SpaceID || source.Project != selected.ProjectID)) ||
		(source.Storage == m.GithubStoreID && (source.SpaceID != "" || source.Branch == "")) {
		return sessioncontext.NativeNamespace{}, sessioncontext.ErrForbidden
	}
	repo, err := SessionNativeRepository(visibilitySessionMount{database: selected.DatabaseID, db: s.db}, selected)
	if err != nil {
		return sessioncontext.NativeNamespace{}, err
	}
	return repo.NativeNamespace(), nil
}

type visibilitySessionMount struct {
	database string
	db       dal.DB
}

func (m visibilitySessionMount) ID() string { return m.database }
func (m visibilitySessionMount) DB() dal.DB { return m.db }
