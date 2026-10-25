package githubstore4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func createdAtSnapshot(t *testing.T, pair map[string][]byte) *ProjectSnapshot {
	t.Helper()
	fake := newSnapshotFake(t)
	snapshot := &ProjectSnapshot{client: fake, Head: createCommittedHead, files: map[string]githubauth4datatug.GitHubTreeEntry{}}
	for name, body := range pair {
		oid := testGitBlobOID(body)
		fake.files[oid] = body
		snapshot.files[name] = githubauth4datatug.GitHubTreeEntry{Path: name, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(body))}
	}
	return snapshot
}

func TestQueryCreatedAtRemainsServerOwnedAcrossPreviewReadAndUpdate(t *testing.T) {
	at := time.Date(2026, 10, 21, 12, 0, 0, 123, time.UTC)
	ctx := datatug.WithQueryCreationTime(context.Background(), at)
	request := queryRequest()
	request.Query.ID = "q"
	request.Query.Title = "Q"
	request.Query.CreatedAt = "client-forged"
	created, err := PreviewQueryMutation(ctx, request, nil)
	if err != nil {
		t.Fatal(err)
	}
	if created.Response.Query.CreatedAt != at.Format(time.RFC3339Nano) {
		t.Fatalf("caller controlled creation: %q", created.Response.Query.CreatedAt)
	}
	pair := map[string][]byte{}
	for _, change := range created.Changes {
		pair[change.Path] = change.Content
	}
	read, err := createdAtSnapshot(t, pair).ReadQueryRevision(ctx, "~", "q")
	if err != nil || !read.SaveSupported || read.Revision != created.Response.Revision {
		t.Fatalf("Core-created query is not editable: %+v %v", read, err)
	}
	request.IfNoneMatch = false
	request.IfMatch = read.Revision
	request.Query.Title = "Renamed"
	request.Query.Text = "SELECT 2"
	request.Query.CreatedAt = "2099-01-01T00:00:00Z"
	updated, err := PreviewQueryMutation(datatug.WithQueryCreationTime(ctx, at.Add(time.Hour)), request, pair)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Response.Query.CreatedAt != created.Response.Query.CreatedAt {
		t.Fatal("update changed original creation time")
	}
	for _, change := range updated.Changes {
		if change.Delete {
			delete(pair, change.Path)
		} else {
			pair[change.Path] = change.Content
		}
	}
	reread, err := createdAtSnapshot(t, pair).ReadQueryRevision(ctx, "~", "q")
	if err != nil || !reread.SaveSupported || reread.Revision != updated.Response.Revision {
		t.Fatalf("updated query lost canonical revision: %+v %v", reread, err)
	}
	var value datatug.QueryDefWithFolderPath
	if err = json.Unmarshal(reread.Query, &value); err != nil {
		t.Fatal(err)
	}
	if value.CreatedAt != created.Response.Query.CreatedAt {
		t.Fatal("persisted original creation time changed")
	}
}

func TestQueryCreatedAtInvalidPersistedMetadataIsRejected(t *testing.T) {
	for name, value := range map[string]any{"missing": nil, "null": nil, "number": 7, "array": []string{}, "empty": "", "invalid": "yesterday", "zero": "0001-01-01T00:00:00Z", "non-UTC": "2026-10-21T13:00:00+01:00", "unknown-field": "2026-10-21T12:00:00Z"} {
		t.Run(name, func(t *testing.T) {
			fields := map[string]any{"id": "q", "title": "Q", "type": "TugQL"}
			if name != "missing" {
				fields["createdAt"] = value
			}
			if name == "unknown-field" {
				fields["privileged"] = true
			}
			raw, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			pair := map[string][]byte{"queries/q.query.json": raw, "queries/q.query.tugql": []byte("SELECT 1")}
			read, err := createdAtSnapshot(t, pair).ReadQueryRevision(context.Background(), "~", "q")
			if name == "unknown-field" {
				if err != nil || read.SaveSupported || read.Revision == "" {
					t.Fatalf("unknown metadata became editable: %+v %v", read, err)
				}
			} else if !errors.Is(err, ErrInvalidProjectSnapshot) || read != nil {
				t.Fatalf("invalid creation metadata was admitted: %+v %v", read, err)
			}
			request := queryRequest()
			request.Query.ID = "q"
			request.Query.Title = "Q"
			request.IfNoneMatch = false
			request.IfMatch = "invalid-metadata-revision"
			if read != nil {
				request.IfMatch = read.Revision
			}
			if _, err = PreviewQueryMutation(context.Background(), request, pair); err == nil || (name == "unknown-field" && !errors.Is(err, ErrUnsupportedExistingQuery)) {
				t.Fatalf("invalid persisted metadata accepted: %v", err)
			}
		})
	}
}
