package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/detectiveai"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/strongo/aichat/ai"
)

const detectiveBodyLimit = 256 << 10

type DetectiveRouteOptions struct {
	Service    DetectiveRouteService
	AIProvider func(context.Context, *http.Request) (ai.LLMProvider, error)
}

type DetectiveRouteService interface {
	State(context.Context, string, string, string, string) (detective.State, error)
	RunSavedQuery(context.Context, string, facade4datatug.HostedQueryRunRequest) (facade4datatug.HostedQueryRunResponse, error)
	Action(context.Context, string, facade4datatug.HostedDetectiveAction) (facade4datatug.HostedDetectiveResponse, error)
	CaseEvents(context.Context, string, string, string, string, int) (detective.CaseEventsPage, error)
	KnowledgeProposals(context.Context, string, string, string, string) (facade4datatug.HostedKnowledgePage, error)
	KnowledgeAction(context.Context, string, facade4datatug.HostedKnowledgeAction) (facade4datatug.HostedKnowledgeResponse, error)
	LinkedIncidents(context.Context, string, string, string, string) (facade4datatug.HostedIncidentLinks, error)
	ProjectIncidents(context.Context, string, string, string, string) (facade4datatug.HostedProjectIncidents, error)
	ProjectIncident(context.Context, string, string, string, string, string) (facade4datatug.HostedProjectIncident, error)
	IncidentEvents(context.Context, string, string, string, string, string, uint64, int) (facade4datatug.HostedIncidentEvents, error)
	IncidentAction(context.Context, string, facade4datatug.HostedIncidentAction) (facade4datatug.HostedIncidentResponse, error)
	CreateOrResumeDemo(context.Context, string, facade4datatug.DetectiveDemoProjectRequest) (models4datatug.SharedProjectRef, error)
	AIProposals(context.Context, string, string, string, string) (facade4datatug.HostedAIPage, error)
	AIGenerate(context.Context, string, facade4datatug.HostedAIGenerate, ai.LLMProvider) (detectiveai.Response, error)
	AIReview(context.Context, string, facade4datatug.HostedAIReview) (detectiveai.Proposal, error)
	AIConfirm(context.Context, string, facade4datatug.HostedAIConfirm) (detectiveai.Receipt, error)
}

func httpGetDetectiveAIProposals(options DetectiveRouteOptions) http.HandlerFunc {
	return withDetectiveRead(options, []string{"storage", "spaceID", "project", "after"}, func(w http.ResponseWriter, r *http.Request, actor, space, project string) {
		result, err := options.Service.AIProposals(r.Context(), actor, space, project, r.URL.Query().Get("after"))
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	})
}

