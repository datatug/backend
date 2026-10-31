package api4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/extension"
)

// SessionContextProject is an admitted source locator, not a storage parent.
type SessionContextProject struct {
	Storage, Project, Branch, SpaceID, ProjectID string
}
type SessionContextEnvironment struct {
	// NativeDetective overrides the legacy global capability for this exact scope.
	NativeDetective *bool                       `json:"nativeDetective,omitempty"`
	EnvironmentID   string                      `json:"environmentId"`
	IdentityDomain  string                      `json:"identityDomain"`
	Title           string                      `json:"title,omitempty"`
	Subjects        []SessionContextSubject     `json:"subjects,omitempty"`
	QuerySources    []SessionContextQuerySource `json:"querySources,omitempty"`
}

// SessionContextQuerySource describes an admitted concrete source; it grants no access.
type SessionContextQuerySource struct {
	Kind            string `json:"kind"`
	ConnectionID    string `json:"connectionId,omitempty"`
	Origin          string `json:"origin,omitempty"`
	DatabaseID      string `json:"databaseId"`
	FixtureSHA256   string `json:"fixtureSha256"`
	CatalogRevision string `json:"catalogRevision,omitempty"`
}
type SessionContextSubject struct {
	ID      string                 `json:"id"`
	Label   string                 `json:"label"`
	Subject sessioncontext.Subject `json:"subject"`
	Type    apicontract.ValueType  `json:"type"`
	Shape   string                 `json:"shape"`
	Scope   sessioncontext.Scope   `json:"scope"`
}
type SessionContextCapabilities struct {
	OperationScope  *facade4datatug.SessionOperationScope `json:"operationScope,omitempty"`
	NativeDetective bool                                  `json:"nativeDetective"`
	ActorID         string                                `json:"actorId"`
	SchemaVersion   int                                   `json:"schemaVersion"`
	DatabaseID      string                                `json:"databaseId"`
	ProjectID       string                                `json:"projectId"`
	Environments    []SessionContextEnvironment           `json:"environments"`
	Actions         []string                              `json:"actions"`
	Subjects        []SessionContextSubject               `json:"subjects,omitempty"`
}

// Catalog must return verified environments for this admitted source. An empty
// catalog fails closed; clients cannot turn arbitrary environment names into grants.
type SessionContextCatalog func(context.Context, SessionContextProject) ([]SessionContextEnvironment, error)
type SessionContextRouteOptions struct {
	ActiveSessions func(context.Context, datatug.ProjectLifecycleScope, facade4datatug.SessionOperationScope, []sessioncontext.Session) ([]sessioncontext.Session, error)
	workFactory    func(func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error)) WorkRouteService
	Work           WorkRouteService
	Native         *facade4datatug.HostedSessionDetectiveService
	Resolve        func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error)
}

