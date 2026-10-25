package facade4datatug

import (
	"encoding/json"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
	"sort"
	"strings"
)

type shippingComponentBundle struct {
	queries []datatug.QueryDefWithFolderPath
	check   detective.Check
	assets  dalgostore.ProjectAssetBatch
}

var shippingComponentFiles = template4datatug.ShippingComponentFiles

func shippingComponentDescriptor() models4datatug.ShippingComponentDescriptor {
	return models4datatug.ShippingComponentDescriptor{ComponentID: template4datatug.ShippingComponentID, Version: template4datatug.ShippingComponentVersion, Digest: template4datatug.ShippingComponentDigest, SourceCommit: template4datatug.ShippingComponentCommit}
}

// loadShippingComponent parses only the fixed server bundle. It does not admit
// sources; every query is admitted in the caller's current transaction later.
func loadShippingComponent() (shippingComponentBundle, error) {
	var zero shippingComponentBundle
	files, err := shippingComponentFiles()
	if err != nil {
		return zero, ErrDetectiveUnavailable
	}
	bundle := shippingComponentBundle{}
	for _, id := range []string{"assignment-outcome", "current-route", "events", "events-comparison", "historical-route", "partner-enabled", "readiness", "request-receipt", "timings"} {
		var q datatug.QueryDef
		if strictAssetDecode(files["queries/shipping/"+id+".query.json"], &q) != nil || q.ID != id {
			return zero, ErrDetectiveUnavailable
		}
		q.Text = string(files["queries/shipping/"+id+".query.sql"])
		query := datatug.QueryDefWithFolderPath{FolderPath: "shipping", QueryDef: q}
		body, err := json.Marshal(query)
		if err != nil || len(body) > models4datatug.MaxSharedProjectQueryBytes || query.Validate() != nil || q.ConnectionID != models4datatug.ShippingSourceID || admitShippingSQL(q) != nil {
			return zero, ErrDetectiveUnavailable
		}
		bundle.queries = append(bundle.queries, query)
	}
	if strictAssetDecode(files["checks/shipping-request-received.json"], &bundle.check) != nil || bundle.check.ID != "shipping-request-received" {
		return zero, ErrDetectiveUnavailable
	}
	for _, id := range []string{"Order", "ShippingRequest"} {
		var entity datatug.Entity
		if strictAssetDecode(files["entities/"+id+"/"+id+".entity.json"], &entity) != nil || entity.ID != id || entity.Validate() != nil {
			return zero, ErrDetectiveUnavailable
		}
		bundle.assets.Entities = append(bundle.assets.Entities, &entity)
	}
	var board datatug.Board
	if strictAssetDecode(files["boards/shipping/board.json"], &board) != nil || board.ID != "shipping" || board.Validate() != nil {
		return zero, ErrDetectiveUnavailable
	}
	bundle.assets.Boards = datatug.Boards{&board}
	return bundle, nil
}
func (bundle shippingComponentBundle) installation(actor, op string) models4datatug.ShippingComponentInstallation {
	out := models4datatug.ShippingComponentInstallation{ShippingComponentDescriptor: shippingComponentDescriptor(), ActorID: actor, OperationID: op, CheckIDs: []string{bundle.check.ID}}
	for _, q := range bundle.queries {
		out.QueryIDs = append(out.QueryIDs, strings.TrimPrefix(q.FolderPath+"/", "~/")+q.ID)
	}
	for _, entity := range bundle.assets.Entities {
		out.EntityIDs = append(out.EntityIDs, entity.ID)
	}
	for _, board := range bundle.assets.Boards {
		out.BoardIDs = append(out.BoardIDs, board.ID)
	}
	sort.Strings(out.QueryIDs)
	sort.Strings(out.EntityIDs)
	sort.Strings(out.BoardIDs)
	return out
}
