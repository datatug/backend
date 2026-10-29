package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func (s *WorkService) contextRepository(space, project string) (*sessioncontext.DALRepository, error) {
	// This is the existing session-context operational namespace, including the
	// exact source locator hashing. Private execution snapshots use that same API.
	parent := record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", space), "ext", "datatug"), "sessionProjects", sessionProjectHash(project))
	return sessioncontext.NewDALRepository(s.mounted, parent)
}
func sessionProjectHash(project string) string {
	sum := sha256.Sum256([]byte("firestore\x00" + project))
	return hex.EncodeToString(sum[:])
}

func (s *WorkService) guardedContextRepository(actor, space, project string) (*sessioncontext.DALRepository, error) {
	return s.project.GuardedSessionRepository(s.mounted, SessionOperationScope{Storage: m.FirestoreStoreID, Project: project, SpaceID: space, ProjectID: project}, actor)
}

func workContextPolicy(actor string, item m.WorkItem, envs []m.WorkEnvironment, write bool) sessioncontext.Authorizer {
	return func(_ context.Context, access sessioncontext.Access) error {
		if access.Principal.Actor != actor || access.Principal.ProjectID != item.ProjectID {
			return sessioncontext.ErrForbidden
		}
		if access.Scope != nil {
			found := false
			for _, env := range envs {
				found = found || env.EnvironmentID == access.Scope.EnvironmentID && env.IdentityDomain == access.Scope.IdentityDomain
			}
			if !found {
				return sessioncontext.ErrForbidden
			}
		}
		if !write && access.Action != "read" && access.Action != "copyContext" && access.Action != "readEntryRevision" && access.Action != "listEntryRevisions" {
			return sessioncontext.ErrForbidden
		}
		return nil
	}
}
func (s *WorkService) workContext(repo sessioncontext.Repository, actor string, item m.WorkItem, envs []m.WorkEnvironment, write bool) (*sessioncontext.Service, sessioncontext.Principal, error) {
	p := sessioncontext.Principal{Actor: actor, DatabaseID: s.mounted.ID(), ProjectID: item.ProjectID}
	service, e := sessioncontext.NewWorkService(repo, sessioncontext.WorkBinding{WorkItemID: item.ID, SessionID: item.ContextSessionID, IndexOwner: item.CreatedBy, DatabaseID: p.DatabaseID, ProjectID: p.ProjectID}, workContextPolicy(actor, item, envs, write))
	return service, p, e
}

type workReadContext struct{ reader sessioncontext.Reader }

func (r workReadContext) View(_ context.Context, f func(sessioncontext.Reader) error) error {
	return f(r.reader)
}
func (r workReadContext) Transact(context.Context, func(sessioncontext.Transaction) error) error {
	return sessioncontext.ErrReadOnly
}

func (s *WorkService) Context(ctx context.Context, actor, space, project, id string) (sessioncontext.Snapshot, error) {
	var out sessioncontext.Snapshot
	if s == nil || detectiveScope(actor, space, project) != nil || !detectiveID(id) {
		return out, ErrDetectiveInvalid
	}
	envs, e := s.environments(ctx, actor, space, project)
	if e != nil {
		return out, e
	}
	repo, e := s.contextRepository(space, project)
	if e != nil {
		return out, e
	}
	e = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, e := s.access(ctx, tx, actor, space, project); e != nil {
			return e
		}
		item, e := readWork(ctx, tx, space, project, id)
		if e != nil {
			return e
		}
		reader, e := repo.ReaderInTransaction(tx)
		if e != nil {
			return e
		}
		service, p, e := s.workContext(workReadContext{reader}, actor, item, envs, false)
		if e != nil {
			return e
		}
		out, e = service.GetSnapshot(ctx, p, item.ContextSessionID)
		return e
	})
	return out, e
}

func contextSelection(snapshot sessioncontext.Snapshot) []sessioncontext.EntryRef {
	refs := []sessioncontext.EntryRef{}
	for _, e := range snapshot.Entries {
		refs = append(refs, sessioncontext.EntryRef{EntryID: e.ID, RevisionID: e.CurrentRevisionID})
	}
	return refs
}

