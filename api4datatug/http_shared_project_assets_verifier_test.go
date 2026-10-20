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

// Keep the production request verifier. Only the host credential-adapter seam
// supplies synthetic verified claims, as a real Firebase adapter would.
func TestSharedAssetPOSTProductionVerifierAndBoundedContent(t *testing.T) {
	beforeVerify, beforeToken := verifyAuthenticatedRequest, apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = beforeVerify; apicore.GetAuthTokenFromHttpRequest = beforeToken })
	verifyAuthenticatedRequest = apicore.VerifyRequestAndCreateUserContext
	tokenCalls := 0
	apicore.GetAuthTokenFromHttpRequest = func(r *http.Request, required bool) (*sneatauth.Token, error) {
		tokenCalls++
		if !required {
			t.Fatal("authentication must be required")
		}
		if r.Header.Get("Authorization") != "Bearer synthetic-verified-credential" {
			return nil, errors.New("credential rejected")
		}
		return &sneatauth.Token{UID: "real-verifier-actor"}, nil
	}
	for _, kind := range []string{"board", "entity"} {
		body := `{"spaceID":"s","storage":"firestore","project":"p","environment":"demo","operationId":"save","ifNoneMatch":true,"` + kind + `":{"id":"b","title":"Board"}}`
		for _, tc := range []struct {
			name, body string
			length     int64
			auth       bool
			status     int
		}{
			{"positive", body, int64(len(body)), true, 200},
			{"unknown-length-bounded", body, -1, true, 200},
			{"declared-excess", body, 256<<10 + 1, true, 400},
			{"unknown-length-actual-excess", strings.Repeat("x", 256<<10+1), -1, true, 400},
			{"underdeclared-actual-excess", strings.Repeat("x", 256<<10+1), 1, true, 400},
			{"empty", "", -1, true, 400},
			{"duplicate", `{"spaceID":"s","spaceID":"forged"}`, 40, true, 400},
			{"unknown-field", `{"unknown":true}`, 16, true, 400},
			{"signed-out", body, int64(len(body)), false, 401},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				service := &assetRouteFixture{}
				handler := httpPostSharedProjectAsset(SharedProjectAssetRouteOptions{Service: service}, kind)
				r := httptest.NewRequest("POST", "/", strings.NewReader(tc.body))
				r.ContentLength = tc.length
				r.Header.Set("Content-Type", "application/json")
				if tc.auth {
					r.Header.Set("Authorization", "Bearer synthetic-verified-credential")
				}
				w := httptest.NewRecorder()
				before := tokenCalls
				handler(w, r)
				if w.Code != tc.status {
					t.Fatalf("got %d: %s", w.Code, w.Body)
				}
				if tc.status == 200 {
					if service.calls != 1 || service.actor != "real-verifier-actor" || tokenCalls != before+1 || r.ContentLength != tc.length {
						t.Fatal("real verifier or request length bypassed")
					}
				} else if service.calls != 0 {
					t.Fatal("invalid request reached mutation")
				}
			})
		}
	}
	// GET still has the actual no-content contract, even for valid credentials.
	f := &assetRouteFixture{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/?storage=firestore&spaceID=s&project=p&environment=demo&id=b", strings.NewReader(`{}`))
	r.Header.Set("Authorization", "Bearer synthetic-verified-credential")
	sharedAssetRead(SharedProjectAssetRouteOptions{Service: f}, "board", false, nil)(w, r)
	if w.Code != 400 || f.calls != 0 {
		t.Fatal("GET accepted a request body")
	}
}
