package api4datatug

import (
	"context"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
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
	return detectiveai.Response{Text: "review"}, nil
}

func (s *detectiveRouteRecorder) RunSavedQuery(_ context.Context, actor string, request facade4datatug.HostedQueryRunRequest) (facade4datatug.HostedQueryRunResponse, error) {
	s.actor, s.run = actor, request
	s.calls++
	return facade4datatug.HostedQueryRunResponse{Receipt: request.OperationID}, nil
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
