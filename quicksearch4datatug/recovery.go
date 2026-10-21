package quicksearch4datatug

import (
	"context"
	"time"
)

// WriterRecoveryBarrier must prove the old process/operation cannot issue any
// further provider requests (for example after an authoritative instance kill).
// Lease expiry or a caller assertion alone is not a recovery barrier.
type WriterRecoveryBarrier interface {
	FenceWriter(context.Context, Scope, string) error
}

func (s *Service) RecoverWriter(ctx context.Context, scope Scope, operation string, barrier WriterRecoveryBarrier) error {
	if barrier == nil || operation == "" {
		return ErrDenied
	}
	key := scope.Key()
	st, e := s.store.Read(ctx, key)
	if e != nil || st.Lease != operation {
		return ErrConflict
	}
	if e = barrier.FenceWriter(ctx, scope, operation); e != nil {
		return ErrUnavailable
	}
	return s.store.Update(ctx, key, func(st *State) error {
		if st.Lease != operation {
			return ErrConflict
		}
		st.Lease = ""
		st.LeaseUntil = time.Time{}
		if st.Phase == "indexing" {
			st.Phase = "error"
			st.Error = "index_interrupted"
		}
		return nil
	})
}

type writerFenceKey struct{}

func checkWriterFence(ctx context.Context) error {
	if fence, ok := ctx.Value(writerFenceKey{}).(func() error); ok {
		return fence()
	}
	return nil
}

// CurrentWriter is trusted host recovery information, never a browser API.
func (s *Service) CurrentWriter(ctx context.Context, canonical Scope) (string, time.Time, error) {
	st, e := s.store.Read(ctx, canonical.Key())
	return st.Lease, st.LeaseUntil, e
}

// WriterOperation is trusted maintenance information, never exposed by routes.
type WriterOperation struct {
	ID                   string
	CredentialGeneration string
	LeaseUntil           time.Time
	Scope                Scope
}

func (s *Service) CurrentOperation(ctx context.Context, canonical Scope) (WriterOperation, error) {
	st, e := s.store.Read(ctx, canonical.Key())
	return WriterOperation{ID: st.Lease, CredentialGeneration: st.CredentialGeneration, LeaseUntil: st.LeaseUntil, Scope: st.Scope}, e
}
