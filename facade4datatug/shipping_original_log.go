package facade4datatug

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"

	"github.com/dal-go/dalgo2logs"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
)

const shippingOriginalReaderID = "shipping-original-policy1"
const shippingOriginalCollection = "original_log"

// files is the server-owned immutable packaged filesystem, never request data.
// The owning adapter alone frames/selects entries and produces digest/span refs.
func readShippingOriginalLog(ctx context.Context, files fs.FS, artifact models4datatug.ShippingArtifact, lookup shippingOriginalLookup) (*ShippingOriginalLog, error) {
	info, err := fs.Stat(files, artifact.ID)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != artifact.Bytes {
		return nil, errOriginalInvalid
	}
	db, err := dalgo2logs.NewDBFromImmutableFS(dalgo2logs.Config{ID: shippingOriginalReaderID, Sources: []dalgo2logs.Source{{Collection: shippingOriginalCollection, Path: artifact.ID, Format: dalgo2logs.JSONL, TimestampField: "occurred_at"}}, MaxFileBytes: 8 << 20, MaxLineBytes: 16 << 10, MaxEntries: 20000, MaxResults: 1}, files)
	if err != nil {
		return nil, err
	}
	ref := fmt.Sprintf("%s:%s:%s:%d:%d", shippingOriginalReaderID, shippingOriginalCollection, artifact.SHA256, lookup.start, lookup.end)
	data := map[string]any{}
	r := record.NewRecordWithData(record.NewKeyWithID(shippingOriginalCollection, shippingHash([]byte(ref))), data)
	// The pinned immutable-FS constructor returns only *dalgo2logs.fileHandle,
	// whose Close method owns its admission lifetime; no arbitrary DB enters.
	closer := db.(io.Closer)
	err = db.Get(ctx, r)
	err = errors.Join(err, closer.Close(), ctx.Err())
	if err != nil {
		return nil, err
	}
	return shippingOriginalLogFromFields(data, artifact, lookup, ref)
}

// shippingOriginalLogFromFields validates actual adapter field representations
// against the admitted artifact/span. It frames or parses no source entry.
func shippingOriginalLogFromFields(data map[string]any, artifact models4datatug.ShippingArtifact, lookup shippingOriginalLookup, ref string) (*ShippingOriginalLog, error) {
	raw, rawOK := data["raw"].(string)
	gotRef, refOK := data["source_ref"].(string)
	parser, parserOK := data["parser"].(string)
	status, statusOK := data["parse_status"].(string)
	offset, offsetOK := data["byte_offset"].(int64)
	if !rawOK || !refOK || !parserOK || !statusOK || !offsetOK || gotRef != ref || len(gotRef) > 512 || parser != "jsonl" || offset != lookup.start || int64(len(raw)) != lookup.end-lookup.start {
		return nil, errOriginalInvalid
	}
	switch status {
	case "parsed", "missing_timestamp", "invalid_timestamp":
	default:
		return nil, errOriginalInvalid
	}
	if err := shippingOriginalIdentity([]byte(raw), lookup); err != nil {
		return nil, err
	}
	log := &ShippingOriginalLog{Artifact: artifact.ID, ArtifactSHA256: artifact.SHA256, ArtifactBytes: artifact.Bytes, ByteStart: lookup.start, ByteEnd: lookup.end, SourceRef: gotRef, Parser: parser, ParseStatus: status, RawBase64: base64.StdEncoding.EncodeToString([]byte(raw))}
	return boundedJSONValue(log, 24<<10, errOriginalLimit)
}