// NewSessionContextRouteOptions keeps composition in the host narrow. The actual
// OVDB Firestore mount supplies database identity and transaction owner. Namespace
// selection is derived only after current project membership has been verified.
func NewSessionContextRouteOptions(mounted sessioncontext.MountedDatabase, shared *facade4datatug.SharedProjectService, github GitHubProjectRouteOptions, catalog SessionContextCatalog) SessionContextRouteOptions {
	options := SessionContextRouteOptions{Resolve: func(ctx context.Context, actor string, selected SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		var caps SessionContextCapabilities
		engine, ok := mounted.(interface{ Engine() string })
		if !ok || engine.Engine() != "firestore" || actor == "" {
			return nil, sessioncontext.Principal{}, caps, sessioncontext.ErrUnavailable
		}
		var environments []SessionContextEnvironment
		switch selected.Storage {
		case models4datatug.GithubStoreID:
			repo, owner, folder, valid := parseGitHubProjectKey(selected.Project)
			if !valid || selected.Branch == "" {
				return nil, sessioncontext.Principal{}, caps, sessioncontext.ErrInvalid
			}
			_, client, access, err := authorizeRegisteredGitHubProject(ctx, github, actor, repo, owner, folder)
			if err != nil {
				return nil, sessioncontext.Principal{}, caps, sessioncontext.ErrForbidden
			}
			selected.SpaceID, selected.ProjectID = access.SpaceID, access.SharedProjectID
			if catalog != nil {
				environments, err = catalog(ctx, selected)
				if err != nil {
					return nil, sessioncontext.Principal{}, caps, sessioncontext.ErrUnavailable
				}
			}
			if len(environments) > 0 {
				break
			}

			snapshot, err := githubstore4datatug.OpenProjectSnapshot(ctx, client, folder, selected.Branch)
			if err != nil {
				return nil, sessioncontext.Principal{}, caps, sessioncontext.ErrUnavailable
			}

			summary, err := snapshot.ProjectSummary(ctx)
			var identity struct {
				ID string `json:"id"`
			}
			if err != nil || json.Unmarshal(summary, &identity) != nil || identity.ID != selected.ProjectID {
				return nil, sessioncontext.Principal{}, caps, sessioncontext.ErrForbidden
			}
			declared, err := snapshot.Environments(ctx)
			if err != nil {
				return nil, sessioncontext.Principal{}, caps, sessioncontext.ErrUnavailable
			}
			verifiedSample := admittedChinookSample(ctx, snapshot)
			for _, env := range declared {
				digest := sha256.Sum256([]byte(selected.Storage + "\x00" + selected.ProjectID + "\x00" + env.ID))
				environment := SessionContextEnvironment{EnvironmentID: env.ID, IdentityDomain: "source-" + hex.EncodeToString(digest[:16]), Title: env.Title}
				if verifiedSample && declaredChinookEnvironment(env) {
					environment.Subjects = []SessionContextSubject{chinookInvoiceSubject(sessioncontext.Scope{EnvironmentID: env.ID, IdentityDomain: environment.IdentityDomain})}
				}
				environments = append(environments, environment)
			}

		case models4datatug.FirestoreStoreID:
			if shared == nil || authorizeSessionContextProject(ctx, shared, actor, selected.SpaceID, selected.Project) != nil {
				return nil, sessioncontext.Principal{}, caps, sessioncontext.ErrForbidden
			}
			selected.ProjectID = selected.Project
		default:
			return nil, sessioncontext.Principal{}, caps, sessioncontext.ErrInvalid
		}
		if models4datatug.ValidateSharedProjectIdentifier(selected.SpaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(selected.ProjectID) != nil {
			return nil, sessioncontext.Principal{}, caps, sessioncontext.ErrForbidden
		}
		var err error
		if selected.Storage == models4datatug.FirestoreStoreID {
			environments, err = sharedSessionEnvironments(ctx, shared, actor, selected, catalog)
		}
		if err != nil || len(environments) == 0 {
			return nil, sessioncontext.Principal{}, caps, sessioncontext.ErrUnavailable
		}
		permitted := make(map[sessioncontext.Scope]bool, len(environments))
		for _, env := range environments {
			if env.EnvironmentID == "" || env.IdentityDomain == "" {
				return nil, sessioncontext.Principal{}, caps, sessioncontext.ErrUnavailable
			}
			permitted[sessioncontext.Scope{EnvironmentID: env.EnvironmentID, IdentityDomain: env.IdentityDomain}] = true
		}
		repo, err := shared.GuardedSessionRepository(mounted, facade4datatug.SessionOperationScope{Storage: selected.Storage, Project: selected.Project, SpaceID: selected.SpaceID, ProjectID: selected.ProjectID}, actor)
		if err != nil {
			return nil, sessioncontext.Principal{}, caps, err
		}
		principal := sessioncontext.Principal{Actor: actor, DatabaseID: mounted.ID(), ProjectID: selected.ProjectID}
		service, err := newSessionService(repo, func(_ context.Context, access sessioncontext.Access) error {
			if access.Principal.Actor != principal.Actor || access.Principal.DatabaseID != principal.DatabaseID || access.Principal.ProjectID != principal.ProjectID || access.Scope != nil && !permitted[*access.Scope] {
				return sessioncontext.ErrForbidden
			}
			return nil
		})
		if err != nil {
			return nil, sessioncontext.Principal{}, caps, err
		}
		caps = SessionContextCapabilities{ActorID: principal.Actor, SchemaVersion: 1, DatabaseID: principal.DatabaseID, ProjectID: principal.ProjectID, Environments: environments, Actions: []string{"createSession", "createBag", "putEntry", "applyContext", "clearBag", "transitionSession", "pinInput", "reportDashboard", "reportClientRun", "recordRunExecution", "renameSession", "renameBag", "importLegacy"}}
		operationScope, err := sessionOperationScopeFor(mounted, selected.Storage, selected.Project, selected.SpaceID, selected.ProjectID)
		if err != nil {
			return nil, sessioncontext.Principal{}, caps, err
		}
		caps.OperationScope = &operationScope
		for _, env := range environments {
			for _, subject := range env.Subjects {
				subject.Scope = sessioncontext.Scope{EnvironmentID: env.EnvironmentID, IdentityDomain: env.IdentityDomain}
				caps.Subjects = append(caps.Subjects, subject)
			}
		}
		return service, principal, caps, err
	}}
	options.workFactory = func(resolve func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error)) WorkRouteService {
		return newSessionWorkService(mounted, shared, resolve)
	}
	if shared != nil {
		options.ActiveSessions = shared.ActiveProjectSessions
	}
	options.refreshWorkService()
	return options
}

