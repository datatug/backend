package facade4datatug

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
)

func TestServerDiscoveryConsumesPublishedCoreWriter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native host/port IDs use colon filenames")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "datatug-project.json"), []byte(`{"id":"demo","title":"Demo","access":"private"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store := filestore.NewProjectStore("demo", dir)
	server := &datatug.ProjDbServer{Server: datatug.ServerRef{Driver: "mysql", Host: "writer-host", Port: 3306}}
	server.ID = server.Server.GetID()
	server.Title = "Writer fixture"
	if err := server.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := store.DbServersStore("mysql").SaveProjDbServer(t.Context(), server); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	if err := filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(dir, name)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(relative)] = body
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const owning = "dbs/mysql/mysql:writer-host:3306.dbserver.json"
	if len(files[owning]) == 0 {
		t.Fatal("published writer did not emit the expected owning identity", files)
	}
	refs, err := ProjectServerDefinitionRefs(t.Context(), files)
	if err != nil || len(refs) != 1 || refs[0] != (datatug.ProjectObjectRef{Kind: "server", ID: "mysql/" + server.ID}) {
		t.Fatal("published writer discovery", refs, err)
	}
}
