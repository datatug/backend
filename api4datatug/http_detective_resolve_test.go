package api4datatug

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

func TestIncidentResolveStrictDisjointHTTP(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	valid := `{"storage":"firestore","spaceID":"space","project":"project","environment":"demo","operationId":"resolve-1","incidentRef":"store/INC-1","expectedSeq":5,"type":"resolve","criterionVersion":2,"run":{"storeId":"firestore","projectId":"project","environment":"demo","checkId":"assignment","checkVersion":1,"runId":"actual-run"},"recovery":{"storeId":"firestore","spaceID":"space","projectId":"project","sourceId":"shipping-working-copy","receiptActorId":"verified-actor","operationId":"replay","requestSHA256":"` + strings.Repeat("a", 64) + `","result":{"generation":"g-1","revision":3,"sha256":"` + strings.Repeat("b", 64) + `"}},"humanNote":"Verified actual assignment."}`
	for name, body := range map[string]string{"valid": valid, "duplicate": strings.Replace(valid, `"humanNote":`, `"criterionVersion":2,"humanNote":`, 1), "mixed": strings.Replace(valid, `"humanNote":`, `"criterion":{},"humanNote":`, 1), "null": strings.Replace(valid, `"run":{`, `"run":null,"unused":{`, 1), "alias": strings.Replace(valid, `"checkId"`, `"checkID"`, 1), "payload alias": strings.Replace(valid, `"requestSHA256"`, `"requestSha256"`, 1), "server outcome": strings.Replace(valid, `"humanNote":`, `"outcome":"pass","humanNote":`, 1), "blank note": strings.Replace(valid, "Verified actual assignment.", " ", 1), "old action fields": strings.Replace(valid, `"type":"resolve"`, `"type":"append-message"`, 1)} {
		t.Run(name, func(t *testing.T) {
			service := new(detectiveContractRecorder)
			r := httptest.NewRequest("POST", "/v0/datatug/detective/incident_action", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			httpPostDetectiveIncidentAction(DetectiveRouteOptions{Service: service})(w, r)
			if name == "valid" {
				if w.Code != 200 || service.actor != "verified-actor" {
					t.Fatal("strict valid shape refused", w.Code, w.Body)
				}
			} else if w.Code != 400 || service.operation != "" {
				t.Fatal("invalid Resolve entered owner", w.Code, service.operation)
			}
		})
	}
}
