package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

// legacyWatchReferenceRewrite replaces the native-environment Watch reference
// of one item with the exact environment-free representation persisted by 795
// and earlier: the target keeps the mapped local Work environment and the
// indexed subject is the environment-free identity.
func legacyWatchReferenceRewrite(t *testing.T, f *workTestFixture, item m.WorkItem, created m.WorkDetail) m.WorkTarget {
	t.Helper()
	legacyTarget := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project, Environment: "local-work-demo"}
	current := ""
	for _, link := range created.Links {
		if link.Target.Kind == "watch" {
			current = link.ID
		}
	}
	if current == "" {
		t.Fatalf("create produced no Watch reference: %+v", created.Links)
	}
	legacySubject := legacyWatchArtifactSubject(legacyTarget)
	link := m.WorkLink{ID: m.WorkLinkID(item.ID, "reference", legacyTarget), SourceID: item.ID, Relation: "reference", Target: legacyTarget, CreatedBy: "actor", CreatedAt: sharedTestTime}
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, d := m.NewDetectiveDocumentRecord(f.space, f.project, m.WorkLinksCollection, link.ID)
		if e := prepareDetectiveDocument(d, f.space, f.project, m.WorkLinksCollection, link.ID, 1, link, sharedTestTime, time.Time{}); e != nil {
			return e
		}
		d.WorkSubjects = []string{item.ID, legacySubject}
		if e := tx.Set(ctx, r); e != nil {
			return e
		}
		return tx.Delete(ctx, m.NewDetectiveDocumentKey(f.space, f.project, m.WorkLinksCollection, current))
	}); e != nil {
		t.Fatal(e)
	}
	return legacyTarget
}

// legacyWatchFixture creates the divergent mapped-local/native-remote setup the
// 795 compatibility path must survive, and returns the created item with its
// retained Watch evidence.
func legacyWatchFixture(t *testing.T) (*workTestFixture, m.WorkItem) {
	t.Helper()
	f, _ := newWorkWatchFixture(t)
	mapped := f.s.environments
	f.s.environments = func(ctx context.Context, actor, space, project string) ([]m.WorkEnvironment, error) {
		envs, e := mapped(ctx, actor, space, project)
		for i := range envs {
			envs[i].EnvironmentID = "local-work-demo"
		}
		return envs, e
	}
	binding := f.s.watch.bindings[0]
	binding.Checks[0].Scope.EnvironmentID = "local-work-demo"
	if e := f.s.ConfigureWatch(WorkWatchConfig{Bindings: []WorkWatchBinding{binding}}); e != nil {
		t.Fatal(e)
	}
	draft := &m.WorkDraft{Type: "incident", Title: "Legacy 795 Watch reference", Priority: "high", OwnerID: "actor", AssigneeIDs: []string{"actor"}, PrimaryAssigneeID: "actor", Severity: "major", Environment: "local-work-demo"}
	created, e := f.s.WatchAction(f.ctx, "actor", m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, OperationID: "legacy-create", Action: "create", WatchID: "watch", EventID: "event-1", Draft: draft})
	if e != nil {
		t.Fatalf("WatchAction create: %v", e)
	}
	legacyWatchReferenceRewrite(t, f, created.Item, created)
	return f, created.Item
}

func legacyWatchLinked(t *testing.T, f *workTestFixture, item m.WorkItem, binding WorkWatchBinding) bool {
	t.Helper()
	linked := false
	if e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		linked, e = watchItemLinkedForBinding(ctx, tx, item, "watch", binding)
		return e
	}); e != nil {
		t.Fatalf("legacy link lookup: %v", e)
	}
	return linked
}

