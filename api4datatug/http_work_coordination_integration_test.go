//go:build integration

package api4datatug

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestWorkWatchCoordinationFirestoreHTTPActivationUsesCurrentManagerAndPreservesManifest(t *testing.T) {
	f := newWorkFirestoreFixture(t, context.Background(), false)
	actors := map[string]facade4datatug.WorkWatchActor{}
	for _, actor := range []string{"alice", "bob", "viewer", "outsider"} {
		actors[actor] = facade4datatug.WorkWatchActor{ActorID: actor, Token: "synthetic-activation-only-" + actor}
	}
	// Publishing the descriptor must work before the coordinator can be
	// contacted. These fixed runtime settings never come from the HTTP body.
	const endpoint = "https://coordinator.example.test"
	if e := f.service.ConfigureWatch(facade4datatug.WorkWatchConfig{Bindings: []facade4datatug.WorkWatchBinding{{ID: "activation", SpaceID: "space", ProjectID: "project", Endpoint: endpoint, Namespace: "native", CoordinatorProject: "project", Environment: "uat", Actors: actors, Checks: []facade4datatug.WorkWatchCheckMapping{{CheckID: "source-check", CheckVersion: "1", WorkCheckID: "local-check", Scope: sessioncontext.Scope{EnvironmentID: "uat", IdentityDomain: "configured-uat"}, Inputs: []facade4datatug.WorkWatchInputMapping{{Name: "order_id", Type: "integer", SubjectID: "order-id"}}}}}}}); e != nil {
		t.Fatal(e)
	}
	root, _ := m.NewSharedLinkedProjectRecord("space", "project")
	before, e := f.client.Doc(root.Key().String()).Get(f.ctx)
	if e != nil {
		t.Fatal(e)
	}
	var initial m.SharedLinkedProject
	if e = before.DataTo(&initial); e != nil || initial.Coordination != nil {
		t.Fatal("activation fixture already has a descriptor", e)
	}
	mux := http.NewServeMux()
	registerWorkRoutes(func(method, path string, handler http.HandlerFunc) { mux.HandleFunc(method+" "+path, handler) }, f.service)
	f.installAttestationSeam()
	call := func(actor string) *httptest.ResponseRecorder {
		f.actor = actor
		request := httptest.NewRequest(http.MethodPost, "/v0/datatug/work/watch-coordination", strings.NewReader(`{"spaceID":"space","projectID":"project"}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer verified-test-transport")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		return response
	}
	for _, actor := range []string{"bob", "viewer", "outsider"} {
		if response := call(actor); response.Code != http.StatusForbidden {
			t.Fatalf("%s activated descriptor: %d %s", actor, response.Code, response.Body.String())
		}
	}
	afterDenied, e := f.client.Doc(root.Key().String()).Get(f.ctx)
	if e != nil || !reflect.DeepEqual(before.Data(), afterDenied.Data()) {
		t.Fatal("denied activation changed project metadata", e)
	}
	for attempt := 0; attempt < 2; attempt++ {
		response := call("alice")
		var result map[string]bool
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &result) != nil || len(result) != 1 || !result["configured"] {
			t.Fatalf("manager activation %d: %d %s", attempt, response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "synthetic-activation-only") || strings.Contains(response.Body.String(), endpoint) {
			t.Fatal("activation response exposed runtime settings")
		}
	}
	after, e := f.client.Doc(root.Key().String()).Get(f.ctx)
	if e != nil {
		t.Fatal(e)
	}
	var published m.SharedLinkedProject
	if e = after.DataTo(&published); e != nil || published.Coordination == nil || published.Coordination.Endpoint != endpoint || published.Coordination.Namespace != "native" {
		t.Fatal("configured descriptor not published", e)
	}
	remaining := after.Data()
	delete(remaining, "coordination")
	if !reflect.DeepEqual(before.Data(), remaining) {
		t.Fatal("activation replaced unrelated project metadata")
	}
}
