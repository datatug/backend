package api4datatug

import (
	"context"
	"encoding/json"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// NewGitHubProjectVisibilityInventory binds metadata-only archive/restore to
// fresh GitHub read authority, a pinned branch, and current DataTug project ACLs.
// It performs no GitHub write and never archives the repository itself.
func NewGitHubProjectVisibilityInventory(options GitHubProjectRouteOptions) facade4datatug.ProjectVisibilityInventory {
	return facade4datatug.ProjectVisibilityInventoryFunc(func(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (facade4datatug.ProjectVisibilityTargets, error) {
		var out facade4datatug.ProjectVisibilityTargets
		repo, owner, folder, ok := parseGitHubProjectKey(scope.Project)
		if !ok || options.Service == nil || options.provider() == nil {
			return out, datatug.ErrProjectUsageIncomplete
		}
		_, client, access, err := authorizeRegisteredGitHubProject(ctx, options, scope.ActorID, repo, owner, folder)
		if err != nil {
			return out, err
		}
		snapshot, err := githubstore4datatug.OpenProjectSnapshot(ctx, client, folder, scope.Branch)
		if err != nil {
			return out, err
		}
		summary, err := snapshot.ProjectSummary(ctx)
		if err != nil {
			return out, err
		}
		var identity struct{ ID string }
		if json.Unmarshal(summary, &identity) != nil || identity.ID != access.SharedProjectID {
			return out, githubstore4datatug.ErrInvalidProjectSnapshot
		}
		manage, err := options.Service.ReadGitHubVisibilityAccess(ctx, tx, scope.ActorID, access.SpaceID, access.SharedProjectID, access.Binding)
		if err != nil {
			return out, err
		}
		objects, err := snapshot.VisibilityTargets(ctx)
		if err != nil {
			return out, err
		}
		out = facade4datatug.ProjectVisibilityTargets{SpaceID: access.SpaceID, ProjectID: access.SharedProjectID, SourceRevision: snapshot.Head, Objects: objects, Access: map[datatug.ProjectObjectRef]facade4datatug.ProjectLifecyclePermissions{}}
		for _, object := range objects {
			out.Access[object.Ref] = facade4datatug.ProjectLifecyclePermissions{CanRead: true, CanManage: manage}
		}
		return out, nil
	})
}

// Only the user-facing folder response is filtered. The pinned source and
// direct query/board/card readers keep archived definitions available.
func filterGitHubQueryFolder(folder *githubstore4datatug.QueryFolder, parent string, archived map[datatug.ProjectObjectRef]bool) {
	if folder == nil {
		return
	}
	current := parent
	if folder.ID != "~" {
		if current != "" {
			current += "/"
		}
		current += folder.ID
	}
	items := folder.Items[:0]
	for _, body := range folder.Items {
		var head struct{ ID string }
		if json.Unmarshal(body, &head) != nil {
			continue
		}
		id := head.ID
		if current != "" {
			id = current + "/" + id
		}
		if !archived[datatug.ProjectObjectRef{Kind: "query", ID: id}] {
			items = append(items, body)
		}
	}
	folder.Items = items
	folders := folder.Folders[:0]
	for _, child := range folder.Folders {
		id := child.ID
		if current != "" {
			id = current + "/" + id
		}
		if archived[datatug.ProjectObjectRef{Kind: "query-folder", ID: id}] {
			continue
		}
		filterGitHubQueryFolder(child, current, archived)
		folders = append(folders, child)
	}
	folder.Folders = folders
}
