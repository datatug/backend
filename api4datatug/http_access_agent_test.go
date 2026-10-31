package api4datatug

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/julienschmidt/httprouter"
)

type agentResolveFunc func(context.Context, facade4datatug.AccessActor, facade4datatug.AccessConnectionScope) (dataaccess.Resolution, error)

func (f agentResolveFunc) ResolveAccess(c context.Context, a facade4datatug.AccessActor, s facade4datatug.AccessConnectionScope) (dataaccess.Resolution, error) {
	return f(c, a, s)
}

func agentHTTP(t *testing.T, router http.Handler, method, path, body string, change func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer verified")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-DataTug-Result-Nonce", strings.Repeat("a", 32))
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	return w
}
func agentRouter(options AccessControlRouteOptions) *httprouter.Router {
	r := httprouter.New()
	registerAccessControlRoutes(r.HandlerFunc, options)
	return r
}

const agentReadBody = `{"spaceID":"s","projectId":"p","connectionId":"catalog","collection":"customers","id":"42"}`
const agentResolveBody = `{"spaceID":"s","projectId":"p","connectionId":"catalog"}`

func TestAgentOptionalPortsDormantAndNoHumanFallback(t *testing.T) {
	var nilResolve agentResolveFunc
	var nilRead accessRecordReadFunc
	for _, typed := range []bool{false, true} {
		calls := 0
		s := new(accessRouteRecorder)
		o := accessRouteTestOptions(s)
		o.Verifier = accessVerifierFunc(func(context.Context, string, bool) (facade4datatug.AccessActor, error) {
			calls++
			return facade4datatug.AccessActor{}, nil
		})
		o.RecordReader = accessRecordReadFunc(func(context.Context, facade4datatug.AccessActor, facade4datatug.AccessRecordReadCommand, dataaccess.ResultRequest) (*dataaccess.Result, error) {
			t.Fatal("human reader fallback")
			return nil, nil
		})
		if typed {
			o.AgentBaselineResolver = nilResolve
			o.AgentRecordReader = nilRead
		}
		router := agentRouter(o)
		for _, path := range []string{"/v0/datatug/access/agent/read", "/v0/datatug/access/agent/resolve"} {
			w := agentHTTP(t, router, http.MethodPost, path, `{}`, nil)
			if w.Code != 503 || w.Header().Get("Cache-Control") != "no-store" || calls != 0 || s.calls != 0 {
				t.Fatalf("dormant path dispatched %s: %d verify=%d domain=%d", path, w.Code, calls, s.calls)
			}
		}
	}
}
func TestAgentRouterOnlyExactTwoActionsReachSelectedPorts(t *testing.T) {
	o := accessRouteTestOptions(new(accessRouteRecorder))
	o.Service = nil // Agent ports have no dependency on an ordinary User service.
	resolves, reads := 0, 0
	o.AgentBaselineResolver = agentResolveFunc(func(ctx context.Context, a facade4datatug.AccessActor, s facade4datatug.AccessConnectionScope) (dataaccess.Resolution, error) {
		resolves++
		d, _ := ctx.Deadline()
		if a.Subject.Kind != dataaccess.User || a.Subject.ID != "uid" || d.After(a.ValidUntil) || s.ConnectionID != "catalog" {
			t.Fatal("unverified resolver facts")
		}
		return dataaccess.Resolution{Subject: dataaccess.Subject{Realm: a.Subject.Realm, Kind: dataaccess.Agent, ID: a.Subject.ID}, Grants: []dataaccess.Grant{}}, nil
	})
	o.AgentRecordReader = accessRecordReadFunc(func(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessRecordReadCommand, q dataaccess.ResultRequest) (*dataaccess.Result, error) {
		reads++
		if a.Subject.Kind != dataaccess.User || c.ID != "42" {
			t.Fatal("unverified reader facts")
		}
		a.Subject.Kind = dataaccess.Agent
		return accessRetainedHTTPResult(t, ctx, a, q, nil), nil
	})
	router := agentRouter(o)
	w := agentHTTP(t, router, http.MethodPost, "/v0/datatug/access/agent/resolve", agentResolveBody, nil)
	var resolution dataaccess.Resolution
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &resolution) != nil || resolution.Subject.Kind != dataaccess.Agent || resolution.Grants == nil || len(resolution.Grants) != 0 {
		t.Fatalf("agent resolve response %d %s", w.Code, w.Body)
	}
	w = agentHTTP(t, router, http.MethodPost, "/v0/datatug/access/agent/read", agentReadBody, nil)
	envelope, e := dataaccess.DecodeResultEnvelope(w.Body.Bytes())
	if w.Code != 200 || e != nil || envelope.Lease.Subject.Kind != dataaccess.Agent || string(envelope.Payload) != `{"record":{"name":"controlled"}}` {
		t.Fatalf("agent result bypassed Core %d %s %v", w.Code, w.Body, e)
	}
	if resolves != 1 || reads != 1 {
		t.Fatal("wrong port calls", resolves, reads)
	}
	// The registered router must refuse unsupported methods/actions without even verifying a caller.
	verifies := 0
	o.Verifier = accessVerifierFunc(func(context.Context, string, bool) (facade4datatug.AccessActor, error) {
		verifies++
		return facade4datatug.AccessActor{}, nil
	})
	router = agentRouter(o)
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		for _, action := range []string{"requests", "approve", "refuse", "revoke", "protection", "raw", "activate", "sessions", "unknown"} {
			w = agentHTTP(t, router, method, "/v0/datatug/access/agent/"+action, agentReadBody, nil)
			if w.Code < 400 || verifies != 0 || resolves != 1 || reads != 1 {
				t.Fatalf("unknown agent action dispatched: %s %s %d", method, action, w.Code)
			}
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		for _, action := range []string{"read", "resolve"} {
			w = agentHTTP(t, router, method, "/v0/datatug/access/agent/"+action, agentReadBody, nil)
			if w.Code < 400 || verifies != 0 {
				t.Fatal("wrong method dispatched", method, action, w.Code)
			}
		}
	}
	w = agentHTTP(t, router, http.MethodPost, "/v0/datatug/access/agent/%72ead", agentReadBody, nil)
	if w.Code != http.StatusBadRequest || verifies != 0 || resolves != 1 || reads != 1 {
		t.Fatal("encoded agent alias dispatched", w.Code)
	}
	if _, e := executeAccessControl(o, httptest.NewRequest(http.MethodPost, "/", nil), facade4datatug.AccessActor{}, "agent-activate"); e != facade4datatug.ErrAccessControlDenied {
		t.Fatal("closed agent dispatcher fell through", e)
	}
}
func TestAgentRouterStrictInputsAndNilResults(t *testing.T) {
	o := accessRouteTestOptions(new(accessRouteRecorder))
	calls := 0
	o.AgentBaselineResolver = agentResolveFunc(func(context.Context, facade4datatug.AccessActor, facade4datatug.AccessConnectionScope) (dataaccess.Resolution, error) {
		calls++
		return dataaccess.Resolution{}, nil
	})
	o.AgentRecordReader = accessRecordReadFunc(func(context.Context, facade4datatug.AccessActor, facade4datatug.AccessRecordReadCommand, dataaccess.ResultRequest) (*dataaccess.Result, error) {
		calls++
		return nil, nil
	})
	router := agentRouter(o)
	for _, action := range []string{"resolve", "read"} {
		for _, body := range []string{`{"subject":{"kind":"user"}}`, `{"spaceID":"s","spaceID":"other"}`, `{} {}`, `{"mode":"user"}`} {
			w := agentHTTP(t, router, http.MethodPost, "/v0/datatug/access/agent/"+action, body, nil)
			if w.Code != 400 || calls != 0 {
				t.Fatalf("strict body accepted %s %d %s", action, w.Code, body)
			}
		}
		w := agentHTTP(t, router, http.MethodPost, "/v0/datatug/access/agent/"+action+"?mode=user", agentReadBody, nil)
		if w.Code != 400 || calls != 0 {
			t.Fatal("query authority accepted")
		}
	}
	for _, nonce := range []string{"", strings.Repeat("A", 32), strings.Repeat("g", 32)} {
		w := agentHTTP(t, router, http.MethodPost, "/v0/datatug/access/agent/read", agentReadBody, func(r *http.Request) { r.Header.Set("X-DataTug-Result-Nonce", nonce) })
		if w.Code != 400 || calls != 0 {
			t.Fatal("nonce accepted")
		}
	}
	w := agentHTTP(t, router, http.MethodPost, "/v0/datatug/access/agent/read", agentReadBody, nil)
	if w.Code != 503 || calls != 1 {
		t.Fatal("nil result escaped", w.Code, calls)
	}
	// Error plus retained handle uses the existing error cleanup branch.
	o.AgentRecordReader = accessRecordReadFunc(func(ctx context.Context, a facade4datatug.AccessActor, _ facade4datatug.AccessRecordReadCommand, q dataaccess.ResultRequest) (*dataaccess.Result, error) {
		a.Subject.Kind = dataaccess.Agent
		return accessRetainedHTTPResult(t, ctx, a, q, nil), facade4datatug.ErrAccessControlDenied
	})
	w = agentHTTP(t, agentRouter(o), http.MethodPost, "/v0/datatug/access/agent/read", agentReadBody, nil)
	if w.Code != 403 || strings.Contains(w.Body.String(), "controlled") {
		t.Fatal("partial result escaped")
	}
}

