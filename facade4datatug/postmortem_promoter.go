package facade4datatug

import (
	"context"
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
	"strconv"
)

type NativePostmortemPromoter struct {
	Detective *DetectiveService
	Watch     *CloudWatchService
}

func NewNativePostmortemPromoter(d *DetectiveService, w *CloudWatchService) *NativePostmortemPromoter {
	return &NativePostmortemPromoter{Detective: d, Watch: w}
}
func (p *NativePostmortemPromoter) Save(ctx context.Context, actor string, item m.WorkItem, proposal m.PostmortemRecommendation, operation string) (m.WorkTarget, string, error) {
	target := m.WorkTarget{Kind: proposal.Kind, StoreID: "firestore", ProjectID: item.ProjectID}
	if p == nil || p.Detective == nil {
		return target, "", ErrDetectiveUnavailable
	}
	switch proposal.Kind {
	case "query":
		var q datatug.QueryDefWithFolderPath
		if json.Unmarshal(proposal.DTO, &q) != nil || validatePostmortemReadOnlyQuery(q) != nil {
			return target, "", ErrDetectiveInvalid
		}
		result, e := p.Detective.project.SaveSharedProjectQuery(ctx, actor, item.SpaceID, dto.SaveQueryRequest{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: item.ProjectID}, OperationID: operation, IfNoneMatch: true, Query: q})
		if e != nil {
			return target, "", e
		}
		target.ID = q.ID
		target.Folder = q.FolderPath
		return target, result.Revision, nil
	case "check":
		var check detective.Check
		if json.Unmarshal(proposal.DTO, &check) != nil {
			return target, "", ErrDetectiveInvalid
		}
		check.Version = 0
		result, e := p.Detective.Action(ctx, actor, HostedDetectiveAction{Storage: "firestore", SpaceID: item.SpaceID, OperationID: operation, ActionRequest: detective.ActionRequest{Project: item.ProjectID, Type: "save-check", Check: &check}})
		if e != nil {
			return target, "", e
		}
		target.ID = result.Check.ID
		return target, strconv.FormatInt(result.Check.Version, 10), nil
	case "watch":
		return p.saveWatch(ctx, actor, item, proposal, operation)
	}
	return target, "", ErrDetectiveInvalid
}
