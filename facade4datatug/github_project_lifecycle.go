package facade4datatug

import (
	"context"
	"fmt"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
)

// SetGitHubProjectArchived changes visibility in the caller's existing DataTug
// project index. It never archives the repository or changes provider access.
// The saved branch must match, preventing a stale tab from changing another
// registered branch of the same repository folder.
func (f Facade) SetGitHubProjectArchived(ctx context.Context, userID, projectID, branch string, archived bool) error {
	if err := validateLifecycleCall(userID, projectID); err != nil {
		return err
	}
	return f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		indexRecord, index, exists, err := readProjectIndex(ctx, tx, userID)
		if err != nil {
			return err
		}
		if !exists {
			return ErrProjectNotFound
		}
		store := index.Stores[models4datatug.GithubStoreID]
		if store == nil || store.Projects[projectID] == nil {
			return ErrProjectNotFound
		}
		brief := store.Projects[projectID]
		if brief.Branch != branch {
			return ErrSharedProjectConflict
		}
		if brief.Archived == archived {
			return nil
		}
		if err := tx.Update(ctx, indexRecord.Key(), []update.Update{
			update.ByFieldPath([]string{"stores", models4datatug.GithubStoreID, "projects", projectID, "archived"}, archived),
		}); err != nil {
			return fmt.Errorf("failed to update GitHub project visibility: %w", err)
		}
		return nil
	})
}
