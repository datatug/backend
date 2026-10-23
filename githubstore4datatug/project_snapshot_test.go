package githubstore4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type snapshotFake struct {
	files    map[string][]byte
	tree     []githubauth4datatug.GitHubTreeEntry
	refReads int
	corrupt  bool
}

func newSnapshotFake(t *testing.T) *snapshotFake {
	t.Helper()
	files, err := template4datatug.DemoProjectFiles("demo-project-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := template4datatug.StampClonedQueryCreation(files, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	f := &snapshotFake{files: map[string][]byte{}}
	for name, content := range files {
		oid := testGitBlobOID(content)
		f.files[oid] = content
		f.tree = append(f.tree, githubauth4datatug.GitHubTreeEntry{Path: name, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(content))})
	}
	return f
}
func (f *snapshotFake) GetRef(_ context.Context, branch string) (githubauth4datatug.GitHubRef, error) {
	f.refReads++
	return githubauth4datatug.GitHubRef{Name: branch, OID: createCommittedHead}, nil
}
func (f *snapshotFake) GetCommit(_ context.Context, oid string) (githubauth4datatug.GitHubCommit, error) {
	if oid != createCommittedHead {
		return githubauth4datatug.GitHubCommit{}, errors.New("wrong oid")
	}
	return githubauth4datatug.GitHubCommit{OID: oid, TreeOID: createTreeOID}, nil
}
func (f *snapshotFake) GetTree(_ context.Context, oid string) ([]githubauth4datatug.GitHubTreeEntry, error) {
	if oid != createTreeOID {
		return nil, errors.New("wrong tree")
	}
	return f.tree, nil
}
func (f *snapshotFake) GetBlob(_ context.Context, oid string) ([]byte, error) {
	b, ok := f.files[oid]
	if !ok {
		return nil, errors.New("wrong blob")
	}
	if f.corrupt {
		return []byte("foreign"), nil
	}
	return b, nil
}

func TestPinnedProjectSnapshotReadsRichDemoQueriesWithoutRefRefresh(t *testing.T) {
	fake := newSnapshotFake(t)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	summary, err := snapshot.ProjectSummary(context.Background())
	if err != nil || !strings.Contains(string(summary), "DataTug Demo: DemoDB datasets") {
		t.Fatalf("summary %s: %v", summary, err)
	}
	folder, err := snapshot.AllQueries(context.Background())
	if err != nil || folder.ID != "~" || len(folder.Folders) != 9 {
		t.Fatalf("folders=%+v err=%v", folder, err)
	}
	for _, tc := range []struct{ folder, id, kind string }{
		{"albums", "albums_by_title", "SQL"},
		{"demodb", "chinook-top-customer-spend", "SQL"},
		{"customers", "customer-invoices", "TugQL"},
		{"hosted", "chinook-customer-preview", "TugQL"},
		{"reference", "country-facts", "HTTP"},
	} {
		pair, kind, err := snapshot.QueryFiles(context.Background(), tc.folder, tc.id)
		if err != nil || kind != tc.kind || len(pair) != 2 {
			t.Fatalf("%s/%s: %s %v", tc.folder, tc.id, kind, err)
		}
	}
	if fake.refReads != 1 {
		t.Fatalf("ref reads=%d, want one pinned head", fake.refReads)
	}
}

func TestPinnedProjectSnapshotRefusesBlobMismatch(t *testing.T) {
	fake := newSnapshotFake(t)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	fake.corrupt = true
	if _, err = snapshot.ProjectSummary(context.Background()); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf("corrupt blob read: %v", err)
	}
}

