package facade4datatug

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"
)

type shippingSQLFileProtocol struct {
	*os.File
	writeErr, closeErr error
	short, closed      bool
}

func (f *shippingSQLFileProtocol) Write(bytes []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	if f.short {
		return f.File.Write(bytes[:len(bytes)/2])
	}
	return f.File.Write(bytes)
}
func (f *shippingSQLFileProtocol) Close() error {
	f.closed = true
	return errors.Join(f.File.Close(), f.closeErr)
}

func TestShippingSQLRootedExclusiveMaterializationAndWriteProtocol(t *testing.T) {
	for _, mode := range []string{"closed-root", "collision", "symlink", "internal-symlink"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			assetAssert.NoError(t, err)
			defer func() { _ = root.Close() }()
			target := filepath.Join(t.TempDir(), "original")
			assetAssert.NoError(t, os.WriteFile(target, []byte("original"), 0600))
			switch mode {
			case "closed-root":
				assetAssert.NoError(t, root.Close())
			case "collision":
				assetAssert.NoError(t, root.WriteFile("application.sqlite", []byte("original"), 0600))
			case "internal-symlink":
				assetAssert.NoError(t, root.WriteFile("original", []byte("original"), 0600))
				assetAssert.NoError(t, os.Symlink("original", filepath.Join(dir, "application.sqlite")))
			case "symlink":
				assetAssert.NoError(t, os.Symlink(target, filepath.Join(dir, "application.sqlite")))
			}
			assetAssert.Error(t, materializeShippingSQL(root, []byte("replacement")))
			original, err := os.ReadFile(target)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, "original", string(original))
			if mode == "internal-symlink" {
				inside, e := root.ReadFile("original")
				assetAssert.NoError(t, e)
				assetAssert.Equal(t, "original", string(inside))
			}
		})
	}
	for _, mode := range []string{"write", "close", "short", "success"} {
		t.Run(mode, func(t *testing.T) {
			file, err := os.OpenFile(filepath.Join(t.TempDir(), "application.sqlite"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			assetAssert.NoError(t, err)
			protocol := &shippingSQLFileProtocol{File: file}
			switch mode {
			case "write":
				protocol.writeErr = io.ErrClosedPipe
			case "close":
				protocol.closeErr = io.ErrUnexpectedEOF
			case "short":
				protocol.short = true
			}
			err = writeShippingSQLFile(protocol, []byte("closed application bytes"))
			if mode == "success" {
				assetAssert.NoError(t, err)
			} else {
				assetAssert.Error(t, err)
			}
			if !protocol.closed {
				t.Fatal("file close skipped after write failure")
			}
			_, err = file.Stat()
			assetAssert.Error(t, err)
		})
	}
}

func TestShippingSQLPublicConnectionLimitsAndCancellation(t *testing.T) {
	db := openShippingSQLite(":memory:")
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(context.Background())
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, configureShippingSQLConnection(context.Background(), conn))
	limit, err := sqlite.Limit(conn, 0, -1)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, 150<<10, limit)
	_, err = conn.ExecContext(context.Background(), "CREATE TABLE forbidden(id INTEGER)")
	assetAssert.Error(t, err)
	var trusted int
	assetAssert.NoError(t, conn.QueryRowContext(context.Background(), "PRAGMA trusted_schema").Scan(&trusted))
	assetAssert.Equal(t, 0, trusted)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	assetAssert.Error(t, configureShippingSQLConnection(canceled, conn))
	q := shippingSQLDefinition("SELECT @order_id AS n")
	_, err = executeShippingSQLConnection(canceled, conn, models4datatug.ShippingRevision{}, q, HostedSavedQueryExecution{}, nil, time.Now())
	assetAssert.ErrorIs(t, err, context.Canceled)
	assetAssert.NoError(t, conn.Close())
	assetAssert.Error(t, configureShippingSQLConnection(context.Background(), conn))
}

type shippingChangingColumnsConnector struct{ driver.Connector }

func (c shippingChangingColumnsConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return shippingChangingColumnsConn{Conn: conn}, nil
}

