package api4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"reflect"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

type AccessActorVerifier interface {
	// decision requires fresh independent proof. For ordinary reads a host may
	// return that proof when available, but a delegated credential never has it.
	VerifyAccessActor(context.Context, string, bool) (facade4datatug.AccessActor, error)
}

type AccessControlRouteService interface {
	ReadAccessProtection(context.Context, facade4datatug.AccessActor, facade4datatug.AccessConnectionScope) (facade4datatug.AccessProtectionView, error)
	SetAccessProtection(context.Context, facade4datatug.AccessActor, facade4datatug.AccessProtectionCommand) (facade4datatug.AccessProtectionView, error)
	RequestAccess(context.Context, facade4datatug.AccessActor, facade4datatug.AccessRequestCommand) (facade4datatug.AccessGrantView, error)
	ListAccessRequests(context.Context, facade4datatug.AccessActor, facade4datatug.AccessConnectionScope) (facade4datatug.AccessGrantList, error)
	DecideAccess(context.Context, facade4datatug.AccessActor, facade4datatug.AccessDecisionCommand, dataaccess.GrantState) (facade4datatug.AccessGrantView, error)
	ResolveAccess(context.Context, facade4datatug.AccessActor, facade4datatug.AccessConnectionScope) (dataaccess.Resolution, error)
}

// AccessAgentRouteService is the optional Perimeter agent surface (D23, D25,
// D27): the agent registry, the agent's self-request, its user's inbox and
// forwarding. A missing service leaves these routes dormant.
type AccessAgentRouteService interface {
	RegisterAccessAgent(context.Context, facade4datatug.AccessActor, facade4datatug.AccessAgentCommand) (facade4datatug.AccessAgentView, error)
	ListAccessAgents(context.Context, facade4datatug.AccessActor, facade4datatug.AccessProjectScope) (facade4datatug.AccessAgentList, error)
	DisableAccessAgent(context.Context, facade4datatug.AccessActor, facade4datatug.AccessAgentStateCommand) (facade4datatug.AccessAgentView, error)
	RequestAgentAccess(context.Context, facade4datatug.AccessActor, facade4datatug.AccessRequestCommand) (facade4datatug.AccessGrantView, error)
	ListAgentRequests(context.Context, facade4datatug.AccessActor, facade4datatug.AccessConnectionScope) (facade4datatug.AccessGrantList, error)
	ForwardAccess(context.Context, facade4datatug.AccessActor, facade4datatug.AccessForwardCommand) (facade4datatug.AccessGrantView, error)
	StartAgentSession(context.Context, facade4datatug.AccessActor, facade4datatug.AgentSessionStartCommand) (facade4datatug.AgentSessionView, error)
	RefreshAgentSession(context.Context, facade4datatug.AccessActor, facade4datatug.AgentSessionCommand) (facade4datatug.AgentSessionCredentialView, error)
	EndAgentSession(context.Context, facade4datatug.AccessActor, facade4datatug.AgentSessionCommand) (facade4datatug.AgentSessionEndView, error)
}

// agentHeader selects a registered agent on agent routes; absent means the
// agent acts for the verified person.
const agentHeader = "X-DataTug-Agent"

// agentSessionHeader carries the agent session credential (Perimeter D29) on
// agent routes; the server authorizes against it, never a harness session ID.
const agentSessionHeader = "X-DataTug-Agent-Session"

type AccessDecisionActivationService interface {
	ReadAccessDecisionActivation(context.Context, facade4datatug.AccessActor, string) (facade4datatug.AccessDecisionActivationView, error)
	SetAccessDecisionActivation(context.Context, facade4datatug.AccessActor, facade4datatug.AccessDecisionActivationCommand) (facade4datatug.AccessDecisionActivationView, error)
}

type AccessControlRouteOptions struct {
	Activation   AccessDecisionActivationService
	Service      AccessControlRouteService
	Verifier     AccessActorVerifier
	RecordReader AccessRecordReaderPort
	// Table ports are an independent opt-in profile; nil never falls back to a
	// point reader, ordinary User authority or an ungoverned query route.
	TableReader AccessTableReaderPort
	// Agent ports are optional trusted composition. Missing ports remain dormant;
	// they never fall back to the ordinary User service or reader.
	AgentBaselineResolver AccessAgentBaselineResolverPort
	AgentRecordReader     AccessRecordReaderPort
	AgentTableReader      AccessTableReaderPort
	AgentService          AccessAgentRouteService
}

