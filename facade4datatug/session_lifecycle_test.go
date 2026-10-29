package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func hostedSessionGeneration(t *testing.T, f hostedSessionFixture) int64 {
	t.Helper()
	var generation int64
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		state, err := readProjectLifecycleState(ctx, tx, datatug.ProjectLifecycleScope{ActorID: f.principal.Actor, Storage: f.scope.Storage, SpaceID: f.scope.SpaceID, Project: f.scope.ProjectID}, nil)
		generation = state.generation
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return generation
}

func TestGuardedSessionWriterAdvancesGenerationAndRejectsLegacyLifecycleTransitions(t *testing.T) {
	f := newHostedSessionFixture(t)
	before := hostedSessionGeneration(t, f)
	snapshot, err := f.core.GetSnapshot(f.ctx, f.principal, "session")
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.core.Execute(f.ctx, f.principal, sessioncontext.Command{OpID: "safe-rename", Action: "renameSession", SessionID: "session", ExpectedVersion: snapshot.Session.Version, Title: "Renamed session"})
	if err != nil {
		t.Fatal(err)
	}
	if after := hostedSessionGeneration(t, f); after != before+1 {
		t.Fatalf("writer omitted project fence: %d -> %d", before, after)
	}
	before++
	for _, transition := range []string{"archive", "delete"} {
		_, err = f.core.Execute(f.ctx, f.principal, sessioncontext.Command{OpID: "unsafe-" + transition, Action: "transitionSession", SessionID: "session", ExpectedVersion: result.Receipt.SessionVersion, Transition: transition})
		if !errors.Is(err, sessioncontext.ErrUnavailable) {
			t.Fatalf("unverified %s accepted: %v", transition, err)
		}
		current, err := f.core.GetSnapshot(f.ctx, f.principal, "session")
		if err != nil || current.Session.Version != result.Receipt.SessionVersion || current.Session.State != "active" || hostedSessionGeneration(t, f) != before {
			t.Fatalf("partial rejected lifecycle: %+v %v", current.Session, err)
		}
	}
	if err = seedLegacySessionTransition(t, f, sessioncontext.Command{OpID: "legacy-archive", Action: "transitionSession", SessionID: "session", ExpectedVersion: result.Receipt.SessionVersion, Transition: "archive"}); err != nil {
		t.Fatal(err)
	}
	_, err = f.core.Execute(f.ctx, f.principal, sessioncontext.Command{OpID: "unsafe-restore", Action: "transitionSession", SessionID: "session", ExpectedVersion: result.Receipt.SessionVersion + 1, Transition: "restore"})
	if !errors.Is(err, sessioncontext.ErrUnavailable) || hostedSessionGeneration(t, f) != before {
		t.Fatalf("unverified legacy restore accepted: %v", err)
	}
}

func TestGuardedSessionWriterCannotAddUnknownReferencesAfterArchive(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	f.change(f.query, "archive", "archive-before-session")
	mounted := hostedSessionTestMount{f.db}
	repo, err := f.project.GuardedSessionRepository(mounted, SessionOperationScope{Storage: f.scope.Storage, Project: f.scope.Project, SpaceID: f.scope.SpaceID, ProjectID: f.scope.Project}, f.scope.ActorID)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := sessioncontext.NewService(repo, func(context.Context, sessioncontext.Access) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	p := sessioncontext.Principal{Actor: f.scope.ActorID, DatabaseID: mounted.ID(), ProjectID: f.scope.Project}
	_, err = svc.Execute(f.ctx, p, sessioncontext.Command{OpID: "unknown-session", Action: "createSession", SessionID: "session", BagID: "bag", DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, Title: "Unknown dependencies", Scope: &sessioncontext.Scope{EnvironmentID: "demo", IdentityDomain: "demo-source"}})
	if !errors.Is(err, sessioncontext.ErrUnavailable) {
		t.Fatalf("unknown reference batch admitted: %v", err)
	}
	if _, err = svc.GetSnapshot(f.ctx, p, "session"); !errors.Is(err, sessioncontext.ErrNotFound) {
		t.Fatalf("refused session persisted: %v", err)
	}
}
