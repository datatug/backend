package testsupport4datatug

import (
	"testing"
	"testing/fstest"

	"github.com/datatug/backend/facade4datatug"
)

func TestOriginalLogOpener(t *testing.T) {
	source := facade4datatug.OriginalLogSource{ID: "id", Collection: "c", Path: "a.jsonl", TimestampField: "at", MaxFileBytes: 1 << 10, MaxLineBytes: 64, MaxEntries: 2, MaxResults: 1}
	db, err := OriginalLogOpener(fstest.MapFS{"a.jsonl": {Data: []byte("{}\n")}}, source)
	if err != nil || db == nil || db.Close() != nil {
		t.Fatal(err)
	}
	if db, err = OriginalLogOpener(fstest.MapFS{}, source); err == nil || db != nil {
		t.Fatal("missing log opened", err)
	}
}
