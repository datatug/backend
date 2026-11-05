package api4datatug

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/stretchr/testify/require"
)

// agentServiceRecorder records which agent-surface method a route reached and
// with which verified actor and decoded command.
type agentServiceRecorder struct {
	method  string
	actor   facade4datatug.AccessActor
	command any
	err     error
}

func (r *agentServiceRecorder) record(method string, actor facade4datatug.AccessActor, command any) {
	r.method, r.actor, r.command = method, actor, command
}

func (r *agentServiceRecorder) RegisterAccessAgent(_ context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessAgentCommand) (facade4datatug.AccessAgentView, error) {
	r.record("register", a, c)
	return facade4datatug.AccessAgentView{ID: "agent-1"}, r.err
}
func (r *agentServiceRecorder) ListAccessAgents(_ context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessProjectScope) (facade4datatug.AccessAgentList, error) {
	r.record("list", a, c)
	return facade4datatug.AccessAgentList{}, r.err
}
func (r *agentServiceRecorder) DisableAccessAgent(_ context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessAgentStateCommand) (facade4datatug.AccessAgentView, error) {
	r.record("disable", a, c)
	return facade4datatug.AccessAgentView{}, r.err
}
func (r *agentServiceRecorder) RequestAgentAccess(_ context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessRequestCommand) (facade4datatug.AccessGrantView, error) {
	r.record("request", a, c)
	return facade4datatug.AccessGrantView{}, r.err
}
func (r *agentServiceRecorder) ListAgentRequests(_ context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessConnectionScope) (facade4datatug.AccessGrantList, error) {
	r.record("inbox", a, c)
	return facade4datatug.AccessGrantList{}, r.err
}
func (r *agentServiceRecorder) ForwardAccess(_ context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessForwardCommand) (facade4datatug.AccessGrantView, error) {
	r.record("forward", a, c)
	return facade4datatug.AccessGrantView{}, r.err
}

func (r *agentServiceRecorder) StartAgentSession(_ context.Context, a facade4datatug.AccessActor, c facade4datatug.AgentSessionStartCommand) (facade4datatug.AgentSessionView, error) {
	r.record("session-start", a, c)
	return facade4datatug.AgentSessionView{}, r.err
}
func (r *agentServiceRecorder) RefreshAgentSession(_ context.Context, a facade4datatug.AccessActor, c facade4datatug.AgentSessionCommand) (facade4datatug.AgentSessionCredentialView, error) {
	r.record("session-refresh", a, c)
	return facade4datatug.AgentSessionCredentialView{}, r.err
}
func (r *agentServiceRecorder) EndAgentSession(_ context.Context, a facade4datatug.AccessActor, c facade4datatug.AgentSessionCommand) (facade4datatug.AgentSessionEndView, error) {
	r.record("session-end", a, c)
	return facade4datatug.AgentSessionEndView{}, r.err
}

