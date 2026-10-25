package api4datatug

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/strongo/aichat/ai"
)

type detectiveRouteRecorder struct {
	DetectiveRouteService
	actor     string
	run       facade4datatug.HostedQueryRunRequest
	calls     int
	aiRequest facade4datatug.HostedAIGenerate
	err       error
}

func TestHostedDetectiveHTTPErrorsAreTypedWithoutSourceDetails(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"invalid", facade4datatug.ErrDetectiveInvalid, http.StatusBadRequest, "invalid_detective_request"},
		{"not-authorized", facade4datatug.ErrDetectiveUnauthorized, http.StatusForbidden, "project_denied"},
		{"missing-execution", facade4datatug.ErrDetectiveSnapshot, http.StatusConflict, "execution_unavailable"},
		{"interrupted", facade4datatug.ErrDetectiveInterrupted, http.StatusConflict, "execution_interrupted"},
		{"conflict", detective.ErrConflict, http.StatusConflict, "conflict"},
		{"capacity", facade4datatug.ErrDetectiveCapacity, http.StatusConflict, "capacity"},
		{"canceled", context.Canceled, http.StatusRequestTimeout, "request_canceled"},
		{"unknown-source", errors.New("sensitive source URL must stay private"), http.StatusServiceUnavailable, "detective_unavailable"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			detectiveHTTPError(w, test.err)
			if w.Code != test.status || !strings.Contains(w.Body.String(), test.code) || strings.Contains(w.Body.String(), "sensitive source URL") {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestHostedDetectivePostRejectsOversizeAndNonJSONBeforeService(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	service := new(detectiveRouteRecorder)
	handler := httpPostHostedQueryRun(DetectiveRouteOptions{Service: service})
	for _, test := range []struct {
		name, contentType, body string
		status                  int
	}{
		{"wrong-content-type", "text/plain", `{}`, http.StatusUnsupportedMediaType},
		{"oversize", "application/json", strings.Repeat("a", detectiveBodyLimit+1), http.StatusRequestEntityTooLarge},
		{"trailing-json", "application/json", `{} {}`, http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/v0/datatug/queries/run_query", strings.NewReader(test.body))
			r.Header.Set("Content-Type", test.contentType)
			w := httptest.NewRecorder()
			handler(w, r)
			if w.Code != test.status || service.calls != 0 {
				t.Fatalf("status=%d service calls=%d body=%s", w.Code, service.calls, w.Body.String())
			}
		})
	}
	for _, handler := range []http.HandlerFunc{
		httpPostDetectiveAIReview(DetectiveRouteOptions{Service: service}),
		httpPostDetectiveDemoProject(DetectiveRouteOptions{Service: service}),
		httpPostDetectiveIncidentAction(DetectiveRouteOptions{Service: service}),
		httpPostDetectiveKnowledgeAction(DetectiveRouteOptions{Service: service}),
	} {
		r := httptest.NewRequest(http.MethodPost, "/v0/datatug/detective/review-or-demo", strings.NewReader(`{} {}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != http.StatusBadRequest || service.calls != 0 {
			t.Fatalf("invalid review/demo body reached service: status=%d calls=%d", w.Code, service.calls)
		}
	}
}

func TestHostedDetectiveMutationRoutesRequireServiceAndVerifiedActor(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), nil), nil
	}
	service := new(detectiveContractRecorder)
	provider := func(context.Context, *http.Request) (ai.LLMProvider, error) { return routeAIProvider{}, nil }
	routes := []struct {
		name string
		make func(DetectiveRouteOptions) http.HandlerFunc
	}{
		{"ai-generate", httpPostDetectiveAIGenerate},
		{"ai-review", httpPostDetectiveAIReview},
		{"ai-confirm", httpPostDetectiveAIConfirm},
		{"query-run", httpPostHostedQueryRun},
		{"incident-action", httpPostDetectiveIncidentAction},
		{"knowledge-action", httpPostDetectiveKnowledgeAction},
		{"action", httpPostDetectiveAction},
		{"demo", httpPostDetectiveDemoProject},
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			for _, test := range []struct {
				name    string
				options DetectiveRouteOptions
				want    int
			}{
				{"service-absent", DetectiveRouteOptions{AIProvider: provider}, http.StatusServiceUnavailable},
				{"actor-absent", DetectiveRouteOptions{Service: service, AIProvider: provider}, http.StatusForbidden},
			} {
				t.Run(test.name, func(t *testing.T) {
					r := httptest.NewRequest(http.MethodPost, "/v0/datatug/detective/"+route.name, strings.NewReader(`{}`))
					r.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					route.make(test.options)(w, r)
					if w.Code != test.want || service.operation != "" {
						t.Fatalf("status=%d service=%s body=%s", w.Code, service.operation, w.Body.String())
					}
				})
			}
		})
	}
}

func TestHostedDetectiveCaseHistoryRejectsMissingOrInvalidCursor(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	service := new(detectiveContractRecorder)
	handler := httpGetDetectiveCaseEvents(DetectiveRouteOptions{Service: service})
	for _, query := range []string{
		"storage=firestore&spaceID=space&project=demo&before=1",
		"storage=firestore&spaceID=space&project=demo&caseId=bad%2Fid",
		"storage=firestore&spaceID=space&project=demo&caseId=case-a&before=-1",
		"storage=firestore&spaceID=space&project=demo&caseId=case-a&before=not-a-number",
	} {
		r := httptest.NewRequest(http.MethodGet, "/v0/datatug/detective/case_events?"+query, nil)
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != http.StatusBadRequest || service.operation != "" {
			t.Fatalf("invalid Case history cursor reached service: status=%d operation=%s", w.Code, service.operation)
		}
	}
}

func TestHostedDetectiveReadAndPostStopAtAuthenticationBoundary(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	service := new(detectiveContractRecorder)
	stateURL := "/v0/datatug/detective/state?storage=firestore&spaceID=space&project=demo"
	getState := func(options DetectiveRouteOptions) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		httpGetDetectiveState(options)(w, httptest.NewRequest(http.MethodGet, stateURL, nil))
		return w
	}
	if w := getState(DetectiveRouteOptions{}); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing service: status=%d", w.Code)
	}
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		w.WriteHeader(http.StatusUnauthorized)
		return nil, errors.New("unverified token must stay private")
	}
	if w := getState(DetectiveRouteOptions{Service: service}); w.Code != http.StatusUnauthorized || service.operation != "" {
		t.Fatalf("unverified read: status=%d operation=%s", w.Code, service.operation)
	}
	post := httptest.NewRequest(http.MethodPost, "/v0/datatug/detective/action", strings.NewReader(`{}`))
	post.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	httpPostDetectiveAction(DetectiveRouteOptions{Service: service})(w, post)
	if w.Code != http.StatusUnauthorized || service.operation != "" {
		t.Fatalf("unverified mutation: status=%d operation=%s", w.Code, service.operation)
	}
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), nil), nil
	}
	if w := getState(DetectiveRouteOptions{Service: service}); w.Code != http.StatusForbidden || service.operation != "" {
		t.Fatalf("missing Firebase actor: status=%d operation=%s", w.Code, service.operation)
	}
}

func TestHostedDetectiveIncidentListRequiresExplicitCase(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	service := new(detectiveContractRecorder)
	r := httptest.NewRequest(http.MethodGet, "/v0/datatug/detective/incidents?storage=firestore&spaceID=space&project=demo", nil)
	w := httptest.NewRecorder()
	httpGetDetectiveIncidents(DetectiveRouteOptions{Service: service})(w, r)
	if w.Code != http.StatusBadRequest || service.operation != "" {
		t.Fatalf("unscoped Incident list: status=%d operation=%s", w.Code, service.operation)
	}
}

type routeAIProvider struct{}

func (routeAIProvider) Name() string { return "fixture" }
func (routeAIProvider) Stream(context.Context, ai.ChatRequest) iter.Seq2[ai.Event, error] {
	return func(func(ai.Event, error) bool) {}
}

func (s *detectiveRouteRecorder) AIGenerate(_ context.Context, actor string, request facade4datatug.HostedAIGenerate, provider ai.LLMProvider) (detectiveai.Response, error) {
	s.actor, s.aiRequest = actor, request
	s.calls++
	if provider == nil {
		return detectiveai.Response{}, facade4datatug.ErrDetectiveUnavailable
	}
	return detectiveai.Response{Text: "review"}, s.err
}

func (s *detectiveRouteRecorder) RunSavedQuery(_ context.Context, actor string, request facade4datatug.HostedQueryRunRequest) (facade4datatug.HostedQueryRunResponse, error) {
	s.actor, s.run = actor, request
	s.calls++
	return facade4datatug.HostedQueryRunResponse{Receipt: request.OperationID}, s.err
}

func TestHostedDetectiveRoutesKeepProviderAndServiceFailuresPrivate(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	service := new(detectiveRouteRecorder)
	request := func(path, body string, handler http.HandlerFunc) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	aiBody := `{"storage":"firestore","spaceID":"space","project":"demo","operationId":"ai-1","text":"invoice 7"}`
	providerDenied := httpPostDetectiveAIGenerate(DetectiveRouteOptions{Service: service, AIProvider: func(context.Context, *http.Request) (ai.LLMProvider, error) {
		return nil, errors.New("credential detail must stay private")
	}})
	if w := request("/v0/datatug/detective/ai_proposals", aiBody, providerDenied); w.Code != http.StatusForbidden || service.calls != 0 || strings.Contains(w.Body.String(), "credential detail") {
		t.Fatalf("provider authorization failure: status=%d calls=%d body=%s", w.Code, service.calls, w.Body.String())
	}
	service.err = errors.New("private model/source detail")
	availableProvider := httpPostDetectiveAIGenerate(DetectiveRouteOptions{Service: service, AIProvider: func(context.Context, *http.Request) (ai.LLMProvider, error) {
		return routeAIProvider{}, nil
	}})
	if w := request("/v0/datatug/detective/ai_proposals", aiBody, availableProvider); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "private model/source detail") {
		t.Fatalf("model failure leaked: status=%d body=%s", w.Code, w.Body.String())
	}
	queryBody := `{"storage":"firestore","spaceID":"space","project":"demo","operationId":"query-1","queryId":"hosted/customer","environment":"demo"}`
	if w := request("/v0/datatug/queries/run_query", queryBody, httpPostHostedQueryRun(DetectiveRouteOptions{Service: service})); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "private model/source detail") {
		t.Fatalf("query failure leaked: status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestHostedQueryRouteUsesVerifiedActorAndStrictBody(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	service := new(detectiveRouteRecorder)
	handler := httpPostHostedQueryRun(DetectiveRouteOptions{Service: service})
	call := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/v0/datatug/queries/run_query", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler(response, request)
		return response
	}
	valid := `{"storage":"firestore","spaceID":"space","project":"demo","operationId":"query-1","queryId":"hosted/customer","environment":"demo"}`
	if response := call(valid); response.Code != http.StatusOK || service.calls != 1 || service.actor != "verified-actor" || service.run.QueryID != "hosted/customer" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("valid hosted query route status=%d calls=%d actor=%s request=%+v", response.Code, service.calls, service.actor, service.run)
	}
	for _, body := range []string{
		strings.Replace(valid, `"environment":"demo"`, `"environment":"demo","securityContextId":"forged"`, 1),
		strings.Replace(valid, `"project":"demo"`, `"project":"demo","project":"other"`, 1),
	} {
		if response := call(body); response.Code != http.StatusBadRequest || service.calls != 1 {
			t.Fatalf("untrusted body status=%d calls=%d", response.Code, service.calls)
		}
	}
}

func TestHostedAIGenerationRouteUsesVerifiedActorAndStrictEnvelope(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	service := new(detectiveRouteRecorder)
	providerCalls := 0
	handler := httpPostDetectiveAIGenerate(DetectiveRouteOptions{Service: service, AIProvider: func(context.Context, *http.Request) (ai.LLMProvider, error) {
		providerCalls++
		return routeAIProvider{}, nil
	}})
	call := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/v0/datatug/detective/ai_proposals", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	valid := `{"storage":"firestore","spaceID":"space","project":"demo","operationId":"ai-1","text":"invoice 7"}`
	if w := call(valid); w.Code != http.StatusOK || service.actor != "verified-actor" || service.aiRequest.Text != "invoice 7" || service.calls != 1 || providerCalls != 1 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("AI route status=%d actor=%s calls=%d provider=%d", w.Code, service.actor, service.calls, providerCalls)
	}
	for _, body := range []string{
		strings.Replace(valid, `"text":"invoice 7"`, `"text":"invoice 7","actor":"attacker"`, 1),
		strings.Replace(valid, `"project":"demo"`, `"project":"demo","project":"other"`, 1),
	} {
		if w := call(body); w.Code != http.StatusBadRequest || service.calls != 1 || providerCalls != 1 {
			t.Fatalf("forged AI envelope status=%d calls=%d provider=%d", w.Code, service.calls, providerCalls)
		}
	}
}
