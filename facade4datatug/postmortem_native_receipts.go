package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
	"strconv"
	"time"
)

// postmortemQueryRequestDigest is the digest seam used when validating a
// replay receipt. It is a variable so the defensive marshal-failure path can be
// exercised without a payload that the JSON decoder could never produce.
var postmortemQueryRequestDigest = m.SharedProjectQueryRequestDigest

type postmortemPromotionLookup interface {
	Lookup(context.Context, string, m.WorkItem, m.PostmortemRecommendation, string) (m.WorkTarget, string, bool, error)
}

// Lookup reads native immutable operation evidence. It never invokes Save, so
// reconciling an interrupted effect cannot create a now-rejected recommendation.
func (p *NativePostmortemPromoter) Lookup(ctx context.Context, actor string, item m.WorkItem, proposal m.PostmortemRecommendation, operation string) (m.WorkTarget, string, bool, error) {
	target := m.WorkTarget{Kind: proposal.Kind, StoreID: "firestore", ProjectID: item.ProjectID}
	if p == nil || p.Detective == nil {
		return target, "", false, ErrDetectiveUnavailable
	}
	if proposal.Kind == "watch" {
		return p.lookupWatch(ctx, actor, item, proposal, operation)
	}
	version := ""
	found := false
	err := p.Detective.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := p.Detective.detectiveAccess(ctx, tx, actor, item.SpaceID, item.ProjectID, true); err != nil {
			return err
		}
		switch proposal.Kind {
		case "query":
			var q datatug.QueryDefWithFolderPath
			if json.Unmarshal(proposal.DTO, &q) != nil || validatePostmortemReadOnlyQuery(q) != nil {
				return ErrDetectiveInvalid
			}
			q.CreatedAt = ""
			request := dto.SaveQueryRequest{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: item.ProjectID}, OperationID: operation, IfNoneMatch: true, Query: q}
			digest, err := postmortemQueryRequestDigest(item.SpaceID, request)
			if err != nil {
				return err
			}
			r, receipt := m.NewSharedProjectQuerySaveReceiptRecord(item.SpaceID, item.ProjectID, actor, operation)
			if err = tx.Get(ctx, r); record.IsNotFound(err) {
				return nil
			} else if err != nil {
				return err
			}
			if receipt.Validate() != nil || receipt.ActorID != actor || receipt.SpaceID != item.SpaceID || receipt.ProjectID != item.ProjectID || receipt.OperationID != operation || receipt.RequestDigest != digest || !sameQuerySaveContent(receipt.Result.Query, q) {
				return ErrDetectiveConflict
			}
			target.ID = q.ID
			target.Folder = q.FolderPath
			version = receipt.Result.Revision
			found = true
		case "check":
			var check detective.Check
			if json.Unmarshal(proposal.DTO, &check) != nil {
				return ErrDetectiveInvalid
			}
			check.Version = 0
			request := HostedDetectiveAction{Storage: "firestore", SpaceID: item.SpaceID, OperationID: operation, ActionRequest: detective.ActionRequest{Project: item.ProjectID, Type: "save-check", Check: &check}}
			digest, _ := m.DetectiveRequestDigest(item.SpaceID, item.ProjectID, actor, request.Type, struct {
				IfMatch int64                   `json:"ifMatch"`
				Action  detective.ActionRequest `json:"action"`
			}{request.IfMatch, request.ActionRequest})
			r, receipt := m.NewDetectiveReceiptRecord(item.SpaceID, item.ProjectID, actor, operation)
			if err := tx.Get(ctx, r); record.IsNotFound(err) {
				return nil
			} else if err != nil {
				return err
			}
			var result HostedDetectiveResponse
			if !receipt.MatchesReplay(item.SpaceID, item.ProjectID, actor, operation, request.Type, digest) || json.Unmarshal(receipt.Response, &result) != nil || result.Check == nil || result.Check.ID != check.ID || result.Check.Version < 1 {
				return ErrDetectiveConflict
			}
			accepted := *result.Check
			if detective.ValidateCheck(accepted) != nil {
				return ErrDetectiveConflict
			}
			accepted.Version = 0
			accepted.UpdatedAt = time.Time{}
			accepted.UpdatedBy = ""
			requested := check
			requested.UpdatedAt = time.Time{}
			requested.UpdatedBy = ""
			if workHash(accepted) != workHash(requested) {
				return ErrDetectiveConflict
			}
			target.ID = check.ID
			version = strconv.FormatInt(result.Check.Version, 10)
			found = true
		default:
			return ErrDetectiveInvalid
		}
		return nil
	})
	return target, version, found, err
}
