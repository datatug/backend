package facade4datatug

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"modernc.org/sqlite"
)

func TestConfiguredShippingSQLOwnerEnforcesActualReadOnlyLimitsBeforeReader(t *testing.T) {
	ctx := context.Background()
	db := openShippingSQLite(":memory:")
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	assetAssert.NoError(t, err)
	defer func() { _ = conn.Close() }()
	calls := 0
	err = withShippingSQLConfiguration(ctx, conn, func(actual *sql.Conn) error {
		calls++
		if actual != conn {
			t.Fatal("configuration substituted connection")
		}
		limit, e := sqlite.Limit(actual, 0, -1)
		assetAssert.NoError(t, e)
		assetAssert.Equal(t, 150<<10, limit)
		var queryOnly, trusted int
		assetAssert.NoError(t, actual.QueryRowContext(ctx, "PRAGMA query_only").Scan(&queryOnly))
		assetAssert.NoError(t, actual.QueryRowContext(ctx, "PRAGMA trusted_schema").Scan(&trusted))
		assetAssert.Equal(t, 1, queryOnly)
		assetAssert.Equal(t, 0, trusted)
		_, e = actual.ExecContext(ctx, "CREATE TABLE forbidden(id INTEGER)")
		if e == nil {
			t.Fatal("reader acquired writable SQLite connection")
		}
		var n int
		return actual.QueryRowContext(ctx, "SELECT 1").Scan(&n)
	})
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, 1, calls)
}

func TestConfiguredShippingSQLOwnerRefusesCanceledAndClosedConnectionBeforeReader(t *testing.T) {
	for _, mode := range []string{"canceled", "closed"} {
		t.Run(mode, func(t *testing.T) {
			db := openShippingSQLite(":memory:")
			defer func() { _ = db.Close() }()
			conn, err := db.Conn(context.Background())
			assetAssert.NoError(t, err)
			defer func() { _ = conn.Close() }()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := context.Canceled
			if mode == "canceled" {
				cancel()
			} else {
				assetAssert.NoError(t, conn.Close())
				want = sql.ErrConnDone
			}
			called := false
			err = withShippingSQLConfiguration(ctx, conn, func(*sql.Conn) error {
				called = true
				return nil
			})
			if !errors.Is(err, want) || called {
				t.Fatalf("invalid connection reached reader: called=%v err=%v", called, err)
			}
		})
	}
}

func TestConfiguredShippingSQLOwnerPreservesActualReaderFailure(t *testing.T) {
	ctx := context.Background()
	db := openShippingSQLite(":memory:")
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	assetAssert.NoError(t, err)
	defer func() { _ = conn.Close() }()
	var readErr error
	err = withShippingSQLConfiguration(ctx, conn, func(actual *sql.Conn) error {
		var n int
		readErr = actual.QueryRowContext(ctx, "SELECT absent FROM missing_table").Scan(&n)
		return readErr
	})
	if readErr == nil || err != readErr {
		t.Fatalf("actual SQLite failure changed: read=%v returned=%v", readErr, err)
	}
}
