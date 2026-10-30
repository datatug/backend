package facade4datatug

import (
	"context"
	"errors"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// GuardedSessionRepository is the application boundary for ordinary and native
// session commands. Legacy state transitions cannot bypass project usage review.
// Co-located Firestore writes share the project generation fence. This is writer
// participation, not complete inventory: unknown reference-bearing batches are
// refused once archives exist until their typed projection is installed.
// Cross-database/GitHub histories remain unverified for lifecycle purposes.
func (s *SharedProjectService) GuardedSessionRepository(mounted sessioncontext.MountedDatabase, selected SessionOperationScope, actor string) (*sessioncontext.DALRepository, error) {
	if actor == "" || s != nil && s.now == nil {
		return nil, sessioncontext.ErrUnavailable
	}
	repo, err := SessionNativeRepository(mounted, selected)
	if err != nil {
		return nil, err
	}
	namespace := repo.NativeNamespace()
	coLocated := s != nil && selected.Storage == models4datatug.FirestoreStoreID && sameNativePort(s.db, mounted.DB())
	admission := hostedSessionWriteAdmission{project: s, namespace: namespace, coLocated: coLocated, selected: selected, actor: actor}
	return repo.WithRetainedWriteAdmission(admission.prepare)
}

// This owning boundary also validates descriptors supplied by the session
// repository; foreign or malformed batches fail before any project fence write.
type hostedSessionWriteAdmission struct {
	project   *SharedProjectService
	namespace sessioncontext.NativeNamespace
	coLocated bool
	selected  SessionOperationScope
	actor     string
}

func (a hostedSessionWriteAdmission) prepare(ctx context.Context, tx dal.ReadwriteTransaction, actual sessioncontext.NativeNamespace, changes []sessioncontext.RetainedWrite) (func() error, error) {
	if actual != a.namespace {
		return nil, sessioncontext.ErrForbidden
	}
	for _, change := range changes {
		if change.After.Collection != sessioncontext.Sessions {
			continue
		}
		var after, before sessioncontext.Session
		if apicontract.DecodeStrict(change.After.Payload, &after) != nil || after.ID != change.After.ID || after.ID != change.After.SessionID || after.Version != change.After.Version || after.ProjectID != a.namespace.ProjectID || after.DatabaseID != a.namespace.DatabaseID {
			return nil, sessioncontext.ErrUnavailable
		}
		if change.Before != nil && apicontract.DecodeStrict(change.Before.Payload, &before) != nil {
			return nil, sessioncontext.ErrUnavailable
		}
		lifecycle := func(state string) bool { return state == "archived" || state == "deleted" }
		if after.State != before.State && (lifecycle(after.State) || lifecycle(before.State)) {
			return nil, errors.Join(sessioncontext.ErrUnavailable, datatug.ErrProjectUsageIncomplete)
		}
	}
	if !a.coLocated {
		return func() error { return nil }, nil
	}
	scope := datatug.ProjectLifecycleScope{ActorID: a.actor, Storage: models4datatug.FirestoreStoreID, SpaceID: a.selected.SpaceID, Project: a.selected.ProjectID}
	persist, err := prepareUnprojectedProjectWrite(ctx, tx, scope, a.project.now().UTC())
	if err != nil {
		return nil, errors.Join(sessioncontext.ErrUnavailable, err)
	}
	return persist, nil
}