func TestPinnedProjectSnapshotRejectsUntrustedTreeEntriesBeforePrivateRead(t *testing.T) {
	fake := newSnapshotFake(t)
	original := append([]githubauth4datatug.GitHubTreeEntry(nil), fake.tree...)
	for _, tc := range []struct {
		name   string
		mutate func([]githubauth4datatug.GitHubTreeEntry) []githubauth4datatug.GitHubTreeEntry
		want   error
	}{
		{"duplicate path", func(tree []githubauth4datatug.GitHubTreeEntry) []githubauth4datatug.GitHubTreeEntry {
			return append(tree, tree[0])
		}, ErrInvalidProjectSnapshot},
		{"untrusted parent traversal", func(tree []githubauth4datatug.GitHubTreeEntry) []githubauth4datatug.GitHubTreeEntry {
			return append(tree, githubauth4datatug.GitHubTreeEntry{Path: "../private", Type: "blob", Mode: "100644", OID: createTreeOID})
		}, ErrInvalidProjectSnapshot},
		{"symlink in project", func(tree []githubauth4datatug.GitHubTreeEntry) []githubauth4datatug.GitHubTreeEntry {
			return append(tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/link", Type: "blob", Mode: "120000", OID: createTreeOID})
		}, ErrInvalidProjectSnapshot},
		{"submodule in project", func(tree []githubauth4datatug.GitHubTreeEntry) []githubauth4datatug.GitHubTreeEntry {
			return append(tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/other", Type: "commit", Mode: "160000", OID: createTreeOID})
		}, ErrInvalidProjectSnapshot},
		{"oversized project file", func(tree []githubauth4datatug.GitHubTreeEntry) []githubauth4datatug.GitHubTreeEntry {
			return append(tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/large", Type: "blob", Mode: "100644", OID: createTreeOID, Size: maxProjectReadFile + 1})
		}, ErrInvalidProjectSnapshot},
		{"missing manifest", func(tree []githubauth4datatug.GitHubTreeEntry) []githubauth4datatug.GitHubTreeEntry {
			for i, entry := range tree {
				if entry.Path == "demo-project-1/datatug-project.json" {
					return append(tree[:i], tree[i+1:]...)
				}
			}
			return tree
		}, ErrProjectFileMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake.tree = tc.mutate(append([]githubauth4datatug.GitHubTreeEntry(nil), original...))
			if _, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work"); !errors.Is(err, tc.want) {
				t.Fatalf("untrusted tree accepted: %v", err)
			}
		})
	}
}

func TestPinnedProjectSnapshotRefusesCorruptPrivateMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		content    []byte
		read       func(context.Context, *ProjectSnapshot) error
	}{
		{"missing project identity", "demo-project-1/datatug-project.json", []byte(`{"id":"","title":"Project","access":"protected"}`), func(ctx context.Context, s *ProjectSnapshot) error { _, err := s.ProjectSummary(ctx); return err }},
		{"malformed query listing", "demo-project-1/queries/corrupt.query.json", []byte(`{"id":`), func(ctx context.Context, s *ProjectSnapshot) error { _, err := s.AllQueries(ctx); return err }},
		{"malformed query read", "demo-project-1/queries/corrupt.query.json", []byte(`{"id":`), func(ctx context.Context, s *ProjectSnapshot) error {
			_, err := s.ReadQueryRevision(ctx, "~", "corrupt")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newSnapshotFake(t)
			oid := testGitBlobOID(tc.content)
			fake.files[oid] = tc.content
			found := false
			for i := range fake.tree {
				if fake.tree[i].Path == tc.file {
					fake.tree[i].OID = oid
					fake.tree[i].Size = int64(len(tc.content))
					found = true
					break
				}
			}
			if !found {
				fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: tc.file, Type: "blob", Mode: "100644", OID: oid, Size: int64(len(tc.content))})
			}
			snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.read(context.Background(), snapshot); !errors.Is(err, ErrInvalidProjectSnapshot) {
				t.Fatalf("corrupt metadata returned: %v", err)
			}
		})
	}
}

func TestPinnedProjectSnapshotMarksRichAndLegacyQueriesReadOnly(t *testing.T) {
	fake := newSnapshotFake(t)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	for _, location := range []struct{ folder, id string }{{"albums", "albums_by_title"}, {"demodb", "chinook-top-customer-spend"}, {"customers", "customer-invoices"}} {
		read, err := snapshot.ReadQueryRevision(context.Background(), location.folder, location.id)
		if err != nil || read.SaveSupported || read.Revision == "" || read.BranchHead != createCommittedHead || !strings.Contains(string(read.Query), `"text"`) {
			t.Fatalf("%s/%s read=%+v err=%v", location.folder, location.id, read, err)
		}
	}
}

func TestPinnedProjectSnapshotReturnsCoreRevisionForNarrowSavedQuery(t *testing.T) {
	fake := newSnapshotFake(t)
	for name, content := range map[string][]byte{
		"demo-project-1/queries/saved.query.json":  []byte(`{"id":"saved","title":"Saved","type":"TugQL","createdAt":"2026-10-01T00:00:00Z"}`),
		"demo-project-1/queries/saved.query.tugql": []byte("SELECT CustomerId FROM chinook.Customer"),
	} {
		oid := testGitBlobOID(content)
		fake.files[oid] = content
		fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: name, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(content))})
	}
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	read, err := snapshot.ReadQueryRevision(context.Background(), "~", "saved")
	if err != nil || !read.SaveSupported || len(read.Revision) != 64 || read.BranchHead != createCommittedHead {
		t.Fatalf("saved read %+v err=%v", read, err)
	}
}

