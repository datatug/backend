package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

// TestWorkWatchCreateRejectsPostmortemBeforeAdmission guards the semantic
// integration hole created by the postmortem Work type: WorkDraft.Validate now
// accepts "postmortem", but the native Watch create path has no parent
// Incident/Case and never initialises WorkPostmortem. Such a draft must be
// rejected as ErrDetectiveInvalid before any coordinator/remote admission, so a
// malformed parentless Postmortem can never be persisted.
func TestWorkWatchCreateRejectsPostmortemBeforeAdmission(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	draft := &m.WorkDraft{Type: "postmortem", Title: "Delayed shipment postmortem", Priority: "high", OwnerID: "actor", AssigneeIDs: []string{"actor"}, PrimaryAssigneeID: "actor"}
	if e := draft.Validate(); e != nil {
		t.Fatalf("regression draft must be a valid WorkDraft, got %v", e)
	}
	request := m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, OperationID: "postmortem-watch-create", Action: "create", WatchID: "watch", EventID: "event-1", Draft: draft}
	h.mu.Lock()
	before := h.requests
	h.mu.Unlock()
	if _, e := f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatalf("postmortem Watch create was not rejected as ErrDetectiveInvalid: %v", e)
	}
	h.mu.Lock()
	after := h.requests
	h.mu.Unlock()
	if after != before {
		t.Fatalf("rejected postmortem Watch create contacted the coordinator: %d -> %d", before, after)
	}

	// The same Watch/event still admits the supported parentless Work types.
	for _, kind := range []string{"incident", "case", "task"} {
		created, e := f.s.WatchAction(f.ctx, "actor", watchCreate(f, kind, "watch-create-"+kind))
		if e != nil {
			t.Fatalf("%s Watch create rejected: %v", kind, e)
		}
		if created.Item.Type != kind || created.Item.Version != 1 || len(created.WatchEvidence) != 1 {
			t.Fatalf("%s Watch create produced %+v", kind, created)
		}
		if kind == "incident" && created.Item.Incident == nil {
			t.Fatal("incident Watch create lost Incident payload")
		}
		if kind == "case" && created.Item.Case == nil {
			t.Fatal("case Watch create lost Case payload")
		}
	}
}

// TestWorkWatchReferenceIdentityRequiresSameNativeEnvironment pins the Watch
// artifact identity to the native environment: the same Watch ID in another
// environment is a different artifact and must not satisfy link/sync checks.
func TestWorkWatchReferenceIdentityRequiresSameNativeEnvironment(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("case").Item
	target := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project, Environment: "native-a"}
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if e := u.addWatchReference(ctx, "actor", item, target); e != nil {
			return e
		}
		return u.flush(ctx)
	}); e != nil {
		t.Fatal(e)
	}
	if e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if linked, e := watchItemLinked(ctx, tx, item, target.ID, "native-a"); e != nil || !linked {
			t.Fatalf("native reference not found: %t %v", linked, e)
		}
		if linked, e := watchItemLinked(ctx, tx, item, target.ID, "native-b"); e != nil || linked {
			t.Fatalf("same Watch ID matched a different native environment: %t %v", linked, e)
		}
		if linked, e := watchItemLinked(ctx, tx, item, target.ID); e != nil || linked {
			t.Fatalf("same Watch ID matched an unset native environment: %t %v", linked, e)
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
}

// TestWorkWatchNativeEnvironmentDrivesReferenceAndDiscovery covers the
// divergent case where the trusted native Watch environment differs from the
// mapped local Work environment. Create, sync and discovery must all keep the
// native Watch identity while Check references and context stay local.
func TestWorkWatchNativeEnvironmentDrivesReferenceAndDiscovery(t *testing.T) {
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
	draft := &m.WorkDraft{Type: "incident", Title: "Native environment handoff", Priority: "high", OwnerID: "actor", AssigneeIDs: []string{"actor"}, PrimaryAssigneeID: "actor", Severity: "major", Environment: "local-work-demo"}
	created, e := f.s.WatchAction(f.ctx, "actor", m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, OperationID: "native-env-create", Action: "create", WatchID: "watch", EventID: "event-1", Draft: draft})
	if e != nil {
		t.Fatal(e)
	}
	if len(created.Links) != 2 {
		t.Fatalf("create did not produce a Watch/Check reference pair: %+v", created.Links)
	}
	for _, link := range created.Links {
		switch link.Target.Kind {
		case "watch":
			if link.Target.Environment != "demo" {
				t.Fatalf("Watch reference lost its native environment: %+v", link.Target)
			}
		case "check":
			if link.Target.Environment != "local-work-demo" {
				t.Fatalf("Check reference lost its mapped local environment: %+v", link.Target)
			}
		default:
			t.Fatalf("unexpected reference kind: %+v", link.Target)
		}
	}
	if e = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if linked, e := watchItemLinked(ctx, tx, created.Item, "watch", "local-work-demo"); e != nil || linked {
			t.Fatalf("mapped local Work environment matched the Watch identity: %t %v", linked, e)
		}
		if linked, e := watchItemLinked(ctx, tx, created.Item, "watch", "demo"); e != nil || !linked {
			t.Fatalf("native Watch environment did not match its identity: %t %v", linked, e)
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	view, e := f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch")
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, item := range view.LinkedItems {
		found = found || item.ID == created.Item.ID
	}
	if !found {
		t.Fatalf("native Watch reference is not discoverable: %+v", view.LinkedItems)
	}
	synced, e := f.s.WatchAction(f.ctx, "actor", m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, OperationID: "native-env-sync", Action: "sync", WatchID: "watch", ItemID: created.Item.ID, ExpectedVersion: created.Item.Version})
	if e != nil || synced.Item.Version != created.Item.Version || len(synced.WatchEvidence) != 1 {
		t.Fatalf("sync with the native Watch identity failed: %+v %v", synced, e)
	}
}
