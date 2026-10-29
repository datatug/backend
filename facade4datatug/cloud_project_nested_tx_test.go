// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// transactionalCloudPlans resolves personal accounts the way the host
// directory does: in a transaction of its own (Core's personal-space resolver).
type transactionalCloudPlans struct {
	cloudTestPlans
	db dal.DB
}

func (p transactionalCloudPlans) PersonalAccount(ctx context.Context, user string) (PersonalAccount, error) {
	var account PersonalAccount
	err := p.db.RunReadwriteTransaction(ctx, func(ctx context.Context, _ dal.ReadwriteTransaction) (err error) {
		account, err = p.cloudTestPlans.PersonalAccount(ctx, user)
		return err
	})
	return account, err
}

// errNestedTransaction is what nestedTxRefusingDB answers, as Firestore does,
// when a transaction is opened inside another.
var errNestedTransaction = errors.New("nested transaction")

type nestedTxKey struct{}

// nestedTxRefusingDB refuses a transaction started with the context of a
// running one, which the in-memory store otherwise allows.
type nestedTxRefusingDB struct{ dal.DB }

func (d nestedTxRefusingDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, options ...dal.TransactionOption) error {
	if ctx.Value(nestedTxKey{}) != nil {
		return errNestedTransaction
	}
	return d.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(context.WithValue(ctx, nestedTxKey{}, true), tx)
	}, options...)
}

func (d nestedTxRefusingDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, options ...dal.TransactionOption) error {
	if ctx.Value(nestedTxKey{}) != nil {
		return errNestedTransaction
	}
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(context.WithValue(ctx, nestedTxKey{}, true), tx)
	}, options...)
}

// AC: join-pro-joiner (member reads). A Pro joiner's reads and writes resolve
// the joiner's payer inside the gate's own transaction. On a store that
// refuses nested transactions, as Firestore does, every read of a joined Pro
// member was refused before.
func TestCloudProjectProJoinerGatesNeverNestATransaction(t *testing.T) {
	db := nestedTxRefusingDB{DB: sneatcoretesting.NewMemoryDB()}
	f := newCloudFixtureWith(t, db, transactionalCloudPlans{db: db})
	f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "contributor")
	if got := f.eligibility(cloudFriend, invite, invite.Pin); !got.Allowed || got.Basis != models4datatug.CloudJoinBasisJoinerPro {
		t.Fatalf("join_eligibility = %+v", got)
	}
	if _, err := f.join(cloudFriend, invite); err != nil {
		t.Fatalf("join: %v", err)
	}
	ctx := context.Background()
	if _, err := f.service.ReadProjectConnectionCatalog(ctx, cloudFriend, cloudSpace, cloudProject); err != nil {
		t.Fatalf("connection_catalog: %v", err)
	}
	if _, err := f.service.ListSharedProjectQueries(ctx, cloudFriend, cloudSpace, cloudProject); err != nil {
		t.Fatalf("all_queries: %v", err)
	}
	if _, err := f.service.SaveSharedProjectQuery(ctx, cloudFriend, cloudSpace, sharedQuerySaveRequest(cloudProject, "save-1")); err != nil {
		t.Fatalf("save_query: %v", err)
	}
	if access := f.access(cloudFriend); access.You != "contributor" {
		t.Fatalf("member project_access = %+v", access)
	}
	// Once the joiner's Pro lapses the same gates refuse the member.
	f.now = f.now.Add(48 * time.Hour)
	if _, err := f.service.ListSharedProjectQueries(ctx, cloudFriend, cloudSpace, cloudProject); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("lapsed Pro joiner read: %v", err)
	}
}

type directoryWithoutTransactionRead struct{}

func (directoryWithoutTransactionRead) PersonalAccount(context.Context, string) (PersonalAccount, error) {
	return PersonalAccount{ID: "acct-friend", Title: "Personal"}, nil
}

type transactionReadDirectory struct {
	directoryWithoutTransactionRead
	account PersonalAccount
	err     error
}

func (d transactionReadDirectory) ReadPersonalAccount(context.Context, dal.ReadTransaction, string) (PersonalAccount, error) {
	return d.account, d.err
}

// The in-transaction payer is the directory's answer read through tx: none
// for a user without a personal account, an error when it cannot be proved.
func TestCloudProjectPayerResolvedInTransaction(t *testing.T) {
	f := newCloudFixture(t)
	for _, c := range []struct {
		name      string
		directory PersonalAccountDirectory
		want      string
		wantErr   error
	}{
		{"directory without a transaction read", directoryWithoutTransactionRead{}, "", ErrSharedProjectQueryUnavailable},
		{"no personal account", transactionReadDirectory{err: ErrPersonalAccountUnavailable}, "", nil},
		{"directory failure", transactionReadDirectory{err: errInjected}, "", errInjected},
		{"malformed account", transactionReadDirectory{account: PersonalAccount{ID: "bad/id", Title: "Personal"}}, "", nil},
		{"personal account", transactionReadDirectory{account: PersonalAccount{ID: "acct-friend", Title: "Personal"}}, "acct-friend", nil},
	} {
		f.service.paid.Directory = c.directory
		var got string
		err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) (err error) {
			got, err = f.service.resolvePayerInTransaction(ctx, tx, cloudFriend)
			return err
		})
		if got != c.want || (c.wantErr == nil) != (err == nil) || !errors.Is(err, c.wantErr) {
			t.Fatalf("%s: payer=%q err=%v", c.name, got, err)
		}
	}
	// A payer that cannot be proved fails the member gate closed.
	f.service.paid.Directory = transactionReadDirectory{err: errInjected}
	err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := f.service.readCurrentProHolderInTransaction(ctx, tx, cloudFriend, f.now)
		return err
	})
	if !errors.Is(err, errInjected) {
		t.Fatalf("unproved payer: %v", err)
	}
}
