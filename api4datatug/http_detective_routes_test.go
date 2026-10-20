package api4datatug

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type detectiveContractRecorder struct {
	DetectiveRouteService
	operation string
	actor     string
	space     string
	project   string
	cursor    string
	err       error
}

func (s *detectiveContractRecorder) mark(operation, actor, space, project, cursor string) {
	s.operation, s.actor, s.space, s.project, s.cursor = operation, actor, space, project, cursor
}

func (s *detectiveContractRecorder) State(_ context.Context, actor, space, project, cursor string) (detective.State, error) {
	s.mark("state", actor, space, project, cursor)
	return detective.State{}, s.err
}
func (s *detectiveContractRecorder) CaseEvents(_ context.Context, actor, space, project, id string, before int) (detective.CaseEventsPage, error) {
	s.mark("case-events", actor, space, project, id+":"+strconv.Itoa(before))
	return detective.CaseEventsPage{}, s.err
}
func (s *detectiveContractRecorder) LinkedIncidents(_ context.Context, actor, space, project, id string) (facade4datatug.HostedIncidentLinks, error) {
	s.mark("incidents", actor, space, project, id)
	return facade4datatug.HostedIncidentLinks{}, s.err
}
func (s *detectiveContractRecorder) ProjectIncidents(_ context.Context, actor, space, project, environment string) (facade4datatug.HostedProjectIncidents, error) {
	s.mark("project-incidents", actor, space, project, environment)
	return facade4datatug.HostedProjectIncidents{}, s.err
}
func (s *detectiveContractRecorder) ProjectIncident(_ context.Context, actor, space, project, environment, incidentRef string) (facade4datatug.HostedProjectIncident, error) {
	s.mark("project-incident", actor, space, project, environment+":"+incidentRef)
	return facade4datatug.HostedProjectIncident{}, s.err
}
func (s *detectiveContractRecorder) KnowledgeProposals(_ context.Context, actor, space, project, cursor string) (facade4datatug.HostedKnowledgePage, error) {
	s.mark("knowledge", actor, space, project, cursor)
	return facade4datatug.HostedKnowledgePage{}, s.err
}
func (s *detectiveContractRecorder) AIProposals(_ context.Context, actor, space, project, cursor string) (facade4datatug.HostedAIPage, error) {
	s.mark("ai-proposals", actor, space, project, cursor)
	return facade4datatug.HostedAIPage{}, s.err
}
func (s *detectiveContractRecorder) Action(_ context.Context, actor string, request facade4datatug.HostedDetectiveAction) (facade4datatug.HostedDetectiveResponse, error) {
	s.mark("action", actor, request.SpaceID, request.Project, request.OperationID)
	return facade4datatug.HostedDetectiveResponse{}, s.err
}
func (s *detectiveContractRecorder) IncidentAction(_ context.Context, actor string, request facade4datatug.HostedIncidentAction) (facade4datatug.HostedIncidentResponse, error) {
	s.mark("incident-action", actor, request.SpaceID, request.Project, request.OperationID)
	return facade4datatug.HostedIncidentResponse{}, s.err
}
func (s *detectiveContractRecorder) KnowledgeAction(_ context.Context, actor string, request facade4datatug.HostedKnowledgeAction) (facade4datatug.HostedKnowledgeResponse, error) {
	s.mark("knowledge-action", actor, request.SpaceID, request.Project, request.OperationID)
	return facade4datatug.HostedKnowledgeResponse{}, s.err
}
func (s *detectiveContractRecorder) AIReview(_ context.Context, actor string, request facade4datatug.HostedAIReview) (detectiveai.Proposal, error) {
	s.mark("ai-review", actor, request.SpaceID, request.Project, request.Type)
	return detectiveai.Proposal{}, s.err
}
func (s *detectiveContractRecorder) AIConfirm(_ context.Context, actor string, request facade4datatug.HostedAIConfirm) (detectiveai.Receipt, error) {
	s.mark("ai-confirm", actor, request.SpaceID, request.Project, request.OperationID)
	return detectiveai.Receipt{}, s.err
}
func (s *detectiveContractRecorder) CreateOrResumeDemo(_ context.Context, actor string, request facade4datatug.DetectiveDemoProjectRequest) (models4datatug.SharedProjectRef, error) {
	s.mark("demo", actor, request.SpaceID, "", request.OperationID)
	return models4datatug.SharedProjectRef{}, s.err
}

