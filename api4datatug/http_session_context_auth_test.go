package api4datatug

import (
	"context"
	"encoding/json"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSessionContextPOSTRealVerifierPositiveContentLength(t *testing.T) {
	shippingRealHTTPToken(t)
	github, _, _ := routeOptions(t, githubauth4datatug.RepositoryRead)
	mount := sessionContextUnitMount{db: sneatcoretesting.NewMemoryDB(), engine: "firestore", id: "mounted"}
	configured := NewSessionContextRouteOptions(mount, nil, github, nil)
	service, p, caps, e := configured.Resolve(context.Background(), "firebase-actor", SessionContextProject{Storage: "github.com", Project: "repo@owner@datatug", Branch: "work"})
	if e != nil {
		t.Fatal(e)
	}
	calls := 0
	options := SessionContextRouteOptions{Resolve: func(_ context.Context, actor string, _ SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		calls++
		if actor != "actual-actor" {
			t.Fatal("not actual verified actor")
		}
		return service, p, caps, nil
	}}
	scope := sessioncontext.Scope{EnvironmentID: caps.Environments[0].EnvironmentID, IdentityDomain: caps.Environments[0].IdentityDomain}
	command := sessioncontext.Command{Action: "createSession", OpID: "real-positive", SessionID: "session", BagID: "bag", Scope: &scope, DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, Title: "Private"}
	raw, _ := json.Marshal(command)
	for _, tc := range []struct {
		name, body string
		auth       bool
		length     int64
		status     int
	}{
		{"positive", string(raw), true, int64(len(raw)), 200},
		{"unknown length retry", string(raw), true, -1, 200},
		{"signedout", string(raw), false, int64(len(raw)), 401},
		{"unknown", strings.TrimSuffix(string(raw), "}") + `,"unknown":true}`, true, -1, 400},
		{"trailing", string(raw) + `{}`, true, -1, 400},
		{"actualoversize", string(raw) + strings.Repeat(" ", 4<<20), true, -1, 400},
		{"declaredoversize", string(raw), true, 4<<20 + 1, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/v0/datatug/session-context/commands?databaseId=mounted&projectId=shared-project", strings.NewReader(tc.body))
			req.ContentLength = tc.length
			if tc.auth {
				req.Header.Set("Authorization", "Bearer verified")
			}
			w := httptest.NewRecorder()
			sessionContextHandler(options, "/v0/datatug/session-context")(w, req)
			if w.Code != tc.status {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
	if calls == 0 {
		t.Fatal("real verifier never reached service")
	}
}
