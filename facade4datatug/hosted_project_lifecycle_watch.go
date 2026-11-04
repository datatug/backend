package facade4datatug

import (
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"time"
)

type hostedQueryChangeOrigin struct {
	query              datatug.ProjectObjectRef
	resource, revision string
	at                 time.Time
}

// A queue hash cannot be inverted into a query selector. The immutable owning
// Save receipt supplies the original folder/ID, actor, operation and revision;
// the exact writer's event identity proves the join without reading today's
// replacement definition. All owners/old receipts participate.
func hostedQueryChangeOrigins(scope datatug.ProjectLifecycleScope, rows []hostedLifecycleRow) (map[string]hostedQueryChangeOrigin, error) {
	out := map[string]hostedQueryChangeOrigin{}
	for _, row := range rows {
		var receipt m.SharedProjectQuerySaveReceipt
		if decodeHostedLifecycleNative(row.raw, &receipt) != nil || receipt.Validate() != nil || receipt.SpaceID != scope.SpaceID || receipt.ProjectID != scope.Project {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		expected, _ := m.NewSharedProjectQuerySaveReceiptRecord(scope.SpaceID, scope.Project, receipt.ActorID, receipt.OperationID)
		if row.key.String() != expected.Key().String() {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		resource := receipt.Result.Query.FolderPath + "/" + receipt.Result.Query.ID
		id := watchHash([]string{scope.SpaceID, scope.Project, "", "query", resource, receipt.Result.Revision, receipt.ActorID, receipt.OperationID})
		if _, duplicate := out[id]; duplicate {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		out[id] = hostedQueryChangeOrigin{query: hostedQueryObject(receipt.Result.Query.FolderPath, receipt.Result.Query.ID), resource: watchHash(resource), revision: receipt.Result.Revision, at: receipt.CreatedAtUTC}
	}
	return out, nil
}

func hostedQueryWatchChangeUsage(row hostedLifecycleRow, origins map[string]hostedQueryChangeOrigin, watchEmpty bool) (datatug.ProjectObjectUsage, bool) {
	var value WatchChange
	body, err := json.Marshal(row.raw)
	if err != nil || strictAssetDecode(body, &value) != nil || !watchEmpty || value.Kind != "query" || value.Environment != "" || value.Generation != 0 {
		return datatug.ProjectObjectUsage{}, false
	}
	origin, ok := origins[value.ID]
	if !ok || value.ResourceID != origin.resource || value.Revision != origin.revision || !sameStoredInstant(value.CreatedAt, origin.at) {
		return datatug.ProjectObjectUsage{}, false
	}
	// Source-change work only revalidates the existing coordinator catalogue.
	// Empty all-owner Watch sources prove it holds no execution reservation;
	// future Watch/native acceptance must use the archived-target writer fence.
	return datatug.ProjectObjectUsage{Ref: datatug.ProjectObjectRef{Kind: "snapshot", ID: "watch-change/" + value.ID}, Title: "Query source change", Historical: true, ContentRevision: projectLifecycleHash(value), References: []datatug.ProjectObjectRef{origin.query}}, true
}