func registerSessionContextRoutes(handle extension.HTTPHandleFunc, options SessionContextRouteOptions) {
	registerSessionDetectiveRoutes(handle, options)
	const prefix = "/v0/datatug/session-context"
	for _, path := range []string{"/capabilities", "/sessions", "/sessions/:id", "/operations/:id", "/inputs/:id", "/runs/:id", "/sessions/:id/runs", "/sessions/:id/messages", "/sessions/:id/entries/:entryId/revisions", "/sessions/:id/entries/:entryId/revisions/:revisionId"} {
		handle(http.MethodGet, prefix+path, sessionContextHandler(options, prefix))
	}
	handle(http.MethodPost, prefix+"/commands", sessionContextHandler(options, prefix))
}

func sessionContextHandler(options SessionContextRouteOptions, prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Resolve == nil {
			sessionContextError(w, sessioncontext.ErrUnavailable)
			return
		}
		requestOptions := verify.NoContentAuthRequired
		if r.Method == http.MethodPost {
			requestOptions = verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(4<<20))
		}
		ctx, err := verifyAuthenticatedRequest(w, r, requestOptions)
		if err != nil {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			sharedProjectError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		q, parseErr := url.ParseQuery(r.URL.RawQuery)
		if parseErr != nil {
			sessionContextError(w, sessioncontext.ErrInvalid)
			return
		}
		for key, values := range q {
			if len(values) != 1 || !sessionContextQueryKey(key) {
				sessionContextError(w, sessioncontext.ErrInvalid)
				return
			}
		}
		if _, limitErr := sessionContextPageLimit(q); limitErr != nil {
			sessionContextError(w, sessioncontext.ErrInvalid)
			return
		}
		service, principal, caps, err := options.Resolve(ctx, actor, SessionContextProject{Storage: q.Get("storage"), Project: q.Get("project"), Branch: q.Get("branch"), SpaceID: q.Get("spaceID")})
		if err != nil {
			sessionContextError(w, err)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, prefix)
		if path != "/capabilities" && (q.Get("databaseId") != principal.DatabaseID || q.Get("projectId") != principal.ProjectID) {
			sessionContextError(w, sessioncontext.ErrForbidden)
			return
		}
		var result any
		switch {
		case r.Method == http.MethodGet && path == "/capabilities":
			caps.ActorID = principal.Actor
			result = caps
		case r.Method == http.MethodGet && path == "/sessions":
			limit, _ := sessionContextPageLimit(q)
			page, listErr := service.ListSessions(ctx, principal, q.Get("cursor"), limit)
			err = listErr
			if err == nil && options.ActiveSessions != nil && caps.OperationScope != nil {
				source := datatug.ProjectLifecycleScope{ActorID: actor, Storage: q.Get("storage"), Project: q.Get("project"), SpaceID: q.Get("spaceID"), Branch: q.Get("branch")}
				page.Items, err = options.ActiveSessions(ctx, source, *caps.OperationScope, page.Items)
			}
			result = page
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/sessions/") && strings.Contains(path, "/revisions/"):
			parts := strings.Split(strings.TrimPrefix(path, "/sessions/"), "/")
			if len(parts) != 5 || parts[1] != "entries" || parts[3] != "revisions" {
				sessionContextError(w, sessioncontext.ErrInvalid)
				return
			}
			result, err = service.ReadEntryRevision(ctx, principal, parts[0], parts[2], parts[4])
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/sessions/") && strings.HasSuffix(path, "/revisions"):
			parts := strings.Split(strings.TrimPrefix(path, "/sessions/"), "/")
			if len(parts) != 4 || parts[1] != "entries" {
				sessionContextError(w, sessioncontext.ErrInvalid)
				return
			}
			limit, _ := sessionContextPageLimit(q)
			result, err = service.ListEntryRevisions(ctx, principal, parts[0], parts[2], q.Get("cursor"), limit)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/sessions/") && (strings.HasSuffix(path, "/runs") || strings.HasSuffix(path, "/messages")):
			parts := strings.Split(strings.TrimPrefix(path, "/sessions/"), "/")
			limit, _ := sessionContextPageLimit(q)
			if len(parts) != 2 {
				sessionContextError(w, sessioncontext.ErrInvalid)
				return
			}
			if parts[1] == "runs" {
				result, err = service.ListRuns(ctx, principal, parts[0], q.Get("cursor"), limit)
			} else {
				result, err = service.ListMessages(ctx, principal, parts[0], q.Get("cursor"), limit)
			}
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/runs/"):
			result, err = service.ReadRun(ctx, principal, strings.TrimPrefix(path, "/runs/"))
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/inputs/"):
			input, revisions, inputErr := service.ReadInput(ctx, principal, strings.TrimPrefix(path, "/inputs/"))
			err = inputErr
			result = struct {
				Input     sessioncontext.InputSnapshot   `json:"input"`
				Revisions []sessioncontext.EntryRevision `json:"revisions"`
			}{input, revisions}
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/sessions/"):
			result, err = service.GetSnapshot(ctx, principal, strings.TrimPrefix(path, "/sessions/"))
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/operations/"):
			result, err = service.ReadOperation(ctx, principal, strings.TrimPrefix(path, "/operations/"))
		case r.Method == http.MethodPost && path == "/commands":
			var command sessioncontext.Command
			body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
			if readErr != nil || apicontract.DecodeStrict(body, &command) != nil {
				sessionContextError(w, sessioncontext.ErrInvalid)
				return
			}
			result, err = service.Execute(ctx, principal, command)
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			sessionContextError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, result)
	}
}
func sessionContextError(w http.ResponseWriter, err error) {
	status, code := http.StatusServiceUnavailable, "session_context_unavailable"
	switch {
	case errors.Is(err, sessioncontext.ErrInvalid):
		status, code = http.StatusBadRequest, "invalid_request"
	case errors.Is(err, sessioncontext.ErrForbidden):
		status, code = http.StatusForbidden, "access_denied"
	case errors.Is(err, sessioncontext.ErrNotFound):
		status, code = http.StatusNotFound, "not_found"
	case errors.Is(err, sessioncontext.ErrConflict):
		status, code = http.StatusConflict, "version_conflict"
	case errors.Is(err, sessioncontext.ErrReadOnly):
		status, code = http.StatusConflict, "session_read_only"
	}
	sharedProjectError(w, status, code)
}

