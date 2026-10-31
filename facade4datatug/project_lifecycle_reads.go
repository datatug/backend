package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"strings"
)

// Archive state filters active lists only. It never revokes definition access
// or execution. Deleted identities remain fenced independently below.
func projectObjectArchived(ctx context.Context, tx dal.ReadTransaction, space, project string, object datatug.ProjectObjectRef) (bool, error) {
	if ctx == nil || sharedProjectPortAbsent(tx) || object.Validate() != nil {
		return false, datatug.ErrProjectUsageIncomplete
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "project-definition-read", Storage: models4datatug.FirestoreStoreID, SpaceID: space, Project: project}
	refs := []datatug.ProjectObjectRef{object}
	shards := map[byte]bool{projectLifecycleShard(object): true}
	if object.Kind == "query" || object.Kind == "query-folder" {
		parts := strings.Split(object.ID, "/")
		for i := 1; i < len(parts); i++ {
			parent := datatug.ProjectObjectRef{Kind: "query-folder", ID: strings.Join(parts[:i], "/")}
			refs = append(refs, parent)
			shards[projectLifecycleShard(parent)] = true
		}
	}
	state, err := readProjectLifecycleState(ctx, tx, scope, shards)
	if err != nil {
		return false, err
	}
	for _, ref := range refs {
		if state.archived[ref] {
			return true, nil
		}
	}
	return false, nil
}
func requireProjectObjectActive(ctx context.Context, tx dal.ReadTransaction, space, project string, object datatug.ProjectObjectRef) error {
	if ctx == nil || sharedProjectPortAbsent(tx) || object.Validate() != nil {
		return datatug.ErrProjectUsageIncomplete
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "project-definition-read", Storage: models4datatug.FirestoreStoreID, SpaceID: space, Project: project}
	state, err := readProjectLifecycleState(ctx, tx, scope, map[byte]bool{projectLifecycleShard(object): true})
	if err != nil {
		return err
	}
	if state.deleted[object] {
		return datatug.ErrProjectObjectReferenced
	}
	return nil
}
func hostedQueryObject(folder, id string) datatug.ProjectObjectRef {
	if folder != "~" {
		id = folder + "/" + id
	}
	return datatug.ProjectObjectRef{Kind: "query", ID: id}
}