func TestDetectiveHTTPRoutesBindActorScopeCursorAndErrors(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	service := new(detectiveContractRecorder)
	options := DetectiveRouteOptions{Service: service}
	const scope = "storage=firestore&spaceID=space&project=demo"
	tests := []struct {
		name, method, uri, body, operation, cursor string
		handler                                    http.HandlerFunc
	}{
		{"state", "GET", "/v0/datatug/detective/state?" + scope + "&runsBefore=run-7", "", "state", "run-7", httpGetDetectiveState(options)},
		{"case events", "GET", "/v0/datatug/detective/case_events?" + scope + "&caseId=case-a&before=3", "", "case-events", "case-a:3", httpGetDetectiveCaseEvents(options)},
		{"incident list", "GET", "/v0/datatug/detective/incidents?" + scope + "&caseId=case-a", "", "incidents", "case-a", httpGetDetectiveIncidents(options)},
		{"project incident list", "GET", "/v0/datatug/detective/project_incidents?" + scope + "&environment=demo", "", "project-incidents", "demo", httpGetDetectiveProjectIncidents(options)},
		{"project incident", "GET", "/v0/datatug/detective/incident?" + scope + "&environment=demo&incidentRef=store%2FINC-1", "", "project-incident", "demo:store/INC-1", httpGetDetectiveProjectIncident(options)},
		{"knowledge list", "GET", "/v0/datatug/detective/knowledge_proposals?" + scope + "&after=proposal-a", "", "knowledge", "proposal-a", httpGetDetectiveKnowledgeProposals(options)},
		{"AI list", "GET", "/v0/datatug/detective/ai_proposals?" + scope + "&after=proposal-a", "", "ai-proposals", "proposal-a", httpGetDetectiveAIProposals(options)},
		{"action", "POST", "/v0/datatug/detective/action", `{"storage":"firestore","spaceID":"space","project":"demo","operationId":"op-1","type":"save-check"}`, "action", "op-1", httpPostDetectiveAction(options)},
		{"incident action", "POST", "/v0/datatug/detective/incident_action", `{"storage":"firestore","spaceID":"space","project":"demo","operationId":"op-1","type":"create"}`, "incident-action", "op-1", httpPostDetectiveIncidentAction(options)},
		{"knowledge action", "POST", "/v0/datatug/detective/knowledge_action", `{"storage":"firestore","spaceID":"space","project":"demo","operationId":"op-1","type":"save-draft"}`, "knowledge-action", "op-1", httpPostDetectiveKnowledgeAction(options)},
		{"AI review", "POST", "/v0/datatug/detective/ai_review", `{"storage":"firestore","spaceID":"space","project":"demo","type":"draft"}`, "ai-review", "draft", httpPostDetectiveAIReview(options)},
		{"AI confirm", "POST", "/v0/datatug/detective/ai_confirm", `{"storage":"firestore","spaceID":"space","project":"demo","operationId":"op-1","proposalId":"proposal-a","digest":"digest"}`, "ai-confirm", "op-1", httpPostDetectiveAIConfirm(options)},
		{"demo create", "POST", "/v0/datatug/detective/demo_project", `{"spaceID":"space","operationId":"op-1"}`, "demo", "op-1", httpPostDetectiveDemoProject(options)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			call := func() *httptest.ResponseRecorder {
				r := httptest.NewRequest(test.method, test.uri, strings.NewReader(test.body))
				if test.method == http.MethodPost {
					r.Header.Set("Content-Type", "application/json")
				}
				w := httptest.NewRecorder()
				test.handler(w, r)
				return w
			}
			if w := call(); w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || service.operation != test.operation || service.actor != "verified-actor" || service.cursor != test.cursor {
				t.Fatalf("route status=%d operation=%s actor=%s cursor=%s body=%s", w.Code, service.operation, service.actor, service.cursor, w.Body.String())
			}
			service.err = facade4datatug.ErrDetectiveUnauthorized
			if w := call(); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "project_denied") {
				t.Fatalf("route error status=%d body=%s", w.Code, w.Body.String())
			}
			service.err = nil
		})
	}
}

func TestHostedProjectIncidentRoutesRejectIncompleteOrAmbiguousScope(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	service := new(detectiveContractRecorder)
	for _, route := range []struct {
		uri     string
		handler http.HandlerFunc
	}{
		{"/v0/datatug/detective/project_incidents?storage=firestore&spaceID=space&project=demo", httpGetDetectiveProjectIncidents(DetectiveRouteOptions{Service: service})},
		{"/v0/datatug/detective/project_incidents?storage=firestore&spaceID=space&project=demo&environment=demo&environment=other", httpGetDetectiveProjectIncidents(DetectiveRouteOptions{Service: service})},
		{"/v0/datatug/detective/incident?storage=firestore&spaceID=space&project=demo&environment=demo", httpGetDetectiveProjectIncident(DetectiveRouteOptions{Service: service})},
		{"/v0/datatug/detective/incident?storage=firestore&spaceID=space&project=demo&environment=demo&incidentRef=one&incidentRef=two", httpGetDetectiveProjectIncident(DetectiveRouteOptions{Service: service})},
		{"/v0/datatug/detective/incident?storage=firestore&spaceID=space&project=demo&environment=demo&incidentRef=one&unexpected=yes", httpGetDetectiveProjectIncident(DetectiveRouteOptions{Service: service})},
	} {
		w := httptest.NewRecorder()
		route.handler(w, httptest.NewRequest(http.MethodGet, route.uri, nil))
		if w.Code != http.StatusBadRequest || service.operation != "" {
			t.Fatalf("ambiguous route %s: status=%d operation=%s", route.uri, w.Code, service.operation)
		}
	}
}

func TestDetectiveHTTPRouteRejectsAmbiguousScopeAndUnreviewedBody(t *testing.T) {
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(_ http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		return facade.NewContextWithUser(context.Background(), facade.NewUserContext("verified-actor")), nil
	}
	service := new(detectiveContractRecorder)
	for _, query := range []string{
		"storage=firestore&spaceID=space&project=demo&project=other",
		"storage=github&spaceID=space&project=demo",
		"storage=firestore&spaceID=space&project=demo&unexpected=yes",
	} {
		r := httptest.NewRequest(http.MethodGet, "/v0/datatug/detective/state?"+query, nil)
		w := httptest.NewRecorder()
		httpGetDetectiveState(DetectiveRouteOptions{Service: service})(w, r)
		if w.Code != http.StatusBadRequest || service.operation != "" {
			t.Fatalf("untrusted query status=%d operation=%s", w.Code, service.operation)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/v0/datatug/detective/ai_confirm", strings.NewReader(`{"storage":"firestore","spaceID":"space","project":"demo","actor":"spoofed"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	httpPostDetectiveAIConfirm(DetectiveRouteOptions{Service: service})(w, r)
	if w.Code != http.StatusBadRequest || service.operation != "" {
		t.Fatalf("unreviewed body status=%d operation=%s", w.Code, service.operation)
	}
}
