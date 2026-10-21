package host4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"testing"
)

func TestActiveAccountCheckerReadsExistingVerifiedAccountOnly(t *testing.T) {
	db, ctx := projectContactFixture(t)
	provider := func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: projectActorTestID}}, nil
	}
	check, err := NewActiveAccountChecker(db, provider)
	if err != nil {
		t.Fatal(err)
	}
	if err = check(ctx, projectActorTestID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		reader func(context.Context, string) (*sneatauth.AuthUserInfo, error)
		want   error
	}{
		{"provider", func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
			return nil, errors.New("provider down")
		}, facade4datatug.ErrDetectiveUnavailable},
		{"missing", func(context.Context, string) (*sneatauth.AuthUserInfo, error) { return nil, nil }, facade4datatug.ErrDetectiveUnauthorized},
		{"incomplete", func(context.Context, string) (*sneatauth.AuthUserInfo, error) { return &sneatauth.AuthUserInfo{}, nil }, facade4datatug.ErrDetectiveUnauthorized},
		{"foreign", func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
			return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "foreign"}}, nil
		}, facade4datatug.ErrDetectiveUnauthorized},
		{"disabled", func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
			return &sneatauth.AuthUserInfo{Disabled: true, AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: projectActorTestID}}, nil
		}, facade4datatug.ErrDetectiveUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checker, e := NewActiveAccountChecker(db, tc.reader)
			if e != nil {
				t.Fatal(e)
			}
			if e = checker(ctx, projectActorTestID); !errors.Is(e, tc.want) {
				t.Fatalf("got %v", e)
			}
		})
	}
	for _, identity := range []string{"", "foreign"} {
		if e := check(ctx, identity); !errors.Is(e, facade4datatug.ErrDetectiveUnauthorized) {
			t.Fatal(e)
		}
	}
	if e := check(context.Background(), projectActorTestID); !errors.Is(e, facade4datatug.ErrDetectiveUnauthorized) {
		t.Fatal(e)
	}
	for _, merged := range []bool{false, true} {
		if e := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			user := dbo4userus.NewUserEntry(projectActorTestID)
			if e := tx.Get(ctx, user.Record); e != nil {
				return e
			}
			user.Data.Status = dbmodels.StatusActive
			if merged {
				user.Data.MergedIntoUserID = "survivor"
			} else {
				user.Data.Status = dbmodels.StatusArchived
			}
			return tx.Set(ctx, user.Record)
		}); e != nil {
			t.Fatal(e)
		}
		if e := check(ctx, projectActorTestID); !errors.Is(e, facade4datatug.ErrDetectiveUnauthorized) {
			t.Fatal(e)
		}
	}
	if _, e := NewActiveAccountChecker(nil, provider); !errors.Is(e, facade4datatug.ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
	if _, e := NewActiveAccountChecker(db, nil); !errors.Is(e, facade4datatug.ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
}

type activeAccountReadFailureDB struct {
	dal.DB
	failure error
}
type activeAccountReadFailureTx struct {
	dal.ReadTransaction
	failure error
}

func (tx activeAccountReadFailureTx) Get(context.Context, record.Record) error { return tx.failure }
func (db activeAccountReadFailureDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, activeAccountReadFailureTx{tx, db.failure})
	}, options...)
}
func TestActiveAccountCheckerNativeReadFailures(t *testing.T) {
	db, ctx := projectContactFixture(t)
	provider := func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: projectActorTestID}}, nil
	}
	failure := errors.New("native provider failed")
	check, e := NewActiveAccountChecker(activeAccountReadFailureDB{db, failure}, provider)
	if e != nil {
		t.Fatal(e)
	}
	if e = check(ctx, projectActorTestID); !errors.Is(e, facade4datatug.ErrDetectiveUnavailable) || !errors.Is(e, failure) {
		t.Fatal(e)
	}
	user := dbo4userus.NewUserEntry(projectActorTestID)
	if e = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, user.Record.Key()) }); e != nil {
		t.Fatal(e)
	}
	check, e = NewActiveAccountChecker(db, provider)
	if e != nil {
		t.Fatal(e)
	}
	if e = check(ctx, projectActorTestID); !errors.Is(e, facade4datatug.ErrDetectiveUnauthorized) {
		t.Fatal(e)
	}
}
