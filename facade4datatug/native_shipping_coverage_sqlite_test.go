package facade4datatug

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func nativeCoverageSQLiteConnection(t *testing.T, match, mode string) *sql.Conn {
	t.Helper()
	blob, _, _, e := loadShippingFixture(shippingFixture)
	assetAssert.NoError(t, e)
	path := filepath.Join(t.TempDir(), "source.sqlite")
	assetAssert.NoError(t, os.WriteFile(path, blob, 0600))
	db := sql.OpenDB(shippingFaultConnector{Connector: shippingConnector{path: path}, fault: &shippingSQLFault{match: match, mode: mode}})
	t.Cleanup(func() { _ = db.Close() })
	conn, e := db.Conn(context.Background())
	assetAssert.NoError(t, e)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}
func TestNativeCoverageSQLiteSchemaAndOriginalRowsRefuseDriverFailures(t *testing.T) {
	ctx := context.Background()
	for _, match := range []string{"table_xinfo", "foreign_key_list"} {
		for _, mode := range []string{"query", "scan", "next"} {
			t.Run(match+mode, func(t *testing.T) {
				conn := nativeCoverageSQLiteConnection(t, match, mode)
				c := models4datatug.NativeSemanticCollection{Name: "events"}
				if inspectSemanticCollection(ctx, conn, &c) == nil {
					t.Fatal("driver failure appeared as valid schema")
				}
			})
		}
	}
	for _, mode := range []string{"query", "scan", "next"} {
		t.Run("original-"+mode, func(t *testing.T) {
			conn := nativeCoverageSQLiteConnection(t, "FROM events", mode)
			rows, err := readShippingOriginalRows(ctx, conn, "events", "1=1", nil, 2)
			if err == nil || rows != nil {
				t.Fatal("driver failure published original rows")
			}
		})
	}
	conn := nativeCoverageSQLiteConnection(t, "never", "none")
	_, err := readShippingOriginalRows(ctx, conn, "unauthorized", "1=1", nil, 2)
	assetAssert.ErrorIs(t, err, errOriginalInvalid)
}
func TestNativeCoverageSQLiteSchemaRequiresAuthenticBytesAndBoundedColumns(t *testing.T) {
	_, _, _, fence, blob := shippingOriginalFixture(t)
	pin := fence.Snapshot.Pinned.SourcePin
	bad := pin
	bad.Revision.SHA256 = strings.Repeat("0", 64)
	_, err := inspectSemanticSchema(context.Background(), blob, bad)
	assetAssert.Error(t, err)
	corrupt := []byte("not a sqlite database")
	bad = pin
	bad.Revision.SHA256 = shippingHash(corrupt)
	bad.Revision.Bytes = len(corrupt)
	schema, err := inspectSemanticSchema(context.Background(), corrupt, bad)
	if err == nil || !reflect.DeepEqual(schema, models4datatug.NativeSemanticSchema{}) {
		t.Fatal("invalid sqlite produced metadata")
	}
	t.Run("temp-unavailable", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
		_, err := inspectSemanticSchema(context.Background(), blob, pin)
		assetAssert.Error(t, err)
	})
	var alters strings.Builder
	for i := 0; i < 128; i++ {
		alters.WriteString("ALTER TABLE events ADD COLUMN extra_")
		alters.WriteString(strings.Repeat("x", i+1))
		alters.WriteString(" TEXT;")
	}
	bad, large := originalMutatedSQLite(t, pin, blob, alters.String())
	schema, err = inspectSemanticSchema(context.Background(), large, bad)
	if err == nil || !reflect.DeepEqual(schema, models4datatug.NativeSemanticSchema{}) {
		t.Fatal("unbounded schema published")
	}
}
func TestNativeCoverageSelectedRowsRemainTypedAndOrderScoped(t *testing.T) {
	ctx := context.Background()
	s, _, m := nativeSemanticMappingFixture(t)
	read, err := s.prepareNativeSemantic(ctx, "actor", m.NativeSemanticScope, m.Selection.SchemaToken)
	assetAssert.NoError(t, err)
	for _, mode := range []string{"unsupported-type", "missing-order", "bad-order-type", "missing-query-input", "wrong-selected-type", "missing-column", "invalid-blob", "row-query-error", "capacity", "payload-capacity"} {
		t.Run(mode, func(t *testing.T) {
			current := read
			raw, e := json.Marshal(read.schema)
			assetAssert.NoError(t, e)
			assetAssert.NoError(t, json.Unmarshal(raw, &current.schema))
			current.inputs = map[string]apicontract.TypedValueOrSet{"order_id": read.inputs["order_id"]}
			var selected *apicontract.TypedValue
			collection := "requests"
			switch mode {
			case "unsupported-type":
				for i, c := range current.schema.Collections {
					if c.Name == "requests" {
						current.schema.Collections[i].Columns[0].Type = "BLOB"
					}
				}
			case "missing-order":
				delete(current.inputs, "order_id")
			case "bad-order-type":
				current.inputs["order_id"] = apicontract.ScalarValue(apicontract.NewStringValue("11045"))
			case "missing-query-input":
				current.inputs["extra"] = apicontract.ScalarValue(apicontract.NewIntegerValue("1"))
			case "wrong-selected-type":
				v := apicontract.NewIntegerValue("11045")
				selected = &v
			case "missing-column":
				for i, c := range current.schema.Collections {
					if c.Name == "requests" {
						current.schema.Collections[i].Columns = append(current.schema.Collections[i].Columns, models4datatug.NativeSemanticColumn{Name: "missing", Type: "TEXT"})
					}
				}
			case "invalid-blob":
				current.blob = []byte("invalid")
			case "row-query-error":
				current.pin, current.blob = originalMutatedSQLite(t, read.pin, read.blob, "DROP TABLE requests")
			case "capacity":
				collection = "current_routes"
				current.pin, current.blob = originalMutatedSQLite(t, read.pin, read.blob, `WITH RECURSIVE n(v) AS (SELECT 1 UNION ALL SELECT v+1 FROM n WHERE v<1001) INSERT INTO routes SELECT 'overflow-'||v,17,r.shipper_id,'partner-original','1900-01-01',NULL FROM n CROSS JOIN requests r WHERE r.order_id=11045`)
			case "payload-capacity":
				current.pin, current.blob = originalMutatedSQLite(t, read.pin, read.blob, `UPDATE requests SET message_id=hex(zeroblob(100000)) WHERE order_id=11045`)
			}
			out, e := semanticReadRows(ctx, "actor", m.NativeSemanticScope, current, collection, "request_id", selected)
			if e == nil || !reflect.DeepEqual(out, models4datatug.NativeSemanticRows{}) {
				t.Fatal("invalid source or selection returned rows", mode, e)
			}
		})
	}
	// Unknown/non-owned physical collections never acquire selected-order authority.
	for _, name := range []string{"missing", "events"} {
		out, e := semanticReadRows(ctx, "actor", m.NativeSemanticScope, read, name, "", nil)
		if e == nil || !reflect.DeepEqual(out, models4datatug.NativeSemanticRows{}) {
			t.Fatal("unowned collection published")
		}
	}
}
func TestNativeCoverageSemanticCodecErrorsNeverBecomeProof(t *testing.T) {
	if _, e := semanticDigest(make(chan int)); e == nil {
		t.Fatal("unsupported digest admitted")
	}
	if semanticResponseCapacity(make(chan int)) == nil {
		t.Fatal("unsupported response admitted")
	}
	if semanticType("BLOB") != "" {
		t.Fatal("unknown physical type inferred")
	}
	read := nativeSemanticRead{pin: models4datatug.ShippingSourcePin{SourceID: models4datatug.ShippingSourceID}, entities: datatug.Entities{nil, &datatug.Entity{Fields: datatug.EntityFields{nil}}}}
	if len(semanticEntities(read)) != 1 {
		t.Fatal("nil persisted components not ignored safely")
	}
}

