// Package fakeoriginallog is a test double for the host-composed original-log
// adapter behind facade4datatug.OriginalLogOpener. The real DALgo adapter is
// composed and tested by the host. It imports no backend package, so internal
// facade tests can use it without an import cycle.
package fakeoriginallog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
)

// ErrLimit reports a source over a configured limit.
var ErrLimit = errors.New("fake original log: limit exceeded")

// ErrPath reports a configured path that is not a clean, local, slash-separated path.
var ErrPath = errors.New("fake original log: invalid immutable source path")

// Source is the trusted configuration of one JSONL log, mirroring the
// backend's original-log port without importing it.
type Source struct {
	ID, Collection, Path, TimestampField string
	MaxFileBytes                         int64
	MaxLineBytes, MaxEntries             int
}

// DB frames JSONL entries (terminator included) and exposes them by the hex
// SHA-256 of their source_ref. Only Get and Close are implemented; any other
// dal.DB method panics on the nil embedded DB.
type DB struct {
	dal.DB
	rows   map[string]map[string]any
	Closed bool
}

func (d *DB) Get(_ context.Context, r record.Record) error {
	row, ok := d.rows[fmt.Sprint(r.Key().ID)]
	if !ok {
		return dal.NewErrNotFoundByKey(r.Key(), nil)
	}
	data := r.Data().(map[string]any)
	for k, v := range row {
		data[k] = v
	}
	return nil
}

func (d *DB) Close() error { d.Closed = true; return nil }

// Open reads source.Path from files and frames it. It never closes files.
func Open(files fs.FS, source Source) (*DB, error) {
	if !fs.ValidPath(source.Path) || strings.Contains(source.Path, "\\") {
		return nil, ErrPath
	}
	raw, err := fs.ReadFile(files, source.Path)
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > source.MaxFileBytes {
		return nil, ErrLimit
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	db := &DB{rows: map[string]map[string]any{}}
	for start := 0; start < len(raw); {
		end := bytes.IndexByte(raw[start:], '\n')
		if end < 0 {
			end = len(raw)
		} else {
			end += start + 1
		}
		if end-start > source.MaxLineBytes || len(db.rows) >= source.MaxEntries {
			return nil, ErrLimit
		}
		entry := raw[start:end]
		ref := fmt.Sprintf("%s:%s:%s:%d:%d", source.ID, source.Collection, digest, start, end)
		id := sha256.Sum256([]byte(ref))
		db.rows[hex.EncodeToString(id[:])] = map[string]any{"raw": string(entry), "source_ref": ref, "parser": "jsonl", "parse_status": parseStatus(entry, source.TimestampField), "byte_offset": int64(start)}
		start = end
	}
	return db, nil
}

func parseStatus(entry []byte, timestampField string) string {
	var fields map[string]any
	decoder := jsontext.NewDecoder(bytes.NewReader(entry))
	if json.UnmarshalDecode(decoder, &fields) != nil || fields == nil {
		return "malformed"
	}
	if _, err := decoder.ReadToken(); err != io.EOF {
		return "malformed"
	}
	value, ok := fields[timestampField]
	if !ok {
		return "missing_timestamp"
	}
	text, _ := value.(string)
	if _, err := time.Parse(time.RFC3339Nano, text); err != nil {
		return "invalid_timestamp"
	}
	return "parsed"
}
