package api4datatug

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

type hostedFavoriteTarget interface {
	PrepareFavoriteTarget(context.Context, dal.ReadwriteTransaction, string, m.FavoriteProject, m.Favorite) (func() error, error)
}

func favoriteAdmissionForOptions(options RouteOptions) facade4datatug.FavoriteTargetAdmission {
	return func(ctx context.Context, tx dal.ReadwriteTransaction, actor string, project m.FavoriteProject, item m.Favorite) (func() error, error) {
		if project.StoreID == m.FirestoreStoreID {
			if service, ok := options.SharedProjectQueries.Service.(hostedFavoriteTarget); ok {
				return service.PrepareFavoriteTarget(ctx, tx, actor, project, item)
			}
			return nil, facade4datatug.ErrFavoriteTargetUnavailable
		}
		if project.SpaceID != "" {
			return nil, facade4datatug.ErrFavoriteTargetUnavailable
		}
		repo, owner, folder, ok := parseGitHubProjectKey(project.ProjectID)
		if !ok {
			return nil, facade4datatug.ErrFavoriteTargetUnavailable
		}
		scope := dto.EnvironmentScope{StoreID: "github.com", ProjectID: project.ProjectID}
		if project.Branch != "" {
			scope.Branch = &project.Branch
		}
		snapshot, _, err := githubstore4datatug.OpenPublicProjectSnapshot(ctx, scope, owner, repo, folder)
		if err != nil {
			// Private repositories require the existing registered-project and
			// current GitHub read authority. No private-to-public downgrade.
			if options.GitHubProjects.provider() == nil || options.GitHubProjects.service() == nil {
				return nil, facade4datatug.ErrFavoriteTargetUnavailable
			}
			selected, client, access, accessErr := authorizeRegisteredGitHubProject(ctx, options.GitHubProjects, actor, repo, owner, folder)
			if accessErr != nil {
				return nil, accessErr
			}
			branch := project.Branch
			if branch == "" {
				branch = selected.DefaultBranch
			}
			snapshot, err = githubstore4datatug.OpenProjectSnapshot(ctx, client, folder, branch)
			if err != nil {
				return nil, err
			}
			summary, err := snapshot.ProjectSummary(ctx)
			if err != nil {
				return nil, err
			}
			var identity struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(summary, &identity) != nil || identity.ID != access.SharedProjectID {
				return nil, facade4datatug.ErrFavoriteTargetUnavailable
			}
		}
		switch item.Type {
		case "board":
			_, err = snapshot.Board(ctx, item.ID)
		case "card":
			_, err = snapshot.Card(ctx, item.ID)
		case "query":
			parts := strings.Split(item.ID, "/")
			folder := "~"
			if len(parts) > 1 {
				folder = strings.Join(parts[:len(parts)-1], "/")
			}
			_, err = snapshot.ReadQueryRevision(ctx, folder, parts[len(parts)-1])
		case "meaning":
			document, e := snapshot.MeaningDocument(ctx)
			err = e
			if err == nil && !facade4datatug.FavoriteMeaningExists(document, item.ID) {
				err = facade4datatug.ErrFavoriteTargetUnavailable
			}
		default:
			err = facade4datatug.ErrFavoriteTargetUnavailable
		}
		if err != nil {
			return nil, err
		}
		// This validates a navigation reference only. External Git writers are
		// not fenced by this transaction, so GitHub lifecycle remains unknown.
		return func() error { return ctx.Err() }, nil
	}
}
