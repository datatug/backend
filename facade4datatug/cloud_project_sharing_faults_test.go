// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
)

// shareFaultDB fails the (skip+1)-th transactional call of one kind and
// records whether it did.
type shareFaultDB struct {
	dal.DB
	kind      string // Get, Update, Insert
	skip      int
	seen      *int
	triggered *bool
}

func (db shareFaultDB) fail(kind string) bool {
	if kind != db.kind {
		return false
	}
	*db.seen++
	if *db.seen == db.skip+1 {
		*db.triggered = true
		return true
	}
	return false
}

func (db shareFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, shareFaultROTx{ReadTransaction: tx, db: db})
	}, options...)
}

func (db shareFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, shareFaultRWTx{ReadwriteTransaction: tx, db: db})
	}, options...)
}

type shareFaultROTx struct {
	dal.ReadTransaction
	db shareFaultDB
}

func (tx shareFaultROTx) Get(ctx context.Context, r record.Record) error {
	if tx.db.fail("Get") {
		return errInjected
	}
	return tx.ReadTransaction.Get(ctx, r)
}

type shareFaultRWTx struct {
	dal.ReadwriteTransaction
	db shareFaultDB
}

func (tx shareFaultRWTx) Get(ctx context.Context, r record.Record) error {
	if tx.db.fail("Get") {
		return errInjected
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx shareFaultRWTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	if tx.db.fail("Update") {
		return errInjected
	}
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}
func (tx shareFaultRWTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	if tx.db.fail("Insert") {
		return errInjected
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, options...)
}

// Every injected DAL failure fails the share-and-join command closed.
func TestCloudProjectSharingFailsClosedOnEveryDALFault(t *testing.T) {
	type scenario struct {
		name  string
		setup func(*cloudFixture) CloudProjectInviteResult
		run   func(*cloudFixture, CloudProjectInviteResult) error
	}
	free := func(f *cloudFixture) CloudProjectInviteResult { return CloudProjectInviteResult{} }
	invited := func(f *cloudFixture) CloudProjectInviteResult { return f.invite(cloudOwner, "contributor") }
	ownerQuota := func(f *cloudFixture) CloudProjectInviteResult {
		f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
		return f.invite(cloudOwner, "contributor")
	}
	ownerQuotaMissing := func(f *cloudFixture) CloudProjectInviteResult {
		f.seedPro(cloudOwner, f.now.Add(24*time.Hour), nil)
		return f.invite(cloudOwner, "contributor")
	}
	joinerPro := func(f *cloudFixture) CloudProjectInviteResult {
		f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
		return f.invite(cloudOwner, "contributor")
	}
	joinedOnQuota := func(f *cloudFixture) CloudProjectInviteResult {
		invite := ownerQuota(f)
		if _, err := f.join(cloudFriend, invite); err != nil {
			f.t.Fatal(err)
		}
		f.invite(cloudOwner, "viewer")
		return invite
	}
	joinedPro := func(f *cloudFixture) CloudProjectInviteResult {
		invite := joinerPro(f)
		if _, err := f.join(cloudFriend, invite); err != nil {
			f.t.Fatal(err)
		}
		return invite
	}
	join := func(f *cloudFixture, invite CloudProjectInviteResult) error {
		_, err := f.join(cloudFriend, invite)
		return err
	}
	eligibility := func(f *cloudFixture, invite CloudProjectInviteResult) error {
		_, err := f.service.CloudProjectJoinEligibility(context.Background(), cloudFriend, CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: invite.Pin})
		return err
	}
	access := func(f *cloudFixture, _ CloudProjectInviteResult) error {
		_, err := f.service.ReadCloudProjectAccess(context.Background(), cloudOwner, cloudSpace, cloudProject)
		return err
	}
	ai := func(user string) func(*cloudFixture, CloudProjectInviteResult) error {
		return func(f *cloudFixture, _ CloudProjectInviteResult) error {
			_, err := f.service.ReadSharedProjectAIEligibility(context.Background(), user, cloudSpace, cloudProject)
			return err
		}
	}
	save := func(f *cloudFixture, _ CloudProjectInviteResult) error {
		_, err := f.service.SaveSharedProjectQuery(context.Background(), cloudFriend, cloudSpace, sharedQuerySaveRequest(cloudProject, "save-1"))
		return err
	}
	scenarios := []scenario{
		{"invite", free, func(f *cloudFixture, _ CloudProjectInviteResult) error {
			_, err := f.service.CreateCloudProjectInvite(userCtx(cloudOwner), CloudProjectInviteCommand{SpaceID: cloudSpace, ProjectID: cloudProject, OperationID: "op-x"})
			return err
		}},
		{"eligibility free owner", invited, eligibility},
		{"eligibility owner quota", ownerQuota, eligibility},
		{"eligibility quota missing", ownerQuotaMissing, eligibility},
		{"eligibility joined", joinedPro, eligibility},
		{"join owner quota", ownerQuota, join},
		{"join quota missing", ownerQuotaMissing, join},
		{"join joiner pro", joinerPro, join},
		{"join replay", joinedOnQuota, join},
		{"access owner quota", joinedOnQuota, access},
		{"access quota missing", ownerQuotaMissing, access},
		{"ai owner", free, ai(cloudOwner)},
		{"ai pro member", joinedPro, ai(cloudFriend)},
		{"ai quota member", joinedOnQuota, ai(cloudFriend)},
		{"save quota member", joinedOnQuota, save},
		{"save pro member", joinedPro, save},
	}
	for _, s := range scenarios {
		for _, kind := range []string{"Get", "Update", "Insert"} {
			for skip := 0; ; skip++ {
				f := newCloudFixture(t)
				invite := s.setup(f)
				seen, triggered := 0, false
				raw := f.service.db
				f.service.db = shareFaultDB{DB: raw, kind: kind, skip: skip, seen: &seen, triggered: &triggered}
				err := s.run(f, invite)
				if !triggered {
					break
				}
				if err == nil {
					t.Errorf("%s: %s fault #%d was swallowed", s.name, kind, skip+1)
				}
				if skip > 60 {
					t.Fatal(fmt.Sprintf("%s: runaway %s faults", s.name, kind))
				}
			}
		}
	}
}
