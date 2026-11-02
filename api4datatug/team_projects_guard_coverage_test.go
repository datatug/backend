package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"github.com/strongo/strongoapp/person"
)

// apiGuardSeedTeam creates the reciprocal native user/Space/Contact graph that
// TeamProjectsService requires. It deliberately contains no team-project rows.
func apiGuardSeedTeam(t *testing.T) dal.DB {
	t.Helper()
	db := sneatcoretesting.NewMemoryDB()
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
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, []record.Record{user.Record, space.Record, contact.Record})
	}); err != nil {
		t.Fatal(err)
	}
	return db
}

func apiGuardSaveAssociation(t *testing.T, db dal.DB, team string, ref m.TeamProjectRef, title string) {
	t.Helper()
	r, association, err := m.NewTeamProjectRecord(team, ref)
	if err != nil {
		t.Fatal(err)
	}
	association.Title = title
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
}

func apiGuardReadAssociation(t *testing.T, db dal.DB, team string, ref m.TeamProjectRef) (string, bool) {
	t.Helper()
	r, association, err := m.NewTeamProjectRecord(team, ref)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Get(context.Background(), r)
	if record.IsNotFound(err) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return association.Title, true
}

// apiGuardNativeTeamPorts is the managed native service port. It implements
// ListSpaceProjects, the cloud project read gate and the legacy-association
// guard so each handler branch can be driven independently.
type apiGuardNativeTeamPorts struct {
	// fakeSharedProjectQueryService supplies the unrelated shared-query portion
	// of the mounted route service so this port satisfies the full interface.
	*fakeSharedProjectQueryService
	listings   []m.SpaceProjectListing
	listErr    error
	titles     map[string]string
	readErr    error
	guardErr   error
	listCalls  int
	guardCalls int
	guardActor string
	guardTeam  string
	guardRef   m.TeamProjectRef
}

func (p *apiGuardNativeTeamPorts) ListSpaceProjects(_ context.Context, _ string, _ string) ([]m.SpaceProjectListing, error) {
	p.listCalls++
	return p.listings, p.listErr
}

func (p *apiGuardNativeTeamPorts) ReadCloudTeamProject(_ context.Context, _ dal.ReadTransaction, _ string, ref m.TeamProjectRef) (string, error) {
	if p.readErr != nil {
		return "", p.readErr
	}
	title, ok := p.titles[ref.Key()]
	if !ok {
		return "", facade4datatug.ErrTeamDenied
	}
	return title, nil
}

func (p *apiGuardNativeTeamPorts) GuardLegacySpaceAssociation(_ context.Context, actor, team string, ref m.TeamProjectRef) error {
	p.guardCalls++
	p.guardActor, p.guardTeam, p.guardRef = actor, team, ref
	return p.guardErr
}

// apiGuardCloudOnlyTeamPorts implements only the cloud project read gate, so
// the handler's optional native lister assertion stays false.
type apiGuardCloudOnlyTeamPorts struct {
	*fakeSharedProjectQueryService
	titles map[string]string
}

func (p *apiGuardCloudOnlyTeamPorts) ReadCloudTeamProject(_ context.Context, _ dal.ReadTransaction, _ string, ref m.TeamProjectRef) (string, error) {
	title, ok := p.titles[ref.Key()]
	if !ok {
		return "", facade4datatug.ErrTeamDenied
	}
	return title, nil
}

func apiGuardInstallTeamSeams(t *testing.T, ctx facade.ContextWithUser) {
	t.Helper()
	old := verifyAuthenticatedRequestAndDecodeBody
	t.Cleanup(func() { verifyAuthenticatedRequestAndDecodeBody = old })
	verifyAuthenticatedRequestAndDecodeBody = func(w http.ResponseWriter, r *http.Request, _ verify.RequestOptions, body facade.Request) (facade.ContextWithUser, error) {
		if err := json.NewDecoder(r.Body).Decode(body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return nil, err
		}
		if err := body.Validate(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return nil, err
		}
		return ctx, nil
	}
}

