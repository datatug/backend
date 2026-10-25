package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

type workWatchHTTPFixture struct {
	mu            sync.Mutex
	definition    m.WorkWatchDefinition
	events        []workWatchNativeEvent
	wrongIdentity bool
	requests      int
	server        *httptest.Server
}

func newWorkWatchFixture(t *testing.T) (*workTestFixture, *workWatchHTTPFixture) {
	t.Helper()
	f := newWorkTestFixture(t)
	subject := sessioncontext.Subject{ConceptID: "Order", FieldID: "id", FieldMappingRef: "orders.id"}
	f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return []m.WorkEnvironment{{EnvironmentID: "demo", IdentityDomain: "source-demo", Subjects: []m.WorkSubject{{ID: "order", Label: "Order ID", Type: "integer", Shape: "scalar", Subject: subject}}}}, nil
	}
	for _, member := range []struct{ id, role string }{{"developer", "contributor"}, {"reader", "viewer"}} {
		ref := contactFixtureRef(f.space, member.id)
		seedProjectContact(t, f.db, ref, member.id, true)
		linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, member.role)
	}
	workBoundsPut(t, f, m.DetectiveChecksCollection, "local-check", map[string]string{"id": "local-check"})
	h := &workWatchHTTPFixture{definition: m.WorkWatchDefinition{ID: "watch", Namespace: "native", Project: "project", Environment: "demo", Version: 1, Title: "Shipment overdue", Owner: "actor", Visibility: "shared", CheckID: "native-check", CheckVersion: "v1", Mode: "continuous", Lifecycle: "enabled", Enabled: true}}
	value := apicontract.NewIntegerValue("11045")
	secret := apicontract.NewStringValue("sensitive-unmapped-value")
	h.events = []workWatchNativeEvent{{WorkWatchEvent: m.WorkWatchEvent{ID: "event-1", Namespace: "native", Project: "project", Environment: "demo", WatchID: "watch", RunID: "run-1", DefinitionVersion: 1, Title: "Shipment overdue", Kind: "trigger", Previous: "never", Outcome: "fail", OccurredAt: sharedTestTime, CheckID: "native-check", CheckVersion: "v1", CheckRunRef: "native-run-1"}, Owner: "actor", Visibility: "shared", Inputs: map[string]detective.InputValue{"order_id": {Scalar: &value}, "credential": {Scalar: &secret}}}}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.requests++
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token != "actor-test" && token != "developer-test" && token != "reader-test" {
			w.WriteHeader(401)
			return
		}
		actor := strings.TrimSuffix(token, "-test")
		if r.URL.Query().Get("namespace") != "native" || r.URL.Query().Get("project") != "project" || r.URL.Query().Get("environment") != "demo" {
			w.WriteHeader(403)
			return
		}
		if h.definition.Visibility == "personal" && actor != h.definition.Owner && r.URL.Path != "/v1/watch/identity" {
			w.WriteHeader(404)
			return
		}
		switch r.URL.Path {
		case "/v1/watch/identity":
			if h.wrongIdentity {
				actor = "forged"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": actor, "namespace": "native", "project": "project", "environment": "demo"})
		case "/v1/watch/definition":
			_ = json.NewEncoder(w).Encode(map[string]any{"definition": h.definition})
		case "/v1/watch/definitions":
			_ = json.NewEncoder(w).Encode(map[string]any{"definitions": []m.WorkWatchDefinition{h.definition}})
		case "/v1/watch/event":
			for _, event := range h.events {
				if event.ID == r.URL.Query().Get("id") {
					_ = json.NewEncoder(w).Encode(map[string]any{"event": event})
					return
				}
			}
			w.WriteHeader(404)
		case "/v1/watch/events":
			start := 0
			if before := r.URL.Query().Get("before"); before != "" {
				for i, event := range h.events {
					if event.ID == before {
						start = i + 1
					}
				}
			}
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			if limit < 1 {
				limit = 100
			}
			end := start + limit
			if end > len(h.events) {
				end = len(h.events)
			}
			next := ""
			if end < len(h.events) && end > start {
				next = h.events[end-1].ID
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"events": h.events[start:end], "nextCursor": next})
		case "/v1/watch/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"observations": []map[string]string{{"watchId": "watch", "value": "false", "lastKnown": "false", "availability": "available"}}})
		case "/v1/watch/inbox":
			_ = json.NewEncoder(w).Encode(map[string]any{"notifications": []m.WorkWatchNotification{{ID: "notification", EventID: "event-1", WatchID: "watch", Title: "Shipment overdue", CreatedAt: sharedTestTime}}})
		case "/v1/watch/deliveries":
			_ = json.NewEncoder(w).Encode(map[string]any{"deliveries": []m.WorkWatchDelivery{{ID: "email", WatchID: "watch", Channel: "email", State: "delivered", Attempts: 1, CreatedAt: sharedTestTime}}})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(h.server.Close)
	if e := f.s.ConfigureWatch(WorkWatchConfig{Bindings: []WorkWatchBinding{{ID: "native-bridge", SpaceID: f.space, ProjectID: f.project, Endpoint: h.server.URL, Namespace: "native", CoordinatorProject: "project", Environment: "demo", Actors: map[string]WorkWatchActor{"actor": {ActorID: "actor", Token: "actor-test"}, "developer": {ActorID: "developer", Token: "developer-test"}, "reader": {ActorID: "reader", Token: "reader-test"}}, Checks: []WorkWatchCheckMapping{{CheckID: "native-check", CheckVersion: "v1", WorkCheckID: "local-check", Scope: sessioncontext.Scope{EnvironmentID: "demo", IdentityDomain: "source-demo"}, Inputs: []WorkWatchInputMapping{{Name: "order_id", Type: "integer", SubjectID: "order"}}}}}}}); e != nil {
		t.Fatal(e)
	}
	if e := f.s.PublishWatchCoordination(f.ctx, "actor", f.space, f.project); e != nil {
		t.Fatal(e)
	}
	return f, h
}
func watchCreate(f *workTestFixture, kind, op string) m.WorkWatchAction {
	d := &m.WorkDraft{Type: kind, Title: "Delayed shipment investigation", Priority: "high", OwnerID: "actor", AssigneeIDs: []string{"actor", "developer"}, PrimaryAssigneeID: "actor"}
	if kind == "incident" {
		d.Severity = "major"
		d.Environment = "demo"
	}
	return m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, OperationID: op, Action: "create", WatchID: "watch", EventID: "event-1", Draft: d}
}
func TestWorkWatchTrustedHandoffContextCorrelationAndRecovery(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	view, e := f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch")
	if e != nil || len(view.Events) != 1 || len(view.Contexts) != 1 || len(view.Contexts[0].Entries) != 1 || len(view.Contexts[0].Omitted) != 1 || len(view.Notifications) != 1 {
		t.Fatalf("preview %+v %v", view, e)
	}
	encoded, _ := json.Marshal(view)
	if strings.Contains(string(encoded), "sensitive-unmapped-value") || strings.Contains(string(encoded), "actor-test") {
		t.Fatal("preview leaked omitted data")
	}
	request := watchCreate(f, "incident", "handoff")
	incident, e := f.s.WatchAction(f.ctx, "actor", request)
	if e != nil {
		t.Fatal(e)
	}
	if incident.Item.Version != 1 || len(incident.Links) != 2 || len(incident.WatchEvidence) != 1 || incident.Item.Incident.Environment != "demo" {
		t.Fatalf("incomplete atomic handoff %+v", incident)
	}
	snapshot := f.context(incident.Item.ID)
	if len(snapshot.Entries) != 1 || len(snapshot.Revisions) != 1 || snapshot.Revisions[0].Value.Scalar.Str != "11045" || snapshot.Revisions[0].Provenance != "watch-event" || snapshot.Revisions[0].LegacySourceID != "native/project/demo/watch/event-1" || len(snapshot.ContextSet.Slots) != 0 {
		t.Fatalf("bad context provenance/apply %+v", snapshot)
	}
	request.OperationID = "other-user-same-event"
	repeated, e := f.s.WatchAction(f.ctx, "developer", request)
	if e != nil || repeated.Item.ID != incident.Item.ID || repeated.Item.Version != 1 {
		t.Fatalf("cross-user correlation duplicated item: %+v %v", repeated, e)
	}
	repeated, e = f.s.WatchAction(f.ctx, "developer", request)
	if e != nil || repeated.Item.ID != incident.Item.ID {
		t.Fatal("replay", e)
	}
	caseItem := f.action(m.WorkAction{Action: "create", ParentID: incident.Item.ID, ParentVersion: 1, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "case", Title: "Delegated investigation", Priority: "normal", AssigneeIDs: []string{"developer"}, PrimaryAssigneeID: "developer"}})
	if len(f.context(caseItem.Item.ID).Entries) != 1 {
		t.Fatal("Watch context did not inherit")
	}
	caseItem = f.put(caseItem.Item, "local-finding")
	if len(f.context(incident.Item.ID).Entries) != 1 {
		t.Fatal("child changed parent")
	}
	h.mu.Lock()
	recovery := h.events[0]
	recovery.ID = "event-2"
	recovery.RunID = "run-2"
	recovery.Kind = "recovery"
	recovery.Outcome = "pass"
	recovery.Previous = "false"
	recovery.OccurredAt = sharedTestTime.Add(time.Minute)
	h.events = []workWatchNativeEvent{recovery, h.events[0]}
	h.mu.Unlock()
	syncRequest := m.WorkWatchAction{SpaceID: f.space, ProjectID: f.project, OperationID: "reconcile", Action: "sync", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, WatchID: "watch"}
	synced, e := f.s.WatchAction(f.ctx, "actor", syncRequest)
	if e != nil || len(synced.WatchEvidence) != 2 || synced.Item.Status != "open" || synced.WatchEvidence[1].Event.Kind != "recovery" {
		t.Fatalf("recovery altered status or missing %+v %v", synced, e)
	}
	syncRequest.OperationID = "reconcile-again"
	syncRequest.ExpectedVersion = synced.Item.Version
	again, e := f.s.WatchAction(f.ctx, "actor", syncRequest)
	if e != nil || again.Item.Version != synced.Item.Version || len(again.Activity) != len(synced.Activity) {
		t.Fatalf("duplicate import %+v %v", again, e)
	}
	view, e = f.s.WatchEvents(f.ctx, "developer", f.space, f.project, "watch")
	if e != nil || len(view.LinkedItems) != 1 || view.LinkedItems[0].ID != incident.Item.ID {
		t.Fatal("reverse links", e)
	}
	encoded, _ = json.Marshal(synced)
	if strings.Contains(string(encoded), "sensitive-unmapped-value") || strings.Contains(string(encoded), "11045") {
		t.Fatal("Work history leaked values")
	}
}