type shippingChangingColumnsConn struct{ driver.Conn }

func (c shippingChangingColumnsConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &shippingChangingColumnsRows{}, nil
}

type shippingChangingColumnsRows struct{ calls int }

func (r *shippingChangingColumnsRows) Columns() []string {
	r.calls++
	if r.calls == 1 {
		return []string{"n"}
	}
	return []string{"n", "unexpected"}
}
func (r *shippingChangingColumnsRows) Close() error { return nil }
func (r *shippingChangingColumnsRows) Next(values []driver.Value) error {
	for i := range values {
		values[i] = int64(1)
	}
	return nil
}

func TestShippingSQLRowsFailClosedOnDriverAndProvenanceErrors(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"closed-rows", "cell-type", "iteration", "scan-width", "invalid-clock"} {
		t.Run(mode, func(t *testing.T) {
			var db *sql.DB
			switch mode {
			case "iteration":
				db = sql.OpenDB(shippingFaultConnector{Connector: shippingConnector{path: ":memory:"}, fault: &shippingSQLFault{match: "", mode: "next"}})
			case "scan-width":
				db = sql.OpenDB(shippingChangingColumnsConnector{Connector: shippingConnector{path: ":memory:"}})
			default:
				db = openShippingSQLite(":memory:")
			}
			defer func() { _ = db.Close() }()
			text := "SELECT 1 AS n"
			if mode == "cell-type" {
				text = "SELECT 'not-an-integer' AS n"
			}
			rows, err := db.QueryContext(ctx, text)
			assetAssert.NoError(t, err)
			defer func() { _ = rows.Close() }()
			definition := shippingSQLDefinition("SELECT @order_id AS n")
			if mode == "iteration" {
				definition.Recordsets[0].Columns = datatug.RecordsetColumnDefs{{Name: "route", Type: "string"}, {Name: "partner", Type: "string"}}
			}
			if mode == "closed-rows" {
				assetAssert.NoError(t, rows.Close())
			}
			at := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
			if mode == "invalid-clock" {
				at = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
			}
			result, err := readShippingSQLRows(rows, models4datatug.ShippingRevision{}, definition, HostedSavedQueryExecution{QueryID: "shipping/failure"}, at)
			assetAssert.Error(t, err)
			expected := ""
			switch mode {
			case "closed-rows":
				expected = "Rows are closed"
			case "iteration":
				expected = "iteration failed"
			case "scan-width":
				expected = "destination arguments"
			default:
				assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
			}
			if expected != "" && !strings.Contains(err.Error(), expected) {
				t.Fatalf("wrong driver failure: %v", err)
			}
			if len(result.ResultJSON) != 0 {
				t.Fatal("driver failure returned partial evidence")
			}
		})
	}
}

func TestShippingSQLPrivateDirectoryFailureCannotReachDriver(t *testing.T) {
	s, a, _ := shippingPublishedFixture(t)
	ctx := context.Background()
	pin, blob, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	q := shippingSQLDefinition("SELECT @order_id AS n")
	request := HostedSavedQueryExecution{QueryID: "shipping/receipt", Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11045"))}}
	args, err := shippingSQLArguments(q.QueryDef, request.Inputs)
	assetAssert.NoError(t, err)
	for _, mode := range []string{"missing-root", "collision", "symlink"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			switch mode {
			case "missing-root":
				dir = filepath.Join(dir, "missing")
			case "collision":
				assetAssert.NoError(t, os.WriteFile(filepath.Join(dir, "application.sqlite"), []byte("untouched"), 0600))
			case "symlink":
				target := filepath.Join(t.TempDir(), "outside")
				assetAssert.NoError(t, os.WriteFile(target, []byte("untouched"), 0600))
				assetAssert.NoError(t, os.Symlink(target, filepath.Join(dir, "application.sqlite")))
			}
			result, err := executeShippingSQLAt(ctx, dir, blob, pin, q, request, args, s.now())
			assetAssert.Error(t, err)
			if len(result.ResultJSON) != 0 {
				t.Fatal("failed exclusive materialization reached result availability")
			}
		})
	}
}