// TestLegacy795WatchReferenceNeedsProvenEvidence pins the bounded compatibility
// path: an environment-free legacy reference is visible and sync-authorized only
// while retained evidence proves the exact item, Watch and native
// namespace/project/environment against the current trusted binding. A missing
// or mismatched proof fails closed, and a different native environment never
// matches the legacy reference.
func TestLegacy795WatchReferenceNeedsProvenEvidence(t *testing.T) {
	f, item := legacyWatchFixture(t)
	binding := f.s.watch.bindings[0]

	if !legacyWatchLinked(t, f, item, binding) {
		t.Fatal("proven legacy Watch reference was not recognized for sync")
	}
	view, e := f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch")
	if e != nil {
		t.Fatalf("WatchEvents: %v", e)
	}
	if len(view.LinkedItems) != 1 || view.LinkedItems[0].ID != item.ID {
		t.Fatalf("proven legacy reference was not discovered: %+v", view.LinkedItems)
	}
	if _, e = f.s.WatchAction(f.ctx, "actor", m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, OperationID: "legacy-sync", Action: "sync", WatchID: "watch", ItemID: item.ID, ExpectedVersion: view.LinkedItems[0].Version}); e != nil {
		t.Fatalf("sync over a proven legacy reference failed: %v", e)
	}

	wrong := binding
	wrong.Environment = "demo-wrong"
	if legacyWatchLinked(t, f, item, wrong) {
		t.Fatal("legacy reference matched a different native environment")
	}

	// A mismatched retained proof must not authorize the legacy reference.
	if e = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		evidences, e := readWorkWatchEvidence(ctx, tx, f.space, f.project, item.ID)
		if e != nil {
			return e
		}
		if len(evidences) == 0 {
			return errors.New("fixture wrote no Watch evidence")
		}
		for _, evidence := range evidences {
			record, data, e := readDetectiveDocument(ctx, tx, f.space, f.project, workWatchEvidenceCollection, evidence.ID)
			if e != nil {
				return e
			}
			if !record.Exists() {
				continue
			}
			var changed m.WorkWatchEvidence
			if json.Unmarshal(data.Payload, &changed) != nil {
				return ErrDetectiveUnavailable
			}
			changed.Event.Environment = "demo-wrong"
			next, nd := m.NewDetectiveDocumentRecord(f.space, f.project, workWatchEvidenceCollection, evidence.ID)
			if e = prepareDetectiveDocument(nd, f.space, f.project, workWatchEvidenceCollection, evidence.ID, data.Revision+1, changed, sharedTestTime, time.Time{}); e != nil {
				return e
			}
			nd.WorkSubjects = data.WorkSubjects
			if e = tx.Set(ctx, next); e != nil {
				return e
			}
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if legacyWatchLinked(t, f, item, binding) {
		t.Fatal("legacy reference was accepted with mismatched native evidence")
	}
	view, e = f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch")
	if e != nil {
		t.Fatalf("WatchEvents after evidence mismatch: %v", e)
	}
	if len(view.LinkedItems) != 0 {
		t.Fatalf("legacy reference was discovered with mismatched evidence: %+v", view.LinkedItems)
	}
}

// TestLegacyCompatibilityRejectsAnotherEnvironmentsNativeLink pins the legacy
// lookup to the environment-free subject index: a current-format link for the
// same Watch and item in a different native environment is indexed under that
// environment and must not authorize sync here, even with current evidence.
func TestLegacyCompatibilityRejectsAnotherEnvironmentsNativeLink(t *testing.T) {
	f, item := legacyWatchFixture(t)
	binding := f.s.watch.bindings[0]
	other := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project, Environment: "other"}
	legacy := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project, Environment: "local-work-demo"}
	// Firestore transactions read before writing, so add the other-environment
	// link first and remove the legacy one in a second transaction.
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if e := u.addWatchReference(ctx, "actor", item, other); e != nil {
			return e
		}
		return u.flush(ctx)
	}); e != nil {
		t.Fatal(e)
	}
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, m.NewDetectiveDocumentKey(f.space, f.project, m.WorkLinksCollection, m.WorkLinkID(item.ID, "reference", legacy)))
	}); e != nil {
		t.Fatal(e)
	}
	if legacyWatchLinked(t, f, item, binding) {
		t.Fatal("another environment's native link authorized legacy sync")
	}
}

// TestLegacy795WatchReferenceRequiresEvidence covers the missing-proof case: an
// environment-free link with no retained evidence is invisible to discovery and
// never authorizes a sync.
func TestLegacy795WatchReferenceRequiresEvidence(t *testing.T) {
	f, item := legacyWatchFixture(t)
	binding := f.s.watch.bindings[0]
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		evidences, e := readWorkWatchEvidence(ctx, tx, f.space, f.project, item.ID)
		if e != nil {
			return e
		}
		for _, evidence := range evidences {
			if e = tx.Delete(ctx, m.NewDetectiveDocumentKey(f.space, f.project, workWatchEvidenceCollection, evidence.ID)); e != nil {
				return e
			}
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if legacyWatchLinked(t, f, item, binding) {
		t.Fatal("legacy reference without retained evidence authorized sync")
	}
	view, e := f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch")
	if e != nil {
		t.Fatalf("WatchEvents without evidence: %v", e)
	}
	if len(view.LinkedItems) != 0 {
		t.Fatalf("legacy reference without evidence was discovered: %+v", view.LinkedItems)
	}
	if _, e = f.s.WatchAction(f.ctx, "actor", m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, OperationID: "legacy-sync-denied", Action: "sync", WatchID: "watch", ItemID: item.ID, ExpectedVersion: item.Version}); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatalf("sync without evidence returned %v, want ErrDetectiveUnauthorized", e)
	}
}
