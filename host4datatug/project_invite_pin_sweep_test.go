// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/contactus/backend/dbo4contactus"
	"github.com/sneat-co/sneat-core-modules/invitus/dbo4invitus"
	"github.com/sneat-co/sneat-core-modules/invitus/facade4invitus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dal4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

// gateFixture is a real cloud project with a friend ready to sign in.
type gateFixture struct {
	db                  dal.DB
	sharing             *facade4datatug.SharedProjectService
	ref                 facade4datatug.CloudProjectRef
	ownerCtx, friendCtx facade.ContextWithUser
}

const gateFixtureFriend = "gate_friend"

func newGateFixture(t *testing.T) gateFixture {
	t.Helper()
	db, _ := projectContactFixture(t)
	client := dbmodels.RemoteClientInfo{HostOrApp: "datatug.app", RemoteAddr: "127.0.0.1"}
	userContext := func(user string) facade.ContextWithUser {
		return facade.NewContextWithUserID(context.WithValue(facade.WithSneatDB(context.Background(), db), remoteClientKey{}, client), user)
	}
	f := gateFixture{db: db, ownerCtx: userContext(projectActorTestID), friendCtx: userContext(gateFixtureFriend)}
	var err error
	if f.ref, err = cloudProjectService(t, db).CreateCloudProject(f.ownerCtx, facade4datatug.CloudProjectCreateCommand{ActorID: projectActorTestID, CommandID: "gate-project", Title: "Gate"}); err != nil {
		t.Fatal(err)
	}
	f.sharing = rootsSharingService(t, db, db, time.Now().UTC())
	seedSignedInUser(t, db, gateFixtureFriend, client)
	return f
}

func (f gateFixture) space(t *testing.T) dbo4spaceus.SpaceEntry {
	t.Helper()
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(f.ref.SpaceID))
	if err := f.db.Get(context.Background(), space.Record); err != nil {
		t.Fatal(err)
	}
	return space
}

// ungate makes the Space what one created before the stamp shipped looks like.
func (f gateFixture) ungate(t *testing.T) {
	t.Helper()
	key := f.space(t).Key
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, key, []update.Update{update.ByFieldName("inviteGate", "")})
	}); err != nil {
		t.Fatal(err)
	}
	if f.space(t).Data.InviteGate != "" {
		t.Fatal("the Space is still gated")
	}
}

// oldInvite mints what create_invite minted in an ungated Space: a short-PIN
// invite with no gate and a pending record on the project.
func (f gateFixture) oldInvite(t *testing.T, operation string) facade4datatug.CloudProjectInviteResult {
	t.Helper()
	f.ungate(t)
	real := ensureProjectGate
	ensureProjectGate = func(context.Context, dal.DB, string, string) error { return nil }
	defer func() { ensureProjectGate = real }()
	invite, err := f.sharing.CreateCloudProjectInvite(f.ownerCtx, facade4datatug.CloudProjectInviteCommand{SpaceID: f.ref.SpaceID, ProjectID: f.ref.ProjectID, OperationID: operation, Role: "viewer"})
	if err != nil {
		t.Fatal(err)
	}
	if len(invite.Pin) >= projectInviteMinPinDigits {
		t.Fatalf("old invite pin has %d digits", len(invite.Pin))
	}
	return invite
}

func (f gateFixture) invite(t *testing.T, id string) *dbo4invitus.InviteDbo {
	t.Helper()
	entry, err := facade4invitus.GetPersonalInviteByID(context.Background(), f.db, id)
	if err != nil {
		t.Fatal(err)
	}
	return entry.Data
}

func (f gateFixture) pendingRecords(t *testing.T) map[string]*models4datatug.CloudProjectInvite {
	t.Helper()
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(f.ref.SpaceID, f.ref.ProjectID)
	if err := f.db.Get(context.Background(), projectRecord); err != nil {
		t.Fatal(err)
	}
	return project.Invites
}

func (f gateFixture) genericAccept(inviteID, pin string) error {
	_, err := facade4invitus.ClaimPersonalInvite(f.friendCtx, facade4invitus.ClaimPersonalInviteRequest{
		SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(f.ref.SpaceID)},
		ClaimInviteRequest: facade4invitus.ClaimInviteRequest{
			InviteRequest: facade4invitus.InviteRequest{InviteID: inviteID, Pin: pin},
			Operation:     facade4invitus.InviteClaimOperationAccept,
		},
	})
	return err
}

