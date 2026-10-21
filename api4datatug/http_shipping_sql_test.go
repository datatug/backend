package api4datatug

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

func TestShippingQueryHTTPRealVerifierCanonicalEvidence(t *testing.T) {
	before, token := verifyAuthenticatedRequest, apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before; apicore.GetAuthTokenFromHttpRequest = token })
	verifyAuthenticatedRequest = apicore.VerifyRequestAndCreateUserContext
	apicore.GetAuthTokenFromHttpRequest = func(r *http.Request, required bool) (*sneatauth.Token, error) {
		if !required || r.Header.Get("Authorization") != "Bearer verified" {
			return nil, errors.New("unauthenticated")
		}
		return &sneatauth.Token{UID: "actual-actor"}, nil
	}
	body := `{"storage":"firestore","spaceID":"s","project":"p","operationId":"op","queryId":"shipping/receipt","environment":"training","evidence":{"retention":"project-pinned","incidentRef":"INC-2","context":{"sessionId":"s","expectedSessionVersion":1,"expectedContextSetId":"a","scope":{"environmentId":"e","identityDomain":"d"},"bindings":[{"inputName":"order_id","entryId":"entry","revisionId":"revision"}]}}}`
	for _, tc := range []struct {
		name, body string
		auth       bool
		length     int64
		status     int
	}{
		{"valid", body, true, int64(len(body)), 200}, {"unknown-length", body, true, -1, 200}, {"signed-out", body, false, -1, 401},
		{"actor", strings.Replace(body, `"storage":`, `"actorId":"forged","storage":`, 1), true, -1, 400},
		{"root-alias", strings.Replace(body, `"spaceID":`, `"SpaceID":`, 1), true, -1, 400},
		{"semantic-duplicate", strings.Replace(body, `"spaceID":"s"`, `"spaceID":"s","SpaceID":"other"`, 1), true, -1, 400},
		{"evidence-alias", strings.Replace(body, `"evidence":`, `"Evidence":`, 1), true, -1, 400},
		{"scope-alias", strings.Replace(body, `"identityDomain":`, `"IdentityDomain":`, 1), true, -1, 400},
		{"binding-alias", strings.Replace(body, `"revisionId":`, `"RevisionId":`, 1), true, -1, 400},
		{"forged-manifest", strings.Replace(body, `"retention":`, `"manifestRef":"browser-forged","retention":`, 1), true, -1, 400},
		{"trailing", body + `{}`, true, -1, 400}, {"null", "null", true, -1, 400}, {"actual-oversize", strings.Repeat("x", detectiveBodyLimit+1), true, -1, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &detectiveRouteRecorder{}
			request := httptest.NewRequest("POST", "/", strings.NewReader(tc.body))
			request.ContentLength = tc.length
			request.Header.Set("Content-Type", "application/json")
			if tc.auth {
				request.Header.Set("Authorization", "Bearer verified")
			}
			response := httptest.NewRecorder()
			httpPostHostedQueryRun(DetectiveRouteOptions{Service: service})(response, request)
			if response.Code != tc.status {
				t.Fatalf("status %d: %s", response.Code, response.Body)
			}
			if tc.status == 200 {
				if service.calls != 1 || service.actor != "actual-actor" || service.run.Evidence == nil || service.run.Evidence.CaseID != "" {
					t.Fatal("actual actor/optional Case envelope lost")
				}
			} else if service.calls != 0 {
				t.Fatal("invalid authority reached service")
			}
		})
	}
}