func TestPinnedProjectSnapshotReadsSavedSQLQueryConnection(t *testing.T) {
	ctx := context.Background()
	request := queryRequest()
	request.Query.ID, request.Query.Title = "saved", "Saved SQL"
	request.Query.Type = datatug.QueryTypeSQL
	request.Query.Text = "SELECT CustomerId FROM Customer"
	request.Query.ConnectionID = "chinook-sqlite"
	request.Query.Federation = nil
	saved, err := PreviewQueryMutation(ctx, request, nil)
	if err != nil {
		t.Fatal(err)
	}
	fake := newSnapshotFake(t)
	for _, change := range saved.Changes {
		oid := testGitBlobOID(change.Content)
		fake.files[oid] = change.Content
		fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/" + change.Path, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(change.Content))})
	}
	snapshot, err := OpenProjectSnapshot(ctx, fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	read, err := snapshot.ReadQueryRevision(ctx, "~", request.Query.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !read.SaveSupported || read.UnsupportedSaveReason != "" || read.Revision != saved.Response.Revision || read.BranchHead != createCommittedHead {
		t.Fatalf("saved SQL query is not editable with its canonical revision: %+v; saved revision=%q", read, saved.Response.Revision)
	}
	var query datatug.QueryDefWithFolderPath
	if err := json.Unmarshal(read.Query, &query); err != nil {
		t.Fatal(err)
	}
	if query.ConnectionID != request.Query.ConnectionID || query.ID != request.Query.ID || query.Title != request.Query.Title || query.Type != request.Query.Type || query.Text != request.Query.Text || query.FolderPath != "~" {
		t.Fatalf("saved SQL query changed on read: %+v", query)
	}
}

func TestPinnedProjectSnapshotKeepsUnsupportedQueryMetadataReadOnly(t *testing.T) {
	for _, tc := range []struct {
		name, metadata string
	}{
		{"unknown top-level field", `{"id":"saved","title":"Saved","type":"TugQL","purpose":"legacy contract","createdAt":"2026-10-01T00:00:00Z"}`},
		{"unknown field alongside connection", `{"id":"saved","title":"Saved","type":"TugQL","connectionId":"chinook-sqlite","purpose":"legacy contract","createdAt":"2026-10-01T00:00:00Z"}`},
		{"invalid connection type", `{"id":"saved","title":"Saved","type":"TugQL","connectionId":123,"createdAt":"2026-10-01T00:00:00Z"}`},
		{"unknown nested federation field", `{"id":"saved","title":"Saved","type":"TugQL","federation":{"ovdbBaseUrl":"https://demodb.dev/ovdb","expectedServerIdentity":"legacy"},"createdAt":"2026-10-01T00:00:00Z"}`},
		{"identity differs from path", `{"id":"other","title":"Saved","type":"TugQL","createdAt":"2026-10-01T00:00:00Z"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newSnapshotFake(t)
			for name, content := range map[string][]byte{
				"demo-project-1/queries/saved.query.json":  []byte(tc.metadata),
				"demo-project-1/queries/saved.query.tugql": []byte("SELECT CustomerId FROM chinook.Customer"),
			} {
				oid := testGitBlobOID(content)
				fake.files[oid] = content
				fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: name, Type: "blob", Mode: "100644", OID: oid, Size: int64(len(content))})
			}
			snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
			if err != nil {
				t.Fatal(err)
			}
			read, err := snapshot.ReadQueryRevision(context.Background(), "~", "saved")
			if err != nil || read.SaveSupported || read.Revision == "" || !strings.Contains(string(read.Query), `"text"`) {
				t.Fatalf("unsupported definition lost on read: %+v %v", read, err)
			}
		})
	}
}

func TestClonedTemplateQueriesHaveMandatoryCreationOnRawReadAndList(t *testing.T) {
	at := time.Date(2026, 10, 21, 12, 34, 56, 0, time.UTC)
	files, err := template4datatug.CloneDemoProject("demo-project-1", "new-project", "New project", at)
	if err != nil {
		t.Fatal(err)
	}
	fake := &snapshotFake{files: map[string][]byte{}}
	for name, content := range files {
		oid := testGitBlobOID(content)
		fake.files[oid] = content
		fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: name, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(content))})
	}
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	listed, err := snapshot.AllQueries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	var check func(*QueryFolder)
	check = func(folder *QueryFolder) {
		for _, raw := range folder.Items {
			var q struct {
				CreatedAt string `json:"createdAt"`
			}
			if json.Unmarshal(raw, &q) != nil || q.CreatedAt != at.Format(time.RFC3339Nano) {
				t.Fatalf("missing cloned query timestamp: %s", raw)
			}
			count++
		}
		for _, sub := range folder.Folders {
			check(sub)
		}
	}
	check(listed)
	if count == 0 {
		t.Fatal("no saved queries")
	}
	read, err := snapshot.ReadQueryRevision(context.Background(), "hosted", "chinook-customer-preview")
	if err != nil {
		t.Fatal(err)
	}
	var q struct {
		CreatedAt string `json:"createdAt"`
	}
	if json.Unmarshal(read.Query, &q) != nil || q.CreatedAt != at.Format(time.RFC3339Nano) {
		t.Fatal("raw read lost creation metadata")
	}
}

func TestRawGitHubQueryReadAndListRejectMissingCreation(t *testing.T) {
	fake := newSnapshotFake(t)
	raw := []byte(`{"id":"missing-date","type":"SQL","title":"Missing date"}`)
	oid := testGitBlobOID(raw)
	fake.files[oid] = raw
	fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/queries/missing-date.query.json", Type: "blob", OID: oid, Mode: "100644", Size: int64(len(raw))})
	body := []byte("SELECT 1")
	bodyOID := testGitBlobOID(body)
	fake.files[bodyOID] = body
	fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/queries/missing-date.query.sql", Type: "blob", OID: bodyOID, Mode: "100644", Size: int64(len(body))})
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = snapshot.AllQueries(context.Background()); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf("list accepted undated saved query: %v", err)
	}
	if _, err = snapshot.ReadQueryRevision(context.Background(), "~", "missing-date"); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf("read masked undated query as unsupported: %v", err)
	}
}
