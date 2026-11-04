package testsupport4datatug

import (
	"io/fs"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/testsupport4datatug/fakeoriginallog"
)

// OriginalLogOpener is a facade4datatug.OriginalLogOpener test double for
// external tests that compose a DetectiveService. Hosts inject the real adapter.
func OriginalLogOpener(files fs.FS, source facade4datatug.OriginalLogSource) (facade4datatug.OriginalLogDB, error) {
	db, err := fakeoriginallog.Open(files, fakeoriginallog.Source{ID: source.ID, Collection: source.Collection, Path: source.Path, TimestampField: source.TimestampField, MaxFileBytes: source.MaxFileBytes, MaxLineBytes: source.MaxLineBytes, MaxEntries: source.MaxEntries})
	if err != nil {
		return nil, err
	}
	return db, nil
}
