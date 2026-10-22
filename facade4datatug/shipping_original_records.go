package facade4datatug

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type shippingOriginalColumn struct{ name, kind string }
type shippingOriginalTable struct {
	key     string
	columns []shippingOriginalColumn
}

// Policy1 is the complete admitted 38a51dda schema, never browser-discovered
// lineage or a user-provided table/column/path selector.
var shippingOriginalTables = map[string]shippingOriginalTable{
	"events":         {"event_id", []shippingOriginalColumn{{"event_id", "string"}, {"attempt_id", "string"}, {"sequence", "integer"}, {"kind", "string"}, {"occurred_at", "string"}, {"clock_domain", "string"}, {"precision_ms", "integer"}, {"artifact", "string"}, {"byte_start", "integer"}, {"byte_end", "integer"}, {"artifact_sha256", "string"}}},
	"attempts":       {"attempt_id", []shippingOriginalColumn{{"attempt_id", "string"}, {"request_id", "string"}, {"attempt_no", "integer"}, {"config_revision", "integer"}, {"started_at", "string"}, {"state", "string"}}},
	"requests":       {"request_id", []shippingOriginalColumn{{"request_id", "string"}, {"order_id", "integer"}, {"shipper_id", "integer"}, {"message_id", "string"}, {"correlation_id", "string"}, {"created_at", "string"}}},
	"configurations": {"revision", []shippingOriginalColumn{{"revision", "integer"}, {"published_at", "string"}}},
	"routes":         {"route_id", []shippingOriginalColumn{{"route_id", "string"}, {"revision", "integer"}, {"shipper_id", "integer"}, {"partner_id", "string"}, {"valid_from", "string"}, {"valid_until", "string"}}},
	"partners":       {"partner_id", []shippingOriginalColumn{{"partner_id", "string"}, {"enabled", "integer"}}},
}
var errOriginalNotObserved = errors.New("original artifact not observed")

var errOriginalMissing = errors.New("required original missing")
var errOriginalInvalid = errors.New("original proof invalid")
var errOriginalLimit = errors.New("original bound exceeded")

type shippingOriginalLookup struct {
	artifact                    models4datatug.ShippingArtifact
	start, end                  int64
	event, attempt, kind, order string
}

