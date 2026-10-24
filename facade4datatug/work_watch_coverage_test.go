package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"net/http"
	"strings"
	"testing"

	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestWorkWatchConcurrentExactOperationCommitsOneCanonicalOutcome(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		f, _ := newWorkWatchFixture(t)
		r := watchCreate(f, "case", "simultaneous-operation")
		inner := r
		if mismatch {
			copy := *r.Draft
			copy.Title = "A different accepted request"
			inner.Draft = &copy
		}
		fired := false
		f.s.watch.client.Transport = detectiveRoundTrip(func(request *http.Request) (*http.Response, error) {
			if !fired && strings.HasSuffix(request.URL.Path, "/definition") {
				fired = true
				if _, e := f.s.WatchAction(f.ctx, "actor", inner); e != nil {
					t.Fatal(e)
				}
			}
			return http.DefaultTransport.RoundTrip(request)
		})
		got, e := f.s.WatchAction(f.ctx, "actor", r)
		if mismatch {
			if !errors.Is(e, ErrDetectiveConflict) {
				t.Fatal(e)
			}
		} else if e != nil || len(got.WatchEvidence) != 1 || got.Item.Version != 1 {
			t.Fatal(got, e)
		}
		page, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
		if e != nil || len(page.Items) != 1 {
			t.Fatal("concurrent operation duplicated work", page, e)
		}
	}
}

func TestWorkWatchHandoffRejectsStaleAssignmentsAndMissingLinkedAuthority(t *testing.T) {
	for _, mode := range []string{"unknown assignee", "wrong incident environment", "sync unlinked", "corrupt correlation"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := newWorkWatchFixture(t)
			r := watchCreate(f, "incident", "refused")
			want := ErrDetectiveUnauthorized
			switch mode {
			case "unknown assignee":
				r.Draft.AssigneeIDs = []string{"outsider"}
				r.Draft.PrimaryAssigneeID = "outsider"
			case "wrong incident environment":
				r.Draft.Environment = "other"
			case "sync unlinked":
				item := f.create("case")
				r = m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, Action: "sync", OperationID: "refused", WatchID: "watch", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version}
			case "corrupt correlation":
				b := f.s.watch.bindings[0]
				key := workHash([]string{b.ID, b.Namespace, b.CoordinatorProject, b.Environment, r.WatchID, r.EventID, r.Draft.Type})
				workBoundsPut(t, f, workWatchReceiptsCollection, "create-"+key, workWatchCorrelation{ItemID: "missing", Key: "wrong"})
				want = ErrDetectiveUnavailable
			}
			if _, e := f.s.WatchAction(f.ctx, "actor", r); !errors.Is(e, want) {
				t.Fatal(e)
			}
		})
	}
}

func workWatchCorruptDocument(t *testing.T, f *workTestFixture, collection, id string, mutate func(*m.DetectiveDocument)) {
	t.Helper()
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, d, e := readDetectiveDocument(ctx, tx, f.space, f.project, collection, id)
		if e != nil {
			return e
		}
		mutate(d)
		return tx.Set(ctx, r)
	}); e != nil {
		t.Fatal(e)
	}
}