func sessionContextQueryKey(key string) bool {
	switch key {
	case "storage", "project", "spaceID", "branch", "databaseId", "projectId", "cursor", "limit":
		return true
	}
	return false
}

func admittedChinookSample(ctx context.Context, snapshot *githubstore4datatug.ProjectSnapshot) bool {
	body, err := snapshot.ReadFile(ctx, "connections/demo-db.json")
	if err != nil {
		return false
	}
	return admittedChinookCatalog(body)
}

func admittedChinookCatalog(body []byte) bool {
	if len(body) > 256<<10 {
		return false
	}
	var catalog struct {
		Format      string `json:"format"`
		Connections []struct {
			ID             string `json:"id"`
			Dataset        string `json:"dataset"`
			Storage        string `json:"storage"`
			Readiness      string `json:"readiness"`
			Source         string `json:"source"`
			FixtureSHA256  string `json:"fixtureSha256"`
			BrowserFixture struct {
				URL   string `json:"url"`
				Bytes int64  `json:"bytes"`
			} `json:"browserFixture"`
		} `json:"connections"`
	}
	if json.Unmarshal(body, &catalog) != nil || catalog.Format != datatug.ConnectionCatalogFormat {
		return false
	}
	count := 0
	for _, c := range catalog.Connections {
		if c.ID == "chinook-sqlite" {
			count++
			if c.Dataset != "chinook" || c.Storage != "sqlite" || c.Readiness != "public-api" || c.Source != "https://demodb.dev/ovdb/v1/databases/chinook" || c.FixtureSHA256 != "7651ba378ac2fcd0dfc3c66fb101f7a7eed3ba39a612ec642b96e20702061f15" || (c.BrowserFixture.URL != "https://chinook.demodb.dev/data/chinook.sqlite" && c.BrowserFixture.URL != "/assets/showcase/chinook.sqlite") || c.BrowserFixture.Bytes != 1007616 {
				return false
			}
		}
	}
	return count == 1
}
func chinookInvoiceSubject(scope sessioncontext.Scope) SessionContextSubject {
	const root = "https://github.com/demo-db/chinook/blob/95d14a11256f8db512d5ecd7ea5be56e01d51781/model/"
	return SessionContextSubject{ID: "chinook-invoice-id", Label: "Invoice ID", Type: apicontract.ValueTypeInteger, Shape: "scalar", Scope: scope, Subject: sessioncontext.Subject{ConceptID: "invoice", FieldID: "InvoiceId", FieldMappingRef: root + "chinook.modelspec.json#/records/Invoice/fields/InvoiceId", ModelRef: "modelspec:///chinook.Invoice", ModelRevision: "19be3e0f575e14aa999769da79ba3ecb7fe3cb7e6a7dee151399dcbebfc56a7b", GraphResource: root + "chinook.meaning.yaml", GraphRevision: "08070167da1626c3fd51f6555e846cd8aa1aa068a533db45c53394127bb0fcad", Record: "Invoice", Fields: []string{"InvoiceId"}}}
}