// create_invite gates an older Space on the spot: the new invite has the gate
// and a long PIN, the public accept refuses it, join_project admits through it,
// and the older invite stops being claimable through the public route too.
func TestCreateInviteGatesAnOlderProjectSpace(t *testing.T) {
	f := newGateFixture(t)
	f.ungate(t)
	old := f.oldInvite(t, "old-operation")
	if f.invite(t, old.InviteID).Gate != "" {
		t.Fatal("the old invite should have no gate")
	}
	fresh, err := f.sharing.CreateCloudProjectInvite(f.ownerCtx, facade4datatug.CloudProjectInviteCommand{SpaceID: f.ref.SpaceID, ProjectID: f.ref.ProjectID, OperationID: "new-operation", Role: "contributor"})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.space(t).Data.InviteGate; got != ProjectJoinInviteGate {
		t.Fatalf("Space gate = %q", got)
	}
	if got := f.invite(t, fresh.InviteID); got.Gate != ProjectJoinInviteGate || len(got.Pin) != projectInviteMinPinDigits {
		t.Fatalf("new invite gate = %q, pin digits = %d", got.Gate, len(got.Pin))
	}
	for name, invite := range map[string]facade4datatug.CloudProjectInviteResult{"new": fresh, "old": old} {
		if err := f.genericAccept(invite.InviteID, invite.Pin); !errors.Is(err, facade4invitus.ErrInviteGated) {
			t.Fatalf("public accept of the %s invite: %v", name, err)
		}
	}
	if _, err := f.sharing.JoinCloudProject(f.friendCtx, facade4datatug.CloudProjectJoinCommand{SpaceID: f.ref.SpaceID, ProjectID: f.ref.ProjectID, InviteID: fresh.InviteID, Pin: fresh.Pin}); err != nil {
		t.Fatalf("join_project: %v", err)
	}
	if !f.space(t).Data.HasUserID(gateFixtureFriend) {
		t.Fatal("join_project did not admit the friend")
	}
}

func TestGateProjectSpace(t *testing.T) {
	ctx := context.Background()
	t.Run("a gated Space writes nothing", func(t *testing.T) {
		f := newGateFixture(t)
		if err := gateProjectSpace(ctx, sweepFaultDB{DB: f.db, updateErr: errors.New("wrote")}, f.ref.SpaceID, f.ref.ProjectID); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a project not created for its Space leaves the Space ungated", func(t *testing.T) {
		f := newGateFixture(t)
		f.ungate(t)
		projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord(f.ref.SpaceID, f.ref.ProjectID)
		if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Update(ctx, projectRecord.Key(), []update.Update{update.ByFieldName("dedicatedSpace", false)})
		}); err != nil {
			t.Fatal(err)
		}
		if err := gateProjectSpace(ctx, f.db, f.ref.SpaceID, f.ref.ProjectID); err != nil {
			t.Fatal(err)
		}
		if f.space(t).Data.InviteGate != "" {
			t.Fatal("stamped a Space the project does not own")
		}
	})
	t.Run("another product's gate is refused", func(t *testing.T) {
		f := newGateFixture(t)
		key := f.space(t).Key
		if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Update(ctx, key, []update.Update{update.ByFieldName("inviteGate", "other.flow")})
		}); err != nil {
			t.Fatal(err)
		}
		if err := gateProjectSpace(ctx, f.db, f.ref.SpaceID, f.ref.ProjectID); !errors.Is(err, facade4datatug.ErrSharedProjectConflict) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a missing project or Space is a fault", func(t *testing.T) {
		f := newGateFixture(t)
		if err := gateProjectSpace(ctx, f.db, f.ref.SpaceID, "no-such-project"); !record.IsNotFound(err) {
			t.Fatalf("project: %v", err)
		}
		key := f.space(t).Key
		if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, key) }); err != nil {
			t.Fatal(err)
		}
		if err := gateProjectSpace(ctx, f.db, f.ref.SpaceID, f.ref.ProjectID); !record.IsNotFound(err) {
			t.Fatalf("space: %v", err)
		}
	})
	t.Run("create_invite stops on a failed stamp", func(t *testing.T) {
		boom := errors.New("boom")
		swapInviteFacades(t)
		ensureProjectGate = func(context.Context, dal.DB, string, string) error { return boom }
		_, err := ProjectInvites(nil).CreateMemberInvite(facade.NewContextWithUserID(ctx, "owner"), facade4datatug.CloudProjectInviteRequest{SpaceID: "s1", ProjectID: "p1", ContactID: "c1"})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
}

// sweepFaultDB injects store faults; with txErr or updateErr it also proves a path
// never writes.
type sweepFaultDB struct {
	dal.DB
	txErr, updateErr, queryErr error
	getErr                     map[string]error
	reader                     dal.RecordsReader
}

func (d sweepFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, options ...dal.TransactionOption) error {
	if d.txErr != nil {
		return d.txErr
	}
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, sweepFaultTx{ReadwriteTransaction: tx, db: d})
	}, options...)
}

