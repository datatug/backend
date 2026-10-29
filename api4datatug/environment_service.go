package api4datatug

import (
	"context"
	"encoding/json"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"reflect"
	"strings"
)

// NewEnvironmentRouteService composes the existing authenticated hosted and
// provider boundaries without granting writes from query-save capabilities.
func NewEnvironmentRouteService(hosted *facade4datatug.SharedProjectService, github GitHubProjectRouteOptions) EnvironmentRouteService {
	return &environmentRouteService{hosted: hosted, github: github}
}

// RebindEnvironmentRouteService replaces only this package's known owning
// wrapper at startup. It never mutates a wrapper already serving requests and
// cannot infer ownership of an opaque custom implementation or override port.
func RebindEnvironmentRouteService(existing EnvironmentRouteService, expectedOldProject, newProject *facade4datatug.SharedProjectService, newGitHubOptions GitHubProjectRouteOptions) (EnvironmentRouteService, error) {
	current, ok := existing.(*environmentRouteService)
	if !ok || current == nil || expectedOldProject == nil || newProject == nil || current.hosted != expectedOldProject || current.github.serviceOverride != nil || current.github.Service != nil && current.github.Service != expectedOldProject || newGitHubOptions.Service != newProject || newGitHubOptions.serviceOverride != nil {
		return nil, facade4datatug.ErrEnvironmentInvalid
	}
	return NewEnvironmentRouteService(newProject, newGitHubOptions), nil
}

type environmentRouteService struct {
	hosted *facade4datatug.SharedProjectService
	github GitHubProjectRouteOptions
}

