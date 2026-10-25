package facade4datatug

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"testing"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
)

func TestTypedRowOwnerComparisonRejectsShapeAtFirstAdmission(t *testing.T) {
	ctx := context.Background()
	s, _, request, q := comparisonFixture(t)
	run, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	for _, mode := range []string{"duplicate-declaration", "duplicate-result", "short-row"} {
		t.Run(mode, func(t *testing.T) {
			query := nativeCoverageCopy(t, q)
			result := nativeCoverageCopy(t, run.Result)
			switch mode {
			case "duplicate-declaration":
				query.Recordsets[0].Columns[1].Name = query.Recordsets[0].Columns[0].Name
			case "duplicate-result":
				result.Recordset.Columns[1].Name = result.Recordset.Columns[0].Name
			case "short-row":
				result.Recordset.Rows[0] = result.Recordset.Rows[0][:len(result.Recordset.Rows[0])-1]
			}
			positions, err := comparisonPositions(query.QueryDef, result)
			assetAssert.ErrorIs(t, err, ErrDetectiveSnapshot)
			if positions != nil {
				t.Fatal("malformed comparison acquired positional roles")
			}
		})
	}
}

func TestTypedRowOwnerOriginalSpanRefusesActualSQLiteNullAndWrongType(t *testing.T) {
	_, _, request, fence, blob := shippingOriginalFixture(t)
	selected, _, err := shippingOriginalProfile(fence.Snapshot, request.Selector)
	assetAssert.NoError(t, err)
	for _, column := range []string{"byte_start", "byte_end"} {
		for _, mode := range []string{"null", "wrong-type"} {
			t.Run(column+"-"+mode, func(t *testing.T) {
				statement := fmt.Sprintf("UPDATE events SET %s='not-an-integer' WHERE event_id='%s'", column, selected["event_id"].Str)
				if mode == "null" {
					// Real corrupted SQLite content: temporarily relax the constraint,
					// write NULL, then restore exact schema text. The schema/hash guard
					// must not substitute for typed admission of the actual row.
					statement = fmt.Sprintf(`PRAGMA writable_schema=ON;
UPDATE sqlite_master SET sql=replace(sql,'%[1]s INTEGER NOT NULL','%[1]s INTEGER') WHERE name='events';
PRAGMA schema_version=999;
UPDATE events SET %[1]s=NULL WHERE event_id='%[2]s';
UPDATE sqlite_master SET sql=replace(sql,'%[1]s INTEGER,','%[1]s INTEGER NOT NULL,') WHERE name='events';
PRAGMA schema_version=1000;
PRAGMA writable_schema=OFF;`, column, selected["event_id"].Str)
				}
				pin, b := originalMutatedSQLite(t, fence.Snapshot.Pinned.SourcePin, blob, statement)
				actualSelected := selected
				if mode == "null" {
					actualSelected = typedRowOwnerSelectedEvent(t, pin, b, selected)
					assetAssert.Equal(t, apicontract.ValueTypeNull, actualSelected[column].Type)
				}
				records, lookup, err := shippingOriginalReadRecords(context.Background(), pin, b, actualSelected, *fence.Snapshot.Inputs["order_id"].Scalar)
				assetAssert.ErrorIs(t, err, errOriginalInvalid)
				if records != nil || !reflect.DeepEqual(lookup, shippingOriginalLookup{}) {
					t.Fatal("invalid span type published original proof")
				}
			})
		}
	}
}

func TestTypedRowOwnerOriginalInt64ExtremaStayExactAndCannotGrantArtifact(t *testing.T) {
	_, _, request, fence, blob := shippingOriginalFixture(t)
	selected, _, err := shippingOriginalProfile(fence.Snapshot, request.Selector)
	assetAssert.NoError(t, err)
	for _, value := range []int64{-9223372036854775808, 9223372036854775807} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			pin, b := originalMutatedSQLite(t, fence.Snapshot.Pinned.SourcePin, blob, fmt.Sprintf("UPDATE events SET byte_start=%d,byte_end=%d WHERE event_id='%s'", value, value, selected["event_id"].Str))
			actualSelected := typedRowOwnerSelectedEvent(t, pin, b, selected)
			records, lookup, err := shippingOriginalReadRecords(context.Background(), pin, b, actualSelected, *fence.Snapshot.Inputs["order_id"].Scalar)
			assetAssert.NoError(t, err)
			if len(records) == 0 || lookup.start != value || lookup.end != value {
				t.Fatal("actual int64 cell lost precision in local span projection")
			}
			artifact, err := shippingOriginalArtifact(pin, lookup)
			assetAssert.ErrorIs(t, err, errOriginalInvalid)
			if !reflect.DeepEqual(artifact, models4datatug.ShippingArtifact{}) {
				t.Fatal("invalid exact span acquired original artifact")
			}
		})
	}
}

func TestTypedRowOwnerOriginalRouteBoundKeepsSixteenAndRefusesSeventeen(t *testing.T) {
	_, _, request, fence, blob := shippingOriginalFixture(t)
	selected, _, err := shippingOriginalProfile(fence.Snapshot, request.Selector)
	assetAssert.NoError(t, err)
	for _, n := range []int{16, 17} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			statement := fmt.Sprintf(`CREATE TEMP TABLE route_template AS SELECT * FROM routes WHERE revision=17 AND shipper_id=(SELECT shipper_id FROM requests WHERE order_id=11045) LIMIT 1;
DELETE FROM routes WHERE revision=17 AND shipper_id=(SELECT shipper_id FROM requests WHERE order_id=11045);
WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<%[1]d) INSERT INTO partners SELECT 'bounded-partner-'||x,1 FROM n;
WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<%[1]d) INSERT INTO routes SELECT 'bounded-route-'||n.x,r.revision,r.shipper_id,'bounded-partner-'||n.x,r.valid_from,r.valid_until FROM route_template r CROSS JOIN n;`, n)
			pin, b := originalMutatedSQLite(t, fence.Snapshot.Pinned.SourcePin, blob, statement)
			records, lookup, err := shippingOriginalReadRecords(context.Background(), pin, b, selected, *fence.Snapshot.Inputs["order_id"].Scalar)
			if n == 17 {
				assetAssert.ErrorIs(t, err, errOriginalLimit)
				if records != nil || !reflect.DeepEqual(lookup, shippingOriginalLookup{}) {
					t.Fatal("seventeenth route exposed partial proof")
				}
				return
			}
			assetAssert.NoError(t, err)
			counts := map[string]int{}
			for _, r := range records {
				counts[r.Collection]++
			}
			assetAssert.Equal(t, 16, counts["routes"])
			assetAssert.Equal(t, 16, counts["partners"])
		})
	}
}

// Read the changed selected event from actual SQLite, without manufacturing a
// retained execution/receipt or claiming public source admission for this test.
func typedRowOwnerSelectedEvent(t *testing.T, pin models4datatug.ShippingSourcePin, blob []byte, selected map[string]apicontract.TypedValue) map[string]apicontract.TypedValue {
	t.Helper()
	actual := nativeCoverageCopy(t, selected)
	err := withSemanticSQLite(context.Background(), blob, pin, func(conn *sql.Conn) error {
		rows, e := readShippingOriginalRows(context.Background(), conn, "events", "event_id=?", []any{selected["event_id"].Str}, 2)
		if e != nil {
			return e
		}
		if len(rows) != 1 {
			t.Fatal("missing actual changed event")
		}
		for name, value := range rows[0].Fields {
			actual[name] = value
		}
		return nil
	})
	assetAssert.NoError(t, err)
	return actual
}
