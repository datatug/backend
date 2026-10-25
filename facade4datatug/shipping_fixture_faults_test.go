package facade4datatug

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/datatug/backend/models4datatug"
)

func shippingPackage(t *testing.T) fstest.MapFS {
	t.Helper()
	m := fstest.MapFS{}
	err := fs.WalkDir(shippingFixture, shippingFixturePath[:len(shippingFixturePath)-1], func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if !d.IsDir() {
			b, e := shippingFixture.ReadFile(p)
			if e != nil {
				return e
			}
			m[p] = &fstest.MapFile{Data: b}
		}
		return nil
	})
	assetAssert.NoError(t, err)
	return m
}
func TestShippingFixturePackageAndPrivateOutputFailures(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"base.sqlite", "schema.sql", "manifest.json", "logs/base.jsonl"} {
		for _, mode := range []string{"missing", "corrupt"} {
			t.Run(name+mode, func(t *testing.T) {
				m := shippingPackage(t)
				if mode == "missing" {
					delete(m, shippingFixturePath+name)
				} else {
					m[shippingFixturePath+name] = &fstest.MapFile{Data: []byte("corrupt")}
				}
				_, _, _, err := prepareShippingAt(ctx, t.TempDir(), m, nil, "generation", "initialize", 0)
				assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
			})
		}
	}
	t.Run("temp unavailable", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
		_, _, _, err := prepareShipping(ctx, nil, "g", "initialize", 0)
		assetAssert.Error(t, err)
	})
	t.Run("input write failure", func(t *testing.T) {
		dir := t.TempDir()
		assetAssert.NoError(t, os.Mkdir(filepath.Join(dir, "application.sqlite"), 0700))
		_, _, _, err := prepareShippingAt(ctx, dir, shippingFixture, nil, "g", "initialize", 0)
		assetAssert.Error(t, err)
	})
	for _, mode := range []string{"missing", "wal", "journal", "oversize"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "application.sqlite")
			switch mode {
			case "wal":
				assetAssert.NoError(t, os.WriteFile(path+"-wal", []byte("not accepted"), 0600))
			case "journal":
				assetAssert.NoError(t, os.WriteFile(path+"-journal", []byte("not accepted"), 0600))
			case "oversize":
				assetAssert.NoError(t, os.WriteFile(path, make([]byte, models4datatug.ShippingMaxBytes+1), 0600))
			}
			_, _, _, err := readShippingOutput(filepath.Dir(path), nil, "g", models4datatug.ShippingRevision{})
			assetAssert.Error(t, err)
		})
	}
	c := shippingConnector{path: filepath.Join(t.TempDir(), "missing", "database")}
	_, err := c.Connect(ctx)
	assetAssert.Error(t, err)
	if c.Driver() == nil {
		t.Fatal("missing real driver")
	}
}

// This connector wraps the real SQLite driver at its documented database/sql
// boundary. It exercises actual application rollback/error propagation without
// changing a production global or introducing a test-only service hook.
type shippingSQLFault struct {
	match  string
	mode   string
	cancel context.CancelFunc
}
type shippingFaultConnector struct {
	driver.Connector
	fault *shippingSQLFault
}

func (c shippingFaultConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, e := c.Connector.Connect(ctx)
	if e != nil {
		return nil, e
	}
	return &shippingSQLConn{Conn: conn, fault: c.fault}, nil
}

type shippingSQLConn struct {
	driver.Conn
	fault *shippingSQLFault
}

func (c *shippingSQLConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if c.fault.mode == "exec" && strings.Contains(q, c.fault.match) {
		return nil, errors.New("SQL exec rejected")
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, q, args)
}
func (c *shippingSQLConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, c.fault.match) {
		switch c.fault.mode {
		case "query":
			return nil, errors.New("SQL query rejected")
		case "scan":
			return &shippingSQLRows{badScan: true}, nil
		case "next":
			return &shippingSQLRows{}, nil
		}
	}
	rows, e := c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
	if e == nil && c.fault.mode == "close" && strings.Contains(q, c.fault.match) {
		return nativeResidualCloseErrorRows{Rows: rows}, nil
	}
	if e == nil && c.fault.mode == "cancel-after-schema" && strings.Contains(q, "sqlite_master") {
		return &shippingCancelRows{Rows: rows, cancel: c.fault.cancel}, nil
	}
	return rows, e
}
func (c *shippingSQLConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	if c.fault.mode == "begin" {
		return nil, errors.New("SQL begin rejected")
	}
	tx, e := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, o)
	if e != nil {
		return nil, e
	}
	return shippingSQLTx{Tx: tx, fail: c.fault.mode == "commit"}, nil
}

type shippingSQLTx struct {
	driver.Tx
	fail bool
}

func (tx shippingSQLTx) Commit() error {
	if tx.fail {
		_ = tx.Rollback()
		return errors.New("SQL commit rejected")
	}
	return tx.Tx.Commit()
}

type shippingSQLRows struct {
	badScan bool
	read    bool
}

func (r *shippingSQLRows) Columns() []string {
	if r.badScan {
		return []string{"bad", "shape", "unexpected", "columns", "extra"}
	}
	return []string{"route", "partner"}
}
func (r *shippingSQLRows) Close() error { return nil }
func (r *shippingSQLRows) Next(v []driver.Value) error {
	if r.badScan && !r.read {
		r.read = true
		for i := range v {
			v[i] = "unexpected"
		}
		return nil
	}
	if r.badScan {
		return io.EOF
	}
	return errors.New("iteration failed")
}