// AccessAgentBaselineResolverPort returns only fresh, reduced Agent authority.
// The authenticated User actor is retained for control-plane membership checks.
type AccessAgentBaselineResolverPort interface {
	ResolveAccess(context.Context, facade4datatug.AccessActor, facade4datatug.AccessConnectionScope) (dataaccess.Resolution, error)
}

// AccessRecordReaderPort binds an actual source and applies Core authority
// before touching its data adapter. The HTTP layer never evaluates permissions.
type AccessRecordReaderPort interface {
	ReadAccessRecord(context.Context, facade4datatug.AccessActor, facade4datatug.AccessRecordReadCommand, dataaccess.ResultRequest) (*dataaccess.Result, error)
}

// AccessTableReaderPort pins the actual native source and invokes Core's
// ReadTableResult. The host, not this HTTP layer, supplies source facts and
// applies fresh User authority or the fixed Agent baseline without human grants.
type AccessTableReaderPort interface {
	ReadAccessTable(context.Context, facade4datatug.AccessActor, facade4datatug.AccessTableReadCommand, dataaccess.ResultRequest) (*dataaccess.Result, error)
}

func registerAccessControlRoutes(handle func(string, string, http.HandlerFunc), options AccessControlRouteOptions) {
	for _, operation := range []struct{ method, path, action string }{
		{http.MethodGet, "/v0/datatug/access/decision/activation", "decision-activation-read"},
		{http.MethodPost, "/v0/datatug/access/decision/activation", "decision-activation-set"},
		{http.MethodGet, "/v0/datatug/access/protection", "read-protection"},
		{http.MethodPost, "/v0/datatug/access/protection", "protection"},
		{http.MethodGet, "/v0/datatug/access/requests", "list"},
		{http.MethodGet, "/v0/datatug/access/decision/protection", "decision-read-protection"},
		{http.MethodGet, "/v0/datatug/access/decision/requests", "decision-list"},
		{http.MethodPost, "/v0/datatug/access/requests", "request"},
		{http.MethodPost, "/v0/datatug/access/resolve", "resolve"},
		{http.MethodPost, "/v0/datatug/access/read", "read"},
		{http.MethodPost, "/v0/datatug/access/agent/resolve", "agent-resolve"},
		{http.MethodPost, "/v0/datatug/access/agent/read", "agent-read"},
		{http.MethodPost, "/v0/datatug/access/table/read", "table-read"},
		{http.MethodPost, "/v0/datatug/access/agent/table/read", "agent-table-read"},
		{http.MethodPost, "/v0/datatug/access/grants/:id/approve", "approve"},
		{http.MethodPost, "/v0/datatug/access/grants/:id/refuse", "refuse"},
		{http.MethodPost, "/v0/datatug/access/grants/:id/revoke", "revoke"},
		{http.MethodPost, "/v0/datatug/access/decision/grants/:id/revoke", "decision-revoke"},
		{http.MethodPost, "/v0/datatug/access/grants/:id/forward", "forward"},
		{http.MethodGet, "/v0/datatug/access/agents", "agents-list"},
		{http.MethodPost, "/v0/datatug/access/agents", "agents-register"},
		{http.MethodPost, "/v0/datatug/access/agents/:id/disable", "agents-disable"},
		{http.MethodGet, "/v0/datatug/access/agent-requests", "agents-inbox"},
		{http.MethodPost, "/v0/datatug/access/agent/requests", "agent-request"},
		{http.MethodPost, "/v0/datatug/access/agent/sessions", "agent-session-start"},
		{http.MethodPost, "/v0/datatug/access/agent/sessions/:id/refresh", "agent-session-refresh"},
		{http.MethodPost, "/v0/datatug/access/agent/sessions/:id/end", "agent-session-end"},
		// Web review aliases: the person's agent registry, inbox and forwarding
		// from a fresh web sign-in, which a controlled host admits only on
		// decision routes. Each serves exactly its ordinary action.
		{http.MethodGet, "/v0/datatug/access/decision/agents", "decision-agents-list"},
		{http.MethodPost, "/v0/datatug/access/decision/agents", "decision-agents-register"},
		{http.MethodPost, "/v0/datatug/access/decision/agents/:id/disable", "decision-agents-disable"},
		{http.MethodGet, "/v0/datatug/access/decision/agent-requests", "decision-agents-inbox"},
		{http.MethodPost, "/v0/datatug/access/decision/grants/:id/forward", "decision-forward"},
	} {
		handle(operation.method, operation.path, accessControlHandler(options, operation.action))
	}
}

