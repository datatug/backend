package api4datatug

import (
	"context"
	"errors"
	"github.com/datatug/backend/githubauth4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"testing"
)

func TestQuickSearchCleanupAuthorityDoesNotRequireSourceVisibility(t *testing.T) {
	options, provider, service := routeOptions(t, githubauth4datatug.RepositoryRead)
	provider.listedRepos = []githubauth4datatug.GitHubRepository{{ID: 91, Owner: "owner", Name: "repo", Permissions: githubauth4datatug.GitHubRepositoryPermissions{Admin: true}}}
	service.readErr = errors.New("project unregistered or manifest missing")
	a := quickSearchAuthority{github: options}
	cleanup, ok := any(a).(interface {
		ResolveCleanup(context.Context, string, qs.Scope) (qs.Scope, error)
	})
	if !ok {
		t.Fatal("independent cleanup capability missing")
	}
	input := qs.Scope{Storage: "github.com", Project: "repo@owner@datatug", Branch: "missing-old-branch"}
	got, e := cleanup.ResolveCleanup(context.Background(), "firebase-actor", input)
	if e != nil || got.RepositoryID != 91 || got.Project != "datatug" || got.Audience != "" || got.Branch != "" {
		t.Fatalf("canonical cleanup scope: %+v %v", got, e)
	}
	if provider.authorized != 0 || service.readCalls != 0 {
		t.Fatal("cleanup depended on project source reader")
	}
	provider.listedRepos[0].Permissions.Admin = false
	if _, e = cleanup.ResolveCleanup(context.Background(), "firebase-actor", input); !errors.Is(e, qs.ErrDenied) {
		t.Fatalf("nonadmin admitted: %v", e)
	}
	provider.listedRepos[0].Permissions.Admin = true
	for _, bad := range []struct{ actor, project string }{{"", "repo@owner@datatug"}, {"firebase-actor", "another@owner@datatug"}, {"firebase-actor", "repo@another@datatug"}, {"firebase-actor", "invalid"}} {
		input.Project = bad.project
		if _, e = cleanup.ResolveCleanup(context.Background(), bad.actor, input); e == nil {
			t.Fatalf("invalid cleanup authority admitted: %+v", bad)
		}
	}
}