func TestWorkWatchPermissionsScopeLifecycleAndReceipts(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	request := watchCreate(f, "case", "case-create")
	for _, actor := range []string{"reader", "outsider"} {
		if _, e := f.s.WatchAction(f.ctx, actor, request); e == nil {
			t.Fatalf("%s mutation accepted", actor)
		}
	}
	h.mu.Lock()
	count := h.requests
	h.mu.Unlock()
	if _, e := f.s.WatchEvents(f.ctx, "outsider", f.space, f.project, "watch"); e == nil {
		t.Fatal("outsider preview accepted")
	}
	h.mu.Lock()
	if count != h.requests {
		t.Fatal("unauthorized project contacted coordinator")
	}
	h.mu.Unlock()
	h.mu.Lock()
	h.definition.Visibility = "personal"
	h.mu.Unlock()
	if _, e := f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatal("personal sharing lacked explicit consent", e)
	}
	request.SharePersonal = true
	item, e := f.s.WatchAction(f.ctx, "actor", request)
	if e != nil || item.WatchEvidence[0].SharedBy != "actor" {
		t.Fatal("consent missing", e)
	}
	h.mu.Lock()
	h.definition.Lifecycle = "paused"
	h.mu.Unlock()
	request.OperationID = "new-paused-handoff"
	if _, e = f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatal("paused replay accepted", e)
	}
	h.mu.Lock()
	h.definition.Lifecycle = "completed"
	h.mu.Unlock()
	request.OperationID = "case-create"
	if _, e = f.s.WatchAction(f.ctx, "actor", request); e != nil {
		t.Fatal("completed one-shot history cannot hand off", e)
	}
	request.Draft.Title = "changed replay"
	if _, e = f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatal("payload replay mismatch accepted", e)
	}
	archived := f.action(m.WorkAction{Action: "transition", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Status: "archived", Summary: "No longer actionable"})
	request = watchCreate(f, "case", "another-correlation")
	request.SharePersonal = true
	if _, e = f.s.WatchAction(f.ctx, "actor", request); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatal("archived correlation accepted", e)
	}
	_ = archived
	h.mu.Lock()
	h.wrongIdentity = true
	h.mu.Unlock()
	if _, e = f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch"); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatal("wrong mapped principal accepted", e)
	}
}

func TestWorkWatchHandoffRollsBackEveryStorageInterruption(t *testing.T) {
	observed := 0
	for boundary := 0; boundary <= observed; boundary++ {
		f, _ := newWorkWatchFixture(t)
		request := watchCreate(f, "incident", "recover-handoff")
		fault := &workIOFault{target: boundary}
		f.inject(fault)
		_, e := f.s.WatchAction(f.ctx, "actor", request)
		f.s.project.db = f.db
		if boundary == 0 {
			if e != nil {
				t.Fatal(e)
			}
			observed = fault.count
		}
		result, e := f.s.WatchAction(f.ctx, "actor", request)
		if e != nil {
			t.Fatalf("boundary %d: %v", boundary, e)
		}
		page, e := f.s.List(f.ctx, "actor", f.space, f.project, WorkFilter{})
		if e != nil || len(page.Items) != 1 || len(result.WatchEvidence) != 1 || len(result.Links) != 2 || result.Item.Version != 1 || len(f.context(result.Item.ID).Entries) != 1 {
			t.Fatalf("boundary %d partial or duplicate handoff %+v %v", boundary, result, e)
		}
	}
}
