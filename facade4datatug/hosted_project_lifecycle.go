package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"time"
)

// The host constructs every owning route service from Project BEFORE accepting
// requests. This returns a configured copy and never changes an existing service.
// All registered writers and the session mount must use this exact host DB.
// Drain binaries predating admission fences before enabling lifecycle routes.
type HostedProjectLifecycleServices struct {
	Project   *SharedProjectService
	Lifecycle *SharedProjectLifecycleStore
	Detective *DetectiveService
}
type HostedProjectLifecycleOptions struct {
	Project  *SharedProjectService
	Sessions sessioncontext.MountedDatabase
	// Optional existing owning service. Its configured source provider is reused
	// by immutable-body inventory and definition admission in the returned copies.
	Detective *DetectiveService
}
type hostedProjectLifecycleInventory struct {
	project   *SharedProjectService
	mounted   sessioncontext.MountedDatabase
	registry  string
	detective *DetectiveService
}
type hostedLifecycleCoverage struct {
	Version   int       `json:"version"`
	Mount     string    `json:"mount"`
	Registry  string    `json:"registry"`
	Epoch     string    `json:"epoch"`
	CreatedAt time.Time `json:"createdAt"`
	Verified  bool      `json:"verified"`
}

func (c hostedLifecycleCoverage) valid(space, project string) bool {
	return c.Version == 1 && detectiveID(c.Mount) && (len(c.Registry) == 64 && shippingHex(c.Registry)) && !c.CreatedAt.IsZero() && c.CreatedAt.Location() == time.UTC && c.Epoch == hostedLifecycleEpoch(space, project, c.Mount, c.Registry, c.CreatedAt)
}
func hostedLifecycleEpoch(space, project, mount, registry string, at time.Time) string {
	return projectLifecycleHash(struct {
		Domain, Space, Project, Mount, Registry string
		At                                      time.Time
	}{"hosted-project-lifecycle/1", space, project, mount, registry, at})
}
func hostedLifecycleRegistryDigest() string {
	return projectLifecycleHash(struct{ Sources, Writers []string }{hostedLifecycleCollections(), []string{"query-asset-definition/1", "meaning/1", "session-retained/1", "detective/1", "work-incident-postmortem/1", "watch-retained-enrollment/1", "shipping/1", "favorite/1", "demo-bootstrap-refresh/1", "environment/1"}})
}

// Only NEW projects created through the configured service can acquire a birth
// epoch. Existing/unregistered sources cannot be certified by this constructor.
func NewHostedProjectLifecycleServices(options HostedProjectLifecycleOptions) (HostedProjectLifecycleServices, error) {
	project, mounted := options.Project, options.Sessions
	if project == nil || project.now == nil || sharedProjectPortAbsent(project.db) || project.db.Adapter().Name() != "firestore" || sharedProjectPortAbsent(mounted) || !detectiveID(mounted.ID()) || !sameNativePort(project.db, mounted.DB()) {
		return HostedProjectLifecycleServices{}, datatug.ErrProjectUsageIncomplete
	}
	copy := *project
	inventory := &hostedProjectLifecycleInventory{project: &copy, mounted: mounted, registry: hostedLifecycleRegistryDigest()}
	if options.Detective != nil {
		if options.Detective.project != project {
			return HostedProjectLifecycleServices{}, datatug.ErrProjectUsageIncomplete
		}
		detectiveCopy := *options.Detective
		detectiveCopy.project = &copy
		if !sharedProjectPortAbsent(detectiveCopy.incidentStore) {
			hosted, ok := detectiveCopy.incidentStore.(*HostedIncidentStore)
			if !ok || hosted == nil || hosted.project != project || hosted.service != options.Detective {
				return HostedProjectLifecycleServices{}, datatug.ErrProjectUsageIncomplete
			}
			incidentCopy := *hosted
			incidentCopy.project = &copy
			incidentCopy.service = &detectiveCopy
			detectiveCopy.incidentStore = &incidentCopy
		}
		if detectiveCopy.shippingSessions != nil {
			sessionCopy := *detectiveCopy.shippingSessions
			if sessionCopy.options.Detective != options.Detective {
				return HostedProjectLifecycleServices{}, datatug.ErrProjectUsageIncomplete
			}
			sessionCopy.options.Detective = &detectiveCopy
			detectiveCopy.shippingSessions = &sessionCopy
		}
		inventory.detective = &detectiveCopy
	}
	copy.hostedLifecycle = inventory
	store, err := NewSharedProjectLifecycleStore(&copy, inventory)
	if err != nil {
		return HostedProjectLifecycleServices{}, err
	}
	return HostedProjectLifecycleServices{Project: &copy, Lifecycle: store, Detective: inventory.detective}, nil
}
func (s *SharedProjectService) prepareHostedLifecycleBirth(ctx context.Context, tx dal.ReadwriteTransaction, space, project string, at time.Time, verified bool) (func() error, error) {
	if s.hostedLifecycle == nil {
		return nil, nil
	}
	// Firestore timestamps retain microseconds; the private JSON payload must
	// bind the same canonical creation instant as the native project timestamp.
	at = at.Truncate(time.Microsecond)
	scope := datatug.ProjectLifecycleScope{ActorID: "hosted-project-birth", Storage: m.FirestoreStoreID, SpaceID: space, Project: project}
	state, err := readProjectLifecycleState(ctx, tx, scope, nil)
	if err != nil {
		return nil, err
	}
	if state.generation != 0 || len(state.archived) != 0 || len(state.history) != 0 {
		return nil, datatug.ErrProjectUsageIncomplete
	}
	c := &hostedLifecycleCoverage{Version: 1, Mount: s.hostedLifecycle.mounted.ID(), Registry: s.hostedLifecycle.registry, CreatedAt: at, Verified: verified && s.hostedLifecycle.sourcesBound()}
	c.Epoch = hostedLifecycleEpoch(space, project, c.Mount, c.Registry, at)
	state.coverage = c
	return state.prepareGeneration(ctx, tx, scope, at)
}

func (p *hostedProjectLifecycleInventory) sourcesBound() bool {
	if p.detective == nil {
		return true
	}
	if !sharedProjectPortAbsent(p.detective.incidentStore) {
		hosted, ok := p.detective.incidentStore.(*HostedIncidentStore)
		if !ok || hosted == nil || hosted.project != p.project || hosted.service != p.detective {
			return false
		}
	}
	if p.detective.shippingSessions != nil {
		mount := p.detective.shippingSessions.options.Mounted
		if sharedProjectPortAbsent(mount) || !sameNativePort(mount.DB(), p.project.db) || mount.ID() != p.mounted.ID() {
			return false
		}
	}
	return true
}
