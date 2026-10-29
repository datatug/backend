package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type hostedLifecycleChangingOwnerMount struct {
	db     dal.DB
	change func()
}

func (m hostedLifecycleChangingOwnerMount) ID() string { return "datatug-sessions" }
func (m hostedLifecycleChangingOwnerMount) DB() dal.DB { m.change(); return m.db }

type hostedLifecycleBirthReadFault struct{ dal.ReadwriteTransaction }

func (hostedLifecycleBirthReadFault) Get(context.Context, record.Record) error { return errUsageReader }

func TestHostedLifecycleFactoryRejectsMismatchedAndChangingNestedOwners(t *testing.T) {
	for _, mode := range []string{"detective project", "shipping owner", "changing startup owner"} {
		t.Run(mode, func(t *testing.T) {
			db, project := newHostedLifecycleProject(t)
			detective, err := NewDetectiveService(project, nil)
			if err != nil {
				t.Fatal(err)
			}
			options := HostedProjectLifecycleOptions{Project: project, Sessions: hostedSessionTestMount{db}, Detective: detective}
			switch mode {
			case "detective project":
				copy := *project
				detective.project = &copy
			case "shipping owner":
				detective.shippingSessions = &HostedSessionDetectiveService{options: HostedSessionDetectiveOptions{Detective: &DetectiveService{}}}
			case "changing startup owner":
				options.Sessions = hostedLifecycleChangingOwnerMount{db: db, change: func() { project.now = nil }}
			}
			if _, err = NewHostedProjectLifecycleServices(options); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
				t.Fatal("unbound/changing owner accepted", mode, err)
			}
		})
	}
	f := newHostedLifecycleFixture(t)
	p := f.services.Project.hostedLifecycle
	p.detective = &DetectiveService{project: f.services.Project, incidentStore: &HostedIncidentStore{}}
	if p.sourcesBound() {
		t.Fatal("changed incident owner remained bound")
	}
	p.detective.incidentStore = nil
	p.detective.shippingSessions = &HostedSessionDetectiveService{options: HostedSessionDetectiveOptions{}}
	if p.sourcesBound() {
		t.Fatal("unmounted shipping owner remained bound")
	}
}
func TestHostedLifecycleBirthRefusesExistingControlAndReadFailure(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ctx := context.Background()
	if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if _, err := f.services.Project.prepareHostedLifecycleBirth(ctx, hostedLifecycleBirthReadFault{tx}, f.scope.SpaceID, f.scope.Project, sharedTestTime, true); !errors.Is(err, errUsageReader) {
			t.Fatal("birth source failure ignored", err)
		}
		if _, err := f.services.Project.prepareHostedLifecycleBirth(ctx, tx, f.scope.SpaceID, f.scope.Project, sharedTestTime, true); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
			t.Fatal("existing control was recertified", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
