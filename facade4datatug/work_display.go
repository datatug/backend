package facade4datatug

import (
	"context"
	"errors"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
)

// The caller has authorized project metadata reads in this same transaction.
// Relationships carry identity only; display titles follow the authoritative
// item on every read, including rename, without extra client requests.
func workRelatedItems(ctx context.Context, tx dal.ReadTransaction, space, project, current string, links []m.WorkLink) ([]m.WorkRelatedItem, error) {
	items := []m.WorkRelatedItem{}
	if len(links) > 200 {
		return nil, ErrDetectiveCapacity
	}
	seen := map[string]bool{current: true}
	for _, link := range links {
		if link.Deleted || link.Target.Kind != "work" {
			continue
		}
		if link.Target.ProjectID != "" && link.Target.ProjectID != project || link.Target.StoreID != "" && link.Target.StoreID != m.FirestoreStoreID {
			return nil, ErrDetectiveUnavailable
		}
		id := link.Target.ID
		if link.SourceID != current {
			if link.Target.ID != current {
				return nil, ErrDetectiveUnavailable
			}
			id = link.SourceID
		}
		if !detectiveID(id) {
			return nil, ErrDetectiveUnavailable
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		item, err := readWork(ctx, tx, space, project, id)
		if errors.Is(err, ErrWorkNotFound) {
			continue // Retain the relationship's ID fallback for a missing restore.
		}
		if err != nil {
			return nil, err
		}
		items = append(items, m.WorkRelatedItem{ID: item.ID, Type: item.Type, Title: item.Title})
	}
	return items, nil
}