func TestNativeCoverageOriginalRowsRejectNullDuplicateAndWrongTypedIdentities(t *testing.T) {
	ctx := context.Background()
	_, _, _, fence, blob := shippingOriginalFixture(t)
	for _, tc := range []struct{ name, sql string }{
		{"null-key", `ALTER TABLE events RENAME TO old_events; CREATE TABLE events AS SELECT * FROM old_events; UPDATE events SET event_id=NULL;`},
		{"duplicate-key", `ALTER TABLE events RENAME TO old_events; CREATE TABLE events AS SELECT * FROM old_events; INSERT INTO events SELECT * FROM old_events;`},
		{"wrong-integer", `ALTER TABLE events RENAME TO old_events; CREATE TABLE events AS SELECT * FROM old_events; UPDATE events SET sequence='not-an-integer';`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin, b := originalMutatedSQLite(t, fence.Snapshot.Pinned.SourcePin, blob, tc.sql)
			err := withSemanticSQLite(ctx, b, pin, func(conn *sql.Conn) error {
				rows, e := readShippingOriginalRows(ctx, conn, "events", "1=1", nil, 100)
				if rows != nil {
					t.Fatal("invalid identity exposed partial rows")
				}
				return e
			})
			assetAssert.ErrorIs(t, err, errOriginalInvalid)
		})
	}
}
