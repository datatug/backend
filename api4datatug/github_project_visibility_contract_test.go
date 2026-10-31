package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestGitHubVisibilityPreparedInputsCannotCrossScopeOrAdapter(t *testing.T) {
	scope := datatug.ProjectLifecycleScope{ActorID: "owner", Storage: "github.com", Project: "repo@owner@demo", Branch: "work"}
	owner := &gitHubProjectVisibilityInventory{options: GitHubProjectRouteOptions{Service: &facade4datatug.SharedProjectService{}}}
	other := &gitHubProjectVisibilityInventory{options: owner.options}
	prepared := &preparedGitHubVisibility{owner: owner, scope: scope}
	ctx := context.WithValue(context.Background(), preparedGitHubVisibilityKey{}, prepared)
	changed := scope
	changed.Branch = "another-branch"
	for _, tc := range []struct {
		inventory *gitHubProjectVisibilityInventory
		ctx       context.Context
		scope     datatug.ProjectLifecycleScope
	}{{owner, nil, scope}, {owner, context.Background(), scope}, {owner, context.WithValue(context.Background(), preparedGitHubVisibilityKey{}, (*preparedGitHubVisibility)(nil)), scope}, {other, ctx, scope}, {owner, ctx, changed}} {
		if _, err := tc.inventory.ReadProjectVisibility(tc.ctx, nil, tc.scope); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
			t.Fatalf("accepted foreign or absent preparation: %v", err)
		}
	}
	for _, invalid := range []datatug.ProjectLifecycleScope{{}, scope} {
		if _, err := (&gitHubProjectVisibilityInventory{}).PrepareProjectVisibility(context.Background(), invalid); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
			t.Fatal(err)
		}
	}
	//nolint:staticcheck // SA1012: intentionally verifies refusal of an invalid nil context.
	if _, err := owner.PrepareProjectVisibility(nil, scope); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal(err)
	}
}

func TestGitHubQueryVisibilityFiltersDiscoveryWithoutReplacingDefinitions(t *testing.T) {
	raw := func(id string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%q,"text":"saved definition"}`, id))
	}
	kept := raw("kept")
	nested := raw("nested")
	tree := &githubstore4datatug.QueryFolder{ID: "~", Items: []json.RawMessage{raw("hidden"), kept, json.RawMessage(`{`)}, Folders: []*githubstore4datatug.QueryFolder{{ID: "hidden-folder", Items: []json.RawMessage{raw("child")}}, {ID: "folder", Items: []json.RawMessage{raw("hidden"), nested}, Folders: []*githubstore4datatug.QueryFolder{{ID: "deeper", Items: []json.RawMessage{raw("leaf")}}}}}}
	archived := map[datatug.ProjectObjectRef]bool{{Kind: "query", ID: "hidden"}: true, {Kind: "query-folder", ID: "hidden-folder"}: true, {Kind: "query", ID: "folder/hidden"}: true}
	filterGitHubQueryFolder(nil, "", archived)
	filterGitHubQueryFolder(tree, "", archived)
	if len(tree.Items) != 1 || string(tree.Items[0]) != string(kept) || len(tree.Folders) != 1 || len(tree.Folders[0].Items) != 1 || string(tree.Folders[0].Items[0]) != string(nested) || len(tree.Folders[0].Folders[0].Items) != 1 {
		t.Fatalf("wrong visibility projection %+v", tree)
	}
	// A folder read has the same fully qualified identity as a whole-tree read.
	folder := &githubstore4datatug.QueryFolder{ID: "child", Items: []json.RawMessage{raw("q")}}
	filterGitHubQueryFolder(folder, "parent", map[datatug.ProjectObjectRef]bool{{Kind: "query", ID: "parent/child/q"}: true})
	if len(folder.Items) != 0 {
		t.Fatal("folder prefix omitted from target identity")
	}
}
