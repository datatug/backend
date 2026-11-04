package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

const detectiveCaseEventPageSize = 50

// CaseEvents pages the append-only event records by ordinal. The Case's
// timeline is a recent preview only; older history remains direct-readable.
func (s *DetectiveService) CaseEvents(ctx context.Context, actor, space, project, caseID string, before int) (detective.CaseEventsPage, error) {
	page := detective.CaseEventsPage{CaseID: caseID}
	if s == nil || detectiveScope(actor, space, project) != nil || !detectiveID(caseID) || before < 0 {
		return page, ErrDetectiveInvalid
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.detectiveAccess(txCtx, tx, actor, space, project, false); err != nil {
			return err
		}
		var c detective.Case
		if err := readDetectiveTyped(txCtx, tx, space, project, models4datatug.DetectiveCasesCollection, caseID, &c); err != nil {
			return err
		}
		end := c.TimelineOffset + len(c.Timeline)
		if before != 0 {
			if before > end {
				return ErrDetectiveInvalid
			}
			end = before
		}
		start := end - detectiveCaseEventPageSize
		if start < 0 {
			start = 0
		}
		page.Events = make([]detective.CaseEvent, 0, end-start)
		for ordinal := start; ordinal < end; ordinal++ {
			id := fmt.Sprintf("%s-%012d", caseID, ordinal)
			r, doc, err := readDetectiveDocument(txCtx, tx, space, project, models4datatug.DetectiveCaseEventsCollection, id)
			if err != nil || !r.Exists() {
				return keepTxAbort(ErrDetectiveUnavailable, err)
			}
			var event detective.CaseEvent
			if json.Unmarshal(doc.Payload, &event) != nil {
				return ErrDetectiveUnavailable
			}
			page.Events = append(page.Events, event)
		}
		page.HasMore = start > 0
		if page.HasMore {
			page.NextBefore = start
		}
		return nil
	})
	return page, err
}
