package facade4datatug

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// Legacy restoration uses the owning transition model and shares the generic
// visibility receipt's transaction. New archives only change the overlay.
func (s *operationalProjectVisibilityInventory) PrepareProjectVisibilityRestore(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, ref datatug.ProjectObjectRef) (PreparedProjectVisibilityRestore, error) {
	var out PreparedProjectVisibilityRestore
	targets, err := s.ReadProjectVisibility(ctx, tx, scope)
	if err != nil {
		return out, err
	}
	return s.prepareProjectVisibilityRestore(ctx, tx, scope, targets, ref)
}

// The caller supplies the current owning inventory from this same transaction.
// Separate mutation planning from enumeration so malformed native records and
// storage failures cannot bypass owning authorization or escape partial writes.
func (s *operationalProjectVisibilityInventory) prepareProjectVisibilityRestore(ctx context.Context, tx dal.ReadwriteTransaction, scope datatug.ProjectLifecycleScope, targets ProjectVisibilityTargets, ref datatug.ProjectObjectRef) (PreparedProjectVisibilityRestore, error) {
	var out PreparedProjectVisibilityRestore
	if !targets.Access[ref].CanRead || !targets.Access[ref].CanManage {
		return out, ErrSharedProjectUnauthorized
	}
	var target datatug.ProjectObjectUsage
	found := false
	for _, item := range targets.Objects {
		if item.Ref == ref {
			target, found = item, true
			break
		}
	}
	if !found || !target.Archived {
		return out, datatug.ErrProjectLifecycleConflict
	}
	at := dal.NormalizeTime(s.options.Project.now().UTC())
	switch ref.Kind {
	case "work":
		service := s.options.Work
		if service == nil {
			return out, datatug.ErrProjectUsageIncomplete
		}
		item, err := readWork(ctx, tx, targets.SpaceID, targets.ProjectID, ref.ID)
		if err != nil {
			return out, err
		}
		before := item
		if item.Lifecycle != "archived" || item.Type != "case" {
			return out, datatug.ErrProjectUsageIncomplete
		}
		if err = item.Transition("active", "Restored in DataTug", "", scope.ActorID, false, at); err != nil {
			return out, err
		}
		item.Version++
		item.UpdatedAt = at
		unit := &workUnit{tx: tx, space: targets.SpaceID, project: targets.ProjectID, at: at}
		if err = unit.put(ctx, m.WorkItemsCollection, item.ID, item.Version, item); err != nil {
			return out, err
		}
		if err = unit.bumpGraph(ctx); err != nil {
			return out, err
		}
		event := m.WorkActivity{ID: "visibility-restore-" + strconv.FormatInt(item.Version, 10), ItemID: item.ID, Version: item.Version, ActorID: scope.ActorID, Action: "restore", Fields: []string{"status", "closure"}, At: at, Changes: workChanges(before, item), Summary: "Restored in DataTug"}
		if err = unit.putActivity(ctx, event); err != nil {
			return out, err
		}
		target.Archived = false
		target.ContentRevision = strconv.FormatInt(item.Version, 10)
		return PreparedProjectVisibilityRestore{Target: target, Apply: func() error { return unit.flush(ctx) }}, nil
	case "session":
		if s.options.Mounted == nil {
			return out, datatug.ErrProjectUsageIncomplete
		}
		selected := SessionOperationScope{Storage: scope.Storage, Project: scope.Project, SpaceID: targets.SpaceID, ProjectID: targets.ProjectID}
		repo, err := SessionNativeRepository(s.options.Mounted, selected)
		if err != nil {
			return out, err
		}
		_, sessionID, qualified := strings.Cut(ref.ID, "/")
		canonical, identityErr := sessioncontext.SessionLifecycleID(repo.NativeNamespace(), sessionID)
		if !qualified || identityErr != nil || canonical != ref.ID {
			return out, sessioncontext.ErrForbidden
		}
		buffer, err := repo.BufferInTransaction(tx)
		if err != nil {
			return out, err
		}
		principal := sessioncontext.Principal{Actor: scope.ActorID, DatabaseID: s.options.Mounted.ID(), ProjectID: targets.ProjectID}
		// Both dependencies were constructed above; this constructor only rejects
		// nil repository or authorizer, neither of which can occur here.
		service, _ := sessioncontext.NewService(buffer, sessionVisibilityRestoreAuthorizer(principal))
		var session sessioncontext.Session
		if err = buffer.View(ctx, func(reader sessioncontext.Reader) error {
			_, err := reader.Load(ctx, sessioncontext.Sessions, sessionID, &session)
			return err
		}); err != nil {
			return out, err
		}
		if session.Owner != scope.ActorID || session.WorkItemID != "" || session.State != "archived" || session.DatabaseID != principal.DatabaseID || session.ProjectID != principal.ProjectID {
			return out, sessioncontext.ErrForbidden
		}
		command := sessioncontext.Command{OpID: "visibility-restore-" + projectLifecycleHash(struct {
			Scope   datatug.ProjectLifecycleScope
			Ref     datatug.ProjectObjectRef
			Version int64
		}{scope, ref, session.Version})[:32], Action: "transitionSession", SessionID: sessionID, DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, ExpectedVersion: session.Version, Transition: "restore"}
		receipt, err := service.Execute(ctx, principal, command)
		if err != nil {
			return out, err
		}
		if err = buffer.PrepareFlush(ctx); err != nil {
			return out, err
		}
		target.Archived = false
		target.ContentRevision = strconv.FormatInt(receipt.Receipt.SessionVersion, 10)
		return PreparedProjectVisibilityRestore{Target: target, Apply: func() error { return buffer.Flush(ctx) }}, nil
	case "case":
		record, document, err := readDetectiveDocument(ctx, tx, targets.SpaceID, targets.ProjectID, m.DetectiveCasesCollection, ref.ID)
		if err != nil {
			return out, err
		}
		var old detective.Case
		if !record.Exists() || json.Unmarshal(document.Payload, &old) != nil || old.ID != ref.ID || old.WorkItemID != "" || old.Version != document.Revision {
			return out, datatug.ErrProjectUsageIncomplete
		}
		next, audit, err := detective.RestoreCase(old, scope.ActorID, at)
		if err != nil {
			return out, err
		}
		if err = prepareDetectiveDocument(document, targets.SpaceID, targets.ProjectID, m.DetectiveCasesCollection, ref.ID, next.Version, next, at, document.ExpiresAt); err != nil {
			return out, err
		}
		target.Archived = false
		target.ContentRevision = strconv.FormatInt(next.Version, 10)
		return PreparedProjectVisibilityRestore{Target: target, Apply: func() error {
			if err := tx.Set(ctx, record); err != nil {
				return err
			}
			return writeDetectiveAudit(ctx, tx, targets.SpaceID, targets.ProjectID, scope.ActorID, "visibility-restore-"+ref.ID+"-"+strconv.FormatInt(next.Version, 10), audit)
		}}, nil
	default:
		return out, datatug.ErrProjectUsageIncomplete
	}
}

func sessionVisibilityRestoreAuthorizer(principal sessioncontext.Principal) sessioncontext.Authorizer {
	return func(_ context.Context, access sessioncontext.Access) error {
		if access.Principal != principal {
			return sessioncontext.ErrForbidden
		}
		return nil
	}
}
