package facade4datatug

import (
	"io/fs"

	"github.com/datatug/backend/testsupport4datatug/fakeoriginallog"
)

// testOriginalLogOpener stands in for the host-composed adapter.
func testOriginalLogOpener(files fs.FS, source OriginalLogSource) (OriginalLogDB, error) {
	db, err := fakeoriginallog.Open(files, fakeoriginallog.Source{ID: source.ID, Collection: source.Collection, Path: source.Path, TimestampField: source.TimestampField, MaxFileBytes: source.MaxFileBytes, MaxLineBytes: source.MaxLineBytes, MaxEntries: source.MaxEntries})
	if err != nil {
		return nil, err
	}
	return db, nil
}
