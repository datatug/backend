package facade4datatug

import (
	"context"

	"github.com/dal-go/dalgo/dal"
)

// AuthorizeSessionContextProject applies the existing assigned-contact admission
// to private working context. Ending a paid term does not destroy read access.
// Every transport request, including operation recovery, must call this anew.
func (s *SharedProjectService) AuthorizeSessionContextProject(ctx context.Context, actor, spaceID, projectID string) error {
	if s == nil || !validSharedProjectQueryRequest(ctx, actor, spaceID, projectID) || sharedProjectPortAbsent(s.db) {
		return ErrSharedProjectUnauthorized
	}
	return s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.readSharedProjectQueryAccess(ctx, tx, actor, spaceID, projectID, false)
		if err != nil {
			return err
		}
		if !access.CanRun {
			return ErrSharedProjectUnauthorized
		}
		return nil
	})
}
