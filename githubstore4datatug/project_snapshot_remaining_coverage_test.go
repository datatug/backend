package githubstore4datatug

import (
	"context"
	"errors"
	"github.com/datatug/backend/githubauth4datatug"
	"strings"
	"testing"
)

func TestSnapshotFolderDescriptorsRejectCorruptionBeforeDiscovery(t *testing.T) {
	for _, mode := range []string{"missing blob", "json", "version", "name", "size"} {
		t.Run(mode, func(t *testing.T) {
			fake := newSnapshotFake(t)
			body := []byte(`{"version":1,"name":"folder"}`)
			switch mode {
			case "json":
				body = []byte(`{`)
			case "version":
				body = []byte(`{"version":2,"name":"folder"}`)
			case "name":
				body = []byte(`{"version":1,"name":"foreign"}`)
			case "size":
				body = []byte(strings.Repeat(" ", 4097))
			}
			oid := testGitBlobOID(body)
			fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: "demo-project-1/queries/folder/.datatug-query-folder.json", Type: "blob", OID: oid, Mode: "100644", Size: int64(len(body))})
			if mode != "missing blob" {
				fake.files[oid] = body
			}
			snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = snapshot.AllQueries(context.Background()); err == nil || mode != "missing blob" && !errors.Is(err, ErrInvalidProjectSnapshot) {
				t.Fatal("corrupt folder discovered", err)
			}
		})
	}
}
