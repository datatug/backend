package facade4datatug

import (
	"context"
	"errors"
	"io"
	"reflect"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// One budget is shared across a provider's private source collections. Neither
// per-page limits nor reaching a UI history cutoff can establish completeness.
type projectUsageReadBudget struct{ Documents, Bytes int }

// Call only inside the authorized provider transaction, before its first write.
// This internal scan is independent of visibility/owner/expiry filters. A limit,
// invalid row, cancellation or close error rejects the entire source inventory.
func readProjectUsageDocuments(ctx context.Context, tx dal.ReadTransaction, space, project, collection string, budget *projectUsageReadBudget) (out []projectLifecycleDocument, retErr error) {
	if ctx == nil || tx == nil || budget == nil || budget.Documents < 0 || budget.Documents > 10000 || budget.Bytes < 0 || budget.Bytes > 16<<20 {
		return nil, datatug.ErrProjectUsageIncomplete
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	parent := models4datatug.NewDetectiveDocumentKey(space, project, collection, "anchor").Parent()
	query := dal.From(dal.NewCollectionRef(collection, "", parent)).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(budget.Documents + 1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithData(record.NewIncompleteKey(collection, reflect.String, parent), new(models4datatug.DetectiveDocument))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := reader.Close(); retErr == nil && err != nil {
			out, retErr = nil, err
		}
	}()
	out = []projectLifecycleDocument{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row, err := reader.Next()
		if canceled := ctx.Err(); canceled != nil {
			return nil, canceled
		}
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if budget.Documents == 0 {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		if row == nil || row.Key() == nil || row.Key().Validate() != nil || row.Key().Collection() != collection || row.Key().Parent() == nil || row.Key().Parent().String() != parent.String() {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		doc, ok := row.Data().(*models4datatug.DetectiveDocument)
		id, idOK := row.Key().ID.(string)
		if !ok || doc == nil || !idOK || doc.Validate(space, project, collection, id) != nil || doc.WorkItemID != "" || len(doc.WorkSubjects) != 0 {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		cost := len(doc.Payload) + len(id) + len(collection) + 128
		if cost > budget.Bytes {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		budget.Documents--
		budget.Bytes -= cost
		out = append(out, projectLifecycleDocument{record: row, stored: doc})
	}
}
