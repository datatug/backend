package api4datatug

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/extension"
)

// WithHostedSessionDetective is trusted wiring only. Configuring metadata/status
// does not enable native dispatch: enabled is an explicit proof-gated host flag.
func WithHostedSessionDetective(options SessionContextRouteOptions, mounted sessioncontext.MountedDatabase, detective *facade4datatug.DetectiveService, activeAccount func(context.Context, string) error, enabled bool) (SessionContextRouteOptions, error) {
	resolve := options.Resolve
	if resolve == nil {
		return options, facade4datatug.ErrDetectiveUnavailable
	}
	native, err := facade4datatug.NewHostedSessionDetectiveService(facade4datatug.HostedSessionDetectiveOptions{Mounted: mounted, Detective: detective, ActiveAccount: activeAccount, Enabled: enabled, AuthorizeContent: func(ctx context.Context, actor string, scope facade4datatug.SessionOperationScope, contextScope *sessioncontext.Scope) error {
		_, _, caps, err := resolve(ctx, actor, SessionContextProject{Storage: scope.Storage, Project: scope.Project, SpaceID: scope.SpaceID})
		if err != nil {
			return err
		}
		if caps.OperationScope == nil || *caps.OperationScope != scope {
			return sessioncontext.ErrForbidden
		}
		if contextScope != nil {
			admitted := false
			for _, environment := range caps.Environments {
				if environment.EnvironmentID == contextScope.EnvironmentID && environment.IdentityDomain == contextScope.IdentityDomain {
					admitted = supportedSessionDetectiveEnvironment(scope, environment)
				}
			}
			if !admitted {
				return sessioncontext.ErrForbidden
			}
		}
		return nil
	}})
	if err != nil {
		return options, err
	}
	options.Native = native
	options.Resolve = func(ctx context.Context, actor string, selected SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		service, principal, caps, err := resolve(ctx, actor, selected)
		caps.NativeDetective = false
		if err == nil && enabled && native.ProviderAvailable() && caps.OperationScope != nil {
			for _, environment := range caps.Environments {
				caps.NativeDetective = caps.NativeDetective || supportedSessionDetectiveEnvironment(*caps.OperationScope, environment)
			}
		}
		return service, principal, caps, err
	}
	options.refreshWorkService()
	return options, nil
}

// The initial hosted bridge executes only the verified private embedded demo.
// Firestore storage alone does not establish an executable native profile.
func supportedSessionDetectiveEnvironment(scope facade4datatug.SessionOperationScope, environment SessionContextEnvironment) bool {
	if scope.Storage != "firestore" {
		return false
	}
	expected, subject, err := facade4datatug.EmbeddedDemoSessionScope(scope.SpaceID, scope.ProjectID, environment.EnvironmentID)
	if err != nil || environment.IdentityDomain != expected.IdentityDomain {
		return false
	}
	source := SessionContextQuerySource{Kind: "hosted-embedded", Origin: facade4datatug.HostedEmbeddedDemoOrigin, DatabaseID: "invoices-db", FixtureSHA256: "5723af1dacdb00392e96d04945b99a96f9a9a764cf9410b5a42d2775c9bec320", CatalogRevision: subject.ModelRevision}
	hasSource, hasSubject := false, false
	for _, candidate := range environment.QuerySources {
		hasSource = hasSource || candidate == source
	}
	for _, candidate := range environment.Subjects {
		hasSubject = hasSubject || candidate.Scope == expected && reflect.DeepEqual(candidate.Subject, subject)
	}
	return hasSource && hasSubject
}
func registerSessionDetectiveRoutes(handle extension.HTTPHandleFunc, options SessionContextRouteOptions) {
	const prefix = "/v0/datatug/session-context/detective"
	handle(http.MethodPost, prefix, sessionDetectiveHandler(options, "dispatch"))
	handle(http.MethodGet, prefix+"/operations/:clientOpId", sessionDetectiveHandler(options, "status"))
	handle(http.MethodPost, prefix+"/reconcile", sessionDetectiveHandler(options, "reconcile"))
}
func sessionOperationScope(q url.Values) (facade4datatug.SessionOperationScope, error) {
	scope := facade4datatug.SessionOperationScope{}
	for key, values := range q {
		if len(values) != 1 {
			return scope, sessioncontext.ErrInvalid
		}
		switch key {
		case "storage", "project", "spaceID", "databaseId", "projectId", "namespaceId":
		default:
			return scope, sessioncontext.ErrInvalid
		}
	}
	scope = facade4datatug.SessionOperationScope{Storage: q.Get("storage"), Project: q.Get("project"), SpaceID: q.Get("spaceID"), DatabaseID: q.Get("databaseId"), ProjectID: q.Get("projectId"), NamespaceID: q.Get("namespaceId")}
	if scope.Storage == "" || scope.Project == "" || scope.SpaceID == "" || scope.DatabaseID == "" || scope.ProjectID == "" || scope.NamespaceID == "" {
		return scope, sessioncontext.ErrInvalid
	}
	return scope, nil
}

