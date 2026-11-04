package facade4datatug

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug/fakeoriginallog"
)

func TestShippingOriginalLogSourcePinsAdapterConfigurationAndLimits(t *testing.T) {
	assetAssert.Equal(t, OriginalLogSource{ID: "shipping-original-policy1", Collection: "original_log", Path: "logs/a.jsonl", TimestampField: "occurred_at", MaxFileBytes: 8 << 20, MaxLineBytes: 16 << 10, MaxEntries: 20000, MaxResults: 1}, shippingOriginalLogSource("logs/a.jsonl"))
}

func TestConfigureShippingOriginalLogsRequiresServiceAndOpener(t *testing.T) {
	var nilService *DetectiveService
	assetAssert.ErrorIs(t, nilService.ConfigureShippingOriginalLogs(testOriginalLogOpener), ErrDetectiveUnavailable)
	s := &DetectiveService{}
	assetAssert.ErrorIs(t, s.ConfigureShippingOriginalLogs(nil), ErrDetectiveUnavailable)
	assetAssert.True(t, s.originalLogs == nil)
	assetAssert.NoError(t, s.ConfigureShippingOriginalLogs(testOriginalLogOpener))
	assetAssert.True(t, s.originalLogs != nil)
}

func TestShippingOriginalLogUnconfiguredFailsClosed(t *testing.T) {
	assetAssert.ErrorIs(t, ErrShippingOriginalLogUnconfigured, ErrDetectiveUnavailable)
	raw := `{"event_id":"e","attempt_id":"a","kind":"k","order_id":11045}` + "\n"
	files := fstest.MapFS{"logs/a.jsonl": &fstest.MapFile{Data: []byte(raw)}}
	artifact := models4datatug.ShippingArtifact{ID: "logs/a.jsonl", SHA256: shippingHash([]byte(raw)), Bytes: int64(len(raw))}
	out, err := readShippingOriginalLog(context.Background(), nil, files, artifact, shippingOriginalLookup{start: 0, end: int64(len(raw)), event: "e", attempt: "a", kind: "k", order: "11045"})
	assetAssert.ErrorIs(t, err, ErrShippingOriginalLogUnconfigured)
	assetAssert.True(t, out == nil)

	// Through the whole open: an unconfigured host is an error, never an
	// "unavailable original" response that hides the missing adapter.
	s, _, request, _, _ := shippingOriginalFixture(t)
	s.originalLogs = nil
	opened, err := s.OpenShippingEvidence(context.Background(), "actor", request)
	assetAssert.ErrorIs(t, err, ErrShippingOriginalLogUnconfigured)
	assetAssert.True(t, opened.OriginalEvidence == nil)
}

func TestShippingOriginalLogClosesTheOpenedDatabase(t *testing.T) {
	raw := `{"event_id":"e","attempt_id":"a","kind":"k","order_id":11045,"occurred_at":"2026-10-22T00:00:00Z"}` + "\n"
	files := fstest.MapFS{"logs/a.jsonl": &fstest.MapFile{Data: []byte(raw)}}
	artifact := models4datatug.ShippingArtifact{ID: "logs/a.jsonl", SHA256: shippingHash([]byte(raw)), Bytes: int64(len(raw))}
	var opened *fakeoriginallog.DB
	var gotSource OriginalLogSource
	open := func(files fs.FS, source OriginalLogSource) (OriginalLogDB, error) {
		gotSource = source
		db, err := testOriginalLogOpener(files, source)
		opened, _ = db.(*fakeoriginallog.DB)
		return db, err
	}
	out, err := readShippingOriginalLog(context.Background(), open, files, artifact, shippingOriginalLookup{start: 0, end: int64(len(raw)), event: "e", attempt: "a", kind: "k", order: "11045"})
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, "parsed", out.ParseStatus)
	assetAssert.True(t, opened.Closed)
	assetAssert.Equal(t, shippingOriginalLogSource("logs/a.jsonl"), gotSource)

	failing := errors.New("adapter refused source")
	out, err = readShippingOriginalLog(context.Background(), func(fs.FS, OriginalLogSource) (OriginalLogDB, error) { return nil, failing }, files, artifact, shippingOriginalLookup{start: 0, end: int64(len(raw))})
	assetAssert.ErrorIs(t, err, failing)
	assetAssert.True(t, out == nil)
}