func (s *environmentRouteService) githubScope(ctx context.Context, actor string, scope dto.EnvironmentScope, readSnapshot bool) (dto.EnvironmentScope, *githubstore4datatug.ProjectSnapshot, error) {
	repo, owner, folder, ok := parseGitHubProjectKey(scope.ProjectID)
	if !ok || scope.StoreID != "github.com" && scope.StoreID != "github" || s.github.provider() == nil || s.hosted == nil {
		return scope, nil, facade4datatug.ErrEnvironmentInvalid
	}
	selected, client, access, err := authorizeRegisteredGitHubProject(ctx, s.github, actor, repo, owner, folder)
	if err != nil {
		return scope, nil, err
	}
	if scope.SpaceID != nil && *scope.SpaceID != access.SpaceID {
		return scope, nil, facade4datatug.ErrEnvironmentInvalid
	}
	resolved := selected.DefaultBranch
	if scope.Branch != nil {
		resolved = *scope.Branch
	} else if scope.AuthorityID != "" && scope.ResolvedBranch != nil {
		resolved = *scope.ResolvedBranch
	}
	if resolved == "" {
		return scope, nil, facade4datatug.ErrEnvironmentInvalid
	}
	expected := scope
	expected.StoreID = "github.com"
	expected.AuthorityID = "datatug-cloud:github/1"
	expected.ResolvedBranch = &resolved
	expected.RepositoryID = &selected.ID
	expected.Owner = &selected.Owner
	expected.Repository = &selected.Name
	expected.Folder = &folder
	if scope.AuthorityID != "" && (scope.AuthorityID != expected.AuthorityID || !reflect.DeepEqual(scope.ResolvedBranch, expected.ResolvedBranch) || !reflect.DeepEqual(scope.RepositoryID, expected.RepositoryID) || !reflect.DeepEqual(scope.Owner, expected.Owner) || !reflect.DeepEqual(scope.Repository, expected.Repository) || !reflect.DeepEqual(scope.Folder, expected.Folder)) {
		return scope, nil, facade4datatug.ErrEnvironmentInvalid
	}
	if !readSnapshot {
		return expected, nil, nil
	}
	snapshot, err := githubstore4datatug.OpenProjectSnapshot(ctx, client, folder, resolved)
	if err != nil {
		return expected, nil, err
	}
	summary, err := snapshot.ProjectSummary(ctx)
	if err != nil {
		return expected, nil, err
	}
	var identity struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(summary, &identity) != nil || identity.ID != access.SharedProjectID {
		return expected, nil, githubstore4datatug.ErrInvalidProjectSnapshot
	}
	return expected, snapshot, nil
}
func (s *environmentRouteService) ReadEnvironmentState(ctx context.Context, actor string, scope dto.EnvironmentScope) (*dto.EnvironmentState, error) {
	if scope.StoreID == models4datatug.FirestoreStoreID {
		return s.hosted.ReadEnvironmentState(ctx, actor, scope)
	}
	resolved, snapshot, err := s.githubScope(ctx, actor, scope, true)
	if err != nil {
		return nil, err
	}
	write := false
	if _, err = s.hosted.AuthorizeGitHubProjectWrite(ctx, actor, *resolved.RepositoryID, *resolved.Owner, *resolved.Repository, *resolved.Folder); err == nil {
		provider, err := s.githubEnvironmentProvider(ctx, actor)
		if err == nil {
			_, err = githubstore4datatug.AuthorizeEnvironmentRepository(ctx, provider, actor, *resolved.RepositoryID, *resolved.Owner, *resolved.Repository)
			write = err == nil
		}
	}
	return snapshot.EnvironmentState(ctx, actor, resolved, write)
}
func (s *environmentRouteService) mutation(ctx context.Context, actor string, mutation dto.EnvironmentMutation, kind, name string, order []string) (*dto.EnvironmentOperationResult, error) {
	scope, _, err := s.githubScope(ctx, actor, mutation.Scope, false)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(scope, mutation.Scope) {
		return nil, facade4datatug.ErrEnvironmentInvalid
	}
	provider, err := s.githubEnvironmentProvider(ctx, actor)
	if err != nil {
		return nil, err
	}
	repo, err := githubstore4datatug.AuthorizeEnvironmentRepository(ctx, provider, actor, *scope.RepositoryID, *scope.Owner, *scope.Repository)
	if err != nil {
		return nil, err
	}
	return s.hosted.MutateGitHubEnvironment(ctx, actor, mutation, kind, name, order, repo)
}
func (s *environmentRouteService) CreateEnvironment(ctx context.Context, actor string, r dto.CreateEnvironmentRequest) (*dto.EnvironmentOperationResult, error) {
	if r.Scope.StoreID == models4datatug.FirestoreStoreID {
		return s.hosted.CreateEnvironment(ctx, actor, r)
	}
	return s.mutation(ctx, actor, r.EnvironmentMutation, "create-environment", strings.TrimSpace(r.Name), nil)
}
func (s *environmentRouteService) SaveEnvironmentOrder(ctx context.Context, actor string, r dto.SaveEnvironmentOrderRequest) (*dto.EnvironmentOperationResult, error) {
	if r.Scope.StoreID == models4datatug.FirestoreStoreID {
		return s.hosted.SaveEnvironmentOrder(ctx, actor, r)
	}
	return s.mutation(ctx, actor, r.EnvironmentMutation, "save-environment-order", "", r.EnvironmentOrder)
}
func (s *environmentRouteService) EnvironmentOperationStatus(ctx context.Context, actor string, r dto.EnvironmentOperationStatusRequest) (*dto.EnvironmentOperationResult, error) {
	if r.Scope.StoreID == models4datatug.FirestoreStoreID {
		return s.hosted.EnvironmentOperationStatus(ctx, actor, r)
	}
	scope, _, err := s.githubScope(ctx, actor, r.Scope, false)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(scope, r.Scope) {
		return nil, facade4datatug.ErrEnvironmentInvalid
	}
	provider, err := s.githubEnvironmentProvider(ctx, actor)
	if err != nil {
		return nil, err
	}
	repo, err := githubstore4datatug.AuthorizeEnvironmentReadRepository(ctx, provider, actor, *scope.RepositoryID, *scope.Owner, *scope.Repository)
	if err != nil {
		return nil, err
	}
	result, err := s.hosted.ReconcileGitHubEnvironmentStatus(ctx, actor, r, repo)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *environmentRouteService) githubEnvironmentProvider(ctx context.Context, actor string) (*githubauth4datatug.Provider, error) {
	if s.github.ProviderSet.GitHubApp != nil || s.github.ProviderSet.OAuthApp != nil {
		return s.github.ProviderSet.ForUser(ctx, actor)
	}
	if s.github.Provider == nil {
		return nil, githubauth4datatug.ErrGitHubAppNotConfigured
	}
	return s.github.Provider, nil
}
func (s *environmentRouteService) ReadPublicEnvironmentState(ctx context.Context, scope dto.EnvironmentScope) (*dto.EnvironmentState, error) {
	repo, owner, folder, ok := parseGitHubProjectKey(scope.ProjectID)
	if !ok || scope.StoreID != "github.com" && scope.StoreID != "github" {
		return nil, facade4datatug.ErrEnvironmentInvalid
	}
	return githubstore4datatug.PublicEnvironmentState(ctx, scope, owner, repo, folder)
}
