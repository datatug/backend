package api4datatug

import (
	"context"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIncidentCriterionHTTPStrictDisjointAuthenticatedDTO(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	const common = `"storage":"firestore","spaceID":"space","project":"demo","environment":"demo","operationId":"criterion-1","incidentRef":"store/INC-1","expectedSeq":1,`
	const draft = `{` + common + `"type":"criterion-draft","criterion":{"version":1,"checkID":"request-received","maxAgeSeconds":3600},"evidence":{"retention":"project-pinned","incidentRef":"store/INC-1","context":{"sessionId":"session","expectedSessionVersion":1,"expectedContextSetId":"context","scope":{"environmentId":"demo","identityDomain":"source"},"bindings":[{"inputName":"order_id","entryId":"order","revisionId":"revision"}]}}}`
	const final = `{` + common + `"type":"criterion-finalize","criterionVersion":1}`
	for _, body := range []string{draft, final} {
		service := new(detectiveContractRecorder)
		r := httptest.NewRequest("POST", "/v0/datatug/detective/incident_action", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		httpPostDetectiveIncidentAction(DetectiveRouteOptions{Service: service})(w, r)
		if w.Code != 200 || service.actor != "verified-actor" || service.operation != "incident-action" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("valid binding %d %+v: %s", w.Code, service, w.Body.String())
		}
	}
	for name, body := range map[string]string{
		"invalid retention":         strings.Replace(draft, `"project-pinned"`, `"shared-project"`, 1),
		"wrong input":               strings.Replace(draft, `"order_id"`, `"customer_id"`, 1),
		"empty optional case":       strings.Replace(draft, `"retention":"project-pinned"`, `"caseId":"","retention":"project-pinned"`, 1),
		"duplicate":                 strings.Replace(final, `"criterionVersion":1`, `"criterionVersion":1,"criterionVersion":1`, 1),
		"alias":                     strings.Replace(draft, `"checkID"`, `"checkId"`, 1),
		"server actor":              strings.Replace(final, `"criterionVersion":1`, `"criterionVersion":1,"actor":{"id":"Maya"}`, 1),
		"null":                      strings.Replace(final, `"criterionVersion":1`, `"criterionVersion":null`, 1),
		"mixed":                     strings.Replace(final, `"criterionVersion":1`, `"criterionVersion":1,"evidence":{}`, 1),
		"nested extra":              strings.Replace(draft, `"version":1`, `"version":1,"finalized":true`, 1),
		"missing selection":         strings.Replace(draft, `"entryId":"order",`, ``, 1),
		"old action null criterion": `{` + common + `"type":"append-message","message":{"body":"ordinary"},"criterion":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			service := new(detectiveContractRecorder)
			r := httptest.NewRequest("POST", "/v0/datatug/detective/incident_action", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			httpPostDetectiveIncidentAction(DetectiveRouteOptions{Service: service})(w, r)
			if w.Code != 400 || service.operation != "" {
				t.Fatalf("invalid entered facade %d %+v", w.Code, service)
			}
		})
	}
}