func apiGuardTeamErrorResponse(t *testing.T, w *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	if w.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body=%s", w.Code, wantStatus, w.Body.String())
	}
	if cache := w.Header().Get("Cache-Control"); cache != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cache)
	}
	if wantCode == "" {
		return
	}
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error body %q: %v", w.Body.String(), err)
	}
	if payload.Error.Code != wantCode {
		t.Fatalf("error code = %q, want %q; body=%s", payload.Error.Code, wantCode, w.Body.String())
	}
}

func TestTeamProjectGuardCoverageHTTPBadPayloads(t *testing.T) {
	if err := (&teamProjectsRequest{}).Validate(); err == nil {
		t.Fatal("empty expectedActor accepted")
	}
	if err := (&teamProjectsRequest{ExpectedActor: "user1"}).Validate(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	for _, body := range []string{
		`{"expectedActor":"user1","expectedActor":"other"}`,
		`{"expectedActor":"user1","projectRef":{"storeId":"firestore","storeId":"github.com","projectId":"p"}}`,
		`{"expectedActor":"user1","title":"forged"}`,
		`{"expectedActor":"user1"} {}`,
		`{"expectedActor":"user1"`,
	} {
		var request teamProjectsRequest
		if err := request.UnmarshalJSON([]byte(body)); err == nil {
			t.Fatalf("accepted forged body %s", body)
		}
	}
	stubVerification(t, sneatcoretesting.NewMemoryDB())
	handler := httpTeamProjects(RouteOptions{}, "team_projects")
	for _, body := range []string{`{}`, `{"expectedActor":"user1","expectedActor":"other"}`, `{"expectedActor":"user1","title":"forged"}`, `{not-json`} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("bad payload %q status=%d headers=%v", body, w.Code, w.Header())
		}
	}
}

func TestTeamProjectGuardCoverageHTTPNilPorts(t *testing.T) {
	t.Run("nil database", func(t *testing.T) {
		ctx := facade.WithSneatDBProvider(context.Background(), func(context.Context) (dal.DB, error) {
			return nil, errors.New("no database configured")
		})
		apiGuardInstallTeamSeams(t, facade.NewContextWithUser(ctx, facade.NewUserContext("user1")))
		w := httptest.NewRecorder()
		httpTeamProjects(RouteOptions{}, "team_projects")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"expectedActor":"user1","teamID":"team"}`)))
		apiGuardTeamErrorResponse(t, w, http.StatusServiceUnavailable, "unavailable")
	})

	// A legacy association must not be published when the managed service port
	// is missing: the reader fails closed instead of falling back to stale title.
	t.Run("nil shared project service", func(t *testing.T) {
		db := apiGuardSeedTeam(t)
		legacy := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "legacy"}
		apiGuardSaveAssociation(t, db, "team", legacy, "Legacy title")
		stubVerification(t, db)
		w := httptest.NewRecorder()
		httpTeamProjects(RouteOptions{}, "team_projects")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"expectedActor":"user1","teamID":"team"}`)))
		apiGuardTeamErrorResponse(t, w, http.StatusServiceUnavailable, "unavailable")
		if strings.Contains(w.Body.String(), "Legacy title") {
			t.Fatalf("stale association title leaked: %s", w.Body.String())
		}
	})

	t.Run("nil reader on set_project_team", func(t *testing.T) {
		db := apiGuardSeedTeam(t)
		stubVerification(t, db)
		body := `{"expectedActor":"user1","teamID":"team","projectRef":{"storeId":"firestore","spaceID":"space","projectId":"target"},"linked":true}`
		w := httptest.NewRecorder()
		httpTeamProjects(RouteOptions{}, "set_project_team")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		apiGuardTeamErrorResponse(t, w, http.StatusServiceUnavailable, "unavailable")
		if _, found := apiGuardReadAssociation(t, db, "team", m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "target"}); found {
			t.Fatal("association written without an available project read gate")
		}
	})
}

