package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"

	"github.com/datatug/datatug-core/pkg/apicontract"
)

func shippingReadOriginalEvidence(ctx context.Context, snapshot shippingPinnedRead, blob []byte, selector apicontract.RowEvidenceSelector) (*ShippingOriginalEvidence, error) {
	return shippingReadOriginalEvidenceFrom(ctx, shippingFixture, snapshot, blob, selector)
}

// source is the same immutable server-owned resource dependency used by loadShippingFixture.
func shippingReadOriginalEvidenceFrom(ctx context.Context, source fs.FS, snapshot shippingPinnedRead, blob []byte, selector apicontract.RowEvidenceSelector) (*ShippingOriginalEvidence, error) {
	selected, reason, err := shippingOriginalProfile(snapshot, selector)
	if err != nil {
		return nil, err
	}
	if reason != "" {
		return shippingOriginalUnavailable(reason), nil
	}
	unavailable := func(err error) (*ShippingOriginalEvidence, error) {
		reason := "original-invalid"
		switch {
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, errOriginalLimit):
			reason = "limit"
		case errors.Is(err, errOriginalNotObserved):
			reason = "not-observed"
		case errors.Is(err, errOriginalMissing), errors.Is(err, fs.ErrNotExist):
			reason = "original-missing"
		case errors.Is(err, context.Canceled):
			return nil, err
		}
		return shippingOriginalUnavailable(reason), nil
	}
	order := snapshot.Inputs["order_id"].Scalar
	if snapshot.Comparison != nil {
		member := selected["order_id"]
		order = &member
	}
	if order == nil {
		return shippingOriginalUnavailable("not-admitted"), nil
	}
	records, lookup, err := shippingOriginalReadRecords(ctx, snapshot.Pinned.SourcePin, blob, selected, *order)
	if err != nil {
		return unavailable(err)
	}
	artifact, err := shippingOriginalArtifactFrom(source, snapshot.Pinned.SourcePin, lookup)
	if err != nil {
		return unavailable(err)
	}
	files, err := fs.Sub(source, shippingFixturePath[:len(shippingFixturePath)-1])
	if err != nil {
		return unavailable(err)
	}
	log, err := readShippingOriginalLog(ctx, files, artifact, lookup)
	if err != nil {
		return unavailable(err)
	}
	out := &ShippingOriginalEvidence{Version: 1, Status: "available", Selection: &selector, Records: records, Log: log}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	if len(encoded) > 64<<10 {
		return shippingOriginalUnavailable("limit"), nil
	}
	if err = ctx.Err(); err != nil {
		return unavailable(err)
	}
	return out, nil
}
