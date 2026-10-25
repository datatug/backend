// Copyright 2026 Sneat.co
package testsupport4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
)

// failureRecorder stands in for *testing.T so the setup helper's failure path
// can be observed without failing the real test.
type failureRecorder struct {
	testing.TB
	failure []any
}

func (*failureRecorder) Helper() {}

func (r *failureRecorder) Fatal(args ...any) { r.failure = args }

func TestMustStopsOnlyOnAnError(t *testing.T) {
	recorder := &failureRecorder{}
	must(recorder, nil)
	if recorder.failure != nil {
		t.Fatalf("a nil error stopped setup: %v", recorder.failure)
	}
	cause := errors.New("storage unavailable")
	must(recorder, cause)
	if len(recorder.failure) != 1 || recorder.failure[0] != cause {
		t.Fatalf("setup failure = %v, want %v", recorder.failure, cause)
	}
}

func TestBusinessReaderAnswersOnlyTheFixtureScope(t *testing.T) {
	access := paidBusinessAccess(time.Now().UTC())
	reader := businessReader{access: access}
	got, err := reader.ReadCurrentSpaceServiceAccess(context.Background(), nil, access.Scope)
	if err != nil || got.Scope != access.Scope {
		t.Fatalf("fixture scope = %+v, %v", got, err)
	}
	other := access.Scope
	other.SpaceID = "another_space"
	if _, err := reader.ReadCurrentSpaceServiceAccess(context.Background(), nil, other); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("foreign scope = %v", err)
	}
	if reader.Mode() != contract4paymentus.ModeLive {
		t.Fatalf("reader mode = %q", reader.Mode())
	}
}
