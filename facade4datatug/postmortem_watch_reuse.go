package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"strconv"
)

func (s *PostmortemService) readReusedWatch(ctx context.Context, tx dal.ReadTransaction, actor string, w m.WorkItem, target m.WorkTarget, version string) (watch.Definition, error) {
	var empty watch.Definition
	native, ok := s.Promote.(*NativePostmortemPromoter)
	if !ok || native.Watch == nil {
		return empty, ErrDetectiveUnavailable
	}
	definition, e := native.Watch.readWorkWatch(ctx, tx, actor, WatchCloudScope{SpaceID: w.SpaceID, ProjectID: w.ProjectID, Environment: target.Environment}, target.ID)
	if e != nil {
		return empty, e
	}
	if strconv.FormatInt(definition.Version, 10) != version {
		return empty, ErrDetectiveConflict
	}
	return definition, nil
}