// Perimeter D29: agent session routes carry the session credential header to
// the service; no other route accepts it.
func TestAgentSessionRoutes(t *testing.T) {
	recorder := &agentServiceRecorder{}
	o := accessRouteTestOptions(new(accessRouteRecorder))
	o.AgentService = recorder
	credential := func(r *http.Request) {
		r.Header.Set(agentHeader, "ag-1")
		r.Header.Set(agentSessionHeader, "as-1.secret")
	}
	require.Equal(t, http.StatusOK, agentRouteCall(t, o, http.MethodPost, "agent-session-start", "/v0/datatug/access/agent/sessions",
		`{"spaceID":"s","projectId":"p","harness":"claude-code","harnessSessionId":"h-1"}`, func(r *http.Request) { r.Header.Set(agentHeader, "ag-1") }))
	require.Equal(t, "session-start", recorder.method)
	require.Equal(t, "h-1", recorder.command.(facade4datatug.AgentSessionStartCommand).HarnessSessionID)
	require.Equal(t, http.StatusOK, agentRouteCall(t, o, http.MethodPost, "agent-session-refresh", "/v0/datatug/access/agent/sessions/as-1/refresh", `{"spaceID":"s","projectId":"p"}`, credential))
	require.Equal(t, "session-refresh", recorder.method)
	require.Equal(t, "as-1", recorder.command.(facade4datatug.AgentSessionCommand).SessionID)
	require.Equal(t, "as-1.secret", recorder.actor.AgentSessionCredential)
	require.Equal(t, http.StatusOK, agentRouteCall(t, o, http.MethodPost, "agent-session-end", "/v0/datatug/access/agent/sessions/as-1/end", `{"spaceID":"s","projectId":"p","reason":"harness-ended"}`, credential))
	require.Equal(t, "harness-ended", recorder.command.(facade4datatug.AgentSessionCommand).Reason)
	// The credential travels on agent data and request routes too.
	require.Equal(t, http.StatusOK, agentRouteCall(t, o, http.MethodPost, "agent-request", "/v0/datatug/access/agent/requests", agentRequestBody, credential))
	require.Equal(t, "as-1.secret", recorder.actor.AgentSessionCredential)

	recorder.method = ""
	for name, c := range map[string]struct {
		action, path, body string
		change             func(*http.Request)
	}{
		"credential on a person's route": {"agents-register", "/v0/datatug/access/agents", `{"spaceID":"s","projectId":"p","name":"x"}`, func(r *http.Request) { r.Header.Set(agentSessionHeader, "as-1.x") }},
		"two credentials":                {"agent-request", "/v0/datatug/access/agent/requests", agentRequestBody, func(r *http.Request) { r.Header.Add(agentSessionHeader, "a"); r.Header.Add(agentSessionHeader, "b") }},
		"empty credential":               {"agent-request", "/v0/datatug/access/agent/requests", agentRequestBody, func(r *http.Request) { r.Header["X-Datatug-Agent-Session"] = []string{""} }},
		"refresh with a body field":      {"agent-session-refresh", "/v0/datatug/access/agent/sessions/as-1/refresh", `{"spaceID":"s","projectId":"p","reason":"user"}`, nil},
		"end on another suffix":          {"agent-session-end", "/v0/datatug/access/agent/sessions/as-1/refresh", `{"spaceID":"s","projectId":"p"}`, nil},
		"start with unknown field":       {"agent-session-start", "/v0/datatug/access/agent/sessions", `{"spaceID":"s","projectId":"p","x":1}`, nil},
		"once is not offered":            {"agent-request", "/v0/datatug/access/agent/requests", strings.Replace(agentRequestBody, `"reason"`, `"lifetime":"once","reason"`, 1), nil},
		"always is not offered":          {"agent-request", "/v0/datatug/access/agent/requests", strings.Replace(agentRequestBody, `"reason"`, `"lifetime":"always","reason"`, 1), nil},
	} {
		require.Equal(t, http.StatusBadRequest, agentRouteCall(t, o, http.MethodPost, c.action, c.path, c.body, c.change), name)
		require.Empty(t, recorder.method, name)
	}
	w := accessTestHTTP(t, o, "agent-request", "/v0/datatug/access/agent/requests", strings.Replace(agentRequestBody, `"reason"`, `"lifetime":"always","reason"`, 1), func(r *http.Request) { r.Method = http.MethodPost })
	require.Contains(t, w.Body.String(), "LIFETIME_NOT_OFFERED")
	// An empty lifetime means the default; it is not a refusal.
	require.Equal(t, http.StatusOK, agentRouteCall(t, o, http.MethodPost, "agent-request", "/v0/datatug/access/agent/requests", strings.Replace(agentRequestBody, `"reason"`, `"lifetime":"","reason"`, 1), nil))
	// A deadline or session lifetime passes through to the service.
	require.Equal(t, http.StatusOK, agentRouteCall(t, o, http.MethodPost, "agent-request", "/v0/datatug/access/agent/requests", strings.Replace(agentRequestBody, `"reason"`, `"lifetime":"session","reason"`, 1), nil))
	require.Equal(t, dataaccess.LifetimeSession, recorder.command.(facade4datatug.AccessRequestCommand).Request.Lifetime)
}

const agentRequestBody = `{"spaceID":"s","projectId":"p","request":{"permissions":["data.read"],"scope":{"connection":"c","requires":[]},"reason":"Agent investigates","expiresAt":"2030-01-01T00:00:00Z"}}`

func agentRouteCall(t *testing.T, o AccessControlRouteOptions, method, action, path, body string, change func(*http.Request)) int {
	t.Helper()
	w := accessTestHTTP(t, o, action, path, body, func(r *http.Request) {
		r.Method = method
		if change != nil {
			change(r)
		}
	})
	return w.Code
}

