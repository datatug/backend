package api4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"github.com/strongo/strongoapp/person"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTeamProjectsHTTPPersistsUsingNativeProjectReadGate(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	stubVerification(t, db)
	ctx := context.Background()
	now := time.Now().UTC()
	user := dbo4userus.NewUserEntry("user1")
	user.Data.Status = dbmodels.StatusActive
	user.Data.Type = "person"
	user.Data.Names = &person.NameFields{FirstName: "Test"}
	user.Data.Gender, user.Data.AgeGroup, user.Data.CountryID = "unknown", "unknown", "IE"
	user.Data.CreatedAt, user.Data.CreatedBy = now, "user1"
	user.Data.Created = dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "test", RemoteAddr: "127.0.0.1"}}
	space := dbo4spaceus.NewSpaceEntry("team")
	space.Data.Type = "company"
	space.Data.Title = "Team"
	space.Data.Status = dbmodels.StatusActive
	space.Data.UserIDs = []string{"user1"}
	space.Data.CreatedAt, space.Data.UpdatedAt = now, now
	space.Data.CreatedBy, space.Data.UpdatedBy, space.Data.Version = "user1", "user1", 1
	user.Data.SetSpaceBrief(space.ID, &dbo4userus.UserSpaceBrief{SpaceBrief: space.Data.SpaceBrief, UserContactID: "contact", Roles: []string{"owner"}})
	contact := dal4contactus.NewContactEntry(space.ID, "contact")
	contact.Data.ContactBrief = user.Data.ContactBrief
	contact.Data.UserID = "user1"
	contact.Data.Roles = []string{"owner", "member"}
	contact.Data.Status = dbmodels.StatusActive
	contact.Data.CreatedAt, contact.Data.CreatedBy = now, "user1"
	contact.Data.RelatedIDs = []string{"-"}
	r, p := m.NewProjectRecord("project")
	p.Title = "Server title"
	p.UserIDs = []string{"user1"}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, []record.Record{user.Record, space.Record, contact.Record, r})
	}); err != nil {
		t.Fatal(err)
	}
	routes := map[string]http.HandlerFunc{}
	RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { routes[method+" "+path] = h }, nil, RouteOptions{})
	post := func(op, body string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		routes["POST /v0/datatug/teams/"+op](w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		return w
	}
	set := `{"expectedActor":"user1","teamID":"team","projectRef":{"storeId":"firestore","projectId":"project"},"linked":true}`
	if w := post("set_project_team", set); w.Code != 200 {
		t.Fatalf("native link %d %s", w.Code, w.Body.String())
	}
	if w := post("team_projects", `{"expectedActor":"user1","teamID":"team"}`); w.Code != 200 || !strings.Contains(w.Body.String(), "Server title") {
		t.Fatalf("native list %d %s", w.Code, w.Body.String())
	}
	if w := post("project_teams", `{"expectedActor":"user1","projectRef":{"storeId":"firestore","projectId":"project"}}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"teamIDs":["team"]`) {
		t.Fatalf("native memberships %d %s", w.Code, w.Body.String())
	}
	p.Archived = &m.Created{At: now}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	if w := post("team_projects", `{"expectedActor":"user1","teamID":"team"}`); w.Code != 200 || strings.Contains(w.Body.String(), "Server title") {
		t.Fatalf("archive disclosure %d %s", w.Code, w.Body.String())
	}
	if w := post("set_project_team", strings.Replace(set, `"linked":true`, `"linked":false`, 1)); w.Code != 200 {
		t.Fatalf("native remove stale %d %s", w.Code, w.Body.String())
	}
}

func TestTeamProjectsCommonCloudNeverDowngradesToPublic(t *testing.T) {
	old := openPublicTeamProjectSnapshot
	t.Cleanup(func() { openPublicTeamProjectSnapshot = old })
	called := false
	openPublicTeamProjectSnapshot = func(context.Context, dto.EnvironmentScope, string, string, string) (*githubstore4datatug.ProjectSnapshot, dto.EnvironmentScope, error) {
		called = true
		return nil, dto.EnvironmentScope{}, errors.New("public transport must not run")
	}
	db := sneatcoretesting.NewMemoryDB()
	err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := teamProjectReader(RouteOptions{})(ctx, tx, "actor", m.TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@datatug", ProjectAPI: "cloud", Branch: "main"})
		return err
	})
	if !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) || called {
		t.Fatalf("cloud transport downgraded: public=%v err=%v", called, err)
	}
}

func TestTeamProjectsArchivedIndexIsVetoNotAccessProof(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	ctx := context.Background()
	r, index := m.NewUserExtRecord("actor", "datatug")
	index.Stores = map[string]*m.StoreBrief{"github.com": {Projects: map[string]*m.ProjectBrief{"repo@owner@datatug": {Title: "Private stale title", Archived: true}}}}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := teamProjectReader(RouteOptions{})(ctx, tx, "actor", m.TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@datatug"})
		return err
	})
	if !errors.Is(err, facade4datatug.ErrTeamDenied) {
		t.Fatalf("archived index did not veto provider read: %v", err)
	}
}

func TestTeamProjectsRoutesAccountFenceAndStrictRefs(t *testing.T) {
	stubVerification(t, sneatcoretesting.NewMemoryDB())
	routes := map[string]http.HandlerFunc{}
	RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { routes[method+" "+path] = h }, nil, RouteOptions{})
	for _, op := range []string{"team_projects", "project_teams", "set_project_team"} {
		h := routes["POST /v0/datatug/teams/"+op]
		if h == nil {
			t.Fatal("unmounted route", op)
		}
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"expectedActor":"other","teamID":"team"}`)))
		if w.Code != 409 || !strings.Contains(w.Body.String(), "actor_changed") {
			t.Fatalf("account fence %d %s", w.Code, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cacheable team response")
		}
	}
	for _, body := range []string{
		`{"expectedActor":"user1","projectRef":{"storeId":"machine","projectId":"project","projectApi":"local"}}`,
		`{"expectedActor":"user1","projectRef":{"storeId":"firestore","projectId":"project","spaceID":"../private"}}`,
	} {
		w := httptest.NewRecorder()
		routes["POST /v0/datatug/teams/project_teams"](w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		if w.Code != 400 || !strings.Contains(w.Body.String(), "unsupported_ref") {
			t.Fatalf("unsupported reference %d %s", w.Code, w.Body.String())
		}
	}
}

func TestTeamProjectsRejectForgedPayloadFields(t *testing.T) {
	for _, body := range []string{`{"expectedActor":"actor","expectedActor":"other"}`, `{"expectedActor":"actor","title":"forged"}`, `{"expectedActor":"actor","projectRef":{"storeId":"firestore","storeId":"github.com","projectId":"p"}}`} {
		var r teamProjectsRequest
		if r.UnmarshalJSON([]byte(body)) == nil {
			t.Fatalf("accepted forged body %s", body)
		}
	}
}