func TestWorkWatchCorruptLinkedHistoryFailsClosed(t *testing.T) {
	for _, mode := range []string{"link payload", "sync link payload", "link target", "evidence payload", "receipt payload"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := newWorkWatchFixture(t)
			r := watchCreate(f, "case", "committed")
			item, e := f.s.WatchAction(f.ctx, "actor", r)
			if e != nil {
				t.Fatal(e)
			}
			collection, id := m.WorkLinksCollection, item.Links[0].ID
			for _, link := range item.Links {
				if link.Target.Kind == "watch" {
					id = link.ID
				}
			}
			if mode == "evidence payload" {
				collection, id = workWatchEvidenceCollection, item.WatchEvidence[0].ID
			}
			if mode == "receipt payload" {
				collection, id = workWatchReceiptsCollection, "watch-op-"+workHash([]string{"actor", r.OperationID})
			}
			workWatchCorruptDocument(t, f, collection, id, func(d *m.DetectiveDocument) {
				if mode == "link target" {
					var l m.WorkLink
					if e := json.Unmarshal(d.Payload, &l); e != nil {
						t.Fatal(e)
					}
					l.Deleted = true
					d.Payload, _ = json.Marshal(l)
				} else {
					d.Payload = json.RawMessage(`"wrong model"`)
				}
			})
			switch mode {
			case "receipt payload":
				if _, e = f.s.WatchAction(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveConflict) {
					t.Fatal(e)
				}
			case "sync link payload":
				_, e = f.s.WatchAction(f.ctx, "actor", m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, Action: "sync", OperationID: "sync-broken-link", WatchID: "watch", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version})
				if !errors.Is(e, ErrDetectiveUnavailable) {
					t.Fatal(e)
				}
			case "evidence payload":
				if _, e = f.s.Get(f.ctx, "actor", f.space, f.project, item.Item.ID); !errors.Is(e, ErrDetectiveUnavailable) {
					t.Fatal(e)
				}
			default:
				if _, e = f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch"); !errors.Is(e, ErrDetectiveUnavailable) {
					t.Fatal(e)
				}
			}
		})
	}
}

func TestWorkWatchCurrentItemAndDefinitionAuthoritiesAreRechecked(t *testing.T) {
	for _, mode := range []string{"future event", "nonparticipant link", "incident environment", "archived replay", "unconfigured check", "stale version", "unavailable context repository"} {
		t.Run(mode, func(t *testing.T) {
			f, h := newWorkWatchFixture(t)
			actor := "actor"
			r := watchCreate(f, "case", "current-authority")
			want := ErrDetectiveUnauthorized
			switch mode {
			case "future event":
				h.events[0].DefinitionVersion = h.definition.Version + 1
				want = ErrDetectiveConflict
			case "nonparticipant link":
				item := f.create("case")
				actor = "developer"
				r = m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, Action: "link", OperationID: "unauthorized-link", WatchID: "watch", EventID: "event-1", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version}
			case "incident environment":
				item := f.create("incident")
				item.Item.Incident.Environment = "other"
				workBoundsPut(t, f, m.WorkItemsCollection, item.Item.ID, item.Item)
				r = m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, Action: "link", OperationID: "mismatched-link", WatchID: "watch", EventID: "event-1", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version}
			case "archived replay":
				item, e := f.s.WatchAction(f.ctx, actor, r)
				if e != nil {
					t.Fatal(e)
				}
				f.action(m.WorkAction{Action: "transition", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Status: "archived", Summary: "Retained work"})
				want = ErrDetectiveConflict
			case "unconfigured check":
				h.events[0].CheckVersion = "unconfigured"
				want = ErrDetectiveUnavailable
			case "stale version":
				item := f.create("case")
				r = m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, Action: "link", OperationID: "stale-link", WatchID: "watch", EventID: "event-1", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version + 1}
				want = ErrDetectiveConflict
			case "unavailable context repository":
				item := f.create("case")
				r = m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, Action: "link", OperationID: "missing-context", WatchID: "watch", EventID: "event-1", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version}
				f.s.mounted = nil
				want = sessioncontext.ErrInvalid
			}
			if _, e := f.s.WatchAction(f.ctx, actor, r); !errors.Is(e, want) {
				t.Fatal(e)
			}
		})
	}
}