func TestAgentRoutesReachTheAgentService(t *testing.T) {
	recorder := &agentServiceRecorder{}
	o := accessRouteTestOptions(new(accessRouteRecorder))
	o.AgentService = recorder
	withAgent := func(r *http.Request) { r.Header.Set(agentHeader, "agent-1") }
	cases := []struct {
		method, action, path, body, want string
		change                           func(*http.Request)
	}{
		{http.MethodPost, "agents-register", "/v0/datatug/access/agents", `{"spaceID":"s","projectId":"p","name":"helper"}`, "register", nil},
		{http.MethodGet, "agents-list", "/v0/datatug/access/agents?spaceID=s&projectId=p", "", "list", nil},
		{http.MethodPost, "agents-disable", "/v0/datatug/access/agents/agent-1/disable", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, "disable", nil},
		{http.MethodGet, "agents-inbox", "/v0/datatug/access/agent-requests?spaceID=s&projectId=p&connectionId=c", "", "inbox", nil},
		{http.MethodPost, "forward", "/v0/datatug/access/grants/g1/forward", `{"spaceID":"s","projectId":"p","expectedRevision":1,"note":"please"}`, "forward", nil},
		{http.MethodPost, "agent-request", "/v0/datatug/access/agent/requests", agentRequestBody, "request", withAgent},
		{http.MethodPost, "agent-request", "/v0/datatug/access/agent/requests", agentRequestBody, "request", nil},
	}
	for _, c := range cases {
		recorder.method = ""
		require.Equal(t, http.StatusOK, agentRouteCall(t, o, c.method, c.action, c.path, c.body, c.change), c.action)
		require.Equal(t, c.want, recorder.method)
		require.Equal(t, dataaccess.User, recorder.actor.Subject.Kind)
	}
	require.Equal(t, "", recorder.actor.AgentID)
	agentRouteCall(t, o, http.MethodPost, "agent-request", "/v0/datatug/access/agent/requests", agentRequestBody, withAgent)
	require.Equal(t, "agent-1", recorder.actor.AgentID)
	require.Equal(t, "g1", func() string {
		agentRouteCall(t, o, http.MethodPost, "forward", "/v0/datatug/access/grants/g1/forward", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, nil)
		return recorder.command.(facade4datatug.AccessForwardCommand).GrantID
	}())
	recorder.err = facade4datatug.ErrAccessControlDenied
	require.Equal(t, http.StatusForbidden, agentRouteCall(t, o, http.MethodPost, "agents-register", "/v0/datatug/access/agents", `{"spaceID":"s","projectId":"p","name":"helper"}`, nil))
}

func TestAgentRoutesRefuseBadInputsBeforeTheService(t *testing.T) {
	recorder := &agentServiceRecorder{}
	o := accessRouteTestOptions(new(accessRouteRecorder))
	o.AgentService = recorder
	twoAgents := func(r *http.Request) { r.Header.Add(agentHeader, "a"); r.Header.Add(agentHeader, "b") }
	badAgent := func(r *http.Request) { r.Header.Set(agentHeader, "bad id") }
	agentOnHuman := func(r *http.Request) { r.Header.Set(agentHeader, "a") }
	rawPath := func(r *http.Request) { r.URL.RawPath = "/v0/datatug/access/grants/g%2F1/forward" }
	cases := []struct {
		method, action, path, body string
		change                     func(*http.Request)
	}{
		{http.MethodPost, "agent-request", "/v0/datatug/access/agent/requests", agentRequestBody, twoAgents},
		{http.MethodPost, "agent-request", "/v0/datatug/access/agent/requests", agentRequestBody, badAgent},
		{http.MethodPost, "agents-register", "/v0/datatug/access/agents", `{"spaceID":"s","projectId":"p","name":"helper"}`, agentOnHuman},
		{http.MethodPost, "agent-request", "/v0/datatug/access/agent/requests", `{"spaceID":"s","projectId":"p","request":{}}`, nil},
		{http.MethodPost, "agent-request", "/v0/datatug/access/agent/requests", `{"spaceID":"s"`, nil},
		{http.MethodPost, "agents-register", "/v0/datatug/access/agents", `{"unknown":1}`, nil},
		{http.MethodGet, "agents-list", "/v0/datatug/access/agents?spaceID=s", "", nil},
		{http.MethodGet, "agents-inbox", "/v0/datatug/access/agent-requests?spaceID=s&projectId=p", "", nil},
		{http.MethodPost, "agents-disable", "/v0/datatug/access/agents/bad%20id/disable", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, nil},
		{http.MethodPost, "agents-disable", "/v0/datatug/access/agents/a1/disable", `{"x":1}`, nil},
		{http.MethodPost, "forward", "/v0/datatug/access/grants/g1/forward", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, rawPath},
		{http.MethodPost, "forward", "/v0/datatug/access/grants/g1/other", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, nil},
	}
	for _, c := range cases {
		recorder.method = ""
		require.Equal(t, http.StatusBadRequest, agentRouteCall(t, o, c.method, c.action, c.path, c.body, c.change), c.path)
		require.Empty(t, recorder.method, c.path)
	}
	// A request decoded as a Core denial keeps its code.
	code := agentRouteCall(t, o, http.MethodPost, "agent-request", "/v0/datatug/access/agent/requests",
		`{"spaceID":"s","projectId":"p","request":{"permissions":["data.write"],"scope":{"connection":"c","requires":[]},"reason":"x","expiresAt":"2030-01-01T00:00:00Z"}}`, nil)
	require.Equal(t, http.StatusBadRequest, code)
	require.Empty(t, recorder.method)
	// Without the optional service, the routes stay dormant.
	o.AgentService = nil
	require.Equal(t, http.StatusServiceUnavailable, agentRouteCall(t, o, http.MethodPost, "agents-register", "/v0/datatug/access/agents", `{"spaceID":"s","projectId":"p","name":"helper"}`, nil))
}

