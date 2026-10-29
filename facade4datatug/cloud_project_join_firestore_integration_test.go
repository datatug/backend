//go:build integration

// Copyright 2026 Sneat.co
package facade4datatug

import (
	"testing"
	"time"
)

// On Firestore, which refuses a nested transaction, a Pro joiner reads the
// project after join_project, and a brand-new Pro owner's Free friend is
// offered the join and joins on the owner's quota.
func TestCloudProjectJoinFirestoreMemberReadsAndUnseededOwnerQuota(t *testing.T) {
	t.Run("pro-joiner-reads", func(t *testing.T) {
		db, _, ctx, _ := paidFirestore(t)
		f := newCloudFixtureWith(t, db, transactionalCloudPlans{db: db})
		f.seedPro(cloudFriend, f.now.Add(24*time.Hour), nil)
		invite := f.invite(cloudOwner, "viewer")
		if _, err := f.join(cloudFriend, invite); err != nil {
			t.Fatalf("join: %v", err)
		}
		if _, err := f.service.ReadProjectConnectionCatalog(ctx, cloudFriend, cloudSpace, cloudProject); err != nil {
			t.Fatalf("connection_catalog: %v", err)
		}
		if _, err := f.service.ListSharedProjectQueries(ctx, cloudFriend, cloudSpace, cloudProject); err != nil {
			t.Fatalf("all_queries: %v", err)
		}
	})
	t.Run("pro-owner-without-quota-record", func(t *testing.T) {
		db, _, ctx, _ := paidFirestore(t)
		f := newCloudFixtureWith(t, db, transactionalCloudPlans{db: db})
		f.seedPro(cloudOwner, f.now.Add(24*time.Hour), nil)
		invite := f.invite(cloudOwner, "viewer")
		got, err := f.service.CloudProjectJoinEligibility(ctx, cloudFriend, CloudProjectJoinCommand{SpaceID: cloudSpace, ProjectID: cloudProject, InviteID: invite.InviteID, Pin: invite.Pin})
		if err != nil || !got.Allowed || got.Basis != "owner_quota" {
			t.Fatalf("join_eligibility = %+v, %v", got, err)
		}
		access, err := f.service.ReadCloudProjectAccess(ctx, cloudOwner, cloudSpace, cloudProject)
		if err != nil || len(access.Pending) != 1 || access.Pending[0].WouldJoin != "allowed" {
			t.Fatalf("project_access = %+v, %v", access, err)
		}
		if f.quota(cloudOwner) != nil {
			t.Fatal("a read-only path wrote the owner's quota")
		}
		if _, err := f.join(cloudFriend, invite); err != nil {
			t.Fatalf("join: %v", err)
		}
		if quota := f.quota(cloudOwner); quota == nil || quota.Allocated != 1 {
			t.Fatalf("owner quota after join = %+v", quota)
		}
		if _, err := f.service.ReadProjectConnectionCatalog(ctx, cloudFriend, cloudSpace, cloudProject); err != nil {
			t.Fatalf("owner-quota member connection_catalog: %v", err)
		}
	})
}
