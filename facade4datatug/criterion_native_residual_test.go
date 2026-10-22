package facade4datatug

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
)

func TestCriterionNativeResidualRealSchemaAndRowDigestRejectInvalidTime(t *testing.T) {
	ctx := context.Background()
	s, _, request := nativeSemanticMappingFixture(t)
	read, e := s.prepareNativeSemantic(ctx, "actor", request.NativeSemanticScope, request.Selection.SchemaToken)
	assetAssert.NoError(t, e)
	malformed := read
	malformed.pin.Revision.AcceptedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	// Immutable bytes and actual SQLite schema are unchanged; only the negative
	// provider metadata cannot be encoded into the required full-pin digest.
	out, e := inspectSemanticSchema(ctx, malformed.blob, malformed.pin)
	if e == nil || !reflect.DeepEqual(out, models4datatug.NativeSemanticSchema{}) {
		t.Fatal("unencodable source pin acquired schema token", e)
	}
	collection, ok := semanticCollection(read.schema, "requests")
	if !ok {
		t.Fatal("actual requests schema absent")
	}
	assetAssert.NoError(t, withSemanticSQLite(ctx, read.blob, read.pin, func(conn *sql.Conn) error {
		out, e := readNativeSemanticRows(ctx, conn, "actor", request.NativeSemanticScope, malformed, collection, `SELECT request_id,order_id,shipper_id,message_id,correlation_id,created_at FROM requests WHERE order_id=11045`, nil)
		if e == nil || !reflect.DeepEqual(out, models4datatug.NativeSemanticRows{}) {
			t.Fatal("unencodable source pin acquired row token", e)
		}
		return nil
	}))
}

func TestCriterionNativeResidualRowCountBoundIndependentOfJSONSize(t *testing.T) {
	ctx := context.Background()
	s, _, request := nativeSemanticMappingFixture(t)
	read, e := s.prepareNativeSemantic(ctx, "actor", request.NativeSemanticScope, request.Selection.SchemaToken)
	assetAssert.NoError(t, e)
	owned, ok := semanticCollection(read.schema, "requests")
	if !ok {
		t.Fatal("actual requests schema absent")
	}
	column, index := semanticColumn(owned, "order_id")
	if index < 0 {
		t.Fatal("actual integer column absent")
	}
	// Pure scan capacity test using an actual minimal SQLite projection. This
	// recursive result is NOT an admitted source request or semantic selection.
	projection := models4datatug.NativeSemanticCollection{Name: owned.Name, Kind: owned.Kind, Columns: []models4datatug.NativeSemanticColumn{column}}
	assetAssert.NoError(t, withSemanticSQLite(ctx, read.blob, read.pin, func(conn *sql.Conn) error {
		query := `WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<1000) SELECT 1 AS order_id FROM n`
		rows, e := readNativeSemanticRows(ctx, conn, "actor", request.NativeSemanticScope, read, projection, query, nil)
		if e != nil {
			return e
		}
		if len(rows.Rows) != 1000 || semanticResponseCapacity(rows) != nil {
			t.Fatal("1000 minimal rows exceeded other capacity first")
		}
		query = strings.Replace(query, "x<1000", "x<1001", 1)
		out, e := readNativeSemanticRows(ctx, conn, "actor", request.NativeSemanticScope, read, projection, query, nil)
		if !errors.Is(e, ErrDetectiveCapacity) || !reflect.DeepEqual(out, models4datatug.NativeSemanticRows{}) {
			t.Fatal("1001 rows exposed partial data", e)
		}
		return nil
	}))
}

// Alter only a real SQLite driver's metadata row. No successful schema or
// source authority is fabricated; malformed ordinals must be refused.
type criterionNativeMetadataConnector struct {
	driver.Connector
	mode    string
	changed *bool
}

func (c criterionNativeMetadataConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, e := c.Connector.Connect(ctx)
	if e != nil {
		return nil, e
	}
	return &criterionNativeMetadataConn{Conn: conn, mode: c.mode, changed: c.changed}, nil
}

type criterionNativeMetadataConn struct {
	driver.Conn
	mode    string
	changed *bool
}

func (c *criterionNativeMetadataConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	rows, e := c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
	if e != nil {
		return nil, e
	}
	if c.mode == "pk" && strings.Contains(q, "table_xinfo") || c.mode == "fk" && strings.Contains(q, "foreign_key_list") {
		return &criterionNativeMetadataRows{Rows: rows, mode: c.mode, changed: c.changed}, nil
	}
	return rows, nil
}

type criterionNativeMetadataRows struct {
	driver.Rows
	mode    string
	changed *bool
}