func TestTeamProjectGuardCoverageHTTPMappedStatus(t *testing.T) {
	t.Run("401 nil verified context", func(t *testing.T) {
		apiGuardInstallTeamSeams(t, nil)
		w := httptest.NewRecorder()
		httpTeamProjects(RouteOptions{}, "team_projects")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"expectedActor":"user1","teamID":"team"}`)))
		apiGuardTeamErrorResponse(t, w, http.StatusUnauthorized, "unauthorized")
	})

	t.Run("400 unsupported_ref", func(t *testing.T) {
		stubVerification(t, sneatcoretesting.NewMemoryDB())
		body := `{"expectedActor":"user1","projectRef":{"storeId":"machine","projectId":"project","projectApi":"local"}}`
		w := httptest.NewRecorder()
		httpTeamProjects(RouteOptions{}, "project_teams")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		apiGuardTeamErrorResponse(t, w, http.StatusBadRequest, "unsupported_ref")
	})

	t.Run("400 invalid_team", func(t *testing.T) {
		stubVerification(t, sneatcoretesting.NewMemoryDB())
		w := httptest.NewRecorder()
		httpTeamProjects(RouteOptions{}, "team_projects")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"expectedActor":"user1","teamID":"../team"}`)))
		apiGuardTeamErrorResponse(t, w, http.StatusBadRequest, "invalid_team")
	})

	t.Run("400 invalid_linked", func(t *testing.T) {
		stubVerification(t, sneatcoretesting.NewMemoryDB())
		body := `{"expectedActor":"user1","teamID":"team","projectRef":{"storeId":"firestore","spaceID":"space","projectId":"project"}}`
		w := httptest.NewRecorder()
		httpTeamProjects(RouteOptions{}, "set_project_team")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		apiGuardTeamErrorResponse(t, w, http.StatusBadRequest, "invalid_linked")
	})

	t.Run("409 actor_changed on every operation", func(t *testing.T) {
		stubVerification(t, sneatcoretesting.NewMemoryDB())
		for _, operation := range []string{"team_projects", "project_teams", "set_project_team"} {
			w := httptest.NewRecorder()
			body := `{"expectedActor":"other","teamID":"team","projectRef":{"storeId":"firestore","spaceID":"space","projectId":"project"},"linked":true}`
			httpTeamProjects(RouteOptions{}, operation)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
			apiGuardTeamErrorResponse(t, w, http.StatusConflict, "actor_changed")
		}
	})

	t.Run("403 denied reader", func(t *testing.T) {
		db := apiGuardSeedTeam(t)
		stubVerification(t, db)
		ports := &apiGuardNativeTeamPorts{readErr: facade4datatug.ErrTeamDenied}
		body := `{"expectedActor":"user1","projectRef":{"storeId":"firestore","spaceID":"space","projectId":"project"}}`
		w := httptest.NewRecorder()
		httpTeamProjects(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: ports}}, "project_teams")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		apiGuardTeamErrorResponse(t, w, http.StatusForbidden, "denied")
	})

	t.Run("409 team_limit", func(t *testing.T) {
		db := apiGuardSeedTeam(t)
		legacy := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "legacy"}
		apiGuardSaveAssociation(t, db, "team", legacy, "Legacy title")
		stubVerification(t, db)
		ports := &apiGuardNativeTeamPorts{readErr: facade4datatug.ErrTeamLimit}
		w := httptest.NewRecorder()
		httpTeamProjects(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: ports}}, "team_projects")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"expectedActor":"user1","teamID":"team"}`)))
		apiGuardTeamErrorResponse(t, w, http.StatusConflict, "team_limit")
	})

	t.Run("503 unexpected reader failure", func(t *testing.T) {
		db := apiGuardSeedTeam(t)
		stubVerification(t, db)
		ports := &apiGuardNativeTeamPorts{readErr: errors.New("private backend detail")}
		body := `{"expectedActor":"user1","projectRef":{"storeId":"firestore","spaceID":"space","projectId":"project"}}`
		w := httptest.NewRecorder()
		httpTeamProjects(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: ports}}, "project_teams")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		apiGuardTeamErrorResponse(t, w, http.StatusServiceUnavailable, "unavailable")
		if strings.Contains(w.Body.String(), "private backend detail") {
			t.Fatalf("backend detail leaked: %s", w.Body.String())
		}
	})
}

func TestTeamProjectGuardCoverageNativeListDedupAndProjection(t *testing.T) {
	db := apiGuardSeedTeam(t)
	legacy := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "legacy"}
	nativeOnly := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "native"}
	apiGuardSaveAssociation(t, db, "team", legacy, "Legacy title")
	ports := &apiGuardNativeTeamPorts{
		listings: []m.SpaceProjectListing{
			{ProjectRef: legacy, Title: "Native dedup", AccessRequired: false},
			{ProjectRef: nativeOnly, Title: "Native only", AccessRequired: true},
		},
		titles: map[string]string{legacy.Key(): "Legacy title"},
	}
	stubVerification(t, db)
	w := httptest.NewRecorder()
	httpTeamProjects(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: ports}}, "team_projects")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"expectedActor":"user1","teamID":"team"}`)))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list status=%d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
	}
	var response struct {
		Projects []struct {
			Ref            m.TeamProjectRef `json:"ref"`
			Title          string           `json:"title"`
			AccessRequired bool             `json:"accessRequired"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if ports.listCalls != 1 {
		t.Fatalf("native list calls = %d, want 1", ports.listCalls)
	}
	if len(response.Projects) != 2 {
		t.Fatalf("project rows = %+v, want exactly two deduplicated rows", response.Projects)
	}
	if response.Projects[0].Ref != legacy || response.Projects[0].Title != "Native dedup" || response.Projects[0].AccessRequired {
		t.Fatalf("deduplicated row = %+v", response.Projects[0])
	}
	if response.Projects[1].Ref != nativeOnly || response.Projects[1].Title != "Native only" || !response.Projects[1].AccessRequired {
		t.Fatalf("native-only row = %+v", response.Projects[1])
	}
	for _, row := range response.Projects {
		if row.Title == "Legacy title" {
			t.Fatalf("legacy association title projected over native listing: %+v", response.Projects)
		}
	}
	if title, found := apiGuardReadAssociation(t, db, "team", legacy); !found || title != "Legacy title" {
		t.Fatalf("association mutated: title=%q found=%v", title, found)
	}
}

func TestTeamProjectGuardCoverageNativeListFailure(t *testing.T) {
	db := apiGuardSeedTeam(t)
	legacy := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "legacy"}
	apiGuardSaveAssociation(t, db, "team", legacy, "Legacy title")
	ports := &apiGuardNativeTeamPorts{
		listErr: errors.New("native list unavailable"),
		titles:  map[string]string{legacy.Key(): "Legacy title"},
	}
	stubVerification(t, db)
	w := httptest.NewRecorder()
	httpTeamProjects(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: ports}}, "team_projects")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"expectedActor":"user1","teamID":"team"}`)))
	apiGuardTeamErrorResponse(t, w, http.StatusServiceUnavailable, "unavailable")
	if strings.Contains(w.Body.String(), "Legacy title") {
		t.Fatalf("partial legacy projection after native list failure: %s", w.Body.String())
	}
	if ports.listCalls != 1 {
		t.Fatalf("native list calls = %d, want 1", ports.listCalls)
	}
}

