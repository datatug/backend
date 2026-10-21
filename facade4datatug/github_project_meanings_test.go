package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/datatug/datatug-core/pkg/datatug"
)

type meaningAuthorityFunc func(context.Context, string, int64, string, string, string) (GitHubProjectAccess, error)

func (f meaningAuthorityFunc) AuthorizeGitHubProjectWrite(ctx context.Context, a string, id int64, o, n, p string) (GitHubProjectAccess, error) {
	return f(ctx, a, id, o, n, p)
}

type githubMeaningRepoFixture struct {
	scope GitHubCreateRepositoryScope
	calls int
	err   error
}

func (r *githubMeaningRepoFixture) Scope() GitHubCreateRepositoryScope { return r.scope }
func (r *githubMeaningRepoFixture) ChangeMeanings(_ context.Context, folder, project, shared, branch string, w datatug.ProjectMeaningWrite, admit func() error) (datatug.ProjectMeaningAck, error) {
	r.calls++
	if err := admit(); err != nil {
		return datatug.ProjectMeaningAck{}, err
	}
	return datatug.ProjectMeaningAck{Receipt: w.OperationID}, r.err
}
func TestGitHubMeaningAuthorityScopeAndCurrentGrant(t *testing.T) {
	ctx := context.Background()
	valid := GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}
	request := datatug.ProjectMeaningWrite{OperationID: "operation-1", IfMatch: "revision", Change: datatug.ProjectMeaningAction{Action: "add-entity", ConceptID: "person", Name: "Person"}}
	calls := 0
	authority := meaningAuthorityFunc(func(context.Context, string, int64, string, string, string) (GitHubProjectAccess, error) {
		calls++
		return GitHubProjectAccess{SpaceID: "space", SharedProjectID: "project"}, nil
	})
	repo := &githubMeaningRepoFixture{scope: valid}
	ack, err := ChangeGitHubProjectMeanings(ctx, authority, "actor", 123, "owner", "repo", "datatug", "work", request, repo)
	if err != nil || ack.Receipt != request.OperationID || calls != 2 || repo.calls != 1 {
		t.Fatalf("ack %+v %v calls %d", ack, err, calls)
	}
	for _, invalid := range []GitHubCreateRepositoryScope{{}, {ActorID: "other", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, {ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "read"}, {ActorID: "actor", RepositoryID: 999, Owner: "owner", Name: "repo", Permission: "write"}} {
		repo.scope = invalid
		if _, err := ChangeGitHubProjectMeanings(ctx, authority, "actor", 123, "owner", "repo", "datatug", "work", request, repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatal(err)
		}
	}
	repo.scope = valid
	for _, missing := range []bool{false, true} {
		var auth GitHubMeaningAuthority = authority
		var repository GitHubMeaningRepository = repo
		if missing {
			auth = nil
		} else {
			repository = nil
		}
		if _, err := ChangeGitHubProjectMeanings(ctx, auth, "actor", 123, "owner", "repo", "datatug", "work", request, repository); !errors.Is(err, ErrGitHubQueryInvalid) {
			t.Fatal(err)
		}
	}
	fault := errors.New("grant revoked")
	for _, revokeAt := range []int{1, 2} {
		calls = 0
		auth := meaningAuthorityFunc(func(context.Context, string, int64, string, string, string) (GitHubProjectAccess, error) {
			calls++
			if calls == revokeAt {
				return GitHubProjectAccess{}, fault
			}
			return GitHubProjectAccess{SpaceID: "space", SharedProjectID: "project"}, nil
		})
		if _, err := ChangeGitHubProjectMeanings(ctx, auth, "actor", 123, "owner", "repo", "datatug", "work", request, repo); !errors.Is(err, fault) {
			t.Fatal(err)
		}
	}
	calls = 0
	changed := meaningAuthorityFunc(func(context.Context, string, int64, string, string, string) (GitHubProjectAccess, error) {
		calls++
		project := "project"
		if calls == 2 {
			project = "foreign"
		}
		return GitHubProjectAccess{SpaceID: "space", SharedProjectID: project}, nil
	})
	if _, err := ChangeGitHubProjectMeanings(ctx, changed, "actor", 123, "owner", "repo", "datatug", "work", request, repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal(err)
	}
}
