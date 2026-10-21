package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
)

func TestCloneFilesRejectsInvalidQueryMetadata(t *testing.T) {
	cmd := cloneCommand()
	cmd.ReadSource = func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{"datatug-project.json": []byte(`{"id":"source"}`), "queries/q.query.json": []byte(`null`)}, nil
	}
	if _, err := cmd.cloneFiles(context.Background(), "destination", sharedTestTime); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("malformed source query accepted: %v", err)
	}
}

func TestGitHubQueryCreationFailuresDoNotCommit(t *testing.T) {
	for _, mode := range []string{"zero-clock", "recheck-storage", "changed-intent"} {
		t.Run(mode, func(t *testing.T) {
			db, s, _ := querySaveFixture(t)
			ctx := context.Background()
			if _, err := s.CreateGitHubProject(ctx, githubCommand(), githubRepo()); err != nil {
				t.Fatal(err)
			}
			repo := &fakeGitHubQueryRepo{scope: GitHubCreateRepositoryScope{ActorID: "actor", RepositoryID: 123, Owner: "owner", Name: "repo", Permission: "write"}, head: createNewHead}
			request := querySaveRequest()
			expected := ErrSharedProjectUnavailable
			switch mode {
			case "zero-clock":
				calls := 0
				s.now = func() time.Time {
					calls++
					if calls == 2 {
						return time.Time{}
					}
					return sharedTestTime
				}
			case "recheck-storage":
				repo.head = querySavedHead
				s.db = &failNthGetDB{DB: db, failAt: 3}
				expected = nil
			case "changed-intent":
				if _, err := s.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", request, repo); err != nil {
					t.Fatal(err)
				}
				repo.onPrepare = func() {
					r, op := models4datatug.NewGitHubQueryOperationRecord("actor", request.OperationID)
					if err := db.Get(ctx, r); err != nil {
						t.Fatal(err)
					}
					op.RequestDigest = "invalid"
					if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
						t.Fatal(err)
					}
				}
				expected = ErrGitHubQueryConflict
			}
			before := repo.commits
			_, err := s.SaveGitHubQuery(ctx, "actor", 123, "owner", "repo", "datatug", request, repo)
			if err == nil || expected != nil && !errors.Is(err, expected) {
				t.Fatalf("save returned %v, want %v", err, expected)
			}
			if repo.commits != before {
				t.Fatal("failed request committed query")
			}
		})
	}
}
