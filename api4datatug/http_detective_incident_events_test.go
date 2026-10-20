package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

func (s *detectiveContractRecorder) IncidentEvents(_ context.Context, actor, space, project, environment, ref string, after uint64, limit int) (facade4datatug.HostedIncidentEvents, error) {
	s.mark("incident-events", actor, space, project, environment+":"+ref+":"+strconv.FormatUint(after, 10)+":"+strconv.Itoa(limit))
	return facade4datatug.HostedIncidentEvents{}, s.err
}

func TestIncidentHistoryHTTPBoundsAndAttribution(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	service := new(detectiveContractRecorder)
	options := DetectiveRouteOptions{Service: service}
	const base = "/v0/datatug/detective/incident_events?storage=firestore&spaceID=space&project=demo&environment=demo&incidentRef=store%2FINC-1"
	for _, query := range []string{"&afterSeq=-1", "&afterSeq=x", "&afterSeq=1&afterSeq=2", "&limit=101", "&limit=0", "&limit=-1", "&limit=x", "&limit=2&limit=3", "&actor=forged", "&environment=other"} {
		w := httptest.NewRecorder()
		httpGetDetectiveIncidentEvents(options)(w, httptest.NewRequest("GET", base+query, nil))
		if w.Code != 400 {
			t.Fatalf("%s = %d", query, w.Code)
		}
	}
	w := httptest.NewRecorder()
	httpGetDetectiveIncidentEvents(options)(w, httptest.NewRequest("GET", base+"&afterSeq=2&limit=10", nil))
	if w.Code != 200 || service.actor != "verified-actor" || service.cursor != "demo:store/INC-1:2:10" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("history binding %d %+v", w.Code, service)
	}
	service.err = errors.New("provider unavailable")
	failed := httptest.NewRecorder()
	httpGetDetectiveIncidentEvents(options)(failed, httptest.NewRequest("GET", base, nil))
	if failed.Code != 503 {
		t.Fatalf("provider failure %d", failed.Code)
	}

}

func TestIncidentMessageHTTPRejectsForgedAttribution(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	for _, field := range []string{`"actor":{"id":"Maya"}`, `"via":"cli"`, `"at":"2026-10-20T20:00:00Z"`} {
		body := `{"storage":"firestore","spaceID":"space","project":"demo","type":"append-message","operationId":"m1","environment":"demo","incidentRef":"store/INC-1","expectedSeq":1,"message":{"body":"hello",` + field + `}}`
		r := httptest.NewRequest("POST", "/v0/datatug/detective/incident_action", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		httpPostDetectiveIncidentAction(DetectiveRouteOptions{Service: new(detectiveContractRecorder)})(w, r)
		if w.Code != 400 {
			t.Fatalf("forged %s admitted: %d", field, w.Code)
		}
	}
}
