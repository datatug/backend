package quicksearch4datatug

import (
	"context"
	"sync"
	"sync/atomic"
)

// ReadConcurrency bounds independent source reads within one request.
const ReadConcurrency = 8

// ReadBatch joins all workers before returning input-ordered outcomes. Readers
// must be concurrency safe; cancellation prevents further source calls.
func ReadBatch(ctx context.Context, count int, read func(int) error) []error {
	outcomes := make([]error, count)
	var next atomic.Int64
	var workers sync.WaitGroup
	for w := 0; w < min(count, ReadConcurrency); w++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= count {
					return
				}
				if err := ctx.Err(); err != nil {
					outcomes[i] = err
				} else {
					outcomes[i] = read(i)
				}
			}
		}()
	}
	workers.Wait()
	return outcomes
}

// BatchAuthority optionally supports safe bounded source admission. Authorities
// without this port retain their sequential admission contract.
type BatchAuthority interface {
	AdmitBatch(context.Context, string, Access, []Document) []error
}

func (s *Service) admitDocuments(ctx context.Context, actor string, access Access, docs []Document) []error {
	if batch, ok := s.authority.(BatchAuthority); ok {
		outcomes := batch.AdmitBatch(ctx, actor, access, docs)
		if len(outcomes) == len(docs) {
			return outcomes
		}
		denied := make([]error, len(docs))
		for i := range denied {
			denied[i] = ErrDenied
		}
		return denied
	}
	outcomes := make([]error, len(docs))
	for i, doc := range docs {
		outcomes[i] = s.authority.Admit(ctx, actor, access, doc)
	}
	return outcomes
}
