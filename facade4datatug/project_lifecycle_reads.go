package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// This source-owned read guard applies even when lifecycle coverage is unknown:
// a persisted archive cannot be ignored by a legacy ordinary read/execution.
// Retained history readers deliberately do not use it.
func projectObjectArchived(ctx context.Context, tx dal.ReadTransaction, space, project string, object datatug.ProjectObjectRef) (bool, error) {
	if ctx == nil || sharedProjectPortAbsent(tx) || object.Validate() != nil {
		return false, datatug.ErrProjectUsageIncomplete
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "project-definition-read", Storage: models4datatug.FirestoreStoreID, SpaceID: space, Project: project}
	state, err := readProjectLifecycleState(ctx, tx, scope, map[byte]bool{projectLifecycleShard(object): true})
	return state.archived[object], err
}
func requireProjectObjectActive(ctx context.Context, tx dal.ReadTransaction, space, project string, object datatug.ProjectObjectRef) error {
	archived, err := projectObjectArchived(ctx, tx, space, project, object)
	if err != nil {
		return err
	}
	if archived {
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
