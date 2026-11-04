// Copyright 2026 Sneat.co
package facade4datatug

import (
	"errors"
	"fmt"
	"testing"

	"github.com/dal-go/dalgo/adapters/dalgo2memory"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestKeepTxAbort(t *testing.T) {
	// Anything but an abort is answered by the bare sentinel, cause hidden.
	for _, cause := range []error{nil, errors.New("not found"), status.Error(codes.NotFound, "gone")} {
		if err := keepTxAbort(ErrSharedProjectQueryUnavailable, cause); err != ErrSharedProjectQueryUnavailable {
			t.Fatalf("%v: %v", cause, err)
		}
	}
	// An abort stays reachable for the runner behind the sentinel's identity and message.
	for _, abort := range []error{fmt.Errorf("read: %w", dalgo2memory.ErrTransactionConflict), status.Error(codes.Aborted, "contention")} {
		err := keepTxAbort(ErrDetectiveUnavailable, abort)
		if !errors.Is(err, ErrDetectiveUnavailable) || !isTxAbort(err) || err.Error() != ErrDetectiveUnavailable.Error() {
			t.Fatalf("%v: %v", abort, err)
		}
		if status.Code(err) != codes.Aborted && !dalgo2memory.IsTransactionConflict(err) {
			t.Fatalf("%v: abort lost", abort)
		}
	}
}