func accessRouteAbsent(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

func accessControlHandler(options AccessControlRouteOptions, action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if (strings.HasPrefix(action, "agent-") || strings.HasPrefix(action, "decision-") || action == "table-read") && r.URL.RawPath != "" {
			accessControlError(w, facade4datatug.ErrAccessControlInvalid)
			return
		}
		unavailable := accessRouteAbsent(options.Verifier)
		switch action {
		case "decision-activation-read", "decision-activation-set":
			unavailable = unavailable || accessRouteAbsent(options.Activation)
		case "table-read":
			unavailable = unavailable || accessRouteAbsent(options.TableReader)
		case "agent-table-read":
			unavailable = unavailable || accessRouteAbsent(options.AgentTableReader)
		case "agent-read":
			unavailable = unavailable || accessRouteAbsent(options.AgentRecordReader)
		case "agent-resolve":
			unavailable = unavailable || accessRouteAbsent(options.AgentBaselineResolver)
		case "agent-request", "forward", "agents-list", "agents-register", "agents-disable", "agents-inbox",
			"agent-session-start", "agent-session-refresh", "agent-session-end",
			"decision-forward", "decision-agents-list", "decision-agents-register", "decision-agents-disable", "decision-agents-inbox":
			unavailable = unavailable || accessRouteAbsent(options.AgentService)
		default:
			unavailable = unavailable || accessRouteAbsent(options.Service) || action == "read" && accessRouteAbsent(options.RecordReader)
		}
		if unavailable {
			accessControlError(w, facade4datatug.ErrAccessControlUnavailable)
			return
		}
		if len(r.Header.Values("Authorization")) != 1 {
			sharedProjectError(w, http.StatusUnauthorized, "UNAUTHENTICATED")
			return
		}
		bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || strings.TrimSpace(bearer) == "" {
			sharedProjectError(w, http.StatusUnauthorized, "UNAUTHENTICATED")
			return
		}
		decision := action == "protection" || action == "approve" || action == "refuse" ||
			action == "decision-read-protection" || action == "decision-list" || action == "decision-revoke" || action == "decision-activation-read" || action == "decision-activation-set" ||
			isDecisionAgentAlias(action)
		actor, err := options.Verifier.VerifyAccessActor(r.Context(), strings.TrimSpace(bearer), decision)
		if err != nil {
			accessControlError(w, err)
			return
		}
		if actor.AgentID, err = accessAgentSelector(r, action); err != nil {
			accessControlError(w, err)
			return
		}
		if actor.AgentSessionCredential, err = accessAgentSessionCredential(r, action); err != nil {
			accessControlError(w, err)
			return
		}
		deadline := actor.ValidUntil
		if decision && actor.Decision != nil && actor.Decision.ValidUntil.Before(deadline) {
			deadline = actor.Decision.ValidUntil
		}
		ctx, cancel := context.WithDeadline(r.Context(), deadline)
		defer cancel()
		if action == "table-read" || action == "agent-table-read" {
			port := options.TableReader
			if action == "agent-table-read" {
				port = options.AgentTableReader
			}
			serveAccessTableRead(w, r.WithContext(ctx), actor, port, action == "agent-table-read")
			return
		}
		result, err := executeAccessControl(options, r.WithContext(ctx), actor, action)
		if err != nil {
			if retained, ok := result.(*dataaccess.Result); ok {
				retained.Close()
			}
			accessControlError(w, err)
			return
		}
		if action == "read" || action == "agent-read" {
			retained, ok := result.(*dataaccess.Result)
			if !ok || retained == nil {
				accessControlError(w, facade4datatug.ErrAccessControlUnavailable)
				return
			}
			defer retained.Close()
			w.Header().Set("Content-Type", "application/json")
			output := &accessResultWriter{ResponseWriter: w}
			if err := retained.WriteEnvelope(ctx, output); err != nil && !output.started {
				accessControlError(w, err)
			}
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

// Once external output starts, an I/O error must not append a second JSON
// document. Core performs authorization before its single buffered write.
type accessResultWriter struct {
	http.ResponseWriter
	started bool
}

func (w *accessResultWriter) Write(data []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(data)
}

func accessControlBody(r *http.Request, value any) error {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		return facade4datatug.ErrAccessControlInvalid
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 65537))
	if err != nil || len(data) > 65536 {
		return facade4datatug.ErrAccessControlInvalid
	}
	if err = apicontract.DecodeStrict(data, value); err != nil {
		return facade4datatug.ErrAccessControlInvalid
	}
	return nil
}

func accessControlQuery(r *http.Request) (facade4datatug.AccessConnectionScope, error) {
	q, err := strictActivityQuery(r, "spaceID", "projectId", "connectionId")
	if err != nil || len(q) != 3 || !singleQueryValue(q, "spaceID") || !singleQueryValue(q, "projectId") || !singleQueryValue(q, "connectionId") {
		return facade4datatug.AccessConnectionScope{}, facade4datatug.ErrAccessControlInvalid
	}
	return facade4datatug.AccessConnectionScope{AccessProjectScope: facade4datatug.AccessProjectScope{SpaceID: q.Get("spaceID"), ProjectID: q.Get("projectId")}, ConnectionID: q.Get("connectionId")}, nil
}

func executeAccessControl(options AccessControlRouteOptions, r *http.Request, actor facade4datatug.AccessActor, action string) (any, error) {
	ctx := r.Context()
	service := options.Service
	if strings.HasPrefix(action, "agent-") {
		return executeAccessAgent(options, r, actor, strings.TrimPrefix(action, "agent-"))
	}
	if strings.HasPrefix(action, "agents-") || action == "forward" {
		return executeAccessAgentUser(options.AgentService, r, actor, action, "/v0/datatug/access/")
	}
	if isDecisionAgentAlias(action) {
		return executeAccessAgentUser(options.AgentService, r, actor, strings.TrimPrefix(action, "decision-"), "/v0/datatug/access/decision/")
	}
	switch action {
	case "decision-activation-read", "decision-activation-set":
		return executeAccessDecisionActivation(options.Activation, r, actor, action == "decision-activation-read")
	case "read":
		return executeAccessRecordRead(r, actor, options.RecordReader)
	case "read-protection", "list", "decision-read-protection", "decision-list":
		scope, err := accessControlQuery(r)
		if err != nil {
			return nil, err
		}
		if action == "read-protection" || action == "decision-read-protection" {
			return service.ReadAccessProtection(ctx, actor, scope)
		}
		return service.ListAccessRequests(ctx, actor, scope)
	case "protection":
		var command facade4datatug.AccessProtectionCommand
		if err := accessControlBody(r, &command); err != nil {
			return nil, err
		}
		return service.SetAccessProtection(ctx, actor, command)
	case "request":
		command, err := decodeAccessRequestCommand(r)
		if err != nil {
			return nil, err
		}
		return service.RequestAccess(ctx, actor, command)
	case "resolve":
		var scope facade4datatug.AccessConnectionScope
		if err := accessControlBody(r, &scope); err != nil {
			return nil, err
		}
		return service.ResolveAccess(ctx, actor, scope)
	default:
		var command facade4datatug.AccessDecisionCommand
		if err := accessControlBody(r, &command); err != nil {
			return nil, err
		}
		// Only the explicitly registered native revoke action may use its alias
		// prefix. A path/body cannot select a different credential family/action.
		prefix := "/v0/datatug/access/grants/"
		if action == "decision-revoke" {
			prefix, action = "/v0/datatug/access/decision/grants/", "revoke"
			if !strings.HasPrefix(r.URL.Path, prefix) || !strings.HasSuffix(r.URL.Path, "/revoke") {
				return nil, facade4datatug.ErrAccessControlInvalid
			}
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix), "/"+action)
		if r.URL.RawPath != "" || models4datatug.ValidateSharedProjectIdentifier(id) != nil || (action != "approve" && action != "refuse" && action != "revoke") {
			return nil, facade4datatug.ErrAccessControlInvalid
		}
		command.GrantID = id
		state := map[string]dataaccess.GrantState{"approve": dataaccess.Approved, "refuse": dataaccess.Refused, "revoke": dataaccess.Revoked}[action]
		return service.DecideAccess(ctx, actor, command, state)
	}
}