func shippingOriginalProfile(snapshot shippingPinnedRead, selector apicontract.RowEvidenceSelector) (map[string]apicontract.TypedValue, string, error) {
	if snapshot.Comparison != nil {
		return shippingComparisonOriginalProfile(snapshot, selector)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(snapshot.Pinned.SavedQuery, &fields) != nil {
		return nil, "", ErrDetectiveSnapshot
	}
	// The comparative producer/admission is separately gated. Opt-in can never
	// lose its pair proof by silently entering this scalar ordinary profile.
	for name := range fields {
		if strings.EqualFold(name, "comparison") {
			return nil, "", ErrDetectiveSnapshot
		}
	}
	var q datatug.QueryDefWithFolderPath
	if strictAssetDecode(snapshot.Pinned.SavedQuery, &q) != nil {
		return nil, "", ErrDetectiveSnapshot
	}
	if q.ConnectionID != models4datatug.ShippingSourceID || len(q.Recordsets) != 1 || selector.SlotColumn != "evidence_ref" || selector.RowKeyColumn != "row_key" {
		return nil, "not-admitted", nil
	}
	required := map[string]string{"source_generation": "string", "source_collection": "string", "source_record_key": "string", "row_key": "string", "event_id": "string", "attempt_id": "string", "order_id": "integer", "config_revision": "integer", "sequence": "integer", "kind": "string", "occurred_at": "string", "clock_domain": "string", "precision_ms": "integer", "artifact": "string", "artifact_sha256": "string", "byte_start": "integer", "byte_end": "integer"}
	declared := map[string]string{}
	for _, c := range q.Recordsets[0].Columns {
		if _, exists := declared[c.Name]; exists {
			return nil, "original-invalid", nil
		}
		declared[c.Name] = c.Type
	}
	positions := map[string]int{}
	for i, c := range snapshot.decoded.Recordset.Columns {
		if _, exists := positions[c.Name]; exists {
			return nil, "original-invalid", nil
		}
		positions[c.Name] = i
		if kind, ok := required[c.Name]; ok && c.Type != kind {
			return nil, "not-admitted", nil
		}
	}
	for name, kind := range required {
		if declared[name] != kind {
			return nil, "not-admitted", nil
		}
		if _, ok := positions[name]; !ok {
			return nil, "not-admitted", nil
		}
	}
	var selected map[string]apicontract.TypedValue
	count := 0
	for _, row := range snapshot.decoded.Recordset.Rows {
		if reflect.DeepEqual(row[positions["row_key"]], selector.RowKey) {
			count++
			selected = map[string]apicontract.TypedValue{}
			for name, i := range positions {
				selected[name] = row[i]
			}
		}
	}
	if count != 1 {
		return nil, "", ErrDetectiveSnapshot
	}
	if selected["source_collection"] != apicontract.NewStringValue("events") {
		return nil, "not-admitted", nil
	}
	if selected["event_id"].Type == apicontract.ValueTypeNull {
		return nil, "not-observed", nil
	}
	if selected["event_id"].Type != apicontract.ValueTypeString || selected["event_id"].Str == "" || selected["row_key"] != selected["event_id"] || selected["source_record_key"] != selected["event_id"] || selected["source_generation"] != apicontract.NewStringValue(snapshot.Pinned.SourcePin.Revision.Generation) {
		return nil, "original-invalid", nil
	}
	return selected, "", nil
}
func shippingOriginalReadRecords(ctx context.Context, pin models4datatug.ShippingSourcePin, blob []byte, selected map[string]apicontract.TypedValue, order apicontract.TypedValue) ([]ShippingOriginalRecord, shippingOriginalLookup, error) {
	var records []ShippingOriginalRecord
	var lookup shippingOriginalLookup
	if pin.Revision.FixtureCommit != models4datatug.ShippingFixtureCommit || pin.Revision.FixtureSHA256 != models4datatug.ShippingBaseSHA256 || pin.Revision.SchemaSHA256 != shippingSchemaHash || shippingHash(blob) != pin.Revision.SHA256 {
		return nil, lookup, errOriginalInvalid
	}
	n, e := strconv.ParseInt(order.Str, 10, 64)
	if e != nil || order.Type != apicontract.ValueTypeInteger || n < 1 || strconv.FormatInt(n, 10) != order.Str {
		return nil, lookup, errOriginalInvalid
	}
	dir, err := os.MkdirTemp("", "datatug-original-read-")
	if err != nil {
		return nil, lookup, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	err = withShippingSQLConnection(ctx, dir, blob, func(conn *sql.Conn) error {
		return withShippingSQLConfiguration(ctx, conn, func(conn *sql.Conn) error {
			records, lookup, e = readShippingOriginalRecords(ctx, conn, selected, order)
			return e
		})
	})
	if err != nil {
		return nil, shippingOriginalLookup{}, err
	}
	records, err = boundedJSONValue(records, 32<<10, errOriginalLimit)
	return records, lookup, err
}

// readShippingOriginalRecords owns the bounded physical evidence chain on the
// already configured SQLite connection. Historical pin/config admission stays
// in shippingOriginalReadRecords and no request can choose a connection.
func readShippingOriginalRecords(ctx context.Context, conn *sql.Conn, selected map[string]apicontract.TypedValue, order apicontract.TypedValue) ([]ShippingOriginalRecord, shippingOriginalLookup, error) {
	return readShippingOriginalRecordsFrom(ctx, conn, shippingFixture, selected, order)
}

func readShippingOriginalRecordsFrom(ctx context.Context, conn *sql.Conn, source fs.FS, selected map[string]apicontract.TypedValue, order apicontract.TypedValue) ([]ShippingOriginalRecord, shippingOriginalLookup, error) {
	var records []ShippingOriginalRecord
	var lookup shippingOriginalLookup
	// Validate the actual SQLite schema, not only the retained metadata claim.
	// Source writes already verify this schema; this read independently refuses drift.
	if e := validateShippingSchemaResource(ctx, conn, source, errOriginalInvalid); e != nil {
		return nil, shippingOriginalLookup{}, errOriginalInvalid
	}
	rows, e := readShippingOriginalRows(ctx, conn, "events", "event_id=?", []any{selected["event_id"].Str}, 2)
	if e != nil {
		return nil, shippingOriginalLookup{}, e
	}
	if len(rows) != 1 {
		return nil, shippingOriginalLookup{}, errOriginalMissing
	}
	event := rows[0]
	records = append(records, event)
	one := func(collection, where string, args ...any) (ShippingOriginalRecord, error) {
		items, e := readShippingOriginalRows(ctx, conn, collection, where, args, 2)
		if e != nil {
			return ShippingOriginalRecord{}, e
		}
		if len(items) != 1 {
			return ShippingOriginalRecord{}, errOriginalMissing
		}
		records = append(records, items[0])
		return items[0], nil
	}

	attempt, e := one("attempts", "attempt_id=?", event.Fields["attempt_id"].Str)
	if e != nil {
		return nil, shippingOriginalLookup{}, e
	}
	request, e := one("requests", "request_id=?", attempt.Fields["request_id"].Str)
	if e != nil {
		return nil, shippingOriginalLookup{}, e
	}
	config, e := one("configurations", "revision=?", attempt.Fields["config_revision"].Str)
	if e != nil {
		return nil, shippingOriginalLookup{}, e
	}
	if request.Fields["order_id"] != order {
		return nil, shippingOriginalLookup{}, errOriginalInvalid
	}
	for name, value := range event.Fields {
		if selected[name] != value {
			return nil, shippingOriginalLookup{}, errOriginalInvalid
		}
	}
	if selected["attempt_id"] != attempt.Key || selected["order_id"] != request.Fields["order_id"] || selected["config_revision"] != config.Key {
		return nil, shippingOriginalLookup{}, errOriginalInvalid
	}
	routes, e := readShippingOriginalRows(ctx, conn, "routes", "shipper_id=? AND revision=?", []any{request.Fields["shipper_id"].Str, config.Key.Str}, 17)
	if e != nil {
		return nil, shippingOriginalLookup{}, e
	}
	if len(routes) > 16 {
		return nil, shippingOriginalLookup{}, errOriginalLimit
	}
	records = append(records, routes...)
	partners := map[string]bool{}
	for _, route := range routes {
		partners[route.Fields["partner_id"].Str] = true
	}
	// At most one partner ID per route; the owning route limit above is16.
	ids := make([]string, 0, len(partners))
	for id := range partners {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, e = one("partners", "partner_id=?", id); e != nil {
			return nil, shippingOriginalLookup{}, e
		}
	}
	// A corrupt source/provider row must not turn a nullable cell into span zero.
	if event.Fields["byte_start"].Type != apicontract.ValueTypeInteger || event.Fields["byte_end"].Type != apicontract.ValueTypeInteger {
		return nil, shippingOriginalLookup{}, errOriginalInvalid
	}
	// These exact fields were scanned as int64 by the owning table profile and
	// formatted by shippingSQLCell/FormatInt; no mutation or external read intervenes.
	start, _ := strconv.ParseInt(event.Fields["byte_start"].Str, 10, 64)
	end, _ := strconv.ParseInt(event.Fields["byte_end"].Str, 10, 64)
	lookup = shippingOriginalLookup{artifact: models4datatug.ShippingArtifact{ID: event.Fields["artifact"].Str, SHA256: event.Fields["artifact_sha256"].Str}, start: start, end: end, event: event.Key.Str, attempt: attempt.Key.Str, kind: event.Fields["kind"].Str, order: order.Str}
	return records, lookup, nil
}
func readShippingOriginalRows(ctx context.Context, conn *sql.Conn, collection, where string, args []any, limit int) ([]ShippingOriginalRecord, error) {
	table, ok := shippingOriginalTables[collection]
	if !ok {
		return nil, errOriginalInvalid
	}
	names := make([]string, len(table.columns))
	for i, c := range table.columns {
		names[i] = c.name
	}
	// All identifiers/clauses come exclusively from this fixed policy and callsites.
	rows, err := conn.QueryContext(ctx, "SELECT "+strings.Join(names, ",")+" FROM "+collection+" WHERE "+where+" ORDER BY "+table.key+" LIMIT "+strconv.Itoa(limit), args...) // #nosec G202 -- identifiers come from shippingOriginalTables; WHERE and limits are private literal callsites; all record values use bound args.
	if err != nil {
		return nil, errOriginalInvalid
	}
	var out []ShippingOriginalRecord
	keys := map[string]bool{}
	for rows.Next() {
		raw := make([]any, len(names))
		dest := make([]any, len(names))
		for i := range raw {
			dest[i] = &raw[i]
		}
		if err = rows.Scan(dest...); err != nil {
			break
		}
		item := ShippingOriginalRecord{Collection: collection, Fields: map[string]apicontract.TypedValue{}}
		for i, c := range table.columns {
			v, e := shippingSQLCell(raw[i], c.kind)
			if e != nil {
				err = errOriginalInvalid
				break
			}
			if !utf8.ValidString(v.Str) || len(v.Str) > 1024 {
				err = errOriginalLimit
				break
			}
			item.Fields[c.name] = v
		}
		if err != nil {
			break
		}
		item.Key = item.Fields[table.key]
		if item.Key.Type == apicontract.ValueTypeNull {
			err = errOriginalInvalid
			break
		}
		key := string(item.Key.Type) + ":" + item.Key.Str
		if keys[key] {
			err = errOriginalInvalid
			break
		}
		keys[key] = true
		out = append(out, item)
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return nil, err
	}
	return out, nil
}