func declaredChinookEnvironment(env *datatug.Environment) bool {
	for _, server := range env.DbServers {
		if server == nil || (server.Driver != "sqlite3" && server.Driver != "sqlite") {
			continue
		}
		for _, catalog := range server.Catalogs {
			if catalog == "chinook" || catalog == "chinook-local" {
				return true
			}
		}
	}
	return false
}

func sessionContextPageLimit(q url.Values) (int, error) {
	if q.Get("limit") == "" {
		return 100, nil
	}
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit < 1 || limit > 100 {
		return 0, sessioncontext.ErrInvalid
	}
	return limit, nil
}

var authorizeSessionContextProject = func(ctx context.Context, shared *facade4datatug.SharedProjectService, actor, spaceID, projectID string) error {
	return shared.AuthorizeSessionContextProject(ctx, actor, spaceID, projectID)
}

var demoSessionEnvironments = func(ctx context.Context, shared *facade4datatug.SharedProjectService, actor, spaceID, projectID string) ([]string, error) {
	if shared == nil {
		return nil, facade4datatug.ErrSharedProjectUnauthorized
	}
	return shared.SessionContextDemoEnvironments(ctx, actor, spaceID, projectID)
}

var embeddedDemoSessionScope = facade4datatug.EmbeddedDemoSessionScope
var newSessionService = sessioncontext.NewService
var sessionOperationScopeFor = facade4datatug.SessionOperationScopeFor