func accessControlError(w http.ResponseWriter, err error) {
	status, code := http.StatusServiceUnavailable, "ACCESS_CONTROL_UNAVAILABLE"
	var denial *dataaccess.Denial
	switch {
	case errors.As(err, &denial):
		status, code = http.StatusBadRequest, denial.Code
	case errors.Is(err, facade4datatug.ErrAccessControlInvalid):
		status, code = http.StatusBadRequest, "INVALID_REQUEST"
	case errors.Is(err, facade4datatug.ErrAccessControlDenied):
		status, code = http.StatusForbidden, "ACCESS_DENIED"
	case errors.Is(err, facade4datatug.ErrAccessControlConflict):
		status, code = http.StatusConflict, "REVISION_CONFLICT"
	}
	sharedProjectError(w, status, code)
}

// Agent actions form a closed dispatcher; none can enter a human mutation path.
func executeAccessAgent(options AccessControlRouteOptions, r *http.Request, actor facade4datatug.AccessActor, action string) (any, error) {
	switch action {
	case "read":
		return executeAccessRecordRead(r, actor, options.AgentRecordReader)
	case "resolve":
		var scope facade4datatug.AccessConnectionScope
		if err := accessControlBody(r, &scope); err != nil {
			return nil, err
		}
		return options.AgentBaselineResolver.ResolveAccess(r.Context(), actor, scope)
	case "request":
		command, err := decodeAccessRequestCommand(r)
		if err != nil {
			return nil, err
		}
		return options.AgentService.RequestAgentAccess(r.Context(), actor, command)
	case "session-start":
		var command facade4datatug.AgentSessionStartCommand
		if err := accessControlBody(r, &command); err != nil {
			return nil, err
		}
		return options.AgentService.StartAgentSession(r.Context(), actor, command)
	case "session-refresh", "session-end":
		suffix := strings.TrimPrefix(action, "session-")
		var command facade4datatug.AgentSessionCommand
		var body any = &command.AccessProjectScope
		if suffix == "end" {
			body = &command
		}
		id, err := accessPathID(r, "/v0/datatug/access/agent/sessions/", "/"+suffix, body)
		if err != nil {
			return nil, err
		}
		command.SessionID = id
		if suffix == "refresh" {
			return options.AgentService.RefreshAgentSession(r.Context(), actor, command)
		}
		return options.AgentService.EndAgentSession(r.Context(), actor, command)
	default:
		return nil, facade4datatug.ErrAccessControlDenied
	}
}

