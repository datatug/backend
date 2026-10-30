// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestCloudProjectOwnerContact(t *testing.T) {
	project := func(keys ...string) *models4datatug.SharedLinkedProject {
		p := new(models4datatug.SharedLinkedProject)
		for _, key := range keys {
			at := time.Now()
			ref := contract4linkage.RelationshipEntityRef{SpaceID: "s1", ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: key}}
			_, _ = p.ApplyDirectedRelationshipAndID(at, "actor", "s1", contract4linkage.RelationshipItemRolesCommand{ItemRef: ref.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{string(models4datatug.ProjectRoleOwner)}}})
		}
		return p
	}
	if got := CloudProjectOwnerContact("s1", project()); got != "" {
		t.Fatalf("no owner = %q", got)
	}
	if got := CloudProjectOwnerContact("s1", project("c1")); got != "c1" {
		t.Fatalf("one owner = %q", got)
	}
	if got := CloudProjectOwnerContact("s1", project("c1", "c2")); got != "" {
		t.Fatalf("two owners = %q", got)
	}
	viewer := project()
	_, _ = viewer.ApplyDirectedRelationshipAndID(time.Now(), "actor", "s1", contract4linkage.RelationshipItemRolesCommand{ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: "v1"}, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{"viewer"}}})
	if got := CloudProjectOwnerContact("s1", viewer); got != "" {
		t.Fatalf("a viewer = %q", got)
	}
}

type releaseFaultDB struct {
	dal.DB
	getErr    map[string]error
	updateErr map[string]error
}

func (d releaseFaultDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, options ...dal.TransactionOption) error {
	return d.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(ctx, releaseFaultReadTx{ReadTransaction: tx, db: d})
	}, options...)
}

type releaseFaultReadTx struct {
	dal.ReadTransaction
	db releaseFaultDB
}

func (tx releaseFaultReadTx) Get(ctx context.Context, r record.Record) error {
	if err := tx.db.getErr[r.Key().Collection()]; err != nil {
		return err
	}
	return tx.ReadTransaction.Get(ctx, r)
}

func (d releaseFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, options ...dal.TransactionOption) error {
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, releaseFaultTx{ReadwriteTransaction: tx, db: d})
	}, options...)
}

type releaseFaultTx struct {
	dal.ReadwriteTransaction
	db releaseFaultDB
}

