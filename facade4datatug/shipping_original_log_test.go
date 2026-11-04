package facade4datatug

import (
	"context"
	"encoding/base64"
	"github.com/datatug/backend/models4datatug"
	"testing"
	"testing/fstest"
)

func TestShippingOriginalPublishedReaderExactFramingAndParseState(t *testing.T) {
	for _, tc := range []struct {
		name, raw, status string
		invalid           bool
	}{
		{"crlf", `{"event_id":"e","attempt_id":"a","kind":"k","order_id":11045,"occurred_at":"2026-10-22T00:00:00Z"}` + "\r\n", "parsed", false},
		{"untimed", `{"event_id":"e","attempt_id":"a","kind":"k","order_id":11045}` + "\n", "missing_timestamp", false},
		{"invalid-time", `{"event_id":"e","attempt_id":"a","kind":"k","order_id":11045,"occurred_at":"invalid"}` + "\n", "invalid_timestamp", false},
		{"duplicate", `{"event_id":"e","event_id":"e","attempt_id":"a","kind":"k","order_id":11045}` + "\n", "", true},
		{"malformed", `{"event_id":"e"` + "\n", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := "logs/base.jsonl"
			files := fstest.MapFS{path: &fstest.MapFile{Data: []byte(tc.raw)}}
			artifact := models4datatug.ShippingArtifact{ID: path, SHA256: shippingHash([]byte(tc.raw)), Bytes: int64(len(tc.raw))}
			lookup := shippingOriginalLookup{start: 0, end: int64(len(tc.raw)), event: "e", attempt: "a", kind: "k", order: "11045"}
			out, err := readShippingOriginalLog(context.Background(), testOriginalLogOpener, files, artifact, lookup)
			if tc.invalid {
				if err == nil || out != nil {
					t.Fatal("invalid raw admitted")
				}
				return
			}
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, tc.status, out.ParseStatus)
			bytes, err := base64.StdEncoding.DecodeString(out.RawBase64)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, tc.raw, string(bytes))
			for _, bad := range []shippingOriginalLookup{{start: 1, end: lookup.end, event: "e", attempt: "a", kind: "k", order: "11045"}, {start: 0, end: lookup.end - 1, event: "e", attempt: "a", kind: "k", order: "11045"}} {
				out, err := readShippingOriginalLog(context.Background(), testOriginalLogOpener, files, artifact, bad)
				if err == nil || out != nil {
					t.Fatal("non-entry span admitted")
				}
			}
			artifact.Bytes++
			out, err = readShippingOriginalLog(context.Background(), testOriginalLogOpener, files, artifact, lookup)
			if err == nil || out != nil {
				t.Fatal("false artifact length admitted")
			}
		})
	}
}
