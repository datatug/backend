package facade4datatug

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type GitHubMeaningAuthority interface {
	AuthorizeGitHubProjectWrite(context.Context, string, int64, string, string, string) (GitHubProjectAccess, error)
}
type GitHubMeaningRepository interface {
	Scope() GitHubCreateRepositoryScope
	ChangeMeanings(context.Context, string, string, string, string, datatug.ProjectMeaningWrite, func() error) (datatug.ProjectMeaningAck, error)
}

func MeaningActorOperationID(actor, operation string, scope ...string) string {
	// Git blobs may be copied across branches/projects. Their receipts must
	// remain bound to the original namespace as well as actor and payload.
	encoded, _ := json.Marshal(append([]string{operation}, scope...))
	return models4datatug.DetectiveProjectScopeKey("meaning-operation", actor, string(encoded))
}
func ChangeGitHubProjectMeanings(ctx context.Context, authority GitHubMeaningAuthority, actor string, repositoryID int64, owner, name, folder, branch string, request datatug.ProjectMeaningWrite, repository GitHubMeaningRepository) (datatug.ProjectMeaningAck, error) {
	var empty datatug.ProjectMeaningAck
	if sharedProjectPortAbsent(authority) || sharedProjectPortAbsent(repository) || actor == "" || branch == "" || len(request.OperationID) < 8 || len(request.OperationID) > 128 {
		return empty, ErrGitHubQueryInvalid
	}
	scope := repository.Scope()
	if scope.ActorID != actor || scope.RepositoryID != repositoryID || scope.Permission != "write" || !strings.EqualFold(scope.Owner, owner) || !strings.EqualFold(scope.Name, name) {
		return empty, ErrSharedProjectUnauthorized
	}
	access, err := authority.AuthorizeGitHubProjectWrite(ctx, actor, repositoryID, owner, name, folder)
	if err != nil {
		return empty, err
	}
	return repository.ChangeMeanings(ctx, folder, models4datatug.NewGithubProjectID(owner, name, folder), access.SharedProjectID, branch, request, func() error {
		current, err := authority.AuthorizeGitHubProjectWrite(ctx, actor, repositoryID, owner, name, folder)
		if err != nil {
			return err
		}
		if current.SpaceID != access.SpaceID || current.SharedProjectID != access.SharedProjectID || current.Binding != access.Binding {
			return ErrSharedProjectUnauthorized
		}
		return nil
	})
}