func TestAgentFinalReleaseRetainsCredentialContext(t *testing.T) {
	o := accessRouteTestOptions(new(accessRouteRecorder))
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	o.AgentRecordReader = accessRecordReadFunc(func(ctx context.Context, a facade4datatug.AccessActor, _ facade4datatug.AccessRecordReadCommand, q dataaccess.ResultRequest) (*dataaccess.Result, error) {
		d, _ := ctx.Deadline()
		if d.After(a.ValidUntil) || !d.Before(time.Now().Add(2*time.Hour)) {
			t.Fatal("credential context extended")
		}
		a.Subject.Kind = dataaccess.Agent
		v := accessRetainedHTTPResult(t, ctx, a, q, nil)
		cancel()
		return v, nil
	})
	request := httptest.NewRequest(http.MethodPost, "/v0/datatug/access/agent/read", strings.NewReader(agentReadBody)).WithContext(parent)
	request.Header.Set("Authorization", "Bearer verified")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-DataTug-Result-Nonce", strings.Repeat("a", 32))
	w := httptest.NewRecorder()
	agentRouter(o).ServeHTTP(w, request)
	if w.Code < 400 || strings.Contains(w.Body.String(), "controlled") {
		t.Fatal("cancelled agent payload escaped", w.Code)
	}
}
