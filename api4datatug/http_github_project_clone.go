package api4datatug

import (
	"context"
	"errors"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/backend/models4datatug"
)

var clonePublicDemo = githubstore4datatug.ClonePublicDemo

func (o GitHubProjectRouteOptions) readCloneSource(ctx context.Context, actor string, source models4datatug.GitHubProjectCloneSource) (map[string][]byte, error) {
	publicDemo := source.RepositoryID == 330379815 && source.Owner == "datatug" && source.Name == "datatug-demo-project" && source.Folder == "demo-project-1"
	if publicDemo {
		files, err := clonePublicDemo(ctx, source.Commit, source.Tree)
		if err != nil {
			return nil, facade4datatug.ClassifyGitHubProjectCreateError("public_source_read", facade4datatug.ErrGitHubProjectInvalid, err)
		}
		return files, nil
	}
	provider := o.provider()
	if provider == nil {
		return nil, facade4datatug.ErrSharedProjectUnauthorized
	}
	if _, err := o.service().ResolveGitHubProject(ctx, actor, source.RepositoryID, source.Owner, source.Name, source.Folder); err != nil {
		return nil, facade4datatug.ClassifyGitHubProjectCreateError("source_membership", facade4datatug.ErrSharedProjectUnauthorized, err)
	}
	client, err := provider.AuthorizeReadRepository(ctx, actor, githubauth4datatug.RepositoryRef{ID: source.RepositoryID, Owner: source.Owner, Name: source.Name})
	if err != nil {
		return nil, facade4datatug.ClassifyGitHubProjectCreateError("source_authorization", facade4datatug.ErrSharedProjectUnauthorized, err)
	}
	scope := client.Scope()
	if scope.FirebaseUID != actor || scope.Repository.ID != source.RepositoryID || !strings.EqualFold(scope.Repository.Owner, source.Owner) || !strings.EqualFold(scope.Repository.Name, source.Name) {
		return nil, facade4datatug.ErrSharedProjectUnauthorized
	}
	snapshot, err := githubstore4datatug.OpenProjectSnapshotAtHead(ctx, client, source.Folder, source.Branch, source.Commit)
	if err != nil {
		return nil, facade4datatug.ClassifyGitHubProjectCreateError("source_snapshot", facade4datatug.ErrGitHubProjectInvalid, err)
	}
	files, err := snapshot.PrivateCloneFiles(ctx, source.Tree)
	if errors.Is(err, githubstore4datatug.ErrCloneSourceTooLarge) {
		return nil, facade4datatug.ClassifyGitHubProjectCreateError("source_files", facade4datatug.ErrGitHubSourceTooLarge, err)
	}
	if err != nil {
		return nil, facade4datatug.ClassifyGitHubProjectCreateError("source_files", facade4datatug.ErrGitHubProjectInvalid, err)
	}
	return files, nil
}
