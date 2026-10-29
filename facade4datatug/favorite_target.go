package facade4datatug

import (
	"context"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// PrepareFavoriteTarget authorizes a project definition reference, not query
// execution or access to a referenced external data source. No target content
// is returned. The exact definition is read in the favorite transaction.
func (s *SharedProjectService) PrepareFavoriteTarget(ctx context.Context, tx dal.ReadwriteTransaction, actor string, project m.FavoriteProject, item m.Favorite) (func() error, error) {
	scope, err := favoriteHostedScope(actor, project)
	if err != nil || s == nil || tx == nil || item.Validate() != nil {
		return nil, ErrFavoriteTargetUnavailable
	}
	if _, err = s.readSharedProjectQueryAccess(ctx, tx, actor, scope.SpaceID, scope.Project, false); err != nil {
		return nil, err
	}
	switch item.Type {
	case "query":
		refs, complete, err := resolveHostedDefinitionReferences(ctx, tx, scope, []datatug.ProjectDefinitionDependency{{Kind: "query", ID: item.ID}})
		if err != nil {
			return nil, err
		}
		if !complete || len(refs) != 1 || refs[0].ID != item.ID {
			return nil, ErrFavoriteTargetUnavailable
		}
	case "board", "card":
		if _, err = loadHostedProjectAsset(ctx, tx, scope.SpaceID, scope.Project, item.Type, item.ID); err != nil {
			return nil, err
		}
	case "meaning":
		_, _, doc, err := readProjectMeanings(ctx, tx, scope.SpaceID, scope.Project)
		if err != nil {
			return nil, err
		}
		if !FavoriteMeaningExists(doc, item.ID) {
			return nil, ErrFavoriteTargetUnavailable
		}
	default:
		// Database browser identities do not yet have a hosted definition
		// resolver. Never reinterpret them as connection IDs.
		return nil, ErrFavoriteTargetUnavailable
	}
	// Favorites are inactive references: an archived target is still a valid
	// saved navigation destination. They block Delete only. The point-read
	// generation serializes against lifecycle writes; it grants no Complete.
	state, err := readProjectLifecycleState(ctx, tx, scope, map[byte]bool{})
	if err != nil {
		return nil, err
	}
	return state.prepareGeneration(ctx, tx, scope, time.Now().UTC())
}

func FavoriteMeaningExists(document datatug.ProjectMeaningsDocument, id string) bool {
	if document.Validate() != nil {
		return false
	}
	for _, entity := range document.Entities {
		if entity.ConceptID == id {
			return true
		}
		for _, field := range entity.Fields {
			if field.ConceptID == id {
				return true
			}
		}
	}
	return false
}