func TestTeamProjectGuardCoverageLegacyRowsWithoutNativeLister(t *testing.T) {
	db := apiGuardSeedTeam(t)
	legacy := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "legacy"}
	apiGuardSaveAssociation(t, db, "team", legacy, "Legacy title")
	ports := &apiGuardCloudOnlyTeamPorts{titles: map[string]string{legacy.Key(): "Legacy title"}}
	stubVerification(t, db)
	w := httptest.NewRecorder()
	httpTeamProjects(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: ports}}, "team_projects")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"expectedActor":"user1","teamID":"team"}`)))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("legacy list status=%d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
	}
	var response struct {
		Projects []struct {
			Ref            m.TeamProjectRef `json:"ref"`
			Title          string           `json:"title"`
			AccessRequired bool             `json:"accessRequired"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Projects) != 1 || response.Projects[0].Ref != legacy || response.Projects[0].Title != "Legacy title" || response.Projects[0].AccessRequired {
		t.Fatalf("legacy projection = %+v", response.Projects)
	}
}

func TestTeamProjectGuardCoverageSetProjectTeamGuard(t *testing.T) {
	for _, test := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{name: "denied", err: &facade4datatug.SpaceAccessError{Code: "denied"}, status: http.StatusForbidden, code: "denied"},
		{name: "conflict", err: &facade4datatug.SpaceAccessError{Code: "conflict"}, status: http.StatusConflict, code: "conflict"},
		{name: "unsupported ref", err: &facade4datatug.SpaceAccessError{Code: "unsupported_ref"}, status: http.StatusBadRequest, code: "unsupported_ref"},
	} {
		t.Run("refused "+test.name, func(t *testing.T) {
			db := apiGuardSeedTeam(t)
			stubVerification(t, db)
			ref := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "target"}
			ports := &apiGuardNativeTeamPorts{guardErr: test.err}
			body := `{"expectedActor":"user1","teamID":"team","projectRef":{"storeId":"firestore","spaceID":"space","projectId":"target"},"linked":true}`
			w := httptest.NewRecorder()
			httpTeamProjects(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: ports}}, "set_project_team")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
			apiGuardTeamErrorResponse(t, w, test.status, test.code)
			if ports.guardCalls != 1 || ports.guardActor != "user1" || ports.guardTeam != "team" || ports.guardRef != ref {
				t.Fatalf("guard arguments = calls:%d actor:%q team:%q ref:%+v", ports.guardCalls, ports.guardActor, ports.guardTeam, ports.guardRef)
			}
			if _, found := apiGuardReadAssociation(t, db, "team", ref); found {
				t.Fatal("refused guard still wrote a team-project association")
			}
		})
	}

	t.Run("allowed guard persists association", func(t *testing.T) {
		db := apiGuardSeedTeam(t)
		stubVerification(t, db)
		ref := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "target"}
		ports := &apiGuardNativeTeamPorts{titles: map[string]string{ref.Key(): "Guard target"}}
		body := `{"expectedActor":"user1","teamID":"team","projectRef":{"storeId":"firestore","spaceID":"space","projectId":"target"},"linked":true}`
		w := httptest.NewRecorder()
		httpTeamProjects(RouteOptions{SharedProjectQueries: SharedProjectQueryRouteOptions{Service: ports}}, "set_project_team")(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("allowed guard status=%d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
		}
		var response struct {
			TeamID string `json:"teamID"`
			Linked bool   `json:"linked"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.TeamID != "team" || !response.Linked {
			t.Fatalf("set_project_team projection = %+v", response)
		}
		if ports.guardCalls != 1 {
			t.Fatalf("guard calls = %d, want 1", ports.guardCalls)
		}
		if title, found := apiGuardReadAssociation(t, db, "team", ref); !found || title != "Guard target" {
			t.Fatalf("association = title:%q found:%v", title, found)
		}
	})
}

// apiGuardRunTeamProjectReader executes the reader inside a real memory-DB
// transaction, exactly as TeamProjectsService does.
func apiGuardRunTeamProjectReader(db dal.DB, options RouteOptions, actor string, ref m.TeamProjectRef) (string, error) {
	var title string
	err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		title, e = teamProjectReader(options)(ctx, tx, actor, ref)
		return e
	})
	return title, err
}

func TestTeamProjectGuardCoverageReaderGitHubPublicBranches(t *testing.T) {
	old := openPublicTeamProjectSnapshot
	t.Cleanup(func() { openPublicTeamProjectSnapshot = old })
	githubRef := m.TeamProjectRef{StoreID: m.GithubStoreID, ProjectID: "repo@owner@datatug", Branch: "work"}

	t.Run("invalid project key is rejected before transport", func(t *testing.T) {
		called := false
		openPublicTeamProjectSnapshot = func(context.Context, dto.EnvironmentScope, string, string, string) (*githubstore4datatug.ProjectSnapshot, dto.EnvironmentScope, error) {
			called = true
			return nil, dto.EnvironmentScope{}, errors.New("must not open")
		}
		db := sneatcoretesting.NewMemoryDB()
		_, err := apiGuardRunTeamProjectReader(db, RouteOptions{}, "firebase-actor", m.TeamProjectRef{StoreID: m.GithubStoreID, ProjectID: "not-a-qualified-key"})
		if !errors.Is(err, facade4datatug.ErrSharedProjectInvalid) || called {
			t.Fatalf("invalid key transport=%v err=%v", called, err)
		}
	})

	t.Run("public failure without ports is unauthorized not a downgrade", func(t *testing.T) {
		called := false
		openPublicTeamProjectSnapshot = func(context.Context, dto.EnvironmentScope, string, string, string) (*githubstore4datatug.ProjectSnapshot, dto.EnvironmentScope, error) {
			called = true
			return nil, dto.EnvironmentScope{}, errors.New("public transport unavailable")
		}
		db := sneatcoretesting.NewMemoryDB()
		_, err := apiGuardRunTeamProjectReader(db, RouteOptions{}, "firebase-actor", githubRef)
		if !called || !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("public call=%v err=%v", called, err)
		}
	})

	t.Run("public snapshot projects current title", func(t *testing.T) {
		repo := newRouteRepo(t, githubauth4datatug.RepositoryRead)
		openPublicTeamProjectSnapshot = func(ctx context.Context, _ dto.EnvironmentScope, owner, name, folder string) (*githubstore4datatug.ProjectSnapshot, dto.EnvironmentScope, error) {
			if owner != "owner" || name != "repo" || folder != "datatug" {
				return nil, dto.EnvironmentScope{}, errors.New("unexpected public selector")
			}
			snapshot, err := githubstore4datatug.OpenProjectSnapshot(ctx, repo, folder, "work")
			return snapshot, dto.EnvironmentScope{}, err
		}
		db := sneatcoretesting.NewMemoryDB()
		title, err := apiGuardRunTeamProjectReader(db, RouteOptions{}, "firebase-actor", githubRef)
		if err != nil || title != "Owned project" {
			t.Fatalf("public projection title=%q err=%v", title, err)
		}
	})
}

type apiGuardNativeTeamService struct {
	*routeService
	resolveCalls  int
	resolvedActor string
	resolvedID    int64
	resolvedOwner string
	resolvedRepo  string
	resolvedPath  string
}

func (s *apiGuardNativeTeamService) ResolveGitHubProjectInTransaction(_ context.Context, _ dal.ReadTransaction, actor string, repositoryID int64, owner, name, folder string) (facade4datatug.GitHubProjectAccess, error) {
	s.resolveCalls++
	s.resolvedActor, s.resolvedID = actor, repositoryID
	s.resolvedOwner, s.resolvedRepo, s.resolvedPath = owner, name, folder
	if actor != "firebase-actor" || repositoryID != 91 {
		return facade4datatug.GitHubProjectAccess{}, facade4datatug.ErrSharedProjectUnauthorized
	}
	return facade4datatug.GitHubProjectAccess{SpaceID: "space", SharedProjectID: "shared-project"}, nil
}

func TestTeamProjectGuardCoverageReaderAuthorizedGitHubBranches(t *testing.T) {
	old := openPublicTeamProjectSnapshot
	t.Cleanup(func() { openPublicTeamProjectSnapshot = old })
	openPublicTeamProjectSnapshot = func(context.Context, dto.EnvironmentScope, string, string, string) (*githubstore4datatug.ProjectSnapshot, dto.EnvironmentScope, error) {
		return nil, dto.EnvironmentScope{}, errors.New("public transport must not be used for an authorized read")
	}
	githubRef := m.TeamProjectRef{StoreID: m.GithubStoreID, ProjectID: "repo@owner@datatug", Branch: "work"}

	t.Run("missing native reader fails closed", func(t *testing.T) {
		options, provider, service := routeOptions(t, githubauth4datatug.RepositoryRead)
		db := sneatcoretesting.NewMemoryDB()
		_, err := apiGuardRunTeamProjectReader(db, RouteOptions{GitHubProjects: options}, "firebase-actor", githubRef)
		if !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
			t.Fatalf("missing native reader err=%v", err)
		}
		if provider.resolved == 0 || provider.authorized == 0 || service.readCalls == 0 {
			t.Fatalf("authorized fixture calls list=%d resolved=%d authorized=%d reads=%d", provider.listed, provider.resolved, provider.authorized, service.readCalls)
		}
	})

	t.Run("native linked project projects current title", func(t *testing.T) {
		options, provider, service := routeOptions(t, githubauth4datatug.RepositoryRead)
		native := &apiGuardNativeTeamService{routeService: service}
		options.serviceOverride = native
		db := sneatcoretesting.NewMemoryDB()
		linked, project := m.NewSharedLinkedProjectRecord("space", "shared-project")
		project.Title = "linked"
		project.RelatedIDs = []string{contract4linkage.NoRelatedID}
		if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, linked)
		}); err != nil {
			t.Fatal(err)
		}
		title, err := apiGuardRunTeamProjectReader(db, RouteOptions{GitHubProjects: options}, "firebase-actor", githubRef)
		if err != nil || title != "Owned project" {
			t.Fatalf("native projection title=%q err=%v", title, err)
		}
		if native.resolveCalls != 1 || native.resolvedActor != "firebase-actor" || native.resolvedID != 91 || native.resolvedOwner != "owner" || native.resolvedRepo != "repo" || native.resolvedPath != "datatug" {
			t.Fatalf("native resolve args = calls:%d actor:%q id:%d owner:%q repo:%q folder:%q", native.resolveCalls, native.resolvedActor, native.resolvedID, native.resolvedOwner, native.resolvedRepo, native.resolvedPath)
		}
		if provider.resolved == 0 || provider.authorized == 0 || service.readCalls == 0 {
			t.Fatalf("authorized fixture calls list=%d resolved=%d authorized=%d reads=%d", provider.listed, provider.resolved, provider.authorized, service.readCalls)
		}
	})

	t.Run("archived linked project vetoes", func(t *testing.T) {
		options, _, service := routeOptions(t, githubauth4datatug.RepositoryRead)
		native := &apiGuardNativeTeamService{routeService: service}
		options.serviceOverride = native
		db := sneatcoretesting.NewMemoryDB()
		linked, project := m.NewSharedLinkedProjectRecord("space", "shared-project")
		project.Title = "linked"
		project.RelatedIDs = []string{contract4linkage.NoRelatedID}
		project.Archived = &m.Created{At: time.Now().UTC()}
		if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, linked)
		}); err != nil {
			t.Fatal(err)
		}
		_, err := apiGuardRunTeamProjectReader(db, RouteOptions{GitHubProjects: options}, "firebase-actor", githubRef)
		if !errors.Is(err, facade4datatug.ErrTeamDenied) {
			t.Fatalf("archived linked project err=%v", err)
		}
		if native.resolveCalls != 1 {
			t.Fatalf("native resolve calls = %d, want 1", native.resolveCalls)
		}
	})
}
