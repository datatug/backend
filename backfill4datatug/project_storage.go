// Package backfill4datatug plans one-time data backfills.
package backfill4datatug

import "github.com/datatug/backend/models4datatug"

// ProjectStorage returns the storage value a project record without one should
// get, or "" when the record already has one.
func ProjectStorage(data map[string]any) string {
	if storage, _ := data["storage"].(string); storage != "" {
		return ""
	}
	if _, bound := data["github"].(map[string]any); bound {
		return models4datatug.GithubStoreID
	}
	return models4datatug.FirestoreStoreID
}

// BriefStorage returns the project briefs in a user's index that lack storage,
// keyed by store ID and project ID: each brief takes the ID of its store.
func BriefStorage(data map[string]any) map[[2]string]string {
	missing := map[[2]string]string{}
	stores, _ := data["stores"].(map[string]any)
	for storeID, rawStore := range stores {
		store, _ := rawStore.(map[string]any)
		projects, _ := store["projects"].(map[string]any)
		for projectID, rawBrief := range projects {
			brief, _ := rawBrief.(map[string]any)
			if storage, _ := brief["storage"].(string); brief != nil && storage == "" {
				missing[[2]string{storeID, projectID}] = storeID
			}
		}
	}
	return missing
}
