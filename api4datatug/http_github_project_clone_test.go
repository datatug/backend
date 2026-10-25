package api4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/models4datatug"
)

func TestCloneSourceReadAuthorityIndependentOfDestination(t *testing.T) {
	repo := newRouteRepo(t, githubauth4datatug.RepositoryRead)
	filtered := repo.tree[:0]
	for _, entry := range repo.tree {
		if entry.Path == "datatug/datatug-project.json" {
			filtered = append(filtered, entry)
		}
	}
	repo.tree = filtered
	repo.tree = append(repo.tree, githubauth4datatug.GitHubTreeEntry{Path: "datatug", Type: "tree", OID: routeTree})
	provider := &routeProvider{repo: repo}
	service := &routeService{}
	options := GitHubProjectRouteOptions{providerOverride: provider, serviceOverride: service}
	source := models4datatug.GitHubProjectCloneSource{Kind: "github-project", RepositoryID: 91, Owner: "owner", Name: "repo", Folder: "datatug", Branch: "main", Commit: routeHead, Tree: routeTree}
	if _, err := options.readCloneSource(context.Background(), "firebase-actor", source); err != nil {
		t.Fatal(err)
	}
	if service.readCalls != 1 || service.writeCalls != 0 || provider.authorized != 1 || repo.refCalls != 0 {
		t.Fatal("source read did not independently authorize pinned project")
	}
	service.readErr = facade4datatug.ErrSharedProjectUnauthorized
	if _, err := options.readCloneSource(context.Background(), "firebase-actor", source); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("revocation: %v", err)
	}
	if provider.authorized != 1 {
		t.Fatal("read provider used after revoked Space access")
	}
}

func TestCloneSourceReadKeepsCauseButPreservesDenial(t *testing.T) {
	cause := errors.New("private membership fault")
	service := &routeService{readErr: cause}
	options := GitHubProjectRouteOptions{providerOverride: &routeProvider{}, serviceOverride: service}
	source := models4datatug.GitHubProjectCloneSource{Kind: "github-project", RepositoryID: 91, Owner: "owner", Name: "repo", Folder: "datatug", Branch: "main", Commit: routeHead, Tree: routeTree}
	_, err := options.readCloneSource(context.Background(), "firebase-actor", source)
	if !errors.Is(err, cause) || !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) || facade4datatug.GitHubProjectCreatePublicError(err) != facade4datatug.ErrSharedProjectUnauthorized {
		t.Fatalf("cause or public denial lost: %v", err)
	}
}