// An operator catalog always takes precedence. The fallback has no arbitrary
// environment or project-name defaults: private demo admission owns both.
func privateDemoSessionEnvironments(ctx context.Context, shared *facade4datatug.SharedProjectService, actor string, selected SessionContextProject) ([]SessionContextEnvironment, error) {
	admitted, err := demoSessionEnvironments(ctx, shared, actor, selected.SpaceID, selected.ProjectID)
	if err != nil {
		return nil, err
	}
	if len(admitted) == 0 {
		return nil, nil
	}
	catalog, err := sharedPublicConnectionCatalog()
	if err != nil || !admittedChinookCatalog(catalog) {
		return nil, sessioncontext.ErrUnavailable
	}
	environments := admittedDemoSessionEnvironments(selected, admitted)
	for _, environment := range admitted {
		scope, subject, err := embeddedDemoSessionScope(selected.SpaceID, selected.ProjectID, environment)
		if err != nil {
			return nil, sessioncontext.ErrUnavailable
		}
		environments = append(environments, SessionContextEnvironment{EnvironmentID: scope.EnvironmentID, IdentityDomain: scope.IdentityDomain, Title: "Embedded demo invoices", Subjects: []SessionContextSubject{{ID: "embedded-demo-invoice-id", Label: "Embedded demo invoice", Type: apicontract.ValueTypeInteger, Shape: "scalar", Scope: scope, Subject: subject}}})
		environments[len(environments)-1].QuerySources = []SessionContextQuerySource{{Kind: "hosted-embedded", Origin: facade4datatug.HostedEmbeddedDemoOrigin, DatabaseID: "invoices-db", FixtureSHA256: "5723af1dacdb00392e96d04945b99a96f9a9a764cf9410b5a42d2775c9bec320", CatalogRevision: subject.ModelRevision}}
	}
	return environments, nil
}

func sharedSessionEnvironments(ctx context.Context, shared *facade4datatug.SharedProjectService, actor string, selected SessionContextProject, catalog SessionContextCatalog) ([]SessionContextEnvironment, error) {
	if catalog != nil {
		configured, err := catalog(ctx, selected)
		if err != nil || len(configured) > 0 {
			return configured, err
		}
	}
	return privateDemoSessionEnvironments(ctx, shared, actor, selected)
}

func admittedDemoSessionEnvironments(selected SessionContextProject, admitted []string) []SessionContextEnvironment {
	environments := make([]SessionContextEnvironment, 0, len(admitted))
	for _, id := range admitted {
		digest := sha256.Sum256([]byte(selected.Storage + "\x00" + selected.SpaceID + "\x00" + selected.ProjectID + "\x00" + id + "\x00" + template4datatug.DemoProjectCommit))
		scope := sessioncontext.Scope{EnvironmentID: id, IdentityDomain: "source-" + hex.EncodeToString(digest[:16])}
		environments = append(environments, SessionContextEnvironment{EnvironmentID: id, IdentityDomain: scope.IdentityDomain, Title: "Chinook invoices", Subjects: []SessionContextSubject{chinookInvoiceSubject(scope)}})
		environments[len(environments)-1].QuerySources = []SessionContextQuerySource{{Kind: "public-sqlite", ConnectionID: "chinook-sqlite", DatabaseID: "chinook", FixtureSHA256: "7651ba378ac2fcd0dfc3c66fb101f7a7eed3ba39a612ec642b96e20702061f15"}}
	}
	return environments
}

// Rebind the Work source catalog whenever the host composes a native source adapter.
func (o *SessionContextRouteOptions) refreshWorkService() {
	if o.workFactory != nil {
		o.Work = o.workFactory(o.Resolve)
	}
}
