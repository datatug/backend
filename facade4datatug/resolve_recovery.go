package facade4datatug

import (
	"context"
	"database/sql"
	"os"
	"reflect"
	"strconv"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// Only this server-bundled semantic profile is supported for fresh Resolve.
// Metadata ignored for semantic comparison is still bound by the full retained
// definition digest. No query ID/title or SQL alias/whitespace inference.
func resolveObservationProfile(raw []byte) (datatug.QueryDef, error) {
	var query datatug.QueryDefWithFolderPath
	if strictAssetDecode(raw, &query) != nil {
		return datatug.QueryDef{}, ErrDetectiveSnapshot
	}
	bundle, err := loadShippingComponent()
	if err != nil {
		return datatug.QueryDef{}, err
	}
	var expected datatug.QueryDef
	for _, q := range bundle.queries {
		if q.ID == "assignment-outcome" {
			expected = q.QueryDef
		}
	}
	normalized := func(q datatug.QueryDef) datatug.QueryDef {
		q.ID = ""
		q.Title = ""
		q.CreatedAt = ""
		q.Purpose = ""
		return q
	}
	if expected.ID == "" || !reflect.DeepEqual(normalized(expected), normalized(query.QueryDef)) {
		return datatug.QueryDef{}, ErrDetectiveUnavailable
	}
	return query.QueryDef, nil
}

type resolveRecoveryRow struct {
	Request, Message, Attempt, State, Assignment, Partner, Accepted, Dedup string
	AttemptNumber, Configuration, Receipts, Assignments, Attempts          int64
}

func readResolveRecovery(ctx context.Context, blob []byte, meta models4datatug.ShippingRevision, order int64, after bool) (resolveRecoveryRow, error) {
	var out resolveRecoveryRow
	if !shippingValidRevision(meta) || len(blob) != meta.Bytes || shippingHash(blob) != meta.SHA256 {
		return out, ErrDetectiveSnapshot
	}
	dir, err := os.MkdirTemp("", "datatug-resolve-read-")
	if err != nil {
		return out, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	err = withShippingSQLConnection(ctx, dir, blob, func(conn *sql.Conn) error {
		return withShippingSQLConfiguration(ctx, conn, func(conn *sql.Conn) error {
			var e error
			out, e = readResolveRecoveryConnection(ctx, conn, meta, order, after)
			return e
		})
	})
	if err != nil {
		return resolveRecoveryRow{}, err
	}
	return out, nil
}

// readResolveRecoveryConnection owns the bounded recovery SQL protocol. The
// caller retains immutable blob admission, native-driver limits, and the private
// connection lifecycle. The connection must already be configured read-only.
func readResolveRecoveryConnection(ctx context.Context, conn *sql.Conn, meta models4datatug.ShippingRevision, order int64, after bool) (resolveRecoveryRow, error) {
	var out resolveRecoveryRow
	err := func() error {
		schema, e := shippingFixture.ReadFile(shippingFixturePath + "schema.sql")
		if e != nil || shippingHash(schema) != shippingSchemaHash {
			return ErrDetectiveSnapshot
		}
		if e = shippingValidateSchema(ctx, conn, schema); e != nil {
			return e
		}
		if e = conn.QueryRowContext(ctx, "SELECT request_id,message_id FROM requests WHERE order_id=?", order).Scan(&out.Request, &out.Message); e != nil {
			return e
		}
		if e = conn.QueryRowContext(ctx, "SELECT current_config FROM workspace_state").Scan(&out.Configuration); e != nil {
			return e
		}
		if out.Configuration != meta.Configuration {
			return ErrDetectiveSnapshot
		}
		if e = conn.QueryRowContext(ctx, "SELECT count(*) FROM receipts WHERE request_id=? AND message_id=?", out.Request, out.Message).Scan(&out.Receipts); e != nil {
			return e
		}
		if e = conn.QueryRowContext(ctx, "SELECT count(*) FROM assignments x JOIN attempts a ON a.attempt_id=x.attempt_id WHERE a.request_id=?", out.Request).Scan(&out.Assignments); e != nil {
			return e
		}
		if e = conn.QueryRowContext(ctx, "SELECT count(*) FROM attempts WHERE request_id=?", out.Request).Scan(&out.Attempts); e != nil {
			return e
		}
		var config int64
		if e = conn.QueryRowContext(ctx, "SELECT attempt_id,attempt_no,config_revision,state FROM latest_attempts WHERE request_id=?", out.Request).Scan(&out.Attempt, &out.AttemptNumber, &config, &out.State); e != nil {
			return e
		}
		if out.Receipts != 1 {
			return ErrDetectiveSnapshot
		}
		if !after {
			if out.Assignments != 0 {
				return ErrDetectiveSnapshot
			}
			return nil
		}
		if out.Assignments != 1 || out.State != "accepted" || config != out.Configuration {
			return ErrDetectiveSnapshot
		}
		if e = conn.QueryRowContext(ctx, "SELECT assignment_id,partner_id,accepted_at,deduplication_key FROM assignments WHERE attempt_id=?", out.Attempt).Scan(&out.Assignment, &out.Partner, &out.Accepted, &out.Dedup); e != nil {
			return e
		}
		var routes, enabled int64
		var partner string
		if e = conn.QueryRowContext(ctx, "SELECT count(*) FROM current_routes WHERE request_id=? AND route_id IS NOT NULL", out.Request).Scan(&routes); e != nil {
			return e
		}
		if routes != 1 {
			return ErrDetectiveSnapshot
		}
		if e = conn.QueryRowContext(ctx, "SELECT partner_id FROM current_routes WHERE request_id=? AND route_id IS NOT NULL", out.Request).Scan(&partner); e != nil {
			return e
		}
		if e = conn.QueryRowContext(ctx, "SELECT enabled FROM partners WHERE partner_id=?", partner).Scan(&enabled); e != nil {
			return e
		}
		if enabled != 1 || partner != out.Partner || out.Dedup != out.Request+":assignment" {
			return ErrDetectiveSnapshot
		}
		var events int64
		if e = conn.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE attempt_id=? AND ((sequence=1 AND kind='replay-started') OR (sequence=2 AND kind='route-resolved') OR (sequence=3 AND kind='assignment-accepted'))", out.Attempt).Scan(&events); e != nil {
			return e
		}
		if events != 3 {
			return ErrDetectiveSnapshot
		}
		return nil
	}()
	if err != nil {
		return resolveRecoveryRow{}, err
	}
	return out, nil
}

func resolveExpectedCells(order int64, row resolveRecoveryRow) []apicontract.TypedValue {
	return []apicontract.TypedValue{apicontract.NewIntegerValue(strconv.FormatInt(order, 10)), apicontract.NewStringValue(row.Request), apicontract.NewStringValue(row.Attempt), apicontract.NewIntegerValue(strconv.FormatInt(row.Configuration, 10)), apicontract.NewStringValue(row.Assignment), apicontract.NewStringValue(row.Partner), apicontract.NewStringValue(row.Accepted), apicontract.NewStringValue(row.Dedup)}
}
