// Copyright 2026 Sneat.co
package facade4datatug

import (
	"github.com/dal-go/dalgo/adapters/dalgo2memory"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// keepTxAbort is the error a transaction callback returns in place of cause, a
// failed read: sentinel, unless cause is a contention abort. An abort is kept
// reachable behind sentinel, so the transaction runner still sees it and runs
// the callback again from a fresh snapshot instead of failing the call. The
// message and errors.Is(…, sentinel) are the same either way, and any other
// cause stays hidden, so a sentinel that withholds why a read failed (whether
// a record exists, say) still does.
func keepTxAbort(sentinel, cause error) error {
	if !isTxAbort(cause) {
		return sentinel
	}
	return txAbortError{sentinel: sentinel, abort: cause}
}

// isTxAbort reports whether err is a read-write transaction's contention
// abort, which its runner retries: Firestore's ABORTED status, or the
// in-memory test database's ErrTransactionConflict.
func isTxAbort(err error) bool {
	if dalgo2memory.IsTransactionConflict(err) {
		return true
	}
	s, ok := status.FromError(err)
	return ok && s.Code() == codes.Aborted
}

type txAbortError struct{ sentinel, abort error }

func (e txAbortError) Error() string { return e.sentinel.Error() }

func (e txAbortError) Unwrap() []error { return []error{e.sentinel, e.abort} }
