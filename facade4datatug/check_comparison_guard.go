package facade4datatug

import (
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// Comparison executes through its separately admitted saved-query owner. A
// Check/criterion must never turn two frozen orders into an ordinary scalar
// execution or accept a transitive query without that owner's proof protocol.
func rejectCheckComparisonQueries(queries map[string]models4datatug.DetectiveAcceptedQuery) error {
	for _, query := range queries {
		var definition datatug.QueryDefWithFolderPath
		if strictAssetDecode(query.JSON, &definition) != nil || definition.Comparison != nil {
			return ErrDetectiveUnavailable
		}
	}
	return nil
}
