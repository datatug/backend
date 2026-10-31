package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type visibilityPreparedInventory struct {
	ProjectVisibilityInventory
	prepare func(context.Context, datatug.ProjectLifecycleScope) (context.Context, error)
}

func (p visibilityPreparedInventory) PrepareProjectVisibility(ctx context.Context, scope datatug.ProjectLifecycleScope) (context.Context, error) {
	return p.prepare(ctx, scope)
}

type visibilityPreparationTestKey struct{}

func TestVisibilityPreparesProviderBeforeMetadataTransaction(t *testing.T) {
	f := newVisibilityGuardFixture(t)
	preparations, reads := 0, 0
	f.store.options.GitHub = visibilityPreparedInventory{
		ProjectVisibilityInventory: ProjectVisibilityInventoryFunc(func(ctx context.Context, tx dal.ReadTransaction, scope datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
			reads++
			if ctx.Value(visibilityPreparationTestKey{}) != scope {
				t.Fatal("transaction lost exact prepared source scope")
			}
			return f.view, nil
		}),
		prepare: func(ctx context.Context, scope datatug.ProjectLifecycleScope) (context.Context, error) {
			preparations++
			// The real memory adapter rejects nesting exactly as Firestore does.
			err := f.db.RunReadonlyTransaction(ctx, func(context.Context, dal.ReadTransaction) error { return nil })
			return context.WithValue(ctx, visibilityPreparationTestKey{}, scope), err
		},
	}
	catalog, err := f.store.ListProjectLifecycle(context.Background(), f.scope, false)
	if err != nil {
		t.Fatal(err)
	}
	review, err := f.store.ReviewProjectLifecycle(context.Background(), f.scope, f.target)
	if err != nil || review.Revision != catalog.Revision {
		t.Fatal(review, err)
	}
	write := datatug.ProjectLifecycleWrite{OperationID: "prepare-archive", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: f.target, Action: "archive"}}
	if _, err = f.store.ChangeProjectLifecycle(context.Background(), f.scope, write); err != nil {
		t.Fatal(err)
	}
	if preparations != 3 || reads != 3 {
		t.Fatalf("preparation/transaction counts: %d/%d", preparations, reads)
	}
}

func TestVisibilityPreparationFailurePreventsMetadataReadOrWrite(t *testing.T) {
	for _, mode := range []string{"provider error", "nil context"} {
		t.Run(mode, func(t *testing.T) {
			f := newVisibilityGuardFixture(t)
			write := f.request(t, "archive", "prepare-failure")
			sentinel := errors.New("provider denied or snapshot unavailable")
			want := sentinel
			if mode == "nil context" {
				want = datatug.ErrProjectUsageIncomplete
			}
			f.store.options.GitHub = visibilityPreparedInventory{
				ProjectVisibilityInventory: ProjectVisibilityInventoryFunc(func(context.Context, dal.ReadTransaction, datatug.ProjectLifecycleScope) (ProjectVisibilityTargets, error) {
					t.Fatal("provider error entered metadata transaction")
					return ProjectVisibilityTargets{}, nil
				}),
				prepare: func(context.Context, datatug.ProjectLifecycleScope) (context.Context, error) {
					if mode == "provider error" {
						return nil, sentinel
					}
					return nil, nil
				},
			}
			if _, err := f.store.ListProjectLifecycle(context.Background(), f.scope, false); !errors.Is(err, want) {
				t.Fatal(err)
			}
			if _, err := f.store.ReviewProjectLifecycle(context.Background(), f.scope, f.target); !errors.Is(err, want) {
				t.Fatal(err)
			}
			if _, err := f.store.ChangeProjectLifecycle(context.Background(), f.scope, write); !errors.Is(err, want) {
				t.Fatal(err)
			}
		})
	}
}

func TestVisibilityRejectsMissingRequestContextBeforeProvider(t *testing.T) {
	f := newVisibilityGuardFixture(t)
	//nolint:staticcheck // SA1012: intentionally verifies refusal of an invalid nil context.
	if _, err := f.store.ListProjectLifecycle(nil, f.scope, false); !errors.Is(err, datatug.ErrProjectLifecycleInvalid) {
		t.Fatal(err)
	}
}
