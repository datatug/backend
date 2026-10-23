package api4datatug

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type migrationRouteFake struct {
	actor, space, project, digest string
	calls                         int
	err                           error
}

func (f *migrationRouteFake) PlanMigration(_ context.Context, a, s, p string) (facade4datatug.WorkMigrationReport, error) {
	f.actor, f.space, f.project = a, s, p
	f.calls++
	return facade4datatug.WorkMigrationReport{State: "planned"}, f.err
}
func (f *migrationRouteFake) MigrateLegacy(ctx context.Context, a, s, p, d string) (facade4datatug.WorkMigrationReport, error) {
	f.digest = d
	return f.PlanMigration(ctx, a, s, p)
}

func TestWorkMigrationHTTPStrictContractAndVerifiedActor(t *testing.T) {
	setQueryActivityVerifier(t, func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(r.Context(), facade.NewUserContext("verified-owner")), nil
	})
	service := &migrationRouteFake{}
	for _, test := range []struct {
		plan         bool
		target, body string
		want         int
	}{
		{true, "/?spaceID=space&projectID=project", "", 200},
		{true, "/?spaceID=space&projectID=project&actorID=forged", "", 400},
		{true, "/?spaceID=space&spaceID=other&projectID=project", "", 400},
		{true, "/?spaceID=space&projectID=%zz", "", 400},
		{false, "/", `{"spaceID":"space","projectID":"project","digest":"source-digest"}`, 200},
		{false, "/", `{"spaceID":"space","projectID":"project","digest":"source-digest","actorID":"forged"}`, 400},
		{false, "/", `{"spaceID":"space","projectID":"project","digest":"x","digest":"y"}`, 400},
		{false, "/?spaceID=other", `{"spaceID":"space","projectID":"project","digest":"source-digest"}`, 400},
	} {
		method := http.MethodPost
		if test.plan {
			method = http.MethodGet
		}
		req := httptest.NewRequest(method, test.target, strings.NewReader(test.body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		before := service.calls
		workMigrationHandler(service, test.plan)(res, req)
		if res.Code != test.want {
			t.Fatalf("%s %s: %d %s", test.target, test.body, res.Code, res.Body.String())
		}
		if test.want != 200 && service.calls != before {
			t.Fatal("invalid envelope reached service")
		}
		if res.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("migration metadata cacheable")
		}
	}
	if service.actor != "verified-owner" || service.space != "space" || service.project != "project" || service.digest != "source-digest" {
		t.Fatalf("unverified scope: %+v", service)
	}
	service.err = facade4datatug.ErrWorkMigrationRequired
	res := httptest.NewRecorder()
	workMigrationHandler(service, true)(res, httptest.NewRequest(http.MethodGet, "/?spaceID=space&projectID=project", nil))
	if res.Code != 409 {
		t.Fatalf("gate error=%d", res.Code)
	}
}
