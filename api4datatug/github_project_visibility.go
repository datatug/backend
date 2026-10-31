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
type gitHubProjectVisibilityInventory struct{ options GitHubProjectRouteOptions }
type preparedGitHubVisibilityKey struct{}
type preparedGitHubVisibility struct {
	owner   *gitHubProjectVisibilityInventory
	scope   datatug.ProjectLifecycleScope
	access  facade4datatug.GitHubProjectAccess
	source  string
	objects []datatug.ProjectObjectUsage
}

func NewGitHubProjectVisibilityInventory(options GitHubProjectRouteOptions) facade4datatug.ProjectVisibilityInventory {
	return &gitHubProjectVisibilityInventory{options: options}
}

// Provider credential refresh and project resolution can start their own DAL
// transactions. Materialize the authorized immutable source before the metadata
// transaction, then recheck current project authority in that transaction.
func (s *gitHubProjectVisibilityInventory) PrepareProjectVisibility(ctx context.Context, scope datatug.ProjectLifecycleScope) (context.Context, error) {
	repo, owner, folder, ok := parseGitHubProjectKey(scope.Project)
	if ctx == nil || !ok || scope.Storage != "github.com" || scope.ActorID == "" || scope.Branch == "" || s.options.Service == nil || s.options.provider() == nil {
		return ctx, datatug.ErrProjectUsageIncomplete
	}
	_, client, access, err := authorizeRegisteredGitHubProject(ctx, s.options, scope.ActorID, repo, owner, folder)
	if err != nil {
		return ctx, err
	}
	snapshot, err := githubstore4datatug.OpenProjectSnapshot(ctx, client, folder, scope.Branch)
	if err != nil {
		return ctx, err
	}
	summary, err := snapshot.ProjectSummary(ctx)
	if err != nil {
		return ctx, err
	}
	var identity struct{ ID string }
	if json.Unmarshal(summary, &identity) != nil || identity.ID != access.SharedProjectID {
		return ctx, githubstore4datatug.ErrInvalidProjectSnapshot
	}
	objects, err := snapshot.VisibilityTargets(ctx)
	if err != nil {
		return ctx, err
	}
	prepared := &preparedGitHubVisibility{owner: s, scope: scope, access: access, source: snapshot.Head, objects: objects}
	return context.WithValue(ctx, preparedGitHubVisibilityKey{}, prepared), nil
}

func (s *gitHubProjectVisibilityInventory) ReadProjectVisibility(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (out facade4datatug.ProjectVisibilityTargets, err error) {
	if ctx == nil || s.options.Service == nil {
		return out, datatug.ErrProjectUsageIncomplete
	}
	prepared, ok := ctx.Value(preparedGitHubVisibilityKey{}).(*preparedGitHubVisibility)
	if !ok || prepared == nil || prepared.owner != s || prepared.scope != scope {
		return out, datatug.ErrProjectUsageIncomplete
	}
	access := prepared.access
	manage, err := s.options.Service.ReadGitHubVisibilityAccess(ctx, tx, scope.ActorID, access.SpaceID, access.SharedProjectID, access.Binding)
	if err != nil {
		return out, err
	}
	objects := make([]datatug.ProjectObjectUsage, len(prepared.objects))
	copy(objects, prepared.objects)
	out = facade4datatug.ProjectVisibilityTargets{SpaceID: access.SpaceID, ProjectID: access.SharedProjectID, SourceRevision: prepared.source, Objects: objects, Access: map[datatug.ProjectObjectRef]facade4datatug.ProjectLifecyclePermissions{}}
	for i, object := range objects {
		out.Objects[i].References = append([]datatug.ProjectObjectRef(nil), object.References...)
		out.Access[object.Ref] = facade4datatug.ProjectLifecyclePermissions{CanRead: true, CanManage: manage}
	}
	return out, nil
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