func (d sweepFaultDB) Get(ctx context.Context, r record.Record) error {
	if err := d.getErr[r.Key().Collection()]; err != nil {
		return err
	}
	return d.DB.Get(ctx, r)
}

func (d sweepFaultDB) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if q.String() != "" && strings.Contains(q.String(), "invites") {
		if d.queryErr != nil {
			return nil, d.queryErr
		}
		if d.reader != nil {
			return d.reader, nil
		}
	}
	return d.DB.ExecuteQueryToRecordsReader(ctx, q)
}

type sweepFaultTx struct {
	dal.ReadwriteTransaction
	db sweepFaultDB
}

func (tx sweepFaultTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	if tx.db.updateErr != nil {
		return tx.db.updateErr
	}
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

type failingInvitesReader struct {
	dal.RecordsReader
	err error
}

func (r failingInvitesReader) Next() (record.Record, error) { return nil, r.err }
func (failingInvitesReader) Close() error                   { return nil }

// setInviteField changes one stored invite field.
func (f gateFixture) setInviteField(t *testing.T, inviteID, field string, value any) {
	t.Helper()
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, facade4invitus.NewInviteKey(inviteID), []update.Update{update.ByFieldName(field, value)})
	}); err != nil {
		t.Fatal(err)
	}
}

// A dry run reports what apply would do and writes nothing, not even for an
// invite already revoked, and it never prints a PIN. A short-PIN invite that is
// no longer pending is not listed.
func TestSweepDryRunOnlyReports(t *testing.T) {
	f := newGateFixture(t)
	old := f.oldInvite(t, "dry-run")
	revoked := f.oldInvite(t, "already-revoked")
	accepted := f.oldInvite(t, "accepted")
	f.setInviteField(t, revoked.InviteID, "status", dbo4invitus.InviteStatusRevoked)
	f.setInviteField(t, accepted.InviteID, "status", dbo4invitus.InviteStatusAccepted)
	f.reserve(t, old.InviteID, false)
	sweep, err := SweepProjectInvitePins(context.Background(), sweepFaultDB{DB: f.db, txErr: errors.New("a dry run wrote")}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := ProjectInvitePinSweepInvite{SpaceID: f.ref.SpaceID, InviteID: old.InviteID, Status: "pending", PinDigits: len(old.Pin), Outcome: InvitePinSweepWouldRevoke}
	if sweep.Applied || sweep.ProjectSpaces != 1 || !slices.Equal(sweep.UngatedSpaces, []string{f.ref.SpaceID}) || !slices.Equal(sweep.Invites, []ProjectInvitePinSweepInvite{want}) {
		t.Fatalf("sweep = %+v", sweep)
	}
	if sweep.PendingRecordsToRemove != 2 || sweep.ReservationsToRelease != 1 || sweep.PendingRecordsRemoved != 0 || sweep.ReservationsReleased != 0 {
		t.Fatalf("counts = %+v", sweep)
	}
	encoded, err := json.Marshal(sweep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"pin"`) || strings.Contains(string(encoded), old.Pin+`"`) {
		t.Fatalf("the report carries a PIN: %s", encoded)
	}
	pending := f.pendingRecords(t)
	if f.invite(t, old.InviteID).Status != dbo4invitus.InviteStatusPending || f.space(t).Data.InviteGate != "" || pending[old.InviteID] == nil || pending[revoked.InviteID] == nil {
		t.Fatal("the dry run changed something")
	}
}

// reserve seeds what a join that stopped after its reservation leaves: the
// reservation and, with slot, the project slot held on the owner's quota.
func (f gateFixture) reserve(t *testing.T, inviteID string, slot bool) {
	t.Helper()
	at := time.Now().UTC()
	updates := []update.Update{update.ByFieldPath([]string{"quotaReservations", inviteID}, &models4datatug.CloudProjectQuotaReservation{UserID: gateFixtureFriend, ReservedAt: at})}
	if slot {
		updates = append(updates, update.ByFieldPath([]string{"quotaSlot"}, &models4datatug.CloudProjectQuotaSlot{InviteID: inviteID, UserID: gateFixtureFriend, ReservedAt: at}))
	}
	projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord(f.ref.SpaceID, f.ref.ProjectID)
	if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, projectRecord.Key(), updates)
	}); err != nil {
		t.Fatal(err)
	}
}