type shippingCancelRows struct {
	driver.Rows
	cancel context.CancelFunc
}

func (r *shippingCancelRows) Close() error { err := r.Rows.Close(); r.cancel(); return err }

func TestShippingRealSQLiteFailureBoundaries(t *testing.T) {
	base, schema, manifest, err := loadShippingFixture(shippingFixture)
	assetAssert.NoError(t, err)
	for _, tc := range []struct{ name, match, mode string }{
		{"pragma", "PRAGMA foreign_keys", "exec"}, {"integrity", "integrity_check", "query"}, {"integrity-scan", "integrity_check", "scan"}, {"schema-query", "sqlite_master", "query"}, {"schema-scan", "sqlite_master", "scan"}, {"schema-next", "sqlite_master", "next"}, {"reference-query", "", "cancel-after-schema"}, {"begin", "", "begin"}, {"workspace", "SELECT generation", "query"}, {"action", "UPDATE workspace_state", "exec"}, {"config", "SELECT current_config", "query"}, {"artifacts", "SELECT count(*) FROM attempts", "query"}, {"commit", "", "commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			path := filepath.Join(t.TempDir(), "application.sqlite")
			assetAssert.NoError(t, os.WriteFile(path, base, 0600))
			db := sql.OpenDB(shippingFaultConnector{Connector: shippingConnector{path: path}, fault: &shippingSQLFault{match: tc.match, mode: tc.mode, cancel: cancel}})
			defer func() { _ = db.Close() }()
			_, err := applyShippingSQLite(ctx, db, schema, manifest, "generation", "initialize", 0)
			assetAssert.Error(t, err)
		})
	}
	db := openShippingSQLite(":memory:")
	defer func() { _ = db.Close() }()
	assetAssert.Error(t, shippingValidateSchema(context.Background(), db, []byte("invalid schema")))
	assetAssert.ErrorIs(t, shippingValidateSchema(context.Background(), db, schema), ErrDetectiveUnavailable)
	// Schema matches but the application state is missing: structural SQL success
	// does not imply an admitted fixture instance.
	_, err = db.Exec(string(schema))
	assetAssert.NoError(t, err)
	_, err = applyShippingSQLite(context.Background(), db, schema, manifest, "g", "correct", 0)
	assetAssert.Error(t, err)
}

func TestShippingReplayRealDriverFailuresAndGuards(t *testing.T) {
	ctx := context.Background()
	base, schema, manifest, err := loadShippingFixture(shippingFixture)
	assetAssert.NoError(t, err)
	corrected, _, _, err := prepareShipping(ctx, base, "shipping-base-v1", "correct", 0)
	assetAssert.NoError(t, err)
	for _, tc := range []struct{ match, mode string }{
		{"SELECT assignment_id", "query"}, {"SELECT route_id", "query"}, {"SELECT route_id", "scan"}, {"SELECT route_id", "next"}, {"SELECT enabled", "query"}, {"SELECT count(*) FROM receipts", "query"}, {"INSERT INTO attempts", "exec"}, {"INSERT INTO events", "exec"},
	} {
		t.Run(tc.match+tc.mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "copy.sqlite")
			assetAssert.NoError(t, os.WriteFile(path, corrected, 0600))
			db := sql.OpenDB(shippingFaultConnector{Connector: shippingConnector{path: path}, fault: &shippingSQLFault{match: tc.match, mode: tc.mode}})
			defer func() { _ = db.Close() }()
			_, err := applyShippingSQLite(ctx, db, schema, manifest, "shipping-base-v1", "replay", 11045)
			assetAssert.Error(t, err)
		})
	}
	for _, mutation := range []string{"UPDATE partners SET enabled=0", "DELETE FROM receipts WHERE request_id='request-11045'", ""} {
		t.Run(mutation, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "copy.sqlite")
			assetAssert.NoError(t, os.WriteFile(path, corrected, 0600))
			db := openShippingSQLite(path)
			defer func() { _ = db.Close() }()
			if mutation != "" {
				_, e := db.Exec(mutation)
				assetAssert.NoError(t, e)
			}
			m := manifest
			if mutation == "" {
				m.Logs[1].Entries = nil
			}
			_, e := applyShippingSQLite(ctx, db, schema, m, "shipping-base-v1", "replay", 11045)
			assetAssert.Error(t, e)
		})
	}
}

func TestShippingRootedOutputRejectsMissingRootAndEscapingSymlinks(t *testing.T) {
	_, _, _, err := readShippingOutput(filepath.Join(t.TempDir(), "missing"), nil, "g", models4datatug.ShippingRevision{})
	assetAssert.Error(t, err)
	outside := filepath.Join(t.TempDir(), "outside.sqlite")
	assetAssert.NoError(t, os.WriteFile(outside, []byte("outside capability"), 0600))
	for _, name := range []string{"application.sqlite", "application.sqlite-wal", "application.sqlite-journal"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			assetAssert.NoError(t, os.Symlink(outside, filepath.Join(dir, name)))
			bytes, _, _, err := readShippingOutput(dir, nil, "g", models4datatug.ShippingRevision{})
			assetAssert.Error(t, err)
			if len(bytes) != 0 {
				t.Fatal("rooted output exposed bytes beyond its private directory")
			}
		})
	}
}