func TestWorkWatchActionRejectsAmbiguousCommandsAndUnavailableContext(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	for _, mutate := range []func(*m.WorkWatchAction){
		func(r *m.WorkWatchAction) { r.OperationID = "" },
		func(r *m.WorkWatchAction) { r.Draft = nil },
		func(r *m.WorkWatchAction) { r.Action = "link" },
		func(r *m.WorkWatchAction) { r.Action = "sync"; r.Draft = nil; r.ItemID = "work"; r.ExpectedVersion = 1 },
		func(r *m.WorkWatchAction) { r.Action = "unexpected" },
	} {
		r := watchCreate(f, "case", "invalid")
		mutate(&r)
		if _, e := f.s.WatchAction(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveInvalid) {
			t.Fatal(e)
		}
	}
	if e := (*WorkService)(nil).watchAdmission(f.ctx, "actor", f.space, f.project); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal(e)
	}
	if _, e := f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "bad/watch"); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal(e)
	}
	if _, e := watchDefinition(workWatchRemote{}, "watch"); !errors.Is(e, ErrWorkNotFound) {
		t.Fatal(e)
	}
	envs, e := f.s.environments(f.ctx, "actor", f.space, f.project)
	if e != nil {
		t.Fatal(e)
	}
	b := f.s.watch.bindings[0]
	event := h.events[0]
	unknown := event
	unknown.CheckVersion = "unconfigured"
	if _, _, e := watchPreview(unknown, b, envs); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
	if _, _, e := watchPreview(event, b, nil); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatal(e)
	}
	large := apicontract.NewStringValue(strings.Repeat("x", 4096))
	b.Checks[0].Inputs[0].Type = "string"
	envs[0].Subjects[0].Type = "string"
	event.Inputs = map[string]detective.InputValue{"order_id": {Scalar: &large}}
	preview, _, e := watchPreview(event, b, envs)
	if e != nil || len(preview.Entries) != 0 || len(preview.Omitted) != 1 {
		t.Fatal("oversize context was shared", preview, e)
	}
	// Environment catalog failure must happen before local mutation, even for a
	// well-formed and otherwise authorized event from the trusted coordinator.
	f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return nil, ErrDetectiveUnavailable
	}
	if _, e = f.s.WatchAction(f.ctx, "actor", watchCreate(f, "case", "catalog-offline")); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
	if _, e = f.s.WatchEvents(f.ctx, "actor", f.space, f.project, ""); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
}

func TestWorkWatchViewsRecoverEveryReadInterruption(t *testing.T) {
	f, _ := newWorkWatchFixture(t)
	if _, e := f.s.WatchAction(f.ctx, "actor", watchCreate(f, "case", "existing")); e != nil {
		t.Fatal(e)
	}
	observed := 0
	for boundary := 0; boundary <= observed; boundary++ {
		fault := &workIOFault{target: boundary}
		f.inject(fault)
		view, e := f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch")
		f.s.project.db = f.db
		if boundary == 0 {
			if e != nil {
				t.Fatal(e)
			}
			observed = fault.count
		}
		if e == nil && (len(view.LinkedItems) != 1 || len(view.Events) != 1) {
			t.Fatalf("boundary%d returned partial view: %+v", boundary, view)
		}
		recovered, e := f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch")
		if e != nil || len(recovered.LinkedItems) != 1 || len(recovered.Events) != 1 {
			t.Fatalf("boundary%d recovery: %+v %v", boundary, recovered, e)
		}
	}
}

func TestWorkWatchLinkRecoversEveryStorageInterruptionWithoutOverwritingContext(t *testing.T) {
	observed := 0
	for boundary := 0; boundary <= observed; boundary++ {
		f, _ := newWorkWatchFixture(t)
		original := f.put(f.create("case").Item, "existing-order")
		r := m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, Action: "link", OperationID: "recover-link", WatchID: "watch", EventID: "event-1", ItemID: original.Item.ID, ExpectedVersion: original.Item.Version}
		fault := &workIOFault{target: boundary}
		f.inject(fault)
		_, e := f.s.WatchAction(f.ctx, "actor", r)
		f.s.project.db = f.db
		if boundary == 0 {
			if e != nil {
				t.Fatal(e)
			}
			observed = fault.count
		}
		linked, e := f.s.WatchAction(f.ctx, "actor", r)
		if e != nil || len(linked.WatchEvidence) != 1 || len(linked.Links) != 2 || linked.Item.Version != original.Item.Version+1 {
			t.Fatalf("boundary%d link failed/repeated: %+v %v", boundary, linked, e)
		}
		if context := f.context(linked.Item.ID); len(context.Entries) != 2 || context.Entries[0].Alias == context.Entries[1].Alias {
			t.Fatalf("boundary%d original context overwritten: %+v", boundary, context)
		}
	}
}
