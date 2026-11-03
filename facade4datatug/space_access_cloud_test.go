package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"strings"
	"testing"
	"time"
)

func TestNativeSpaceListOnlyPreservesIndependentCloudOwnerExecution(t *testing.T) {
	f := newCloudFixture(t)
	f.invite(cloudOwner, "viewer") // protected but no paid join/admission
	ctx := context.Background()
	ref := cloudProjectRef(cloudSpace, cloudProject)
	err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := dbo4userus.NewUserEntry(cloudOwner)
		u.Data.Status = dbmodels.StatusActive
		u.Data.Type = "person"
		u.Data.Title = "Native Owner"
		u.Data.CreatedAt = f.now
		u.Data.CreatedBy = cloudOwner
		u.Data.Created = dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "unit-test", RemoteAddr: "127.0.0.1"}}
		u.Data.Gender = "unknown"
		u.Data.AgeGroup = "unknown"
		u.Data.SpaceIDs = []string{cloudSpace}
		u.Data.Spaces = map[string]*dbo4userus.UserSpaceBrief{cloudSpace: {UserContactID: "owner-contact"}}
		u.Data.Spaces[cloudSpace].Type = "personal"
		u.Data.Spaces[cloudSpace].Roles = []string{"owner", "member"}
		u.Data.Spaces[cloudSpace].Title = "Native Project"
		if err := tx.Set(ctx, u.Record); err != nil {
			return err
		}
		if err := tx.Update(ctx, cloudTestSpaceKey(cloudSpace), []update.Update{update.ByFieldName("status", dbmodels.StatusActive)}); err != nil {
			return err
		}
		r, _ := m.NewSharedLinkedProjectRecord(cloudSpace, cloudProject)
		if err := tx.Update(ctx, r.Key(), []update.Update{update.ByFieldName("linkageRevision", int64(1)), update.ByFieldName("access", m.AccessProtected)}); err != nil {
			return err
		}
		sr, state := spaceAccessStateRecord(ref)
		state.Policy = m.SpaceAccessPolicyVersion
		state.Revision = 1
		state.Slots = map[string]spaceGrantSlot{"list_only": {Generation: 1, Revoked: true}}
		return tx.Set(ctx, sr)
	})
	if err != nil {
		t.Fatal(err)
	}
	op := m.SpaceAccessOperation{ActorID: cloudOwner, ProjectRef: m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: cloudSpace, ProjectID: cloudProject}, SourceID: "native-test-source", OperationID: "list_only_owner", RequestDigest: strings.Repeat("a", 64), RequiresWrite: true}
	ticket, err := f.service.IssueSpaceAccessDispatchTicket(ctx, op)
	if err != nil {
		t.Fatal("role-free association imposed new funding on independent owner", err)
	}
	if !ticket.Fenced {
		t.Fatal("managed content escaped final dispatch fence")
	}
	if err = f.service.ConsumeSpaceAccessDispatchTicket(ctx, op, ticket); err != nil {
		t.Fatal(err)
	}
	if project := f.project(cloudSpace, cloudProject); project.ProjectLifecycleEpoch != "" {
		t.Fatalf("list-only association minted a project epoch: %q", project.ProjectLifecycleEpoch)
	}
	if f.ownerAdmission() != nil {
		t.Fatal("list-only association created a paid/grant admission")
	}
}

func TestNativeSpaceFreshCloudFundingReservesOriginalOwnerAtomically(t *testing.T) {
	f := newCloudFixture(t)
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), count(0))
	ctx := context.Background()
	ref := cloudProjectRef(cloudSpace, cloudProject)
	r, p := m.NewSharedLinkedProjectRecord(cloudSpace, cloudProject)
	if err := f.db.Get(ctx, r); err != nil {
		t.Fatal(err)
	}
	p.Access = m.AccessProtected
	if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	reserve := func(fail bool) error {
		return f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			if err := tx.Get(ctx, r); err != nil {
				return err
			}
			funding, err := f.service.spaceAccessFunding(ctx, tx, ref, p)
			if err != nil {
				return err
			}
			if funding.Kind != "pro" || funding.ContactLimit != 5 {
				return fmt.Errorf("invalid current original-owner funding %+v", funding)
			}
			if err = applyPendingSpaceFunding(ctx, tx, ref, funding); err != nil {
				return err
			}
			if fail {
				return errors.New("injected graph write failure")
			}
			return nil
		})
	}
	if err := reserve(true); err == nil {
		t.Fatal("injected failure ignored")
	}
	if f.ownerAdmission() != nil || f.quota(cloudOwner).Allocated != 0 {
		t.Fatal("failed command left funding allocation")
	}
	if err := reserve(false); err != nil {
		t.Fatal(err)
	}
	admission := f.ownerAdmission()
	if admission == nil || admission.ActorID != cloudOwner || admission.PayerID != "acct-"+cloudOwner || f.quota(cloudOwner).Allocated != 1 {
		t.Fatalf("funding %+v quota %+v", admission, f.quota(cloudOwner))
	}
	if err := reserve(false); err != nil {
		t.Fatal("existing immutable funding rejected", err)
	}
	if f.quota(cloudOwner).Allocated != 1 {
		t.Fatal("funding replay allocated twice")
	}
}
