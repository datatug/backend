package api4datatug

import (
	"context"
	"encoding/json"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"strings"
)

func (a quickSearchAuthority) ReadMetadata(ctx context.Context, actor string, access qs.Access, environment string) (qs.MetadataSnapshot, error) {
	if access.Scope.Storage == "firestore" {
		return a.detective.ReadQuickSearchMetadata(ctx, actor, access.Scope.SpaceID, access.Scope.Project, environment)
	}
	snapshot, e := a.openMetadataSnapshot(ctx, actor, access)
	if e != nil {
		return qs.MetadataSnapshot{}, e
	}
	result, e := snapshot.SearchMetadata(ctx)
	if e != nil {
		return qs.MetadataSnapshot{}, e
	}
	if environment != "" {
		found := false
		for _, d := range result.Documents {
			if d.Kind == "environment" && d.Reference.EnvironmentID == environment {
				found = true
			}
		}
		if !found {
			return qs.MetadataSnapshot{}, qs.ErrDenied
		}
	}
	final, e := a.openMetadataSnapshot(ctx, actor, access)
	if e != nil {
		return qs.MetadataSnapshot{}, e
	}
	if final.Head != snapshot.Head {
		return qs.MetadataSnapshot{}, qs.ErrConflict
	}
	return result, nil
}
func (a quickSearchAuthority) openMetadataSnapshot(ctx context.Context, actor string, access qs.Access) (*githubstore4datatug.ProjectSnapshot, error) {
	if actor == "" || a.github.provider() == nil {
		return nil, qs.ErrDenied
	}
	scope := access.Scope
	if access.Audience != "public" {
		snapshot, e := openAuthorizedGitHubSnapshot(ctx, a.github, actor, access.GitHubName+"@"+access.GitHubOwner+"@"+scope.Project, scope.Branch, scope.RepositoryID)
		if e != nil {
			return nil, qs.ErrDenied
		}
		return snapshot, nil
	}
	selected, e := a.github.provider().ResolveRepositoryByName(ctx, actor, access.GitHubOwner, access.GitHubName)
	if e != nil || selected.ID != scope.RepositoryID || !strings.EqualFold(selected.Owner, access.GitHubOwner) || !strings.EqualFold(selected.Name, access.GitHubName) {
		return nil, qs.ErrDenied
	}
	client, e := a.github.provider().AuthorizeReadRepository(ctx, actor, githubauth4datatug.RepositoryRef{ID: selected.ID, Owner: selected.Owner, Name: selected.Name})
	if e != nil {
		return nil, qs.ErrDenied
	}
	snapshot, e := githubstore4datatug.OpenProjectSnapshot(ctx, client, scope.Project, scope.Branch)
	if e != nil {
		return nil, qs.ErrUnavailable
	}
	b, e := snapshot.ProjectSummary(ctx)
	var manifest struct {
		ID string `json:"id"`
	}
	if e != nil || json.Unmarshal(b, &manifest) != nil || manifest.ID == "" {
		return nil, qs.ErrDenied
	}
	return snapshot, nil
}