func (s *WorkService) contextMutation(ctx context.Context, u *workUnit, actor string, a workAccess, item *m.WorkItem, r m.WorkAction, envs []m.WorkEnvironment, out *m.WorkDetail) (*sessioncontext.BufferedRepository, error) {
	needed := r.Action == "create" || r.Action == "context" || r.Action == "refresh-context" || r.Action == "propose-context" || r.Action == "accept-context" || r.Action == "execution-snapshot"
	if !needed {
		return nil, nil
	}
	repo, e := s.guardedContextRepository(actor, item.SpaceID, item.ProjectID)
	if e != nil {
		return nil, e
	}
	buffer, e := repo.BufferInTransaction(u.tx)
	if e != nil {
		return nil, e
	}
	service, p, e := s.workContext(buffer, actor, *item, envs, true)
	if e != nil {
		return nil, e
	}
	if r.Action == "create" {
		if len(envs) == 0 {
			return nil, sessioncontext.ErrUnavailable
		}
		scope := &sessioncontext.Scope{EnvironmentID: envs[0].EnvironmentID, IdentityDomain: envs[0].IdentityDomain}
		if r.ContextScope != nil {
			scope = r.ContextScope
		}
		_, e = service.Execute(ctx, p, sessioncontext.Command{OpID: r.OperationID, Action: "createSession", SessionID: item.ContextSessionID, DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, BagID: "wb_" + item.ID, Title: item.Title, Scope: scope})
		if e != nil {
			return nil, e
		}
		if item.ParentID == "" {
			return buffer, nil
		}
		parent, e := readWork(ctx, u.tx, item.SpaceID, item.ProjectID, item.ParentID)
		if e != nil {
			return nil, e
		}
		source, _, e := s.workContext(buffer, actor, parent, envs, false)
		if e != nil {
			return nil, e
		}
		snapshot, e := source.GetSnapshot(ctx, p, parent.ContextSessionID)
		if e != nil {
			return nil, e
		}
		refs := contextSelection(snapshot)
		if len(refs) > 0 {
			_, e = sessioncontext.CopyContext(ctx, p, source, service, sessioncontext.CopyContextCommand{OpID: "inherit_" + workHash(r.OperationID)[:32], SourceSessionID: parent.ContextSessionID, DestinationSessionID: item.ContextSessionID, ExpectedSourceVersion: snapshot.Session.Version, ExpectedDestinationVersion: 1, Selection: refs})
		}
		return buffer, e
	}
	if r.Action == "context" {
		if r.ContextCommand == nil || r.ContextCommand.SessionID != item.ContextSessionID || r.ContextCommand.OpID != r.OperationID {
			return nil, ErrDetectiveInvalid
		}
		_, e = service.Execute(ctx, p, *r.ContextCommand)
		return buffer, e
	}
	if r.Action == "propose-context" {
		if len(r.Selection) == 0 || len(r.Selection) > sessioncontext.MaxSnapshotEntries || !detectiveID(r.TargetItemID) || r.TargetItemID == item.ID {
			return nil, ErrDetectiveInvalid
		}
		target, e := readWork(ctx, u.tx, item.SpaceID, item.ProjectID, r.TargetItemID)
		if e != nil {
			return nil, e
		}
		if target.Version != r.TargetVersion || target.Lifecycle == "archived" {
			return nil, ErrDetectiveConflict
		}
		snapshot, e := service.GetSnapshot(ctx, p, item.ContextSessionID)
		if e != nil {
			return nil, e
		}
		targetService, _, e := s.workContext(buffer, actor, target, envs, false)
		if e != nil {
			return nil, e
		}
		targetSnapshot, e := targetService.GetSnapshot(ctx, p, target.ContextSessionID)
		if e != nil {
			return nil, e
		}
		if snapshot.Session.Version != r.SourceSessionVersion || targetSnapshot.Session.Version != r.TargetSessionVersion {
			return nil, ErrDetectiveConflict
		}
		valid := map[sessioncontext.EntryRef]bool{}
		for _, ref := range contextSelection(snapshot) {
			valid[ref] = true
		}
		seen := map[sessioncontext.EntryRef]bool{}
		for _, ref := range r.Selection {
			if !valid[ref] || seen[ref] {
				return nil, ErrDetectiveInvalid
			}
			seen[ref] = true
		}
		if e = u.reserveRelated(ctx, "workProposals", item.ID, target.ID); e != nil {
			return nil, e
		}
		proposal := m.WorkProposal{ID: "p_" + workHash([]string{actor, r.OperationID})[:32], SourceID: item.ID, TargetID: target.ID, SourceVersion: item.Version, TargetVersion: target.Version, SourceSessionVersion: r.SourceSessionVersion, TargetSessionVersion: r.TargetSessionVersion, Selection: r.Selection, ActorID: actor, State: "proposed", CreatedAt: u.at}
		if e = u.put(ctx, "workProposals", proposal.ID, 1, proposal); e != nil {
			return nil, e
		}
		return buffer, nil
	}
	if r.Action == "accept-context" {
		if item.OwnerID != actor && !a.access.CanManageAssignments {
			return nil, ErrDetectiveUnauthorized
		}
		pr, pd, e := readDetectiveDocument(ctx, u.tx, item.SpaceID, item.ProjectID, "workProposals", r.ProposalID)
		if e != nil {
			return nil, e
		}
		var proposal m.WorkProposal
		if !pr.Exists() || json.Unmarshal(pd.Payload, &proposal) != nil || proposal.TargetID != item.ID || proposal.State != "proposed" || proposal.TargetVersion != r.ExpectedVersion {
			return nil, ErrDetectiveConflict
		}
		sourceItem, e := readWork(ctx, u.tx, item.SpaceID, item.ProjectID, proposal.SourceID)
		if e != nil {
			return nil, e
		}
		if sourceItem.Version != proposal.SourceVersion || sourceItem.Lifecycle == "archived" {
			return nil, ErrDetectiveConflict
		}
		source, _, e := s.workContext(buffer, actor, sourceItem, envs, false)
		if e != nil {
			return nil, e
		}
		_, e = sessioncontext.CopyContext(ctx, p, source, service, sessioncontext.CopyContextCommand{OpID: r.OperationID, SourceSessionID: sourceItem.ContextSessionID, DestinationSessionID: item.ContextSessionID, ExpectedSourceVersion: proposal.SourceSessionVersion, ExpectedDestinationVersion: proposal.TargetSessionVersion, Selection: proposal.Selection})
		if e != nil {
			return nil, e
		}
		proposal.State = "accepted"
		if e = u.put(ctx, "workProposals", proposal.ID, pd.Revision+1, proposal); e != nil {
			return nil, e
		}
		sourceItem.Version++
		sourceItem.UpdatedAt = u.at
		if e = u.put(ctx, m.WorkItemsCollection, sourceItem.ID, sourceItem.Version, sourceItem); e != nil {
			return nil, e
		}
		eventID := workHash([]string{actor, r.OperationID, "source"})
		if e = u.put(ctx, m.WorkActivityCollection, eventID, 1, m.WorkActivity{ID: eventID, ItemID: sourceItem.ID, Version: sourceItem.Version, ActorID: actor, Action: "context-accepted", At: u.at}); e != nil {
			return nil, e
		}
		return buffer, nil
	}
	if r.Action == "refresh-context" {
		if item.Inheritance != "follow-parent" || item.ParentID == "" {
			return nil, ErrDetectiveInvalid
		}
		parent, e := readWork(ctx, u.tx, item.SpaceID, item.ProjectID, item.ParentID)
		if e != nil {
			return nil, e
		}
		if parent.Lifecycle == "archived" {
			return nil, ErrDetectiveConflict
		}
		source, _, e := s.workContext(buffer, actor, parent, envs, false)
		if e != nil {
			return nil, e
		}
		snapshot, e := source.GetSnapshot(ctx, p, parent.ContextSessionID)
		if e != nil {
			return nil, e
		}
		_, e = sessioncontext.CopyContext(ctx, p, source, service, sessioncontext.CopyContextCommand{OpID: r.OperationID, SourceSessionID: parent.ContextSessionID, DestinationSessionID: item.ContextSessionID, ExpectedSourceVersion: r.SourceSessionVersion, ExpectedDestinationVersion: r.TargetSessionVersion, Selection: contextSelection(snapshot)})
		return buffer, e
	}
	// All other admitted context actions returned above. The remaining action
	// is execution-snapshot (the initial needed allowlist excludes all others).
	{
		snapshot, e := service.GetSnapshot(ctx, p, item.ContextSessionID)
		if e != nil {
			return nil, e
		}
		if snapshot.Session.Version != r.SourceSessionVersion || len(r.Selection) == 0 || len(snapshot.Bags) == 0 {
			return nil, ErrDetectiveConflict
		}
		privateID := "exec_" + workHash([]string{actor, r.OperationID})[:32]
		// NewService rejects only a nil repository or authorizer. The buffer
		// was validated above and workContextPolicy always returns a function.
		private, _ := sessioncontext.NewService(buffer, workContextPolicy(actor, *item, envs, true))
		_, e = private.Execute(ctx, p, sessioncontext.Command{OpID: "prepare_" + workHash(r.OperationID)[:32], Action: "createSession", SessionID: privateID, DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, BagID: "bag_" + privateID, Title: item.Title, Scope: &snapshot.Bags[0].Scope})
		if e != nil {
			return nil, e
		}
		_, e = sessioncontext.CopyContext(ctx, p, service, private, sessioncontext.CopyContextCommand{OpID: r.OperationID, SourceSessionID: item.ContextSessionID, DestinationSessionID: privateID, ExpectedSourceVersion: r.SourceSessionVersion, ExpectedDestinationVersion: 1, Selection: r.Selection})
		if e != nil {
			return nil, e
		}
		out.ExecutionSessionID = privateID
		// Durable recovery points to the same private execution session; a lost
		// response never creates another private authority.
		return buffer, nil
	}
}
