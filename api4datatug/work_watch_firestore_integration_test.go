//go:build integration

package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func workWatchFirestoreProvider(t *testing.T, f *workFirestoreFixture) *httptest.Server {
	t.Helper()
	definition := map[string]any{"id": "watch", "namespace": "native", "project": "project", "environment": "uat", "version": 1, "title": "Delayed Northwind shipment", "owner": "alice", "visibility": "shared", "checkId": "watch-check", "checkVersion": "v1", "mode": "continuous", "lifecycle": "enabled", "enabled": true}
	event := map[string]any{"id": "event", "namespace": "native", "project": "project", "environment": "uat", "watchId": "watch", "runId": "run", "definitionVersion": 1, "title": "Delayed Northwind shipment", "kind": "trigger", "previous": "never", "outcome": "fail", "occurredAt": f.now, "checkId": "watch-check", "checkVersion": "v1", "owner": "alice", "visibility": "shared", "inputs": map[string]any{"order_id": map[string]string{"type": "integer", "value": "11045"}}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if actor != "alice" && actor != "bob" && actor != "viewer" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/v1/watch/identity":
			if err := json.NewEncoder(w).Encode(map[string]string{"id": actor, "namespace": "native", "project": "project", "environment": "uat"}); err != nil {
				t.Errorf("encode synthetic provider fixture: %v", err)
			}
		case "/v1/watch/definition":
			if err := json.NewEncoder(w).Encode(map[string]any{"definition": definition}); err != nil {
				t.Errorf("encode synthetic provider fixture: %v", err)
			}
		case "/v1/watch/event":
			if err := json.NewEncoder(w).Encode(map[string]any{"event": event}); err != nil {
				t.Errorf("encode synthetic provider fixture: %v", err)
			}
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	e := f.service.ConfigureWatch(facade4datatug.WorkWatchConfig{Bindings: []facade4datatug.WorkWatchBinding{{ID: "firestore-bridge", SpaceID: "space", ProjectID: "project", Endpoint: server.URL, Namespace: "native", CoordinatorProject: "project", Environment: "uat", Actors: map[string]facade4datatug.WorkWatchActor{"alice": {ActorID: "alice", Token: "alice"}, "bob": {ActorID: "bob", Token: "bob"}, "viewer": {ActorID: "viewer", Token: "viewer"}}, Checks: []facade4datatug.WorkWatchCheckMapping{{CheckID: "watch-check", CheckVersion: "v1", WorkCheckID: "watch-check", Scope: sessioncontext.Scope{EnvironmentID: "uat", IdentityDomain: "configured-uat"}, Inputs: []facade4datatug.WorkWatchInputMapping{{Name: "order_id", Type: "integer", SubjectID: "order-id"}}}}}}})
	if e != nil {
		t.Fatal(e)
	}
	if e = f.service.PublishWatchCoordination(f.ctx, "alice", "space", "project"); e != nil {
		t.Fatal(e)
	}
	return server
}
func TestWorkWatchFirestoreConcurrentActorsCommitOneHandoff(t *testing.T) {
	f := newWorkFirestoreFixture(t, context.Background(), false)
	workWatchFirestoreProvider(t, f)
	record, document := m.NewDetectiveDocumentRecord("space", "project", m.DetectiveChecksCollection, "watch-check")
	*document = m.DetectiveDocument{Version: 1, SpaceID: "space", ProjectID: "project", Kind: m.DetectiveChecksCollection, ID: "watch-check", Revision: 1, Payload: []byte(`{"id":"watch-check"}`), UpdatedAt: f.now}
	if _, e := f.client.Doc(record.Key().String()).Set(f.ctx, document); e != nil {
		t.Fatal(e)
	}
	requests := []m.WorkWatchAction{{SpaceID: "space", ProjectID: "project", OperationID: "alice-handoff", Action: "create", WatchID: "watch", EventID: "event", Draft: &m.WorkDraft{Type: "incident", Title: "Investigate delayed order", Priority: "high", Severity: "major", Environment: "uat"}}, {SpaceID: "space", ProjectID: "project", OperationID: "bob-handoff", Action: "create", WatchID: "watch", EventID: "event", Draft: &m.WorkDraft{Type: "incident", Title: "Investigate delayed order", Priority: "high", Severity: "major", Environment: "uat"}}}
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]m.WorkDetail, 2)
	errs := make([]error, 2)
	for i, actor := range []string{"alice", "bob"} {
		wg.Add(1)
		go func(i int, actor string) {
			defer wg.Done()
			<-start
			results[i], errs[i] = f.service.WatchAction(f.ctx, actor, requests[i])
		}(i, actor)
	}
	close(start)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || results[0].Item.ID == "" || results[0].Item.ID != results[1].Item.ID {
		t.Fatalf("competing handoff ids=%s/%s errors=%v/%v", results[0].Item.ID, results[1].Item.ID, errs[0], errs[1])
	}
	item, e := f.service.Get(f.ctx, "alice", "space", "project", results[0].Item.ID)
	if e != nil || item.Item.Version != 1 || len(item.WatchEvidence) != 1 || len(item.Links) != 2 || len(item.Activity) != 1 {
		t.Fatalf("duplicate/partial handoff %+v %v", item, e)
	}
	snapshot, e := f.service.Context(f.ctx, "bob", "space", "project", item.Item.ID)
	if e != nil || len(snapshot.Entries) != 1 || len(snapshot.Revisions) != 1 || snapshot.Revisions[0].Value.Scalar.Str != "11045" {
		t.Fatal("transactional context absent", e)
	}
	if _, e = f.service.WatchAction(f.ctx, "viewer", m.WorkWatchAction{SpaceID: "space", ProjectID: "project", OperationID: "viewer-new", Action: "create", WatchID: "watch", EventID: "event", Draft: &m.WorkDraft{Type: "task", Title: "Unauthorized task", Priority: "normal"}}); !errors.Is(e, facade4datatug.ErrDetectiveUnauthorized) {
		t.Fatal("viewer created handoff", e)
	}
}

func TestWorkWatchFirestoreMissingSourceRollsBackEntireHandoff(t *testing.T) {
	f := newWorkFirestoreFixture(t, context.Background(), false)
	workWatchFirestoreProvider(t, f)
	request := m.WorkWatchAction{SpaceID: "space", ProjectID: "project", OperationID: "source-missing", Action: "create", WatchID: "watch", EventID: "event", Draft: &m.WorkDraft{Type: "task", Title: "Missing Check", Priority: "normal"}}
	if _, e := f.service.WatchAction(f.ctx, "alice", request); !errors.Is(e, facade4datatug.ErrWorkNotFound) {
		t.Fatal("missing native artifact accepted", e)
	}
	page, e := f.service.List(f.ctx, "alice", "space", "project", facade4datatug.WorkFilter{})
	if e != nil || len(page.Items) != 0 {
		t.Fatal("failed handoff left canonical item", e)
	}
}
