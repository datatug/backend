package facade4datatug

import (
	"context"
	"errors"
	"io/fs"

	"github.com/datatug/datatug-core/pkg/apicontract"
)

func shippingReadOriginalEvidence(ctx context.Context, open OriginalLogOpener, snapshot shippingPinnedRead, blob []byte, selector apicontract.RowEvidenceSelector) (*ShippingOriginalEvidence, error) {
	return shippingReadOriginalEvidenceFrom(ctx, open, shippingFixture, snapshot, blob, selector)
}

// source is the same immutable server-owned resource dependency used by loadShippingFixture.
func shippingReadOriginalEvidenceFrom(ctx context.Context, open OriginalLogOpener, source fs.FS, snapshot shippingPinnedRead, blob []byte, selector apicontract.RowEvidenceSelector) (*ShippingOriginalEvidence, error) {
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
		case errors.Is(err, context.Canceled), errors.Is(err, ErrShippingOriginalLogUnconfigured):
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
	log, err := readShippingOriginalLog(ctx, open, files, artifact, lookup)
	if err != nil {
		return unavailable(err)
	}
	out := &ShippingOriginalEvidence{Version: 1, Status: "available", Selection: &selector, Records: records, Log: log}
	return sealShippingOriginalEvidence(ctx, out)
}

// sealShippingOriginalEvidence owns only completed response encoding, the
// aggregate bound and standard cancellation. All actual reads remain outside.
func sealShippingOriginalEvidence(ctx context.Context, out *ShippingOriginalEvidence) (*ShippingOriginalEvidence, error) {
	var err error
	out, err = boundedJSONValueAtCompletion(ctx, out, 64<<10, errOriginalLimit)
	if err != nil {
		if errors.Is(err, errOriginalLimit) || errors.Is(err, context.DeadlineExceeded) {
			return shippingOriginalUnavailable("limit"), nil
		}
		return nil, err
	}
	return out, nil
}
