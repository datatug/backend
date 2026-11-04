package facade4datatug

import (
	"context"
	"encoding/json"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestNativeCoverageOriginalProfileRefusesAmbiguousAndUndeclaredLineage(t *testing.T) {
	_, _, request, fence, _ := shippingOriginalFixture(t)
	for _, mode := range []string{"malformed", "comparison-without-proof", "wrong-source", "wrong-slot", "duplicate-declaration", "duplicate-column", "wrong-column-type", "missing-column", "missing-declaration", "no-row", "duplicate-row", "foreign-collection", "null-event", "mismatched-source-key", "mismatched-generation"} {
		t.Run(mode, func(t *testing.T) {
			snapshot := fence.Snapshot
			selector := request.Selector
			raw, e := json.Marshal(snapshot.decoded)
			assetAssert.NoError(t, e)
			assetAssert.NoError(t, json.Unmarshal(raw, &snapshot.decoded))
			pinned := *snapshot.Pinned
			snapshot.Pinned = &pinned
			var q datatug.QueryDefWithFolderPath
			assetAssert.NoError(t, json.Unmarshal(pinned.SavedQuery, &q))
			switch mode {
			case "malformed":
				snapshot.Pinned.SavedQuery = []byte("{")
			case "comparison-without-proof":
				snapshot.Pinned.SavedQuery = append(append([]byte(nil), pinned.SavedQuery[:len(pinned.SavedQuery)-1]...), []byte(`,"comparison":null}`)...)
			case "wrong-source":
				q.ConnectionID = "other"
			case "wrong-slot":
				selector.SlotColumn = "other"
			case "duplicate-declaration":
				q.Recordsets[0].Columns = append(q.Recordsets[0].Columns, q.Recordsets[0].Columns[0])
			case "duplicate-column":
				snapshot.decoded.Recordset.Columns = append(snapshot.decoded.Recordset.Columns, snapshot.decoded.Recordset.Columns[0])
			case "wrong-column-type":
				for i, c := range snapshot.decoded.Recordset.Columns {
					if c.Name == "event_id" {
						snapshot.decoded.Recordset.Columns[i].Type = "integer"
					}
				}
			case "missing-column":
				snapshot.decoded.Recordset.Columns = snapshot.decoded.Recordset.Columns[1:]
			case "missing-declaration":
				q.Recordsets[0].Columns = q.Recordsets[0].Columns[1:]
			case "no-row":
				selector.RowKey = apicontract.NewStringValue("absent-event")
			case "duplicate-row":
				snapshot.decoded.Recordset.Rows = append(snapshot.decoded.Recordset.Rows, snapshot.decoded.Recordset.Rows[0])
			default:
				names := map[string]string{"foreign-collection": "source_collection", "null-event": "event_id", "mismatched-source-key": "source_record_key", "mismatched-generation": "source_generation"}
				for i, c := range snapshot.decoded.Recordset.Columns {
					if c.Name == names[mode] {
						value := apicontract.NewStringValue("foreign")
						if mode == "null-event" {
							value = apicontract.NewNullValue()
						}
						snapshot.decoded.Recordset.Rows[0][i] = value
					}
				}
			}
			if mode != "malformed" && mode != "comparison-without-proof" {
				snapshot.Pinned.SavedQuery, e = json.Marshal(q)
				assetAssert.NoError(t, e)
			}
			selected, reason, e := shippingOriginalProfile(snapshot, selector)
			if mode == "null-event" {
				assetAssert.NoError(t, e)
				assetAssert.Equal(t, "not-observed", reason)
			} else if mode == "no-row" || mode == "duplicate-row" || mode == "malformed" || mode == "comparison-without-proof" {
				assetAssert.ErrorIs(t, e, ErrDetectiveSnapshot)
			} else if e == nil && reason == "" {
				t.Fatal("invalid lineage admitted", selected)
			}
			if selected != nil {
				t.Fatal("invalid lineage returned protected selected fields")
			}
		})
	}
}

func TestNativeCoverageOriginalArtifactAndRawIdentityBoundaries(t *testing.T) {
	_, _, request, fence, blob := shippingOriginalFixture(t)
	selected, _, e := shippingOriginalProfile(fence.Snapshot, request.Selector)
	assetAssert.NoError(t, e)
	_, lookup, e := shippingOriginalReadRecords(context.Background(), fence.Snapshot.Pinned.SourcePin, blob, selected, *fence.Snapshot.Inputs["order_id"].Scalar)
	assetAssert.NoError(t, e)
	for _, mode := range []string{"unknown-artifact", "unknown-event", "wrong-hash", "negative-span", "duplicate-admission", "wrong-admitted-size"} {
		t.Run(mode, func(t *testing.T) {
			pin := fence.Snapshot.Pinned.SourcePin
			pin.Revision.Artifacts = append([]models4datatug.ShippingArtifact(nil), pin.Revision.Artifacts...)
			l := lookup
			switch mode {
			case "unknown-artifact":
				l.artifact.ID = "unknown.jsonl"
			case "unknown-event":
				l.event = "unknown"
			case "wrong-hash":
				l.artifact.SHA256 = strings.Repeat("0", 64)
			case "negative-span":
				l.start = -1
			case "duplicate-admission":
				pin.Revision.Artifacts = append(pin.Revision.Artifacts, pin.Revision.Artifacts[0])
			case "wrong-admitted-size":
				pin.Revision.Artifacts[0].Bytes++
			}
			_, err := shippingOriginalArtifact(pin, l)
			if err == nil {
				t.Fatal("unproven artifact admitted")
			}
		})
	}
	for _, raw := range []string{`{"x":`, `{"x":[`, `{"x":{"a":`, `{"x":[{"a":1,"a":2}]}`, `{"x":]}`, `{"x":[1,]}`, `{"x":{"a":1,}}`, `{"event_id":"e","attempt_id":"a","kind":"k","order_id":11045.0}`, `{"event_id":"e","attempt_id":"a","kind":"k","order_id":9223372036854775808}`} {
		if shippingOriginalIdentity([]byte(raw), lookup) == nil {
			t.Fatal("malformed or inexact identity admitted")
		}
	}
	positive := []byte(`{"event_id":"e","attempt_id":"a","kind":"k","order_id":11045,"nested":{"a":[1,true,null,{"n":9223372036854775807}]}}`)
	assetAssert.NoError(t, shippingOriginalIdentity(positive, shippingOriginalLookup{event: "e", attempt: "a", kind: "k", order: "11045"}))
}

func TestNativeCoverageOriginalReaderMissingAndNonRegularFiles(t *testing.T) {
	for _, mode := range []string{"missing", "directory", "hash", "canceled", "oversize-line"} {
		t.Run(mode, func(t *testing.T) {
			raw := []byte(`{"event_id":"e","attempt_id":"a","kind":"k","order_id":11045}` + "\n")
			files := fstest.MapFS{"logs/base.jsonl": &fstest.MapFile{Data: raw}}
			artifact := models4datatug.ShippingArtifact{ID: "logs/base.jsonl", SHA256: shippingHash(raw), Bytes: int64(len(raw))}
			lookup := shippingOriginalLookup{start: 0, end: int64(len(raw)), event: "e", attempt: "a", kind: "k", order: "11045"}
			ctx := context.Background()
			switch mode {
			case "missing":
				delete(files, artifact.ID)
			case "directory":
				files[artifact.ID].Mode = fs.ModeDir
			case "hash":
				artifact.SHA256 = strings.Repeat("0", 64)
			case "canceled":
				c, cancel := context.WithCancel(ctx)
				cancel()
				ctx = c
			case "oversize-line":
				files[artifact.ID].Data = []byte(strings.Repeat("x", (16<<10)+1))
				artifact.Bytes = int64(len(files[artifact.ID].Data))
			}
			out, err := readShippingOriginalLog(ctx, testOriginalLogOpener, files, artifact, lookup)
			if err == nil || out != nil {
				t.Fatal("invalid original produced payload")
			}
		})
	}
}

func TestNativeCoverageOriginalHistoricalRowsRequireCompleteChain(t *testing.T) {
	_, _, r, fence, blob := shippingOriginalFixture(t)
	selected, _, e := shippingOriginalProfile(fence.Snapshot, r.Selector)
	assetAssert.NoError(t, e)
	order := *fence.Snapshot.Inputs["order_id"].Scalar
	for _, tc := range []struct{ name, statement string }{
		{"event-absent", `DELETE FROM events`},
		{"request-absent", `DELETE FROM requests`},
		{"selected-event-changed", `UPDATE events SET kind='changed' WHERE sequence=1`},
		{"route-value-overlong", `UPDATE routes SET partner_id=replace(hex(zeroblob(600)),'00','xx')`},
		{"record-size", `UPDATE routes SET valid_from=replace(hex(zeroblob(1000)),'00','xx')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin, b := originalMutatedSQLite(t, fence.Snapshot.Pinned.SourcePin, blob, tc.statement)
			out, _, err := shippingOriginalReadRecords(context.Background(), pin, b, selected, order)
			if err == nil || out != nil {
				t.Fatal("incomplete or unbounded original chain admitted")
			}
		})
	}
	for _, value := range []apicontract.TypedValue{apicontract.NewStringValue("11045"), apicontract.NewIntegerValue("0"), apicontract.NewIntegerValue("01"), apicontract.NewIntegerValue("9223372036854775808")} {
		out, _, err := shippingOriginalReadRecords(context.Background(), fence.Snapshot.Pinned.SourcePin, blob, selected, value)
		if err == nil || out != nil {
			t.Fatal("invalid order identity admitted")
		}
	}
	pin := fence.Snapshot.Pinned.SourcePin
	pin.Revision.FixtureCommit = "foreign"
	out, _, err := shippingOriginalReadRecords(context.Background(), pin, blob, selected, order)
	if err == nil || !reflect.ValueOf(out).IsZero() {
		t.Fatal("foreign fixture admitted")
	}
}

func TestNativeCoverageOriginalUnavailableClassificationNeverLeaksRecords(t *testing.T) {
	_, _, request, fence, blob := shippingOriginalFixture(t)
	for _, mode := range []string{"missing-input", "corrupt-pin", "not-observed", "missing-event", "deadline", "canceled", "limit", "strict-definition"} {
		t.Run(mode, func(t *testing.T) {
			snapshot := fence.Snapshot
			snapshot.Pinned = nativeCoverageCopy(t, fence.Snapshot.Pinned)
			snapshot.Inputs = nativeCoverageCopy(t, fence.Snapshot.Inputs)
			snapshot.decoded = nativeCoverageCopy(t, fence.Snapshot.decoded)
			selector := request.Selector
			bytes := blob
			ctx := context.Background()
			switch mode {
			case "missing-input":
				delete(snapshot.Inputs, "order_id")
			case "corrupt-pin":
				snapshot.Pinned.SourcePin.Revision.FixtureCommit = "foreign"
			case "not-observed":
				snapshot.Pinned.SourcePin.Revision.Artifacts = nil
			case "missing-event":
				snapshot.Pinned.SourcePin, bytes = originalMutatedSQLite(t, snapshot.Pinned.SourcePin, blob, "DELETE FROM events")
			case "deadline":
				c, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
				ctx = c
			case "canceled":
				c, cancel := context.WithCancel(ctx)
				cancel()
				ctx = c
			case "limit":
				snapshot.Pinned.SourcePin, bytes = originalMutatedSQLite(t, snapshot.Pinned.SourcePin, blob, `WITH RECURSIVE n(v) AS(SELECT 1 UNION ALL SELECT v+1 FROM n WHERE v<17) INSERT INTO routes SELECT 'limit-'||v,17,r.shipper_id,'partner-test','2000-01-01',NULL FROM n CROSS JOIN requests r WHERE r.order_id=11045`)
			case "strict-definition":
				snapshot.Pinned.SavedQuery = []byte(`{"unknown":true}`)
			}
			out, e := shippingReadOriginalEvidence(ctx, testOriginalLogOpener, snapshot, bytes, selector)
			if mode == "canceled" {
				assetAssert.ErrorIs(t, e, context.Canceled)
				if out != nil {
					t.Fatal("canceled payload")
				}
				return
			}
			if mode == "strict-definition" {
				assetAssert.ErrorIs(t, e, ErrDetectiveSnapshot)
				if out != nil {
					t.Fatal("bad definition payload")
				}
				return
			}
			assetAssert.NoError(t, e)
			if out == nil || out.Status != "unavailable" || out.Log != nil || len(out.Records) > 0 {
				t.Fatal("unavailable original leaked fields", mode)
			}
			want := map[string]string{"missing-input": "not-admitted", "corrupt-pin": "original-invalid", "not-observed": "not-observed", "missing-event": "original-missing", "deadline": "limit", "limit": "limit"}[mode]
			assetAssert.Equal(t, want, out.Reason)
		})
	}
}