var sessionDetectiveStatus = func(native *facade4datatug.HostedSessionDetectiveService, ctx context.Context, actor string, scope facade4datatug.SessionOperationScope, op string, reconcile bool) (facade4datatug.SessionDetectiveStatus, error) {
	return native.Status(ctx, actor, scope, op, reconcile)
}

func sessionDetectiveHandler(options SessionContextRouteOptions, mode string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Native == nil {
			sessionDetectiveError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		requestOptions := verify.NoContentAuthRequired
		if mode == "dispatch" || mode == "reconcile" {
			// The strict bounded decoder below owns the body limit, including chunked
			// requests. Native POSTs carry JSON and cannot use the bodyless GET gate.
			requestOptions = verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(-1))
		}
		ctx, err := verifyAuthenticatedRequest(w, r, requestOptions)
		if err != nil {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			sessionDetectiveError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		// Gate before namespace reconstruction or any acceptance lookup, including
		// missing and malformed operations. Token validity alone is not this gate.
		if err = options.Native.RequireActiveAccount(ctx, actor); err != nil {
			sessionDetectiveError(w, err)
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			sessionDetectiveError(w, sessioncontext.ErrInvalid)
			return
		}
		scope, err := sessionOperationScope(query)
		if err != nil {
			sessionDetectiveError(w, err)
			return
		}
		var result facade4datatug.SessionDetectiveStatus
		switch mode {
		case "dispatch":
			var request facade4datatug.SessionDetectiveRequest
			if err := decodeSessionDetectiveBody(w, r, 128<<10, &request); err != nil {
				sessionDetectiveError(w, err)
				return
			}
			result, err = options.Native.Dispatch(ctx, actor, scope, request)
			if err != nil {
				sessionDetectiveError(w, err)
				return
			}
		case "status":
			op := strings.TrimPrefix(r.URL.Path, "/v0/datatug/session-context/detective/operations/")
			if op == r.URL.Path || op == "" || strings.Contains(op, "/") {
				sessionDetectiveError(w, sessioncontext.ErrInvalid)
				return
			}
			result, err = sessionDetectiveStatus(options.Native, ctx, actor, scope, op, false)
			if err != nil {
				sessionDetectiveError(w, err)
				return
			}
		case "reconcile":
			var request struct {
				OpID string `json:"operationId"`
			}
			if err := decodeSessionDetectiveBody(w, r, 4096, &request); err != nil {
				sessionDetectiveError(w, err)
				return
			}
			result, err = sessionDetectiveStatus(options.Native, ctx, actor, scope, request.OpID, true)
			if err != nil {
				sessionDetectiveError(w, err)
				return
			}
		default:
			sessionDetectiveError(w, sessioncontext.ErrInvalid)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}
func decodeSessionDetectiveBody(w http.ResponseWriter, r *http.Request, limit int64, value any) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	var oversized *http.MaxBytesError
	if errors.As(err, &oversized) {
		return facade4datatug.ErrDetectiveCapacity
	}
	if err != nil || apicontract.DecodeStrict(body, value) != nil {
		return sessioncontext.ErrInvalid
	}
	return nil
}
func sessionDetectiveError(w http.ResponseWriter, err error) {
	status, code := http.StatusServiceUnavailable, "session_detective_unavailable"
	switch {
	case errors.Is(err, sessioncontext.ErrInvalid), errors.Is(err, facade4datatug.ErrDetectiveInvalid):
		status, code = http.StatusBadRequest, "invalid_request"
	case errors.Is(err, sessioncontext.ErrForbidden), errors.Is(err, facade4datatug.ErrDetectiveUnauthorized), errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized):
		status, code = http.StatusForbidden, "access_denied"
	case errors.Is(err, sessioncontext.ErrNotFound):
		status, code = http.StatusNotFound, "operation_not_found"
	case errors.Is(err, sessioncontext.ErrConflict), errors.Is(err, facade4datatug.ErrDetectiveConflict):
		status, code = http.StatusConflict, "operation_conflict"
	case errors.Is(err, sessioncontext.ErrReadOnly):
		status, code = http.StatusConflict, "session_fenced"
	case errors.Is(err, facade4datatug.ErrDetectiveCapacity):
		status, code = http.StatusRequestEntityTooLarge, "capacity_exceeded"
	}
	sharedProjectError(w, status, code)
}