func (tx releaseFaultTx) Get(ctx context.Context, r record.Record) error {
	if err := tx.db.getErr[r.Key().Collection()]; err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx releaseFaultTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	if err := tx.db.updateErr[key.Collection()]; err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

func TestReleaseRevokedCloudInvites(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	ref := CloudProjectRef{SpaceID: "s1", ProjectID: "p1"}
	const mode, product, payer = "live", "datatug", "payer1"
	reservation := func(user string, age time.Duration) *models4datatug.CloudProjectQuotaReservation {
		return &models4datatug.CloudProjectQuotaReservation{UserID: user, ReservedAt: at.Add(-age)}
	}
	seed := func(t *testing.T, sharing models4datatug.CloudProjectSharing, allocated int64) dal.DB {
		t.Helper()
		db := sneatcoretesting.NewMemoryDB()
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		project.CloudProjectSharing = sharing
		project.RelatedIDs = []string{"-"}
		quotaRecord, quota := models4datatug.NewProtectedProjectQuotaRecord(mode, product, payer)
		quota.Version, quota.Mode, quota.Product, quota.PayerID, quota.BasisDigest = 1, mode, product, payer, "digest"
		quota.Allocated, quota.Revision = allocated, 5
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			if err := tx.Set(ctx, projectRecord); err != nil {
				return err
			}
			if allocated < 0 {
				return nil
			}
			return tx.Set(ctx, quotaRecord)
		}); err != nil {
			t.Fatal(err)
		}
		return db
	}
	read := func(t *testing.T, db dal.DB) (*models4datatug.SharedLinkedProject, *models4datatug.ProtectedProjectQuota) {
		t.Helper()
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		if err := db.Get(ctx, projectRecord); err != nil {
			t.Fatal(err)
		}
		quotaRecord, quota := models4datatug.NewProtectedProjectQuotaRecord(mode, product, payer)
		if err := db.Get(ctx, quotaRecord); err != nil && !record.IsNotFound(err) {
			t.Fatal(err)
		}
		return project, quota
	}
	abandoned := func() models4datatug.CloudProjectSharing {
		return models4datatug.CloudProjectSharing{
			Invites:           map[string]*models4datatug.CloudProjectInvite{"dead": {ContactID: "c"}, "live": {ContactID: "d"}},
			QuotaReservations: map[string]*models4datatug.CloudProjectQuotaReservation{"dead": reservation("u1", 0)},
			QuotaSlot:         &models4datatug.CloudProjectQuotaSlot{InviteID: "dead", UserID: "u1", ReservedAt: at},
		}
	}
	t.Run("returns the slot to the quota, once", func(t *testing.T) {
		db := seed(t, abandoned(), 3)
		out, err := ReleaseRevokedCloudInvites(ctx, db, ref, []string{"dead"}, mode, product, payer, at)
		if err != nil || out != (RevokedCloudInviteRelease{PendingRemoved: 1, ReservationsReleased: 1, QuotaReturned: 1}) {
			t.Fatalf("out = %+v, %v", out, err)
		}
		project, quota := read(t, db)
		if project.QuotaSlot != nil || project.QuotaReservations["dead"] != nil || project.Invites["dead"] != nil || project.Invites["live"] == nil || quota.Allocated != 2 || quota.Revision != 6 {
			t.Fatalf("project %+v, quota %+v", project.CloudProjectSharing, quota)
		}
		out, err = ReleaseRevokedCloudInvites(ctx, db, ref, []string{"dead"}, mode, product, payer, at)
		if _, quota = read(t, db); err != nil || out != (RevokedCloudInviteRelease{}) || quota.Allocated != 2 {
			t.Fatalf("again: %+v, %v, quota %+v", out, err, quota)
		}
	})
	t.Run("hands the slot to a live reservation, not to another revoked one", func(t *testing.T) {
		sharing := abandoned()
		sharing.QuotaReservations["adead"] = reservation("u2", 0)
		sharing.QuotaReservations["zlive"] = reservation("u3", 0)
		db := seed(t, sharing, 3)
		out, err := ReleaseRevokedCloudInvites(ctx, db, ref, []string{"dead", "adead"}, mode, product, payer, at)
		if err != nil || out.QuotaReturned != 0 || out.ReservationsReleased != 2 {
			t.Fatalf("out = %+v, %v", out, err)
		}
		project, quota := read(t, db)
		if project.QuotaSlot == nil || project.QuotaSlot.InviteID != "zlive" || project.QuotaSlot.UserID != "u3" || quota.Allocated != 3 {
			t.Fatalf("slot %+v, quota %+v", project.QuotaSlot, quota)
		}
	})
	t.Run("a consumed slot returns nothing", func(t *testing.T) {
		sharing := abandoned()
		sharing.Members = map[string]*models4datatug.CloudProjectMember{"m": {Basis: models4datatug.CloudJoinBasisOwnerQuota, UserID: "u9"}}
		db := seed(t, sharing, 3)
		out, err := ReleaseRevokedCloudInvites(ctx, db, ref, []string{"dead"}, mode, product, "", at)
		if err != nil || out.HeldInviteID != "" || out.QuotaReturned != 0 || out.ReservationsReleased != 1 {
			t.Fatalf("out = %+v, %v", out, err)
		}
		if project, quota := read(t, db); project.QuotaSlot != nil || quota.Allocated != 3 {
			t.Fatalf("slot %+v, quota %+v", project.QuotaSlot, quota)
		}
	})
	t.Run("an admission consumed the slot: no refund, slot cleared", func(t *testing.T) {
		db := seed(t, abandoned(), 3)
		admission, data := models4datatug.NewProjectAdmissionRecord(ref.SpaceID, ref.ProjectID)
		*data = models4datatug.ProjectAdmission{
			Version: 1, Mode: mode, Product: product, PayerID: payer, ActorID: "owner", SpaceID: ref.SpaceID, ProjectID: ref.ProjectID,
			CommandID: "cmd", RequestDigest: "digest", LimitsVersion: "limits", SubscriptionID: "sub", OwnerGeneration: 1, CreatedAt: at,
			ProfileVersion: "1", QuotaBasisDigest: "basis", QuotaRevision: 1, ProtectedProjectsLimit: 1, ProtectedUsersLimit: 1,
		}
		if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, admission) }); err != nil {
			t.Fatal(err)
		}
		out, err := ReleaseRevokedCloudInvites(ctx, db, ref, []string{"dead"}, mode, product, payer, at)
		if err != nil || out.QuotaReturned != 0 || out.ReservationsReleased != 1 || out.HeldInviteID != "" {
			t.Fatalf("out = %+v, %v", out, err)
		}
		if project, quota := read(t, db); project.QuotaSlot != nil || quota.Allocated != 3 || quota.Revision != 5 {
			t.Fatalf("slot %+v, quota %+v", project.QuotaSlot, quota)
		}
	})
	// 1.5 TTLs: expired, but it would look live if the TTL were doubled.
	expiredAge := defaultCloudReservationTTL * 3 / 2
	t.Run("an expired reservation sorting first does not inherit the slot; a live one does", func(t *testing.T) {
		sharing := abandoned()
		sharing.QuotaReservations["aexpired"] = reservation("u2", expiredAge)
		sharing.QuotaReservations["zlive"] = reservation("u3", defaultCloudReservationTTL/2)
		db := seed(t, sharing, 3)
		out, err := ReleaseRevokedCloudInvites(ctx, db, ref, []string{"dead"}, mode, product, payer, at)
		if err != nil || out.QuotaReturned != 0 {
			t.Fatalf("out = %+v, %v", out, err)
		}
		if project, quota := read(t, db); project.QuotaSlot == nil || project.QuotaSlot.InviteID != "zlive" || quota.Allocated != 3 {
			t.Fatalf("slot %+v, quota %+v", project.QuotaSlot, quota)
		}
	})
	t.Run("with only an expired reservation left the slot is cleared and refunded once", func(t *testing.T) {
		sharing := abandoned()
		sharing.QuotaReservations["aexpired"] = reservation("u2", expiredAge)
		db := seed(t, sharing, 3)
		for range 2 {
			if _, err := ReleaseRevokedCloudInvites(ctx, db, ref, []string{"dead"}, mode, product, payer, at); err != nil {
				t.Fatal(err)
			}
		}
		if project, quota := read(t, db); project.QuotaSlot != nil || quota.Allocated != 2 || quota.Revision != 6 {
			t.Fatalf("slot %+v, quota %+v", project.QuotaSlot, quota)
		}
	})
	t.Run("the preview names a slot apply would hold, and writes nothing", func(t *testing.T) {
		db := seed(t, abandoned(), 3)
		for _, tc := range []struct {
			name, payer string
			invites     []string
			want        string
		}{
			{"no payer", "", []string{"dead"}, "dead"},
			{"a payer", payer, []string{"dead"}, ""},
			{"another invite", "", []string{"other"}, ""},
		} {
			if held, err := PreviewHeldCloudInviteSlot(ctx, db, ref, tc.invites, tc.payer, at); err != nil || held != tc.want {
				t.Fatalf("%s: %q, %v", tc.name, held, err)
			}
		}
		if project, _ := read(t, db); project.QuotaSlot == nil || project.Invites["dead"] == nil {
			t.Fatal("the preview wrote")
		}
		noSlot := seed(t, models4datatug.CloudProjectSharing{}, 3)
		if held, err := PreviewHeldCloudInviteSlot(ctx, noSlot, ref, []string{"dead"}, "", at); err != nil || held != "" {
			t.Fatalf("no slot: %q, %v", held, err)
		}
		// Handing the slot on returns nothing, so nothing would be held.
		sharing := abandoned()
		sharing.QuotaReservations["zlive"] = reservation("u3", 0)
		if held, err := PreviewHeldCloudInviteSlot(ctx, seed(t, sharing, 3), ref, []string{"dead"}, "", at); err != nil || held != "" {
			t.Fatalf("handed on: %q, %v", held, err)
		}
		admission, _ := models4datatug.NewProjectAdmissionRecord(ref.SpaceID, ref.ProjectID)
		for _, collection := range []string{admission.Key().Collection(), "projects"} {
			faulty := releaseFaultDB{DB: db, getErr: map[string]error{collection: errors.New("boom")}}
			if _, err := PreviewHeldCloudInviteSlot(ctx, faulty, ref, []string{"dead"}, "", at); err == nil {
				t.Fatalf("%s fault: no error", collection)
			}
		}
	})
	t.Run("without a payer the slot and its reservation stay", func(t *testing.T) {
		db := seed(t, abandoned(), 3)
		out, err := ReleaseRevokedCloudInvites(ctx, db, ref, []string{"dead"}, mode, product, "", at)
		if err != nil || out != (RevokedCloudInviteRelease{PendingRemoved: 1, HeldInviteID: "dead"}) {
			t.Fatalf("out = %+v, %v", out, err)
		}
		if project, quota := read(t, db); project.QuotaSlot == nil || project.QuotaReservations["dead"] == nil || quota.Allocated != 3 {
			t.Fatalf("slot %+v, quota %+v", project.QuotaSlot, quota)
		}
	})
	for name, allocated := range map[string]int64{"no quota record": -1, "nothing allocated": 0} {
		t.Run(name+" clears the slot and writes no quota", func(t *testing.T) {
			db := seed(t, abandoned(), allocated)
			out, err := ReleaseRevokedCloudInvites(ctx, db, ref, []string{"dead"}, mode, product, payer, at)
			if err != nil || out.QuotaReturned != 0 || out.ReservationsReleased != 1 {
				t.Fatalf("out = %+v, %v", out, err)
			}
			if project, _ := read(t, db); project.QuotaSlot != nil {
				t.Fatalf("slot %+v", project.QuotaSlot)
			}
		})
	}
	t.Run("nothing held writes nothing", func(t *testing.T) {
		boom := errors.New("wrote")
		db := releaseFaultDB{DB: seed(t, models4datatug.CloudProjectSharing{}, 3), updateErr: map[string]error{"projects": boom}}
		if out, err := ReleaseRevokedCloudInvites(ctx, db, ref, []string{"dead"}, mode, product, payer, at); err != nil || out != (RevokedCloudInviteRelease{}) {
			t.Fatalf("out = %+v, %v", out, err)
		}
	})
	boom := errors.New("boom")
	admissionRecord, _ := models4datatug.NewProjectAdmissionRecord(ref.SpaceID, ref.ProjectID)
	quotaRecord, _ := models4datatug.NewProtectedProjectQuotaRecord(mode, product, payer)
	projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
	for name, tc := range map[string]struct{ get, update string }{
		"project read":   {get: projectRecord.Key().Collection()},
		"admission read": {get: admissionRecord.Key().Collection()},
		"quota read":     {get: quotaRecord.Key().Collection()},
		"quota write":    {update: quotaRecord.Key().Collection()},
		"project write":  {update: projectRecord.Key().Collection()},
	} {
		t.Run(name+" fault", func(t *testing.T) {
			db := releaseFaultDB{DB: seed(t, abandoned(), 3), getErr: map[string]error{}, updateErr: map[string]error{}}
			if tc.get != "" {
				db.getErr[tc.get] = boom
			}
			if tc.update != "" {
				db.updateErr[tc.update] = boom
			}
			if _, err := ReleaseRevokedCloudInvites(ctx, db, ref, []string{"dead"}, mode, product, payer, at); !errors.Is(err, boom) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