// The web review aliases reach exactly their ordinary action, verified as
// decision routes, so a controlled host admits a fresh web sign-in there.
func TestAgentDecisionAliasesServeTheirOrdinaryAction(t *testing.T) {
	recorder := &agentServiceRecorder{}
	o := accessRouteTestOptions(new(accessRouteRecorder))
	o.AgentService = recorder
	cases := []struct {
		method, action, path, body, want string
	}{
		{http.MethodPost, "decision-agents-register", "/v0/datatug/access/decision/agents", `{"spaceID":"s","projectId":"p","name":"helper"}`, "register"},
		{http.MethodGet, "decision-agents-list", "/v0/datatug/access/decision/agents?spaceID=s&projectId=p", "", "list"},
		{http.MethodPost, "decision-agents-disable", "/v0/datatug/access/decision/agents/agent-1/disable", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, "disable"},
		{http.MethodGet, "decision-agents-inbox", "/v0/datatug/access/decision/agent-requests?spaceID=s&projectId=p&connectionId=c", "", "inbox"},
		{http.MethodPost, "decision-forward", "/v0/datatug/access/decision/grants/g1/forward", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, "forward"},
	}
	for _, c := range cases {
		recorder.method = ""
		require.Equal(t, http.StatusOK, agentRouteCall(t, o, c.method, c.action, c.path, c.body, nil), c.action)
		require.Equal(t, c.want, recorder.method, c.action)
		require.NotNil(t, recorder.actor.Decision, c.action)
	}
	agentRouteCall(t, o, http.MethodPost, "decision-agents-disable", "/v0/datatug/access/decision/agents/agent-1/disable", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, nil)
	require.Equal(t, "agent-1", recorder.command.(facade4datatug.AccessAgentStateCommand).AgentID)
	agentRouteCall(t, o, http.MethodPost, "decision-forward", "/v0/datatug/access/decision/grants/g1/forward", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, nil)
	require.Equal(t, "g1", recorder.command.(facade4datatug.AccessForwardCommand).GrantID)
	// The ordinary routes stay non-decision routes.
	agentRouteCall(t, o, http.MethodGet, "agents-list", "/v0/datatug/access/agents?spaceID=s&projectId=p", "", nil)
	require.Nil(t, recorder.actor.Decision)

	// An alias only accepts its own path family, and never an agent selector.
	for name, c := range map[string]struct {
		action, path, body string
		change             func(*http.Request)
	}{
		"forward on the ordinary path": {"decision-forward", "/v0/datatug/access/grants/g1/forward", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, nil},
		"disable on the ordinary path": {"decision-agents-disable", "/v0/datatug/access/agents/a1/disable", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, nil},
		"escaped path":                 {"decision-forward", "/v0/datatug/access/decision/grants/g1/forward", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, func(r *http.Request) { r.URL.RawPath = "/v0/datatug/access/decision/grants/g%2F1/forward" }},
		"agent selector":               {"decision-agents-register", "/v0/datatug/access/decision/agents", `{"spaceID":"s","projectId":"p","name":"x"}`, func(r *http.Request) { r.Header.Set(agentHeader, "a") }},
	} {
		recorder.method = ""
		require.Equal(t, http.StatusBadRequest, agentRouteCall(t, o, http.MethodPost, c.action, c.path, c.body, c.change), name)
		require.Empty(t, recorder.method, name)
	}
	// A session credential never rides on an alias either.
	require.Equal(t, http.StatusBadRequest, agentRouteCall(t, o, http.MethodGet, "decision-agents-list", "/v0/datatug/access/decision/agents?spaceID=s&projectId=p", "", func(r *http.Request) { r.Header.Set(agentSessionHeader, "as-1.x") }))
	// An action without its own case fails closed instead of reaching another one.
	recorder.method = ""
	_, err := executeAccessAgentUser(recorder, httptest.NewRequest(http.MethodPost, "/v0/datatug/access/agents/a1/enable", nil), facade4datatug.AccessActor{}, "agents-enable", "/v0/datatug/access/")
	require.ErrorIs(t, err, facade4datatug.ErrAccessControlInvalid)
	require.Empty(t, recorder.method)
	require.False(t, isDecisionAgentAlias("decision-agents-enable"))
	o.AgentService = nil
	require.Equal(t, http.StatusServiceUnavailable, agentRouteCall(t, o, http.MethodPost, "decision-forward", "/v0/datatug/access/decision/grants/g1/forward", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, nil))
}