// An invite another product gates is reported and left alone, whether the
// invite or its Space carries the gate. Revoked ones keep their records too.
func TestSweepLeavesAnotherProductsInvites(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, f gateFixture, inviteID string, gated bool) {
		t.Helper()
		sweep, err := SweepProjectInvitePins(ctx, f.db, true)
		if err != nil || len(sweep.Invites) != 1 || sweep.Invites[0].Outcome != InvitePinSweepForeignGate || sweep.Invites[0].Gated != gated || sweep.PendingRecordsRemoved != 0 {
			t.Fatalf("sweep = %+v, %v", sweep, err)
		}
		if f.invite(t, inviteID).Status != dbo4invitus.InviteStatusPending || f.pendingRecords(t)[inviteID] == nil {
			t.Fatal("the sweep touched another product's invite")
		}
	}
	t.Run("the invite's gate", func(t *testing.T) {
		f := newGateFixture(t)
		old := f.oldInvite(t, "foreign-invite")
		f.setInviteField(t, old.InviteID, "gate", "other.flow")
		check(t, f, old.InviteID, true)
	})
	t.Run("the Space's gate", func(t *testing.T) {
		f := newGateFixture(t)
		old := f.oldInvite(t, "foreign-space")
		key := f.space(t).Key
		if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Update(ctx, key, []update.Update{update.ByFieldName("inviteGate", "other.flow")})
		}); err != nil {
			t.Fatal(err)
		}
		check(t, f, old.InviteID, false)
		if f.space(t).Data.InviteGate != "other.flow" {
			t.Fatal("the sweep replaced another product's gate")
		}
	})
	t.Run("a revoked one", func(t *testing.T) {
		f := newGateFixture(t)
		old := f.oldInvite(t, "foreign-revoked")
		f.setInviteField(t, old.InviteID, "gate", "other.flow")
		f.setInviteField(t, old.InviteID, "status", dbo4invitus.InviteStatusRevoked)
		sweep, err := SweepProjectInvitePins(ctx, f.db, true)
		if err != nil || sweep.PendingRecordsRemoved != 0 || f.pendingRecords(t)[old.InviteID] == nil {
			t.Fatalf("sweep = %+v, %v", sweep, err)
		}
	})
}

