package githubstore4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/datatug/backend/githubauth4datatug"
)

func TestAllQueriesRejectsMissingCreationMetadata(t *testing.T) {
	fake := newSnapshotFake(t)
	body := []byte(`{"id":"q","type":"SQL"}`)
	oid := testGitBlobOID(body)
	fake.files[oid] = body
	snapshot := &ProjectSnapshot{client: fake, files: map[string]githubauth4datatug.GitHubTreeEntry{"queries/q.query.json": {Path: "queries/q.query.json", OID: oid, Size: int64(len(body))}}}
	if _, err := snapshot.AllQueries(context.Background()); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf("undated query listed: %v", err)
	}
}
