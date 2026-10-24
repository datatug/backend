package host4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// The initial account row remains valid. Fail only the fresh ownership proof,
// after the identity adapter has resolved its current personal account.
type watchIdentityOwnerFailure struct {
	dal.ReadTransaction
	failure error
	reads   int
}

func (tx *watchIdentityOwnerFailure) Get(ctx context.Context, row record.Record) error {
	tx.reads++
	if tx.reads > 1 {
		return tx.failure
	}
	return tx.ReadTransaction.Get(ctx, row)
}

func TestWatchIdentityOwnershipRevocationAndOutageStayDistinct(t *testing.T) {
	registerContactusForPlanTests()
	ctx := verifiedRequestContext(t, "watchownerproof")
	db := sneatcoretesting.NewMemoryDB()
	bootstrap, err := VerifiedPersonalBootstrap(ctx, "watchownerproof")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = PersonalAccountForCheckout(ctx, db, "watchownerproof", &bootstrap); err != nil {
		t.Fatal(err)
	}
	providerCalls := 0
	reader, err := NewWatchIdentityReader(func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		providerCalls++
		t.Fatal("unproved ownership reached Firebase recipient lookup")
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	storageFailure := errors.New("ownership storage unavailable")
	for _, failure := range []error{record.ErrRecordNotFound, facade.ErrUnauthorized, storageFailure} {
		if err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, got := reader(ctx, &watchIdentityOwnerFailure{ReadTransaction: tx, failure: failure}, "watchownerproof")
			want := failure
			if failure != storageFailure {
				want = watch.ErrForbidden
			}
			if !errors.Is(got, want) {
				t.Fatalf("ownership failure changed classification: got %v want %v", got, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if providerCalls != 0 {
		t.Fatal("revoked ownership produced provider calls")
	}
}
