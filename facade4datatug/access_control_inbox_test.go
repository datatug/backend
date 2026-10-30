package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
)

type accessInboxDB struct {
	dal.DB
	onQuery          func(context.Context) error
	afterTransaction func()
}

func (d accessInboxDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	err := d.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, accessInboxTx{ReadTransaction: tx, onQuery: d.onQuery})
	}, options...)
	if d.afterTransaction != nil {
		d.afterTransaction()
	}
	return err
}

type accessInboxTx struct {
	dal.ReadTransaction
	onQuery func(context.Context) error
}

func (tx accessInboxTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if tx.onQuery != nil {
		if err := tx.onQuery(ctx); err != nil {
			return nil, err
		}
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

func TestAccessControlPrivilegedInboxUsesOriginalProofThroughIOAndRelease(t *testing.T) {
	for _, phase := range []string{"query", "release"} {
		t.Run(phase, func(t *testing.T) {
			f := newAccessUnitFixture(t)
			f.protect(t, 0)
			f.request(t, "")
			originalExpiry := f.at.Add(time.Second)
			f.owner.Decision.ValidUntil = originalExpiry
			expire := func() {
				f.at = originalExpiry
				// Caller mutation must never renew the proof already in flight.
				f.owner.Decision.ValidUntil = originalExpiry.Add(time.Minute)
			}
			queries := 0
			db := accessInboxDB{DB: f.db, onQuery: func(context.Context) error {
				queries++
				if phase == "query" {
					expire()
				}
				return nil
			}}
			if phase == "release" {
				db.afterTransaction = expire
			}
			f.service.options.Project.db = db
			list, err := f.service.ListAccessRequests(context.Background(), f.owner, f.scope)
			if !errors.Is(err, ErrAccessControlDenied) || queries != 1 || len(list.Grants) != 0 || !list.ServerTime.IsZero() {
				t.Fatalf("privileged %s result escaped original proof: grants=%d time=%v queries=%d err=%v", phase, len(list.Grants), list.ServerTime, queries, err)
			}
		})
	}
}

func TestAccessControlPrivilegedInboxQueryHasOriginalProofDeadline(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	f.request(t, "")
	now := time.Now().UTC()
	f.service.options.Project.now = time.Now
	f.owner.ValidUntil = now.Add(time.Hour)
	proofExpiry := now.Add(250 * time.Millisecond)
	f.owner.Decision = &AccessDecisionProof{AuthTime: now, ValidUntil: proofExpiry, BindingID: "independent-pin", BindingRevision: 1}
	parent, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	queryDeadlineBound := false
	f.service.options.Project.db = accessInboxDB{DB: f.db, onQuery: func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		queryDeadlineBound = ok && !deadline.After(proofExpiry.Add(2*time.Millisecond))
		if !queryDeadlineBound {
			return errors.New("query deadline exceeds original proof")
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	list, err := f.service.ListAccessRequests(parent, f.owner, f.scope)
	if !queryDeadlineBound || !errors.Is(err, context.DeadlineExceeded) || len(list.Grants) != 0 {
		t.Fatalf("unbounded inbox I/O: deadlineBound=%v grants=%d err=%v", queryDeadlineBound, len(list.Grants), err)
	}
}

func TestAccessControlOwnOnlyInboxDoesNotRequireDecisionProof(t *testing.T) {
	for _, family := range []AccessCredentialFamily{AccessCredentialProductDelegation, AccessCredentialFirebase} {
		f := newAccessUnitFixture(t)
		f.protect(t, 0)
		f.request(t, "")
		if _, err := f.service.RequestAccess(context.Background(), f.owner, f.requestCommand()); err != nil {
			t.Fatal(err)
		}
		actor := f.sam
		if family == AccessCredentialFirebase {
			actor = f.owner
			actor.Decision = snapshotAccessActor(actor).Decision
			actor.Decision.ValidUntil = f.at
		}
		f.service.options.Project.db = accessInboxDB{DB: f.db, onQuery: func(context.Context) error { f.at = f.at.Add(10 * time.Second); return nil }}
		list, err := f.service.ListAccessRequests(context.Background(), actor, f.scope)
		if err != nil || len(list.Grants) != 1 || list.Grants[0].Grant.Subject != actor.Subject || list.Grants[0].CanApprove {
			t.Fatalf("own-only %s inbox changed: %+v %v", family, list, err)
		}
	}
}
