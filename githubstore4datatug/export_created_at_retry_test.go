package githubstore4datatug

import (
	"context"
	"encoding/json"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"testing"
)

type retryFixtureClient struct {
	*queryFake
	actor  string
	before *func()
}

func (c retryFixtureClient) Scope() githubauth4datatug.RepositoryScope {
	s := c.queryFake.Scope()
	s.FirebaseUID = c.actor
	return s
}

func (c retryFixtureClient) GetCommit(ctx context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
	if *c.before != nil {
		callback := *c.before
		*c.before = nil
		callback()
	}
	return c.queryFake.GetCommit(ctx, oid)
}

// NewCoreQueryRetryRepositoryForTest exposes only test composition so the
// external integration test can use real host admission without import cycles.
func NewCoreQueryRetryRepositoryForTest(t *testing.T, project, actor string) (facade4datatug.GitHubQueryRepository, dto.SaveQueryRequest, func() int, func(func())) {
	t.Helper()
	fake := &queryFake{snapshotFake: newSnapshotFake(t)}
	for i, entry := range fake.tree {
		if entry.Path == "demo-project-1/datatug-project.json" {
			var fields map[string]any
			if err := json.Unmarshal(fake.files[entry.OID], &fields); err != nil {
				t.Fatal(err)
			}
			fields["id"] = project
			body, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			oid := testGitBlobOID(body)
			fake.files[oid] = body
			fake.tree[i].OID = oid
			fake.tree[i].Size = int64(len(body))
		}
	}
	request := queryRequest()
	request.ProjectID = models4datatug.NewGithubProjectID("owner", "repo", "demo-project-1")
	request.Query.ID = "retry-created"
	request.Query.Title = "Retry created"
	request.ExpectedBranchHead = createCommittedHead
	var before func()
	return &queryRepository{client: retryFixtureClient{queryFake: fake, actor: actor, before: &before}}, request, func() int { return fake.createCount }, func(callback func()) { before = callback }
}
