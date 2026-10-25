package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/dal-go/dalgo2logs"
	"github.com/dal-go/record"
)

func TestCriterionOriginalLogOwnerActualAdapterFieldsAndNegativeRepresentations(t *testing.T) {
	ctx := context.Background()
	_, _, request, fence, blob := shippingOriginalFixture(t)
	selected, reason, e := shippingOriginalProfile(fence.Snapshot, request.Selector)
	assetAssert.NoError(t, e)
	if reason != "" {
		t.Fatal("actual source profile unavailable", reason)
	}
	_, lookup, e := shippingOriginalReadRecords(ctx, fence.Snapshot.Pinned.SourcePin, blob, selected, *fence.Snapshot.Inputs["order_id"].Scalar)
	assetAssert.NoError(t, e)
	artifact, e := shippingOriginalArtifact(fence.Snapshot.Pinned.SourcePin, lookup)
	assetAssert.NoError(t, e)
	files, e := fs.Sub(shippingFixture, shippingFixturePath[:len(shippingFixturePath)-1])
	assetAssert.NoError(t, e)
	expected, e := readShippingOriginalLog(ctx, files, artifact, lookup)
	assetAssert.NoError(t, e)
	// Read the real normally published DALGO adapter. No alternate DB, scanner or
	// fake successful record is substituted at this representation boundary.
	db, e := dalgo2logs.NewDBFromImmutableFS(dalgo2logs.Config{ID: shippingOriginalReaderID, Sources: []dalgo2logs.Source{{Collection: shippingOriginalCollection, Path: artifact.ID, Format: dalgo2logs.JSONL, TimestampField: "occurred_at"}}, MaxFileBytes: 8 << 20, MaxLineBytes: 16 << 10, MaxEntries: 20000, MaxResults: 1}, files)
	assetAssert.NoError(t, e)
	ref := fmt.Sprintf("%s:%s:%s:%d:%d", shippingOriginalReaderID, shippingOriginalCollection, artifact.SHA256, lookup.start, lookup.end)
	data := map[string]any{}
	r := record.NewRecordWithData(record.NewKeyWithID(shippingOriginalCollection, shippingHash([]byte(ref))), data)
	e = db.Get(ctx, r)
	e = errors.Join(e, db.(io.Closer).Close(), ctx.Err())
	assetAssert.NoError(t, e)
	actual, e := shippingOriginalLogFromFields(data, artifact, lookup, ref)
	assetAssert.NoError(t, e)
	expectedJSON, e := json.Marshal(expected)
	assetAssert.NoError(t, e)
	actualJSON, e := json.Marshal(actual)
	assetAssert.NoError(t, e)
	if !bytes.Equal(expectedJSON, actualJSON) {
		t.Fatal("actual adapter field projection changed original wire")
	}
	copyFields := func() map[string]any {
		out := map[string]any{}
		for k, v := range data {
			out[k] = v
		}
		return out
	}
	for _, field := range []string{"raw", "source_ref", "parser", "parse_status", "byte_offset"} {
		t.Run("wrong-type-"+field, func(t *testing.T) {
			bad := copyFields()
			bad[field] = struct{}{}
			out, e := shippingOriginalLogFromFields(bad, artifact, lookup, ref)
			if !errors.Is(e, errOriginalInvalid) || out != nil {
				t.Fatal("malformed actual adapter field exposed log", field, e)
			}
		})
	}
	for _, tc := range []struct {
		name, field string
		value       any
	}{
		{"different-ref", "source_ref", ref + "different"},
		{"oversized-ref", "source_ref", strings.Repeat("x", 513)},
		{"different-parser", "parser", "csv"},
		{"unsupported-status", "parse_status", "unparsed"},
		{"different-offset", "byte_offset", lookup.start + 1},
		{"raw-span-mismatch", "raw", data["raw"].(string) + " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := copyFields()
			bad[tc.field] = tc.value
			out, e := shippingOriginalLogFromFields(bad, artifact, lookup, ref)
			if !errors.Is(e, errOriginalInvalid) || out != nil {
				t.Fatal("mismatched adapter identity exposed log", tc.name, e)
			}
		})
	}
	// Keep exact byte length and ref/span but contradict the admitted event ID.
	// This reaches the independent raw identity guard after typed-field admission.
	bad := copyFields()
	bad["raw"] = strings.Replace(data["raw"].(string), lookup.event, strings.Repeat("x", len(lookup.event)), 1)
	out, e := shippingOriginalLogFromFields(bad, artifact, lookup, ref)
	if !errors.Is(e, errOriginalInvalid) || out != nil {
		t.Fatal("raw event identity mismatch exposed log", e)
	}
	// Negative internal representation size boundary only: the real FS reader's
	// stricter line/manifest/span admission is not bypassed or claimed successful.
	var fields map[string]any
	assetAssert.NoError(t, json.Unmarshal([]byte(data["raw"].(string)), &fields))
	fields["oversized_internal_metadata"] = strings.Repeat("x", 20<<10)
	large, e := json.Marshal(fields)
	assetAssert.NoError(t, e)
	largeLookup := lookup
	largeLookup.end = largeLookup.start + int64(len(large))
	largeRef := fmt.Sprintf("%s:%s:%s:%d:%d", shippingOriginalReaderID, shippingOriginalCollection, artifact.SHA256, largeLookup.start, largeLookup.end)
	bad = copyFields()
	bad["raw"] = string(large)
	bad["source_ref"] = largeRef
	out, e = shippingOriginalLogFromFields(bad, artifact, largeLookup, largeRef)
	if !errors.Is(e, errOriginalLimit) || out != nil {
		t.Fatal("24KiB completed log bound lost", e)
	}
}
