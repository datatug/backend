package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
)

// Definition metadata may be managed by the current private Cloud owner or
// admitted Cloud contact. This gate is deliberately separate from execution,
// AI, incidents and retained-history authority.
func (s *DetectiveService) definitionMetadataAccess(ctx context.Context, tx dal.ReadTransaction, actor, space, project string, write bool) (sharedProjectQueryAccess, error) {
	if s == nil || s.project == nil {
		return sharedProjectQueryAccess{}, ErrDetectiveUnavailable
	}
	if err := detectiveScope(actor, space, project); err != nil {
		return sharedProjectQueryAccess{}, err
	}
	access, found, err := s.project.readPrivateCloudOwnerAccess(ctx, tx, actor, space, project, write)
	if found || err != nil {
		if err != nil {
			return access, err
		}
		if write {
			if err = s.project.verifyQueryProjectWriteService(ctx, tx, access, s.now().UTC()); err != nil {
				return sharedProjectQueryAccess{}, err
			}
		}
		return access, nil
	}
	return s.detectiveAccess(ctx, tx, actor, space, project, write)
}
