package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestWorkWatchCoordinationRejectsWrongTypedScope(t *testing.T) {
	verifySharedQueryActor(t)
	for _, body := range []string{`{"spaceID":12,"projectID":"project"}`, `{"spaceID":"space","projectID":["project"]}`} {
		recorder := &workCoordinationRouteRecorder{new(workRouteRecorder)}
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		workWatchCoordinationHandler(recorder)(w, r)
		if w.Code != http.StatusBadRequest || recorder.calls != 0 {
			t.Fatalf("wrong-typed scope reached publisher: status%d calls%d body%s", w.Code, recorder.calls, w.Body.String())
		}
	}
}

func TestWorkWatchReadRequiresVerifiedPrincipalBeforeBridge(t *testing.T) {
	for _, denied := range []bool{true, false} {
		recorder := &workWatchRouteRecorder{workRouteRecorder: new(workRouteRecorder)}
		setQueryActivityVerifier(t, func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
			if denied {
				w.WriteHeader(http.StatusUnauthorized)
				return nil, errors.New("private authentication failure")
			}
			return nil, nil
		})
		w := httptest.NewRecorder()
		workWatchHandler(recorder, false)(w, httptest.NewRequest(http.MethodGet, "/?spaceID=space&projectID=project", nil))
		want := http.StatusForbidden
		if denied {
			want = http.StatusUnauthorized
		}
		if w.Code != want || recorder.calls != 0 || strings.Contains(w.Body.String(), "private") {
			t.Fatalf("unverified caller reached bridge: status%d calls%d body%s", w.Code, recorder.calls, w.Body.String())
		}
	}
}

func TestWorkWatchBridgeErrorsRemainPrivateForReadsAndMutations(t *testing.T) {
	verifySharedQueryActor(t)
	for _, mutation := range []bool{false, true} {
		for _, tc := range []struct {
			err  error
			want int
		}{
			{facade4datatug.ErrDetectiveUnauthorized, http.StatusForbidden},
			{facade4datatug.ErrWorkNotFound, http.StatusNotFound},
			{facade4datatug.ErrDetectiveConflict, http.StatusConflict},
			{errors.New("private coordinator credential and endpoint"), http.StatusServiceUnavailable},
		} {
			recorder := &workWatchRouteRecorder{workRouteRecorder: &workRouteRecorder{err: tc.err}}
			method, target, body := http.MethodGet, "/?spaceID=space&projectID=project&watchId=watch", ""
			if mutation {
				method, target, body = http.MethodPost, "/", `{"spaceID":"space","projectID":"project","action":"sync","watchId":"watch","itemId":"item","expectedVersion":2,"operationId":"sync-watch"}`
			}
			r := httptest.NewRequest(method, target, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			workWatchHandler(recorder, mutation)(w, r)
			if w.Code != tc.want || recorder.calls != 1 || recorder.actor != "verified-actor" || recorder.space != "space" || recorder.project != "project" {
				t.Fatalf("bridge error status/identity lost: status%d recorder%+v body%s", w.Code, recorder, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "private") || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("private bridge error exposed or cached: %s", w.Body.String())
			}
		}
	}
}

func TestWorkSessionInvalidOptionalWatchConfigPreservesWorkCatalog(t *testing.T) {
	t.Setenv("DATATUG_WORK_WATCH_CONFIG", filepath.Join(t.TempDir(), "missing-private-runtime.json"))
	db := sneatcoretesting.NewMemoryDB()
	shared, err := facade4datatug.NewSharedProjectService(db, fakeIDs{}, &sharedHTTPAuthority{}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	service := newSessionWorkService(sessionContextUnitMount{db: db, engine: "firestore", id: "mounted"}, shared, func(_ context.Context, actor string, project SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		calls++
		if actor != "alice" || project.Storage != "firestore" || project.SpaceID != "space" || project.Project != "project" {
			t.Fatalf("ordinary Work catalog lost actor/scope: %s %+v", actor, project)
		}
		return nil, sessioncontext.Principal{}, SessionContextCapabilities{Environments: []SessionContextEnvironment{{EnvironmentID: "uat", IdentityDomain: "uat-domain"}}}, nil
	})
	if service == nil {
		t.Fatal("invalid optional Watch runtime disabled ordinary Work")
	}
	page, err := service.List(context.Background(), "alice", "space", "project", facade4datatug.WorkFilter{})
	// The project is deliberately absent: source catalog composition must still
	// work, while project admission continues to reject the unknown project.
	if err == nil || calls != 1 || len(page.Environments) != 1 || page.Environments[0].IdentityDomain != "uat-domain" {
		t.Fatalf("ordinary catalog/admission changed after invalid optional config: %+v %v calls%d", page, err, calls)
	}
}