func executeAccessRecordRead(r *http.Request, actor facade4datatug.AccessActor, port AccessRecordReaderPort) (any, error) {
	var command facade4datatug.AccessRecordReadCommand
	if err := accessControlBody(r, &command); err != nil {
		return nil, err
	}
	if models4datatug.ValidateSharedProjectIdentifier(command.SpaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(command.ProjectID) != nil ||
		models4datatug.ValidateSharedProjectIdentifier(command.ConnectionID) != nil || models4datatug.ValidateSharedProjectIdentifier(command.Collection) != nil || models4datatug.ValidateSharedProjectIdentifier(command.ID) != nil {
		return nil, facade4datatug.ErrAccessControlInvalid
	}
	nonces := r.Header.Values("X-DataTug-Result-Nonce")
	if len(nonces) != 1 || len(nonces[0]) != 32 || strings.Trim(nonces[0], "0123456789abcdef") != "" {
		return nil, facade4datatug.ErrAccessControlInvalid
	}
	// All five fields are strings, so canonical serialization cannot fail.
	// Hash the decoded command rather than accepting a client digest.
	canonical, _ := json.Marshal(command)
	digest := sha256.Sum256(canonical)
	request := dataaccess.ResultRequest{Nonce: nonces[0], RequestSHA256: hex.EncodeToString(digest[:])}
	return port.ReadAccessRecord(r.Context(), actor, command, request)
}

func decodeAccessRequestCommand(r *http.Request) (facade4datatug.AccessRequestCommand, error) {
	var wire struct {
		facade4datatug.AccessProjectScope
		Request json.RawMessage `json:"request"`
	}
	if err := accessControlBody(r, &wire); err != nil {
		return facade4datatug.AccessRequestCommand{}, err
	}
	// Once and Always are named lifetimes the request flow does not offer; say
	// so rather than calling them malformed (D29 SQ-6, D30).
	var probe struct {
		Lifetime *string `json:"lifetime"`
	}
	if json.Unmarshal(wire.Request, &probe) == nil && probe.Lifetime != nil && *probe.Lifetime != "" &&
		*probe.Lifetime != string(dataaccess.LifetimeDeadline) && *probe.Lifetime != string(dataaccess.LifetimeSession) {
		return facade4datatug.AccessRequestCommand{}, facade4datatug.LifetimeNotOffered
	}
	request, err := dataaccess.DecodeAccessRequest(wire.Request)
	if err != nil {
		var denial *dataaccess.Denial
		if errors.As(err, &denial) {
			return facade4datatug.AccessRequestCommand{}, err
		}
		return facade4datatug.AccessRequestCommand{}, facade4datatug.ErrAccessControlInvalid
	}
	return facade4datatug.AccessRequestCommand{AccessProjectScope: wire.AccessProjectScope, Request: request}, nil
}

// accessAgentSelector reads the optional agent selector. Only agent routes
// accept it; anywhere else its presence is refused rather than ignored.
func accessAgentSelector(r *http.Request, action string) (string, error) {
	values := r.Header.Values(agentHeader)
	if len(values) == 0 {
		return "", nil
	}
	if !strings.HasPrefix(action, "agent-") || len(values) != 1 || models4datatug.ValidateSharedProjectIdentifier(values[0]) != nil {
		return "", facade4datatug.ErrAccessControlInvalid
	}
	return values[0], nil
}

// accessAgentSessionCredential reads the optional session credential; like the
// agent selector, only agent routes accept it.
func accessAgentSessionCredential(r *http.Request, action string) (string, error) {
	values := r.Header.Values(agentSessionHeader)
	if len(values) == 0 {
		return "", nil
	}
	if !strings.HasPrefix(action, "agent-") || len(values) != 1 || values[0] == "" || len(values[0]) > 512 {
		return "", facade4datatug.ErrAccessControlInvalid
	}
	return values[0], nil
}

// executeAccessAgentUser serves the person's side of agent access: their
// agent registry, their agents' requests, and forwarding one to approvers.
// base is the route family's path prefix, ordinary or web review alias.
func executeAccessAgentUser(service AccessAgentRouteService, r *http.Request, actor facade4datatug.AccessActor, action, base string) (any, error) {
	ctx := r.Context()
	switch action {
	case "agents-list":
		q, err := strictActivityQuery(r, "spaceID", "projectId")
		if err != nil || len(q) != 2 || !singleQueryValue(q, "spaceID") || !singleQueryValue(q, "projectId") {
			return nil, facade4datatug.ErrAccessControlInvalid
		}
		return service.ListAccessAgents(ctx, actor, facade4datatug.AccessProjectScope{SpaceID: q.Get("spaceID"), ProjectID: q.Get("projectId")})
	case "agents-inbox":
		scope, err := accessControlQuery(r)
		if err != nil {
			return nil, err
		}
		return service.ListAgentRequests(ctx, actor, scope)
	case "agents-register":
		var command facade4datatug.AccessAgentCommand
		if err := accessControlBody(r, &command); err != nil {
			return nil, err
		}
		return service.RegisterAccessAgent(ctx, actor, command)
	case "agents-disable":
		var command facade4datatug.AccessAgentStateCommand
		id, err := accessPathID(r, base+"agents/", "/disable", &command)
		if err != nil {
			return nil, err
		}
		command.AgentID = id
		return service.DisableAccessAgent(ctx, actor, command)
	case "forward":
		var command facade4datatug.AccessForwardCommand
		id, err := accessPathID(r, base+"grants/", "/forward", &command)
		if err != nil {
			return nil, err
		}
		command.GrantID = id
		return service.ForwardAccess(ctx, actor, command)
	default:
		// A new person-side action must be routed explicitly, never by default.
		return nil, facade4datatug.ErrAccessControlInvalid
	}
}

// isDecisionAgentAlias reports the web review aliases of the person's agent
// routes (see registerAccessControlRoutes).
func isDecisionAgentAlias(action string) bool {
	switch action {
	case "decision-agents-list", "decision-agents-register", "decision-agents-disable", "decision-agents-inbox", "decision-forward":
		return true
	}
	return false
}

// accessPathID decodes the body and extracts the one safe ID segment.
func accessPathID(r *http.Request, prefix, suffix string, body any) (string, error) {
	if err := accessControlBody(r, body); err != nil {
		return "", err
	}
	id, cut := strings.CutPrefix(r.URL.Path, prefix)
	id, trimmed := strings.CutSuffix(id, suffix)
	if !cut || !trimmed || r.URL.RawPath != "" || models4datatug.ValidateSharedProjectIdentifier(id) != nil {
		return "", facade4datatug.ErrAccessControlInvalid
	}
	return id, nil
}
