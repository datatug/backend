package facade4datatug

import (
	"context"
	"sort"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// ListSharedProjectQueryFolders projects explicit declarations, including empty
// copied folders. It does not change direct access to contained definitions.
func (s *SharedProjectService) ListSharedProjectQueryFolders(ctx context.Context, actor, space, project string) ([]string, error) {
	if s == nil || !validSharedProjectQueryRequest(ctx, actor, space, project) {
		return nil, ErrSharedProjectQueryInvalid
	}
	out := []string{}
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.readProjectAccessAdmittingPrivateOwner(ctx, tx, actor, space, project, false); err != nil {
			return err
		}
		r, p := m.NewSharedProjectRecord(space, project)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		if len(p.QueryFolders) > 1000 {
			return ErrSharedProjectQueryUnavailable
		}
		for folder := range p.QueryFolders {
			if validSharedQueryLocation(folder, "placeholder") != nil {
				return ErrSharedProjectQueryUnavailable
			}
			archived, err := projectObjectArchived(ctx, tx, space, project, datatug.ProjectObjectRef{Kind: "query-folder", ID: folder})
			if err != nil {
				return err
			}
			if !archived {
				out = append(out, folder)
			}
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}
