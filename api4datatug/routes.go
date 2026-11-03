package api4datatug

import (
	"net/http"

	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/extension"
)

// RegisterHttpRoutes registers the DataTug module's HTTP routes.
//
// ids is the host's adapter for the domain's IDGenerator port; the host supplies
// it at composition time (datatug-cloud, internal/datatug/adapters.go).
//
// Route paths are literal: the host mounts them verbatim, with no module-id or
// /v0/ prefix added. These are the paths the datatug-apps client already calls.
func RegisterHttpRoutes(handle extension.HTTPHandleFunc, ids facade4datatug.IDGenerator) {
	RegisterHttpRoutesWithPlan(handle, ids, PlanRouteOptions{})
}

// RegisterHttpRoutesWithPlan adds the personal plan route with host-injected
// verification and reads. An unbound route fails closed with 503.
func RegisterHttpRoutesWithPlan(handle extension.HTTPHandleFunc, ids facade4datatug.IDGenerator, plan PlanRouteOptions) {
	registerBaseRoutes(handle, ids, plan, GitHubProjectRouteOptions{}, CloudProjectLifecycleRouteOptions{})
}

func registerBaseRoutes(handle extension.HTTPHandleFunc, ids facade4datatug.IDGenerator, plan PlanRouteOptions, github GitHubProjectRouteOptions, lifecycle CloudProjectLifecycleRouteOptions, favoriteAdmission ...facade4datatug.FavoriteTargetAdmission) {
	handle(http.MethodPost, "/v0/datatug/favorites/list", httpFavorites(false))
	handle(http.MethodPost, "/v0/datatug/favorites/set", httpFavorites(true, favoriteAdmission...))
	handle(http.MethodPost, "/v0/datatug/projects/create_project", httpPostCreateProjectByStore(ids, github))
	handle(http.MethodPost, "/v0/datatug/projects/register_github_project", httpPostRegisterGithubProject(ids))
	handle(http.MethodPost, "/v0/datatug/projects/delete_project", httpPostDeleteProject(lifecycle))
	handle(http.MethodPost, "/v0/datatug/projects/archive_project", httpPostArchiveProject(lifecycle))
	handle(http.MethodGet, "/v0/datatug/plan", httpGetPlan(plan))
}

// RouteOptions preserve the existing plan binding and explicitly opt a host
// into the new shared route. Old registration APIs retain their exact routes.
type RouteOptions struct {
	AccessControl         AccessControlRouteOptions
	ProjectLifecycle      ProjectLifecycleRouteOptions
	Postmortems           PostmortemRouteOptions
	Watch                 CloudWatchRouteOptions
	NativeSemantic        NativeSemanticRouteOptions
	Environments          EnvironmentRouteOptions
	QuickSearch           QuickSearchRouteOptions
	Shipping              ShippingRouteOptions
	Plan                  PlanRouteOptions
	SharedProjects        SharedProjectRouteOptions
	CloudProjects         CloudProjectRouteOptions
	SharedProjectAssets   SharedProjectAssetRouteOptions
	SharedProjectMeanings SharedProjectMeaningRouteOptions
	SharedProjectQueries  SharedProjectQueryRouteOptions
	Detective             DetectiveRouteOptions
	HTTPRun               HTTPRunRouteOptions
	QueryActivity         QueryActivityRouteOptions
	GitHubAuthorization   GitHubAuthorizationRouteOptions
	GitHubProjects        GitHubProjectRouteOptions
	SessionContext        SessionContextRouteOptions
	CloudProjectSharing   CloudProjectSharingRouteOptions
	CloudProjectLifecycle CloudProjectLifecycleRouteOptions
}