func (r *criterionNativeMetadataRows) Next(dest []driver.Value) error {
	if e := r.Rows.Next(dest); e != nil {
		return e
	}
	if r.mode == "pk" {
		if ordinal, ok := dest[5].(int64); ok && ordinal > 0 {
			dest[5] = int64(2)
			*r.changed = true
		}
	} else {
		dest[1] = int64(1)
		*r.changed = true
	}
	return nil
}
func TestCriterionNativeResidualPhysicalKeyMetadataOrdinalsFailClosed(t *testing.T) {
	blob, _, _, e := loadShippingFixture(shippingFixture)
	assetAssert.NoError(t, e)
	for _, mode := range []string{"pk", "fk"} {
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "actual-source.sqlite")
			assetAssert.NoError(t, os.WriteFile(path, blob, 0600))
			changed := false
			db := sql.OpenDB(criterionNativeMetadataConnector{Connector: shippingConnector{path: path}, mode: mode, changed: &changed})
			defer func() { _ = db.Close() }()
			conn, e := db.Conn(context.Background())
			assetAssert.NoError(t, e)
			defer func() { _ = conn.Close() }()
			_, e = conn.ExecContext(context.Background(), "PRAGMA query_only=ON; PRAGMA trusted_schema=OFF")
			assetAssert.NoError(t, e)
			name := "requests"
			if mode == "fk" {
				name = "events"
			}
			collection := models4datatug.NativeSemanticCollection{Name: name}
			e = inspectSemanticCollection(context.Background(), conn, &collection)
			if !changed || !errors.Is(e, ErrDetectiveUnavailable) {
				t.Fatal("malformed real metadata ordinal admitted", mode, changed, e)
			}
		})
	}
}

func TestCriterionNativeResidualRelatedSecondSQLiteReadRejectsMalformedTarget(t *testing.T) {
	ctx := context.Background()
	s, a, mapping := nativeSemanticMappingFixture(t)
	_, e := s.AddNativeSemanticMapping(ctx, "actor", mapping)
	assetAssert.NoError(t, e)
	read, e := s.prepareNativeSemantic(ctx, "actor", mapping.NativeSemanticScope, mapping.Selection.SchemaToken)
	assetAssert.NoError(t, e)
	// Negative source representation: SQLite permits BLOB storage in a TEXT
	// column. Preserve actual account/context/mapping and derive the new byte
	// identity from the changed file, rather than fabricating successful authority.
	pin, blob := originalMutatedSQLite(t, read.pin, read.blob, `UPDATE requests SET message_id=x'0000' WHERE order_id=11045`)
	e = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		var source shippingSource
		rec, err := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingSources", ""), &source)
		if err != nil {
			return err
		}
		source.Current = pin.Revision.ShippingPointer
		if err = tx.Set(ctx, rec); err != nil {
			return err
		}
		if err = tx.Set(ctx, record.NewRecordWithData(shippingRevisionKey(a.SpaceID, a.ProjectID, pin.Revision.Generation, "shippingRevisions", pin.Revision.Revision), &pin.Revision)); err != nil {
			return err
		}
		return tx.Set(ctx, record.NewRecordWithData(shippingRevisionKey(a.SpaceID, a.ProjectID, pin.Revision.Generation, models4datatug.ShippingBlobCollection, pin.Revision.Revision), &shippingBlob{Bytes: blob}))
	})
	assetAssert.NoError(t, e)
	schema, e := s.ReadNativeSemanticSchema(ctx, "actor", a.SpaceID, a.ProjectID, "demo", a.SourceID)
	assetAssert.NoError(t, e)
	rows, e := s.BrowseNativeSemantic(ctx, "actor", models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: mapping.NativeSemanticScope, SchemaToken: schema.SchemaToken, Collection: "current_routes"})
	assetAssert.NoError(t, e)
	if len(rows.Rows) != 1 {
		t.Fatal("valid selected view row lost")
	}
	selected := mapping.NativeSemanticSelectionRequest
	selected.Selection.SchemaToken = schema.SchemaToken
	selected.Selection.RowToken = rows.Rows[0].RowToken
	offers, e := s.RelatedNativeSemantic(ctx, "actor", selected)
	assetAssert.NoError(t, e)
	for _, lookup := range offers.Lookups {
		if lookup.Collection != "requests" {
			continue
		}
		out, err := s.ReadNativeSemanticRelated(ctx, "actor", models4datatug.NativeSemanticRelatedReadRequest{NativeSemanticSelectionRequest: selected, Lookup: lookup})
		if !errors.Is(err, ErrDetectiveUnavailable) || !reflect.DeepEqual(out, models4datatug.NativeSemanticRows{}) {
			t.Fatal("malformed target exposed related rows", err)
		}
		return
	}
	t.Fatal("actual declared requests lookup absent")
}