func httpPostDetectiveAIGenerate(options DetectiveRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil || options.AIProvider == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request facade4datatug.HostedAIGenerate
		ctx, ok := detectivePostBody(w, r, &request)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		provider, err := options.AIProvider(ctx, r)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		result, err := options.Service.AIGenerate(ctx, actor, request, provider)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func httpPostDetectiveAIReview(options DetectiveRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request facade4datatug.HostedAIReview
		ctx, ok := detectivePostBody(w, r, &request)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		result, err := options.Service.AIReview(ctx, actor, request)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func httpPostDetectiveAIConfirm(options DetectiveRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request facade4datatug.HostedAIConfirm
		ctx, ok := detectivePostBody(w, r, &request)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		result, err := options.Service.AIConfirm(ctx, actor, request)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func httpGetDetectiveIncidents(options DetectiveRouteOptions) http.HandlerFunc {
	return withDetectiveRead(options, []string{"storage", "spaceID", "project", "caseId"}, func(w http.ResponseWriter, r *http.Request, actor, space, project string) {
		if !singleQueryValue(r.URL.Query(), "caseId") {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		result, err := options.Service.LinkedIncidents(r.Context(), actor, space, project, r.URL.Query().Get("caseId"))
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	})
}

func httpGetDetectiveProjectIncidents(options DetectiveRouteOptions) http.HandlerFunc {
	return withDetectiveRead(options, []string{"storage", "spaceID", "project", "environment"}, func(w http.ResponseWriter, r *http.Request, actor, space, project string) {
		values := r.URL.Query()
		if !singleQueryValue(values, "environment") || models4datatug.ValidateSharedProjectIdentifier(values.Get("environment")) != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		result, err := options.Service.ProjectIncidents(r.Context(), actor, space, project, values.Get("environment"))
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	})
}

func httpGetDetectiveProjectIncident(options DetectiveRouteOptions) http.HandlerFunc {
	return withDetectiveRead(options, []string{"storage", "spaceID", "project", "environment", "incidentRef"}, func(w http.ResponseWriter, r *http.Request, actor, space, project string) {
		values := r.URL.Query()
		if !singleQueryValue(values, "environment") || models4datatug.ValidateSharedProjectIdentifier(values.Get("environment")) != nil || !singleQueryValue(values, "incidentRef") {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		result, err := options.Service.ProjectIncident(r.Context(), actor, space, project, values.Get("environment"), values.Get("incidentRef"))
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	})
}

func httpPostDetectiveIncidentAction(options DetectiveRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request facade4datatug.HostedIncidentAction
		ctx, ok := detectivePostBody(w, r, &request)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		result, err := options.Service.IncidentAction(ctx, actor, request)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func httpGetDetectiveKnowledgeProposals(options DetectiveRouteOptions) http.HandlerFunc {
	return withDetectiveRead(options, []string{"storage", "spaceID", "project", "after"}, func(w http.ResponseWriter, r *http.Request, actor, space, project string) {
		result, err := options.Service.KnowledgeProposals(r.Context(), actor, space, project, r.URL.Query().Get("after"))
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	})
}

func httpPostDetectiveKnowledgeAction(options DetectiveRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request facade4datatug.HostedKnowledgeAction
		ctx, ok := detectivePostBody(w, r, &request)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		result, err := options.Service.KnowledgeAction(ctx, actor, request)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func httpPostHostedQueryRun(options DetectiveRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request facade4datatug.HostedQueryRunRequest
		ctx, ok := detectivePostBody(w, r, &request)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		result, err := options.Service.RunSavedQuery(ctx, actor, request)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func detectiveScopeFromQuery(r *http.Request, allowed ...string) (space, project string, err error) {
	values, err := strictActivityQuery(r, allowed...)
	if err != nil || !singleQueryValue(values, "storage") || values.Get("storage") != models4datatug.FirestoreStoreID ||
		!singleQueryValue(values, "spaceID") || !singleQueryValue(values, "project") ||
		models4datatug.ValidateSharedProjectIdentifier(values.Get("spaceID")) != nil || models4datatug.ValidateSharedProjectIdentifier(values.Get("project")) != nil {
		return "", "", facade4datatug.ErrDetectiveInvalid
	}
	return values.Get("spaceID"), values.Get("project"), nil
}

func withDetectiveRead(options DetectiveRouteOptions, allowed []string, action func(http.ResponseWriter, *http.Request, string, string, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		space, project, err := detectiveScopeFromQuery(r, allowed...)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		ctx, err := verifyAuthenticatedRequest(w, r, verify.NoContentAuthRequired)
		if err != nil {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		action(w, r.WithContext(ctx), actor, space, project)
	}
}

func httpGetDetectiveState(options DetectiveRouteOptions) http.HandlerFunc {
	return withDetectiveRead(options, []string{"storage", "spaceID", "project", "runsBefore"}, func(w http.ResponseWriter, r *http.Request, actor, space, project string) {
		cursor := r.URL.Query().Get("runsBefore")
		result, err := options.Service.State(r.Context(), actor, space, project, cursor)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		if projection, ok := options.Service.(interface {
			DetectiveStateVisibilityJSON(context.Context, string, string, string, detective.State) (json.RawMessage, error)
		}); ok {
			body, err := projection.DetectiveStateVisibilityJSON(r.Context(), actor, space, project, result)
			if err != nil {
				detectiveHTTPError(w, err)
				return
			}
			writeGitHubJSON(w, http.StatusOK, body)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	})
}

func httpGetDetectiveCaseEvents(options DetectiveRouteOptions) http.HandlerFunc {
	return withDetectiveRead(options, []string{"storage", "spaceID", "project", "caseId", "before"}, func(w http.ResponseWriter, r *http.Request, actor, space, project string) {
		values := r.URL.Query()
		if !singleQueryValue(values, "caseId") || models4datatug.ValidateSharedProjectIdentifier(values.Get("caseId")) != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		before := 0
		if value := values.Get("before"); value != "" {
			var err error
			before, err = strconv.Atoi(value)
			if err != nil || before < 0 {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
		}
		result, err := options.Service.CaseEvents(r.Context(), actor, space, project, values.Get("caseId"), before)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	})
}

func detectivePostBody(w http.ResponseWriter, r *http.Request, out any) (facade.ContextWithUser, bool) {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		sharedProjectError(w, http.StatusUnsupportedMediaType, "json_required")
		return nil, false
	}
	ctx, err := verifyAuthenticatedRequest(w, r, verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(-1)))
	if err != nil {
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, detectiveBodyLimit))
	if err != nil || validateUniqueJSONMembers(body) != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			sharedProjectError(w, http.StatusRequestEntityTooLarge, "detective_too_large")
		} else {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
		}
		return nil, false
	}
	if action, ok := out.(*facade4datatug.HostedIncidentAction); ok {
		if handled, err := facade4datatug.DecodeIncidentCriterionAction(body, action); handled {
			if err != nil {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return nil, false
			}
			return ctx, true
		}
	}
	if handled, err := decodeShippingEnvelope(body, out); handled {
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return nil, false
		}
		return ctx, true
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(out) != nil || ensureJSONEnd(decoder) != nil {
		detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
		return nil, false
	}
	return ctx, true
}

func httpPostDetectiveAction(options DetectiveRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request facade4datatug.HostedDetectiveAction
		ctx, ok := detectivePostBody(w, r, &request)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		result, err := options.Service.Action(ctx, actor, request)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func httpPostDetectiveDemoProject(options DetectiveRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		var request facade4datatug.DetectiveDemoProjectRequest
		ctx, ok := detectivePostBody(w, r, &request)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		result, err := options.Service.CreateOrResumeDemo(ctx, actor, request)
		if err != nil {
			detectiveHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}

func detectiveHTTPError(w http.ResponseWriter, err error) {
	if errors.Is(err, datatug.ErrProjectUsageIncomplete) || errors.Is(err, datatug.ErrProjectObjectReferenced) {
		projectLifecycleHTTPError(w, err)
		return
	}
	status, code := http.StatusServiceUnavailable, "detective_unavailable"
	switch {
	case errors.Is(err, facade4datatug.ErrDetectiveInvalid), errors.Is(err, detective.ErrInvalid), errors.Is(err, detectiveai.ErrInvalid), errors.Is(err, detectiveai.ErrUnsupported):
		status, code = http.StatusBadRequest, "invalid_detective_request"
	case errors.Is(err, facade4datatug.ErrDetectiveUnauthorized), errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized), errors.Is(err, detectiveai.ErrUnauthorized):
		status, code = http.StatusForbidden, "project_denied"
	case errors.Is(err, facade4datatug.ErrDetectiveSnapshot):
		status, code = http.StatusConflict, "execution_unavailable"
	case errors.Is(err, facade4datatug.ErrDetectiveInterrupted):
		status, code = http.StatusConflict, "execution_interrupted"
	case errors.Is(err, incidents.ErrMutationConflict), errors.Is(err, incidents.ErrSequenceConflict), errors.Is(err, facade4datatug.ErrDetectiveConflict), errors.Is(err, detective.ErrConflict), errors.Is(err, detectiveai.ErrStale):
		status, code = http.StatusConflict, "conflict"
	case errors.Is(err, facade4datatug.ErrDetectiveCapacity), errors.Is(err, detective.ErrCapacity):
		status, code = http.StatusConflict, "capacity"
	case errors.Is(err, context.Canceled):
		status, code = http.StatusRequestTimeout, "request_canceled"
	}
	sharedProjectError(w, status, code)
}

var _ DetectiveRouteService = (*facade4datatug.DetectiveService)(nil)