// RegisterHttpRoutesWithOptions mounts the shared command as well as legacy
// routes. An unbound shared service returns 503 without authentication/storage
// effects. Binding this route requires independently reviewed host composition.
func RegisterHttpRoutesWithOptions(handle extension.HTTPHandleFunc, ids facade4datatug.IDGenerator, options RouteOptions) {
	registerAccessControlRoutes(handle, options.AccessControl)
	handle(http.MethodGet, "/v0/datatug/projects/lifecycle/review", httpGetProjectLifecycle(options.ProjectLifecycle, false))
	handle(http.MethodGet, "/v0/datatug/projects/lifecycle/catalog", httpGetProjectLifecycle(options.ProjectLifecycle, true))
	handle(http.MethodPost, "/v0/datatug/projects/lifecycle/change", httpPostProjectLifecycle(options.ProjectLifecycle))
	registerPostmortemRoutes(handle, options.Postmortems)
	registerCloudWatchRoutes(handle, options.Watch)
	registerNativeSemanticRoutes(handle, options.NativeSemantic)
	registerSessionContextRoutes(handle, options.SessionContext)
	registerWorkRoutes(handle, options.SessionContext.Work)
	registerWorkMigrationRoutes(handle, options.SessionContext.Work)
	RegisterQuickSearchRoutes(handle, options.QuickSearch)
	handle(http.MethodGet, "/v0/datatug/environments/state", httpGetEnvironmentState(options.Environments))
	handle(http.MethodPost, "/v0/datatug/environments/save_order", httpPostEnvironmentOrder(options.Environments))
	handle(http.MethodPost, "/v0/datatug/environment/create_environment", httpPostEnvironmentCreate(options.Environments))
	handle(http.MethodPost, "/v0/datatug/environments/operation_status", httpPostEnvironmentStatus(options.Environments))
	handle(http.MethodPost, "/v0/datatug/shipping/action", httpPostShippingAction(options.Shipping))
	handle(http.MethodGet, "/v0/datatug/shipping/publication", httpGetShippingPublication(options.Shipping))
	handle(http.MethodPost, "/v0/datatug/shipping/publication", httpPostShippingPublication(options.Shipping))
	handle(http.MethodGet, "/v0/datatug/shipping/component", httpGetShippingComponent(options.Shipping))
	handle(http.MethodPost, "/v0/datatug/shipping/component", httpPostShippingComponent(options.Shipping))
	handle(http.MethodGet, "/v0/datatug/shipping/context-scope", httpGetShippingContextScope(options.Shipping))
	handle(http.MethodPost, "/v0/datatug/shipping/evidence/open", httpPostShippingEvidenceOpen(options.Shipping))
	handle(http.MethodGet, "/v0/datatug/shipping/source-operations", httpGetShippingSourceOperations(options.Shipping))
	handle(http.MethodPost, "/v0/datatug/shipping/source-operation/open", httpPostShippingSourceOperationOpen(options.Shipping))
	handle(http.MethodGet, "/v0/datatug/shipping/check-run", httpGetShippingRetained(options.Shipping, true))
	handle(http.MethodGet, "/v0/datatug/shipping/execution", httpGetShippingRetained(options.Shipping, false))
	handle(http.MethodGet, "/v0/datatug/shipping/revision", httpGetShippingRevision(options.Shipping))
	registerBaseRoutes(handle, ids, options.Plan, options.GitHubProjects, options.CloudProjectLifecycle, favoriteAdmissionForOptions(options))
	for _, operation := range []string{"team_projects", "project_teams", "set_project_team"} {
		handle(http.MethodPost, "/v0/datatug/teams/"+operation, httpTeamProjects(options, operation))
	}
	handle(http.MethodPost, "/v0/datatug/projects/space_access_preview", httpSpaceAccess(options, "preview"))
	handle(http.MethodPost, "/v0/datatug/projects/space_access_commit", httpSpaceAccess(options, "commit"))
	handle(http.MethodPost, "/v0/datatug/projects/space_access", httpSpaceAccess(options, "read"))
	handle(http.MethodGet, "/v0/datatug/projects/space_access", httpSpaceAccess(options, "read"))
	handle(http.MethodPost, "/v0/datatug/projects/space_access_admit", httpSpaceAccess(options, "admit"))
	handle(http.MethodGet, "/v0/datatug/projects/create_project/status", httpGetGitHubProjectCreateStatus(options.GitHubProjects))
	handle(http.MethodGet, "/v0/datatug/github/projects/pending-setups", httpGetPendingGitHubProjectSetups(options.GitHubProjects))
	handle(http.MethodGet, "/v0/datatug/projects/query_activity_context", httpGetQueryActivityContext(options.QueryActivity))
	handle(http.MethodPost, "/v0/datatug/projects/query_activity_report", httpPostQueryActivityReport(options.QueryActivity))
	handle(http.MethodPost, "/v0/datatug/projects/create_shared_project", httpPostCreateSharedProject(options.SharedProjects))
	registerCloudProjectRoutes(handle, options.CloudProjects)
	handle(http.MethodGet, "/v0/datatug/projects/ai_eligibility", httpGetSharedProjectAIEligibility(options.SharedProjects))
	registerCloudProjectSharingRoutes(handle, options.CloudProjectSharing)
	handle(http.MethodGet, "/v0/datatug/projects/branches", httpGetGitHubProjectBranches(options.GitHubProjects))
	handle(http.MethodGet, "/v0/datatug/meanings/catalog", httpGetProjectMeanings(options.SharedProjectMeanings, options.GitHubProjects))
	handle(http.MethodGet, "/v0/datatug/meanings/discovery", httpGetProjectMeaningDiscovery(options.SharedProjectMeanings, options.GitHubProjects))
	handle(http.MethodGet, "/v0/datatug/dbservers/discovery_refs", httpGetProjectServerDiscoveryRefs(options.SharedProjectQueries, options.GitHubProjects))
	handle(http.MethodPost, "/v0/datatug/meanings/change", httpPostProjectMeanings(options.SharedProjectMeanings, options.GitHubProjects))
	handle(http.MethodGet, "/v0/datatug/projects/capabilities", httpGetProjectCapabilities(options.GitHubProjects, options.SharedProjectQueries))
	handle(http.MethodGet, "/v0/datatug/projects/project_summary", httpGetProjectSummary(options.GitHubProjects, options.SharedProjectQueries))
	handle(http.MethodGet, "/v0/datatug/boards/all_boards", sharedAssetRead(options.SharedProjectAssets, "board", true, httpGetGitHubAllBoards(options.GitHubProjects)))
	handle(http.MethodGet, "/v0/datatug/boards/board", sharedAssetRead(options.SharedProjectAssets, "board", false, httpGetGitHubBoard(options.GitHubProjects)))
	handle(http.MethodGet, "/v0/datatug/cards/all_cards", sharedAssetRead(options.SharedProjectAssets, "card", true, httpGetGitHubAllCards(options.GitHubProjects)))
	handle(http.MethodGet, "/v0/datatug/cards/card", sharedAssetRead(options.SharedProjectAssets, "card", false, httpGetGitHubCard(options.GitHubProjects)))
	handle(http.MethodGet, "/v0/datatug/entities/all_entities", sharedAssetRead(options.SharedProjectAssets, "entity", true, httpGetGitHubAllEntities(options.GitHubProjects)))
	handle(http.MethodGet, "/v0/datatug/entities/entity", sharedAssetRead(options.SharedProjectAssets, "entity", false, httpGetGitHubEntity(options.GitHubProjects)))
	handle(http.MethodGet, "/v0/datatug/environments/all_environments", httpGetGitHubAllEnvironments(options.GitHubProjects))
	handle(http.MethodGet, "/v0/datatug/projects/connection_catalog", httpGetProjectConnectionCatalog(options.GitHubProjects, options.SharedProjectQueries))
	handle(http.MethodGet, "/v0/datatug/queries/all_queries", httpGetProjectAllQueries(options.GitHubProjects, options.SharedProjectQueries))
	handle(http.MethodGet, "/v0/datatug/queries/query_revision", httpGetProjectQueryRevision(options.GitHubProjects, options.SharedProjectQueries))
	handle(http.MethodPost, "/v0/datatug/boards/save_board", httpPostSharedProjectAsset(options.SharedProjectAssets, "board"))
	handle(http.MethodPost, "/v0/datatug/cards/save_card", httpPostSharedProjectAsset(options.SharedProjectAssets, "card"))
	handle(http.MethodPost, "/v0/datatug/entities/save_entity", httpPostSharedProjectAsset(options.SharedProjectAssets, "entity"))
	handle(http.MethodPost, "/v0/datatug/queries/save_query", httpPostSaveQuery(options.GitHubProjects, options.SharedProjectQueries))
	handle(http.MethodPost, "/v0/datatug/queries/run_query", httpPostHostedQueryRun(options.Detective))
	handle(http.MethodPost, "/v0/datatug/http/run", httpPostHTTPRun(options.HTTPRun))
	handle(http.MethodGet, "/v0/datatug/detective/state", httpGetDetectiveState(options.Detective))
	handle(http.MethodPost, "/v0/datatug/detective/action", httpPostDetectiveAction(options.Detective))
	handle(http.MethodGet, "/v0/datatug/detective/ai_proposals", httpGetDetectiveAIProposals(options.Detective))
	handle(http.MethodPost, "/v0/datatug/detective/ai_proposals", httpPostDetectiveAIGenerate(options.Detective))
	handle(http.MethodPost, "/v0/datatug/detective/ai_review", httpPostDetectiveAIReview(options.Detective))
	handle(http.MethodPost, "/v0/datatug/detective/ai_confirm", httpPostDetectiveAIConfirm(options.Detective))
	handle(http.MethodGet, "/v0/datatug/detective/case_events", httpGetDetectiveCaseEvents(options.Detective))
	handle(http.MethodGet, "/v0/datatug/detective/knowledge_proposals", httpGetDetectiveKnowledgeProposals(options.Detective))
	handle(http.MethodPost, "/v0/datatug/detective/knowledge_proposal_action", httpPostDetectiveKnowledgeAction(options.Detective))
	handle(http.MethodGet, "/v0/datatug/detective/incidents", httpGetDetectiveIncidents(options.Detective))
	handle(http.MethodGet, "/v0/datatug/detective/project_incidents", httpGetDetectiveProjectIncidents(options.Detective))
	handle(http.MethodGet, "/v0/datatug/detective/incident", httpGetDetectiveProjectIncident(options.Detective))
	handle(http.MethodGet, "/v0/datatug/detective/incident_events", httpGetDetectiveIncidentEvents(options.Detective))
	handle(http.MethodPost, "/v0/datatug/detective/incident_action", httpPostDetectiveIncidentAction(options.Detective))
	handle(http.MethodPost, "/v0/datatug/detective/demo_project", httpPostDetectiveDemoProject(options.Detective))
	handle(http.MethodPost, "/v0/datatug/github/authorization/start", httpPostStartGitHubAuthorization(options.GitHubAuthorization))
	handle(http.MethodPost, "/v0/datatug/github/authorization/complete", httpPostCompleteGitHubAuthorization(options.GitHubAuthorization))
	handle(http.MethodGet, "/v0/datatug/github/repositories", httpGetGitHubRepositories(options.GitHubAuthorization))
	handle(http.MethodPost, "/v0/datatug/github/oauth/start", httpPostStartGitHubOAuth(options.GitHubAuthorization))
	handle(http.MethodPost, "/v0/datatug/github/oauth/complete", httpPostCompleteGitHubOAuth(options.GitHubAuthorization))
	handle(http.MethodPost, "/v0/datatug/github/oauth/resolve-repository", httpPostResolveGitHubOAuthRepository(options.GitHubAuthorization))
	handle(http.MethodGet, "/v0/datatug/github/oauth/repositories", httpGetGitHubOAuthRepositories(options.GitHubAuthorization))
}
