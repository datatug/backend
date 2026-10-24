package facade4datatug

import (
	"context"
	"reflect"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// shippingWorkContextSelection joins an actor-owned applied execution selection
// to current canonical Work context in the caller's capture transaction. It
// never hydrates a legacy value map or substitutes shared values for the
// explicitly selected private revision.
func (s *DetectiveService) shippingWorkContextSelection(ctx context.Context, tx dal.ReadTransaction, actor string, authority *shippingContextAuthority, reader sessioncontext.Reader, item m.WorkItem, scope sessioncontext.Scope, subject sessioncontext.Subject, private sessioncontext.EntryRevision, requireParticipant bool) (m.ShippingWorkContextSelection, error) {
	var out m.ShippingWorkContextSelection
	access, e := s.project.readSharedProjectQueryAccess(ctx, tx, actor, item.SpaceID, item.ProjectID, false)
	if e != nil {
		return out, e
	}
	if item.Lifecycle == "archived" || item.Incident != nil && item.Incident.Environment != scope.EnvironmentID {
		return out, ErrDetectiveConflict
	}
	if requireParticipant && !access.CanManageAssignments && !item.Participant(actor) {
		return out, ErrDetectiveUnauthorized
	}
	namespace := authority.repo.NativeNamespace()
	binding := sessioncontext.WorkBinding{WorkItemID: item.ID, SessionID: item.ContextSessionID, IndexOwner: item.CreatedBy, DatabaseID: namespace.DatabaseID, ProjectID: item.ProjectID}
	service, e := sessioncontext.NewWorkService(workReadContext{reader}, binding, workContextPolicy(actor, item, []m.WorkEnvironment{{EnvironmentID: scope.EnvironmentID, IdentityDomain: scope.IdentityDomain}}, false))
	if e != nil {
		return out, e
	}
	principal := sessioncontext.Principal{Actor: actor, DatabaseID: namespace.DatabaseID, ProjectID: item.ProjectID}
	// A copied revision carries immutable source coordinates. When this Work
	// session appears in its ancestry, an older head cannot be relabeled current,
	// even if its scalar happens to remain equal after a later edit.
	expected, e := s.shippingWorkAncestor(ctx, tx, reader, principal, item.SpaceID, scope, private, item.ContextSessionID)
	if e != nil {
		return out, e
	}
	var session sessioncontext.Session
	version, e := reader.Load(ctx, sessioncontext.Sessions, item.ContextSessionID, &session)
	if e != nil {
		return out, e
	}
	if session.ID != item.ContextSessionID || session.WorkItemID != item.ID || session.Owner != item.CreatedBy || session.DatabaseID != namespace.DatabaseID || session.ProjectID != item.ProjectID || session.State != "active" || session.Version != version || len(session.BagIDs) > 64 {
		return out, ErrDetectiveConflict
	}
	visited := 0
	found := false
	for _, bagID := range session.BagIDs {
		var bag sessioncontext.Bag
		bagVersion, e := reader.Load(ctx, sessioncontext.Bags, bagID, &bag)
		if e != nil {
			return out, e
		}
		if bag.ID != bagID || bag.SessionID != session.ID || bag.Version != bagVersion {
			return out, ErrDetectiveConflict
		}
		if bag.Scope != scope {
			continue
		}
		for _, entryID := range bag.EntryIDs {
			visited++
			if visited > sessioncontext.MaxSnapshotEntries {
				return out, ErrDetectiveCapacity
			}
			var entry sessioncontext.Entry
			entryVersion, e := reader.Load(ctx, sessioncontext.Entries, entryID, &entry)
			if e != nil {
				return out, e
			}
			if entry.ID != entryID || entry.SessionID != session.ID || entry.BagID != bag.ID || entry.Version != entryVersion {
				return out, ErrDetectiveConflict
			}
			if expected != nil && (expected.EntryID != entry.ID || expected.BagID != bag.ID) {
				continue
			}
			if !reflect.DeepEqual(entry.Subject, subject) {
				continue
			}
			if expected != nil && expected.RevisionID != entry.CurrentRevisionID {
				return out, ErrDetectiveConflict
			}
			revision, e := service.ReadEntryRevision(ctx, principal, session.ID, entry.ID, entry.CurrentRevisionID)
			if e != nil {
				return out, e
			}
			if !reflect.DeepEqual(revision.Subject, subject) || !reflect.DeepEqual(revision.Value, private.Value) {
				if expected != nil {
					return out, ErrDetectiveConflict
				}
				continue
			}
			if found {
				return out, ErrDetectiveConflict
			}
			found = true
			out = m.ShippingWorkContextSelection{WorkItemID: item.ID, WorkVersion: item.Version, SessionID: session.ID, SessionVersion: session.Version, BagID: bag.ID, BagVersion: bag.Version, EntryID: entry.ID, RevisionID: revision.ID}
		}
	}
	if !found {
		return out, ErrDetectiveConflict
	}
	return out, nil
}
func (s *DetectiveService) shippingWorkAncestor(ctx context.Context, tx dal.ReadTransaction, reader sessioncontext.Reader, p sessioncontext.Principal, space string, scope sessioncontext.Scope, revision sessioncontext.EntryRevision, sessionID string) (*sessioncontext.ContextSource, error) {
	seen := map[string]bool{}
	for depth := 0; revision.Source != nil; depth++ {
		source := revision.Source
		if source.SessionID == sessionID {
			copy := *source
			return &copy, nil
		}
		if depth >= 32 || seen[source.RevisionID] {
			return nil, ErrDetectiveConflict
		}
		seen[source.RevisionID] = true
		var sourceSession sessioncontext.Session
		if _, e := reader.Load(ctx, sessioncontext.Sessions, source.SessionID, &sourceSession); e != nil {
			return nil, e
		}
		if sourceSession.ID != source.SessionID || sourceSession.DatabaseID != p.DatabaseID || sourceSession.ProjectID != p.ProjectID {
			return nil, ErrDetectiveUnauthorized
		}
		var service *sessioncontext.Service
		if sourceSession.WorkItemID != "" {
			work, e := readWork(ctx, tx, space, p.ProjectID, sourceSession.WorkItemID)
			if e != nil {
				return nil, e
			}
			if work.ContextSessionID != sourceSession.ID {
				return nil, ErrDetectiveUnauthorized
			}
			service, e = sessioncontext.NewWorkService(workReadContext{reader}, sessioncontext.WorkBinding{WorkItemID: work.ID, SessionID: work.ContextSessionID, IndexOwner: work.CreatedBy, DatabaseID: p.DatabaseID, ProjectID: work.ProjectID}, workContextPolicy(p.Actor, work, []m.WorkEnvironment{{EnvironmentID: scope.EnvironmentID, IdentityDomain: scope.IdentityDomain}}, false))
			if e != nil {
				return nil, e
			}
		} else {
			if sourceSession.Owner != p.Actor {
				return nil, ErrDetectiveUnauthorized
			}
			// The pinned constructor rejects only nil repository/authorizer; both
			// are concrete nonnil values here. Revision reads still authorize below.
			service, _ = sessioncontext.NewService(workReadContext{reader}, func(_ context.Context, a sessioncontext.Access) error {
				if a.Principal != p || a.Scope != nil && *a.Scope != scope {
					return sessioncontext.ErrForbidden
				}
				return nil
			})
		}
		parent, e := service.ReadEntryRevision(ctx, p, source.SessionID, source.EntryID, source.RevisionID)
		if e != nil {
			return nil, e
		}
		if parent.ID != source.RevisionID || parent.EntryID != source.EntryID || parent.BagID != source.BagID || !reflect.DeepEqual(parent.Subject, revision.Subject) || !reflect.DeepEqual(parent.Value, revision.Value) {
			return nil, ErrDetectiveConflict
		}
		revision = parent
	}
	return nil, nil
}