// A reservation abandoned on the revoked invite goes with it, and the owner's
// quota gets its slot back.
func TestSweepReleasesAnAbandonedReservation(t *testing.T) {
	ctx := context.Background()
	realPayer := resolveQuotaPayer
	t.Cleanup(func() { resolveQuotaPayer = realPayer })
	const payer = "acct_gate_owner"
	seedQuota := func(t *testing.T, f gateFixture) *models4datatug.ProtectedProjectQuota {
		t.Helper()
		quotaRecord, quota := models4datatug.NewProtectedProjectQuotaRecord(projectQuotaMode, projectQuotaProduct, payer)
		quota.Version, quota.Mode, quota.Product, quota.PayerID, quota.BasisDigest = 1, projectQuotaMode, projectQuotaProduct, payer, "digest"
		quota.Allocated, quota.Revision = 1, 1
		if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, quotaRecord) }); err != nil {
			t.Fatal(err)
		}
		return quota
	}
	t.Run("the slot goes back to the owner's quota", func(t *testing.T) {
		f := newGateFixture(t)
		old := f.oldInvite(t, "reserved")
		f.reserve(t, old.InviteID, true)
		seedQuota(t, f)
		var gotContact string
		resolveQuotaPayer = func(_ context.Context, _ dal.DB, _, contactID string) (string, error) {
			gotContact = contactID
			return payer, nil
		}
		sweep, err := SweepProjectInvitePins(ctx, f.db, true)
		if err != nil || sweep.ReservationsReleased != 1 || sweep.QuotaReturned != 1 || sweep.PendingRecordsRemoved != 1 {
			t.Fatalf("sweep = %+v, %v", sweep, err)
		}
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(f.ref.SpaceID, f.ref.ProjectID)
		quotaRecord, quota := models4datatug.NewProtectedProjectQuotaRecord(projectQuotaMode, projectQuotaProduct, payer)
		if err := f.db.Get(ctx, projectRecord); err != nil {
			t.Fatal(err)
		}
		if err := f.db.Get(ctx, quotaRecord); err != nil {
			t.Fatal(err)
		}
		if gotContact == "" || project.QuotaSlot != nil || project.QuotaReservations[old.InviteID] != nil || quota.Allocated != 0 || quota.Revision != 2 {
			t.Fatalf("contact %q, slot %+v, reservations %+v, quota %+v", gotContact, project.QuotaSlot, project.QuotaReservations, quota)
		}
		rerun, err := SweepProjectInvitePins(ctx, f.db, true)
		if err != nil || rerun.QuotaReturned != 0 || rerun.ReservationsReleased != 0 {
			t.Fatalf("rerun = %+v, %v", rerun, err)
		}
	})
	t.Run("without the owner's account the slot is reported, not lost", func(t *testing.T) {
		f := newGateFixture(t)
		old := f.oldInvite(t, "held")
		f.reserve(t, old.InviteID, true)
		resolveQuotaPayer = func(context.Context, dal.DB, string, string) (string, error) { return "", nil }
		// The dry run predicts what apply does, so remaining matches.
		dry, err := SweepProjectInvitePins(ctx, sweepFaultDB{DB: f.db, txErr: errors.New("a dry run wrote")}, false)
		if err != nil || len(dry.Invites) != 2 || dry.Invites[0].Outcome != InvitePinSweepWouldRevoke || dry.Invites[1].Outcome != InvitePinSweepQuotaSlotHeld || dry.Invites[1].InviteID != old.InviteID || dry.ReservationsToRelease != 0 || dry.PendingRecordsToRemove != 1 {
			t.Fatalf("dry run = %+v, %v", dry, err)
		}
		sweep, err := SweepProjectInvitePins(ctx, f.db, true)
		if err != nil || len(sweep.Invites) != 2 || sweep.Invites[1].Outcome != InvitePinSweepQuotaSlotHeld || sweep.Invites[1].InviteID != old.InviteID || sweep.ReservationsReleased != 0 {
			t.Fatalf("sweep = %+v, %v", sweep, err)
		}
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(f.ref.SpaceID, f.ref.ProjectID)
		if err := f.db.Get(ctx, projectRecord); err != nil {
			t.Fatal(err)
		}
		if project.QuotaSlot == nil || project.QuotaReservations[old.InviteID] == nil {
			t.Fatal("the held slot was cleared")
		}
	})
	t.Run("a payer fault stops the sweep", func(t *testing.T) {
		boom := errors.New("boom")
		f := newGateFixture(t)
		old := f.oldInvite(t, "payer-fault")
		f.reserve(t, old.InviteID, true)
		resolveQuotaPayer = func(context.Context, dal.DB, string, string) (string, error) { return "", boom }
		if _, err := SweepProjectInvitePins(ctx, f.db, true); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a release fault stops the sweep", func(t *testing.T) {
		boom := errors.New("boom")
		realRelease := releaseRevokedInvites
		t.Cleanup(func() { releaseRevokedInvites = realRelease })
		releaseRevokedInvites = func(context.Context, dal.DB, facade4datatug.CloudProjectRef, []string, string, string, string, time.Time) (facade4datatug.RevokedCloudInviteRelease, error) {
			return facade4datatug.RevokedCloudInviteRelease{}, boom
		}
		f := newGateFixture(t)
		f.oldInvite(t, "release-fault")
		if _, err := SweepProjectInvitePins(ctx, f.db, true); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("with the owner's account the dry run predicts no held slot", func(t *testing.T) {
		f := newGateFixture(t)
		old := f.oldInvite(t, "not-held")
		f.reserve(t, old.InviteID, true)
		resolveQuotaPayer = func(context.Context, dal.DB, string, string) (string, error) { return payer, nil }
		dry, err := SweepProjectInvitePins(ctx, f.db, false)
		if err != nil || len(dry.Invites) != 1 || dry.ReservationsToRelease != 1 {
			t.Fatalf("dry run = %+v, %v", dry, err)
		}
	})
	t.Run("a preview fault stops the dry run", func(t *testing.T) {
		boom := errors.New("boom")
		realPreview := previewHeldSlot
		t.Cleanup(func() { previewHeldSlot = realPreview })
		previewHeldSlot = func(context.Context, dal.DB, facade4datatug.CloudProjectRef, []string, string, time.Time) (string, error) {
			return "", boom
		}
		f := newGateFixture(t)
		f.oldInvite(t, "preview-fault")
		if _, err := SweepProjectInvitePins(ctx, f.db, false); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("the project read faults", func(t *testing.T) {
		boom := errors.New("boom")
		f := newGateFixture(t)
		f.oldInvite(t, "project-fault")
		db := sweepFaultDB{DB: f.db, getErr: map[string]error{"projects": boom}}
		if _, err := SweepProjectInvitePins(ctx, db, false); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestPersonalQuotaPayer(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	realGet := getInviteContact
	t.Cleanup(func() { getInviteContact = realGet })
	f := newGateFixture(t)
	const ownerContact = projectContactTestID
	if payer, err := personalQuotaPayer(ctx, f.db, f.ref.SpaceID, ""); err != nil || payer != "" {
		t.Fatalf("no contact: %q, %v", payer, err)
	}
	if payer, err := personalQuotaPayer(ctx, f.db, f.ref.SpaceID, "nosuchcontact"); err != nil || payer != "" {
		t.Fatalf("missing contact: %q, %v", payer, err)
	}
	getInviteContact = func(context.Context, dal.ReadSession, coretypes.SpaceID, string) (dal4contactus.ContactEntry, error) {
		return dal4contactus.ContactEntry{}, boom
	}
	if _, err := personalQuotaPayer(ctx, f.db, f.ref.SpaceID, "any"); !errors.Is(err, boom) {
		t.Fatalf("contact fault: %v", err)
	}
	getInviteContact = func(_ context.Context, _ dal.ReadSession, space coretypes.SpaceID, id string) (dal4contactus.ContactEntry, error) {
		contact := new(dbo4contactus.ContactDbo)
		contact.UserID = projectActorTestID
		return dal4contactus.NewContactEntryWithData(space, id, contact), nil
	}
	if payer, err := personalQuotaPayer(ctx, f.db, f.ref.SpaceID, ownerContact); err != nil || payer != "" {
		t.Fatalf("no personal account: %q, %v", payer, err)
	}
	account, err := PersonalDirectory(f.db).PersonalAccount(f.ownerCtx, projectActorTestID)
	if err != nil {
		t.Fatal(err)
	}
	if payer, err := personalQuotaPayer(ctx, f.db, f.ref.SpaceID, ownerContact); err != nil || payer != account.ID {
		t.Fatalf("resolved: %q, %v, want %q", payer, err, account.ID)
	}
	realRead := readQuotaPayerAccount
	t.Cleanup(func() { readQuotaPayerAccount = realRead })
	readQuotaPayerAccount = func(context.Context, dal.ReadTransaction, string) (facade4datatug.PersonalAccount, error) {
		return facade4datatug.PersonalAccount{}, boom
	}
	if _, err := personalQuotaPayer(ctx, f.db, f.ref.SpaceID, ownerContact); !errors.Is(err, boom) {
		t.Fatalf("storage fault: %v", err)
	}
}

// Apply revokes only the short-PIN invite through the real invitus revoke: the
// long-PIN invite stays claimable, the old link is dead everywhere, the rerun
// finds nothing, and replaying the old operation mints a working invite.
func TestSweepApplyRevokesOnlyShortPinInvites(t *testing.T) {
	f := newGateFixture(t)
	f.ungate(t)
	old := f.oldInvite(t, "old-operation")
	ctx := context.Background()
	dryRun, err := SweepProjectInvitePins(ctx, f.db, false)
	if err != nil || len(dryRun.Invites) != 1 {
		t.Fatalf("dry run: %+v, %v", dryRun, err)
	}
	sweep, err := SweepProjectInvitePins(ctx, f.db, true)
	if err != nil {
		t.Fatal(err)
	}
	if !sweep.Applied || len(sweep.Invites) != 1 || sweep.Invites[0].Outcome != InvitePinSweepRevoked || sweep.PendingRecordsRemoved != 1 {
		t.Fatalf("sweep = %+v", sweep)
	}
	if f.space(t).Data.InviteGate != ProjectJoinInviteGate {
		t.Fatal("the sweep left the Space ungated")
	}
	if f.invite(t, old.InviteID).Status != dbo4invitus.InviteStatusRevoked || f.pendingRecords(t)[old.InviteID] != nil {
		t.Fatal("the old invite is still live")
	}
	if err := f.genericAccept(old.InviteID, old.Pin); err == nil {
		t.Fatal("public accept of a revoked invite succeeded")
	}
	command := facade4datatug.CloudProjectJoinCommand{SpaceID: f.ref.SpaceID, ProjectID: f.ref.ProjectID, InviteID: old.InviteID, Pin: old.Pin}
	if _, err := f.sharing.JoinCloudProject(f.friendCtx, command); !errors.Is(err, facade4datatug.ErrCloudProjectInviteInvalid) {
		t.Fatalf("join_project on the revoked invite: %v", err)
	}
	if f.space(t).Data.HasUserID(gateFixtureFriend) {
		t.Fatal("the friend got in through a revoked invite")
	}
	replay, err := f.sharing.CreateCloudProjectInvite(f.ownerCtx, facade4datatug.CloudProjectInviteCommand{SpaceID: f.ref.SpaceID, ProjectID: f.ref.ProjectID, OperationID: "old-operation", Role: "viewer"})
	if err != nil {
		t.Fatal(err)
	}
	if replay.InviteID == old.InviteID || len(replay.Pin) != projectInviteMinPinDigits {
		t.Fatalf("replay = %+v", replay)
	}
	rerun, err := SweepProjectInvitePins(ctx, f.db, true)
	if err != nil || len(rerun.Invites) != 0 || len(rerun.UngatedSpaces) != 0 || rerun.PendingRecordsRemoved != 0 {
		t.Fatalf("rerun = %+v, %v", rerun, err)
	}
	if f.invite(t, replay.InviteID).Status != dbo4invitus.InviteStatusPending || f.pendingRecords(t)[replay.InviteID] == nil {
		t.Fatal("the sweep touched a long-PIN invite")
	}
	if _, err := f.sharing.JoinCloudProject(f.friendCtx, facade4datatug.CloudProjectJoinCommand{SpaceID: f.ref.SpaceID, ProjectID: f.ref.ProjectID, InviteID: replay.InviteID, Pin: replay.Pin}); err != nil {
		t.Fatalf("join_project on the new invite: %v", err)
	}
}

// A run that revoked the invite and then failed leaves the pending record; the
// rerun removes it.
func TestSweepRerunFinishesAFailedRun(t *testing.T) {
	f := newGateFixture(t)
	old := f.oldInvite(t, "half-done")
	boom := errors.New("boom")
	realRevoke := revokeSpaceInvite
	t.Cleanup(func() { revokeSpaceInvite = realRevoke })
	revokeSpaceInvite = func(ctx facade.ContextWithUser, r facade4invitus.RevokeSpaceInvitesRequest) (facade4invitus.RevokeSpaceInvitesResponse, error) {
		// The revoke succeeds; only the sweep's own write of the pending record fails.
		return realRevoke(facade.NewContextWithUserID(facade.WithSneatDB(ctx, f.db), ctx.User().GetUserID()), r)
	}
	if err := gateProjectSpace(context.Background(), f.db, f.ref.SpaceID, f.ref.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := SweepProjectInvitePins(context.Background(), sweepFaultDB{DB: f.db, updateErr: boom}, true); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if f.invite(t, old.InviteID).Status != dbo4invitus.InviteStatusRevoked || f.pendingRecords(t)[old.InviteID] == nil {
		t.Fatal("expected a revoked invite with its pending record")
	}
	// Until the rerun, a replay of the operation returns the dead link.
	command := facade4datatug.CloudProjectInviteCommand{SpaceID: f.ref.SpaceID, ProjectID: f.ref.ProjectID, OperationID: "half-done", Role: "viewer"}
	dead, err := f.sharing.CreateCloudProjectInvite(f.ownerCtx, command)
	if err != nil || dead.InviteID != old.InviteID {
		t.Fatalf("replay before the rerun = %+v, %v", dead, err)
	}
	sweep, err := SweepProjectInvitePins(context.Background(), f.db, true)
	if err != nil || len(sweep.Invites) != 0 || sweep.PendingRecordsRemoved != 1 {
		t.Fatalf("rerun = %+v, %v", sweep, err)
	}
	fresh, err := f.sharing.CreateCloudProjectInvite(f.ownerCtx, command)
	if err != nil || fresh.InviteID == old.InviteID || len(fresh.Pin) != projectInviteMinPinDigits {
		t.Fatalf("replay after the rerun = %+v, %v", fresh, err)
	}
	if _, err := f.sharing.JoinCloudProject(f.friendCtx, facade4datatug.CloudProjectJoinCommand{SpaceID: f.ref.SpaceID, ProjectID: f.ref.ProjectID, InviteID: fresh.InviteID, Pin: fresh.Pin}); err != nil {
		t.Fatalf("join_project after the rerun: %v", err)
	}
}

func TestSweepOutcomesAndFaults(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	seams := func(t *testing.T) {
		t.Helper()
		owner, revoke := readSpaceOwner, revokeSpaceInvite
		t.Cleanup(func() { readSpaceOwner, revokeSpaceInvite = owner, revoke })
	}
	t.Run("the pin length is what invitus mints", func(t *testing.T) {
		f := newGateFixture(t)
		invite, err := f.sharing.CreateCloudProjectInvite(f.ownerCtx, facade4datatug.CloudProjectInviteCommand{SpaceID: f.ref.SpaceID, ProjectID: f.ref.ProjectID, OperationID: "gated", Role: "viewer"})
		if err != nil || len(invite.Pin) != projectInviteMinPinDigits {
			t.Fatalf("invite = %+v, %v", invite, err)
		}
		if sweep, err := SweepProjectInvitePins(ctx, f.db, false); err != nil || len(sweep.Invites) != 0 {
			t.Fatalf("sweep = %+v, %v", sweep, err)
		}
	})
	t.Run("no current owner leaves the invite and says so", func(t *testing.T) {
		seams(t)
		f := newGateFixture(t)
		old := f.oldInvite(t, "ownerless")
		readSpaceOwner = func(context.Context, dal.ReadSession, coretypes.SpaceID, string) (dbo4spaceus.SpaceEntry, dbo4userus.UserEntry, error) {
			return dbo4spaceus.SpaceEntry{}, dbo4userus.UserEntry{}, dal4spaceus.ErrNotSpaceOwner
		}
		sweep, err := SweepProjectInvitePins(ctx, f.db, true)
		if err != nil || len(sweep.Invites) != 1 || sweep.Invites[0].Outcome != InvitePinSweepNoSpaceOwner {
			t.Fatalf("sweep = %+v, %v", sweep, err)
		}
		if f.invite(t, old.InviteID).Status != dbo4invitus.InviteStatusPending || f.pendingRecords(t)[old.InviteID] == nil {
			t.Fatal("the invite changed without an owner")
		}
		if f.space(t).Data.InviteGate != ProjectJoinInviteGate {
			t.Fatal("a Space with no owner should still be stamped")
		}
	})
	t.Run("an invite claimed meanwhile keeps its pending record", func(t *testing.T) {
		seams(t)
		f := newGateFixture(t)
		old := f.oldInvite(t, "claimed-meanwhile")
		revokeSpaceInvite = func(facade.ContextWithUser, facade4invitus.RevokeSpaceInvitesRequest) (facade4invitus.RevokeSpaceInvitesResponse, error) {
			return facade4invitus.RevokeSpaceInvitesResponse{}, nil
		}
		sweep, err := SweepProjectInvitePins(ctx, f.db, true)
		if err != nil || sweep.Invites[0].Outcome != InvitePinSweepNoLongerPending || sweep.PendingRecordsRemoved != 0 || f.pendingRecords(t)[old.InviteID] == nil {
			t.Fatalf("sweep = %+v, %v", sweep, err)
		}
	})
	t.Run("a project whose Space is gone is skipped", func(t *testing.T) {
		f := newGateFixture(t)
		key := f.space(t).Key
		if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, key) }); err != nil {
			t.Fatal(err)
		}
		if sweep, err := SweepProjectInvitePins(ctx, f.db, true); err != nil || sweep.ProjectSpaces != 0 {
			t.Fatalf("sweep = %+v, %v", sweep, err)
		}
	})
	t.Run("a Space with two dedicated projects counts once", func(t *testing.T) {
		f := newGateFixture(t)
		f.oldInvite(t, "two-projects")
		second, data := models4datatug.NewSharedProjectRecord(f.ref.SpaceID, "second-project")
		data.DedicatedSpace, data.ConnectionCatalog = true, models4datatug.ConnectionCatalogOwn
		if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, second) }); err != nil {
			t.Fatal(err)
		}
		sweep, err := SweepProjectInvitePins(ctx, f.db, true)
		if err != nil || sweep.ProjectSpaces != 1 || len(sweep.Invites) != 1 || sweep.PendingRecordsRemoved != 1 {
			t.Fatalf("sweep = %+v, %v", sweep, err)
		}
	})
	t.Run("a nil database is refused", func(t *testing.T) {
		if _, err := SweepProjectInvitePins(ctx, nil, false); !errors.Is(err, facade4datatug.ErrProtectedProjectInventory) {
			t.Fatalf("err = %v", err)
		}
	})
	for name, tc := range map[string]struct {
		db    func(sweepFaultDB) sweepFaultDB
		apply bool
		arm   func()
	}{
		"inventory": {db: func(d sweepFaultDB) sweepFaultDB { d.DB = inventoryFault{DB: d.DB, err: boom}; return d }},
		"space read": {db: func(d sweepFaultDB) sweepFaultDB {
			d.getErr = map[string]error{dbo4spaceus.SpacesCollection: boom}
			return d
		}},
		"invite query": {db: func(d sweepFaultDB) sweepFaultDB { d.queryErr = boom; return d }},
		"invite read":  {db: func(d sweepFaultDB) sweepFaultDB { d.reader = failingInvitesReader{err: boom}; return d }},
		"owner read": {arm: func() {
			readSpaceOwner = func(context.Context, dal.ReadSession, coretypes.SpaceID, string) (dbo4spaceus.SpaceEntry, dbo4userus.UserEntry, error) {
				return dbo4spaceus.SpaceEntry{}, dbo4userus.UserEntry{}, boom
			}
		}},
		"revoke": {apply: true, arm: func() {
			revokeSpaceInvite = func(facade.ContextWithUser, facade4invitus.RevokeSpaceInvitesRequest) (facade4invitus.RevokeSpaceInvitesResponse, error) {
				return facade4invitus.RevokeSpaceInvitesResponse{}, boom
			}
		}},
		"stamp": {apply: true, db: func(d sweepFaultDB) sweepFaultDB { d.txErr = boom; return d }},
	} {
		t.Run(name, func(t *testing.T) {
			seams(t)
			f := newGateFixture(t)
			f.ungate(t)
			f.oldInvite(t, "fault")
			db := sweepFaultDB{DB: f.db}
			if tc.db != nil {
				db = tc.db(db)
			}
			if tc.arm != nil {
				tc.arm()
			}
			if _, err := SweepProjectInvitePins(ctx, db, tc.apply); !errors.Is(err, boom) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// inventoryFault fails the project scan only.
type inventoryFault struct {
	dal.DB
	err error
}

func (d inventoryFault) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if strings.Contains(q.String(), "projects") {
		return nil, d.err
	}
	return d.DB.ExecuteQueryToRecordsReader(ctx, q)
}
