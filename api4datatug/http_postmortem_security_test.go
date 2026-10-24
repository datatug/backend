package api4datatug

import (
	"context"
	"errors"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/strongo/aichat/ai"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityPostmortemHTTPStrictWriteEnvelopeNeverCallsProvider(t *testing.T) {
	setQueryActivityVerifier(t, func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(r.Context(), facade.NewUserContext("actor")), nil
	})
	calls := 0
	options := PostmortemRouteOptions{Service: &facade4datatug.PostmortemService{}, AIProvider: func(context.Context, *http.Request) (ai.LLMProvider, error) {
		calls++
		return nil, errors.New("private-provider-details")
	}}
	for _, mode := range []string{"generate", "actions"} {
		for _, tc := range []struct {
			name, uri, body, content string
			status                   int
		}{
			{"query-smuggling", "/?actorId=forged", `{}`, "application/json", 400},
			{"wrong-content-type", "/", `{}`, "text/plain", 415},
			{"extra-json", "/", `{} {}`, "application/json", 400},
			{"duplicate-field", "/", `{"operationId":"a","operationId":"b"}`, "application/json", 400},
			{"forged-actor", "/", `{"actorId":"forged"}`, "application/json", 400},
			{"unknown-field", "/", `{"executeTools":true}`, "application/json", 400},
			{"oversize", "/", strings.Repeat("x", detectiveBodyLimit+1), "application/json", 413},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				r := httptest.NewRequest(http.MethodPost, tc.uri, strings.NewReader(tc.body))
				r.Header.Set("Content-Type", tc.content)
				w := httptest.NewRecorder()
				postmortemHandler(options, mode)(w, r)
				if w.Code != tc.status || calls != 0 {
					t.Fatalf("status=%d provider=%d body=%s", w.Code, calls, w.Body.String())
				}
			})
		}
	}
}
func TestSecurityPostmortemHTTPMissingPrincipalAndProviderFailure(t *testing.T) {
	setQueryActivityVerifier(t, func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(r.Context(), nil), nil
	})
	calls := 0
	options := PostmortemRouteOptions{Service: &facade4datatug.PostmortemService{}, AIProvider: func(context.Context, *http.Request) (ai.LLMProvider, error) {
		calls++
		return nil, errors.New("sensitive-provider-token")
	}}
	request := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	w := httptest.NewRecorder()
	postmortemHandler(options, "generate")(w, request())
	if w.Code != 403 || calls != 0 {
		t.Fatalf("missing principal status=%d calls=%d", w.Code, calls)
	}
	setQueryActivityVerifier(t, func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(r.Context(), facade.NewUserContext("actor")), nil
	})
	w = httptest.NewRecorder()
	postmortemHandler(options, "generate")(w, request())
	if w.Code != 503 || calls != 1 || strings.Contains(w.Body.String(), "sensitive-provider-token") {
		t.Fatalf("provider error leaked status=%d calls=%d body=%s", w.Code, calls, w.Body.String())
	}
	options.AIProvider = nil
	w = httptest.NewRecorder()
	postmortemHandler(options, "generate")(w, request())
	if w.Code != 503 {
		t.Fatalf("missing provider status=%d", w.Code)
	}
}
func TestSecurityPostmortemPublicHTTPRejectsTokenReflection(t *testing.T) {
	options := PostmortemRouteOptions{Service: &facade4datatug.PostmortemService{}}
	for _, header := range []string{"", "Basic private-token", "Bearer private-token"} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", header)
		w := httptest.NewRecorder()
		postmortemHandler(options, "shared")(w, r)
		if w.Code != 404 || strings.Contains(w.Body.String(), "private-token") {
			t.Fatalf("public failure leaked status=%d body=%s", w.Code, w.Body.String())
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Fatal("share privacy headers absent")
		}
	}
}
