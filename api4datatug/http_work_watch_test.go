package api4datatug

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	m "github.com/datatug/backend/models4datatug"
)

type workWatchRouteRecorder struct {
	*workRouteRecorder
	watchAction m.WorkWatchAction
}

func (f *workWatchRouteRecorder) WatchEvents(_ context.Context, actor, space, project, id string) (m.WorkWatchView, error) {
	f.capture(actor, space, project, id)
	return m.WorkWatchView{}, f.err
}
func (f *workWatchRouteRecorder) WatchAction(_ context.Context, actor string, r m.WorkWatchAction) (m.WorkDetail, error) {
	f.capture(actor, r.SpaceID, r.ProjectID, r.WatchID)
	f.watchAction = r
	return m.WorkDetail{}, f.err
}
func TestWorkWatchHTTPVerifiedIdentityAndStrictEnvelope(t *testing.T) {
	verifySharedQueryActor(t)
	for _, tc := range []struct {
		method, path, body string
		want, calls        int
	}{
		{"GET", "/?spaceID=s&projectID=p&watchId=watch", "", 200, 1},
		{"GET", "/?spaceID=s&projectID=p", "", 200, 1},
		{"GET", "/?spaceID=s&projectID=p&watchId=a&watchId=b", "", 400, 0},
		{"GET", "/?spaceID=s&projectID=p&endpoint=https://untrusted.example", "", 400, 0},
		{"GET", "/?spaceID=s", "", 400, 0},
		{"POST", "/", `{"spaceID":"s","projectID":"p","operationId":"op","action":"create","watchId":"watch","eventId":"event","sharePersonal":true,"draft":{"type":"case","title":"Investigate","priority":"normal"}}`, 200, 1},
		{"POST", "/?spaceID=foreign", `{}`, 400, 0},
		{"POST", "/", `{"action":"create","action":"link"}`, 400, 0},
		{"POST", "/", `{"actorId":"owner"}`, 400, 0},
		{"POST", "/", `{"inputs":{"password":"untrusted"}}`, 400, 0},
		{"POST", "/", `{"draft":{"type":"task","unknown":true}}`, 400, 0},
		{"POST", "/", `{} {}`, 400, 0},
	} {
		f := &workWatchRouteRecorder{workRouteRecorder: new(workRouteRecorder)}
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		workWatchHandler(f, tc.method == "POST")(w, r)
		if w.Code != tc.want || f.calls != tc.calls {
			t.Fatalf("%s %s => status%d calls%d body%s", tc.method, tc.path, w.Code, f.calls, w.Body.String())
		}
		if f.calls > 0 && f.actor != "verified-actor" {
			t.Fatal("caller identity not verified")
		}
	}
	w := httptest.NewRecorder()
	workWatchHandler(new(workRouteRecorder), false)(w, httptest.NewRequest(http.MethodGet, "/?spaceID=s&projectID=p", nil))
	if w.Code != 503 {
		t.Fatal("absent integration did not fail closed")
	}
}
