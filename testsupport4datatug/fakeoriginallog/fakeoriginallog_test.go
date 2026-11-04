package fakeoriginallog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/dal-go/record"
)

func source(path string) Source {
	return Source{ID: "id", Collection: "c", Path: path, TimestampField: "at", MaxFileBytes: 1 << 10, MaxLineBytes: 128, MaxEntries: 3}
}

func get(t *testing.T, db *DB, raw string, start, end int) (map[string]any, error) {
	t.Helper()
	digest := sha256.Sum256([]byte(raw))
	ref := fmt.Sprintf("id:c:%s:%d:%d", hex.EncodeToString(digest[:]), start, end)
	id := sha256.Sum256([]byte(ref))
	data := map[string]any{}
	err := db.Get(context.Background(), record.NewRecordWithData(record.NewKeyWithID("c", hex.EncodeToString(id[:])), data))
	if err == nil && data["source_ref"] != ref {
		t.Fatal("wrong ref", data)
	}
	return data, err
}

func TestOpenFramesEntriesAndParseStatus(t *testing.T) {
	lines := []string{`{"at":"2026-10-22T00:00:00Z"}` + "\r\n", `{}` + "\n", `{"at":"bad"}` + "\n"}
	raw := strings.Join(lines, "")
	db, err := Open(fstest.MapFS{"a.jsonl": {Data: []byte(raw)}}, source("a.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	start := 0
	for i, want := range []string{"parsed", "missing_timestamp", "invalid_timestamp"} {
		data, err := get(t, db, raw, start, start+len(lines[i]))
		if err != nil || data["parse_status"] != want || data["raw"] != lines[i] || data["parser"] != "jsonl" || data["byte_offset"] != int64(start) {
			t.Fatalf("%d: %#v %v", i, data, err)
		}
		start += len(lines[i])
	}
	if _, err = get(t, db, raw, 1, len(lines[0])); !record.IsNotFound(err) {
		t.Fatal("non-entry span found", err)
	}
	if db.Close() != nil || !db.Closed {
		t.Fatal("close")
	}
	for _, malformed := range []string{`{"at":`, `{} {}`, `null`} {
		db, err = Open(fstest.MapFS{"m.jsonl": {Data: []byte(malformed)}}, source("m.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		if data, err := get(t, db, malformed, 0, len(malformed)); err != nil || data["parse_status"] != "malformed" {
			t.Fatalf("%q: %#v %v", malformed, data, err)
		}
	}
}

func TestOpenRefusesPathsLimitsAndMissingFiles(t *testing.T) {
	files := fstest.MapFS{"big.jsonl": {Data: make([]byte, 2<<10)}, "line.jsonl": {Data: []byte(strings.Repeat("x", 129))}, "many.jsonl": {Data: []byte("{}\n{}\n{}\n{}\n")}}
	for path, want := range map[string]error{`a\b.jsonl`: ErrPath, "../a.jsonl": ErrPath, "big.jsonl": ErrLimit, "line.jsonl": ErrLimit, "many.jsonl": ErrLimit} {
		if _, err := Open(files, source(path)); !errors.Is(err, want) {
			t.Errorf("%s: %v", path, err)
		}
	}
	if _, err := Open(files, source("missing.jsonl")); err == nil {
		t.Fatal("missing file opened")
	}
}
