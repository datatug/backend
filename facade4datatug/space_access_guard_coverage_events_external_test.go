package facade4datatug_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/contactus/backend/dto4contactus"
	"github.com/sneat-co/contactus/backend/facade4contactus"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contract4contactus"
	eventdal "github.com/sneat-co/sneat-ext-contracts/contactus/dal4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// eventGuardAck mirrors the unexported durable product acknowledgement stored
// in spaceGrantCommands: it is deliberately separate from native evidence.
type eventGuardAck struct {
	EventID, AdmissionIdentity, State string
	GrantGeneration                   int64
}

// eventGuardFaultDB is a local, test-only DAL fault injector patterned on the
// existing spaceAuditFaultDB. It can fail one exact read/write key or one
// update field so a rollback can be observed without changing production code.
type eventGuardFaultDB struct {
	dal.DB
	failGetKeys      map[string]error
	failSetKeys      map[string]error
	failInsertKeys   map[string]error
	failUpdateKeys   map[string]error
	failUpdateFields map[string]error
}

type eventGuardFaultTx struct {
	dal.ReadwriteTransaction
	db *eventGuardFaultDB
}

func (db *eventGuardFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &eventGuardFaultTx{ReadwriteTransaction: tx, db: db})
	}, options...)
}

func (db *eventGuardFaultDB) getFault(key *record.Key) error {
	if db == nil || db.failGetKeys == nil || key == nil {
		return nil
	}
	return db.failGetKeys[key.String()]
}

func (db *eventGuardFaultDB) setFault(key *record.Key) error {
	if db == nil || db.failSetKeys == nil || key == nil {
		return nil
	}
	return db.failSetKeys[key.String()]
}

func (db *eventGuardFaultDB) insertFault(key *record.Key) error {
	if db == nil || db.failInsertKeys == nil || key == nil {
		return nil
	}
	return db.failInsertKeys[key.String()]
}

func (db *eventGuardFaultDB) updateFault(key *record.Key, updates []update.Update) error {
	if db == nil {
		return nil
	}
	if db.failUpdateKeys != nil && key != nil {
		if err := db.failUpdateKeys[key.String()]; err != nil {
			return err
		}
	}
	if db.failUpdateFields != nil {
		for _, u := range updates {
			if u == nil {
				continue
			}
			if err := db.failUpdateFields[u.FieldName()]; err != nil {
				return err
			}
		}
	}
	return nil
}

func (tx *eventGuardFaultTx) Get(ctx context.Context, r record.Record) error {
	if err := tx.db.getFault(r.Key()); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx *eventGuardFaultTx) GetMulti(ctx context.Context, rows []record.Record) error {
	for _, r := range rows {
		if err := tx.db.getFault(r.Key()); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.GetMulti(ctx, rows)
}

func (tx *eventGuardFaultTx) Set(ctx context.Context, r record.Record) error {
	if err := tx.db.setFault(r.Key()); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}

func (tx *eventGuardFaultTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	if err := tx.db.insertFault(r.Key()); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, options...)
}

func (tx *eventGuardFaultTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	if err := tx.db.updateFault(key, updates); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

// eventGuardArmKey registers a one-key fault in an exact collection key map.
func eventGuardArmKey(target map[string]error, key *record.Key, err error) map[string]error {
	if target == nil {
		target = map[string]error{}
	}
	target[key.String()] = err
	return target
}

func eventGuardErrorCode(t *testing.T, err error) string {
	t.Helper()
	var coded *facade4datatug.SpaceAccessError
	if !errors.As(err, &coded) {
		return ""
	}
	return coded.Code
}

// eventGuardNativeRig is a real Core/Contactus composition: the Space, its
// contacts and the immutable authority event are all produced by native
// writers (ArchiveContact then EnsureSpaceMember), never by a fixture insert.
type eventGuardNativeRig struct {
	fixture *testsupport4datatug.ProtectedProject
	team    testsupport4datatug.NativeBusinessSpace
	ref     m.TeamProjectRef
	grant   m.SpaceAccessCommit
	event   contract4contactus.ContactAuthorityEvent
}

func eventGuardNewNativeRig(t *testing.T, db dal.DB) *eventGuardNativeRig {
	t.Helper()
	testsupport4datatug.EnsureNativeContactusComposition()
	fixture := testsupport4datatug.NewProtectedProjectWithDatabase(t, db)
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, fixture.DB, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	team := teams[0]
	ref := grantProjectRef(fixture)
	grant := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_initial_grant")
	ctx := context.Background()
	owner := facade.NewContextWithUserID(facade.WithSneatDB(ctx, fixture.DB), testsupport4datatug.OwnerUID)
	member := facade.NewContextWithUserID(facade.WithSneatDB(ctx, fixture.DB), testsupport4datatug.MemberUID)
	target := dto4contactus.ContactRequest{SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(team.ID)}, ContactID: team.MemberContactID}
	if err := facade4contactus.ArchiveContact(member, target); err != nil {
		t.Fatal(err)
	}
	if err := facade4contactus.EnsureSpaceMember(owner, dto4contactus.EnsureSpaceMemberRequest{ContactRequest: target, UserID: testsupport4datatug.MemberUID, Authorisation: dto4contactus.SpaceMembershipByManager, RequestID: "event_guard_rejoin"}); err != nil {
		t.Fatal(err)
	}
	contact := nativeContact(t, fixture.DB, team.ID, team.MemberContactID)
	event := contract4contactus.ContactAuthorityEvent{V: 1, SpaceID: team.ID, ContactID: team.MemberContactID, UserID: testsupport4datatug.MemberUID, MembershipGeneration: contact.Data.MembershipGeneration, BindingGeneration: contact.Data.BindingGeneration, Status: "active", Member: true, ObservedAt: time.Now().UTC()}
	er, err := eventdal.NewAuthorityEventRecord(event)
	if err != nil {
		t.Fatal(err)
	}
	if err = fixture.DB.Get(ctx, er); err != nil {
		t.Fatalf("native producer authority event missing: %v", err)
	}
	return &eventGuardNativeRig{fixture: fixture, team: team, ref: ref, grant: grant, event: event}
}

func eventGuardReadAck(db dal.DB, ref m.TeamProjectRef, event contract4contactus.ContactAuthorityEvent, generation int64) (eventGuardAck, error) {
	ack := eventGuardAck{}
	id := m.SpaceAccessIdentity("authority_event", event.ID(), strconv.FormatInt(generation, 10))
	err := db.Get(context.Background(), m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantCommands", id, &ack))
	return ack, err
}

func eventGuardAckKey(ref m.TeamProjectRef, event contract4contactus.ContactAuthorityEvent, generation int64) *record.Key {
	id := m.SpaceAccessIdentity("authority_event", event.ID(), strconv.FormatInt(generation, 10))
	return m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantCommands", id, &eventGuardAck{}).Key()
}

func eventGuardAdmissionRef(ref m.TeamProjectRef, space, contact string, generation int64) m.SpaceGrantAdmission {
	probe := m.SpaceGrantAdmission{OwningSpaceID: ref.SpaceID, ProjectID: ref.ProjectID, GranteeSpaceID: space, GrantGeneration: generation, ContactSpaceID: space, ContactID: contact}
	probe.Seal()
	return probe
}

func eventGuardReadAdmission(db dal.DB, ref m.TeamProjectRef, probe m.SpaceGrantAdmission) (m.SpaceGrantAdmission, error) {
	stored := m.SpaceGrantAdmission{}
	err := db.Get(context.Background(), m.NewSpaceAccessRecordRaw(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", probe.Key(), &stored))
	return stored, err
}

func eventGuardExpectedAdmission(t *testing.T, f *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef, space, contact string, generation int64) m.SpaceGrantAdmission {
	t.Helper()
	native := nativeContact(t, f.DB, space, contact)
	expected := m.SpaceGrantAdmission{
		OwningSpaceID: ref.SpaceID, ProjectID: ref.ProjectID, GranteeSpaceID: space, GrantGeneration: generation,
		RootLifecycleEpoch: rootEpoch(t, f, space), ProjectLifecycleEpoch: projectLifecycleEpoch(t, f),
		MembershipGeneration: native.Data.MembershipGeneration, BindingGeneration: native.Data.BindingGeneration,
		ContactSpaceID: space, ContactID: contact, State: "admitted",
	}
	expected.Seal()
	return expected
}

func eventGuardSuppressContact(t *testing.T, f *testsupport4datatug.ProtectedProject, ref m.TeamProjectRef, space, contact string) {
	t.Helper()
	ctx := facade.NewContextWithUserID(context.Background(), testsupport4datatug.OwnerUID)
	req := m.SpaceAccessRequest{ProjectRef: ref, Intent: m.SpaceAccessUnlinkContact, ContactRef: &m.SpaceAccessContactRef{SpaceID: space, ContactID: contact}}
	preview, err := f.Service.PreviewSpaceAccess(ctx, testsupport4datatug.OwnerUID, req)
	if err != nil {
		t.Fatal("suppression preview", err)
	}
	if _, err = f.Service.CommitSpaceAccess(ctx, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "event_guard_suppress"); err != nil {
		t.Fatal("suppression commit", err)
	}
}

// eventGuardRewriteAdmissionState replaces only the persisted decision state of
// the current row, keeping the stored identity/index self-consistent. It is the
// stored-row shape a genuine capacity refusal writes.
func eventGuardRewriteAdmissionState(t *testing.T, db dal.DB, ref m.TeamProjectRef, probe m.SpaceGrantAdmission, state string) m.SpaceGrantAdmission {
	t.Helper()
	stored, err := eventGuardReadAdmission(db, ref, probe)
	if err != nil {
		t.Fatal(err)
	}
	stored.State = state
	stored.Seal()
	if err = db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, m.NewSpaceAccessRecordRaw(ref.SpaceID, ref.ProjectID, "spaceGrantAdmissions", stored.Key(), &stored))
	}); err != nil {
		t.Fatal(err)
	}
	return stored
}

func eventGuardNativeCtx(db dal.DB, userID string) facade.ContextWithUser {
	return facade.NewContextWithUserID(facade.WithSneatDB(context.Background(), db), userID)
}

func eventGuardArchiveAndRejoin(t *testing.T, rig *eventGuardNativeRig) contract4contactus.ContactAuthorityEvent {
	t.Helper()
	target := dto4contactus.ContactRequest{SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(rig.team.ID)}, ContactID: rig.team.MemberContactID}
	if err := facade4contactus.ArchiveContact(eventGuardNativeCtx(rig.fixture.DB, testsupport4datatug.MemberUID), target); err != nil {
		t.Fatal(err)
	}
	if err := facade4contactus.EnsureSpaceMember(eventGuardNativeCtx(rig.fixture.DB, testsupport4datatug.OwnerUID), dto4contactus.EnsureSpaceMemberRequest{ContactRequest: target, UserID: testsupport4datatug.MemberUID, Authorisation: dto4contactus.SpaceMembershipByManager, RequestID: "event_guard_rejoin_again"}); err != nil {
		t.Fatal(err)
	}
	contact := nativeContact(t, rig.fixture.DB, rig.team.ID, rig.team.MemberContactID)
	event := contract4contactus.ContactAuthorityEvent{V: 1, SpaceID: rig.team.ID, ContactID: rig.team.MemberContactID, UserID: testsupport4datatug.MemberUID, MembershipGeneration: contact.Data.MembershipGeneration, BindingGeneration: contact.Data.BindingGeneration, Status: "active", Member: true, ObservedAt: time.Now().UTC()}
	er, err := eventdal.NewAuthorityEventRecord(event)
	if err != nil {
		t.Fatal(err)
	}
	if err = rig.fixture.DB.Get(context.Background(), er); err != nil {
		t.Fatalf("native producer rejoin event missing: %v", err)
	}
	stored, ok := er.Data().(*contract4contactus.ContactAuthorityEvent)
	if !ok {
		t.Fatal("native producer event type mismatch")
	}
	if stored.TransitionKind != contract4contactus.ContactAuthorityTransitionNative {
		t.Fatalf("native rejoin event kind = %q, want %q", stored.TransitionKind, contract4contactus.ContactAuthorityTransitionNative)
	}
	return *stored
}

func TestSpaceAccessGuardCoverageEventsNativeDelivery(t *testing.T) {
	t.Run("admitted native event is acknowledged after admission", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		expected := eventGuardExpectedAdmission(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		if err := rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref); err != nil {
			t.Fatal(err)
		}
		stored, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected)
		if err != nil || stored != expected {
			t.Fatalf("drained admission = %+v, want %+v (%v)", stored, expected, err)
		}
		ack, err := eventGuardReadAck(rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
		if err != nil {
			t.Fatalf("missing acknowledgement: %v", err)
		}
		if ack.EventID != rig.event.ID() || ack.State != "admitted" || ack.GrantGeneration != rig.grant.Generation || ack.AdmissionIdentity != expected.AdmissionIdentity {
			t.Fatalf("acknowledgement %+v does not bind the committed admission %+v", ack, expected)
		}
		if _, err = rig.fixture.Service.ReadSharedProjectSummary(context.Background(), testsupport4datatug.MemberUID, rig.ref.SpaceID, rig.ref.ProjectID); err != nil {
			t.Fatal("admitted native event did not authorize content", err)
		}
	})

	t.Run("suppressed replay is acknowledged as a refusal only", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		eventGuardSuppressContact(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID)
		probe := eventGuardAdmissionRef(rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		refusal, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, probe)
		if err != nil || refusal.State != "suppressed" {
			t.Fatalf("suppression row = %+v (%v)", refusal, err)
		}
		if err = rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref); err != nil {
			t.Fatal(err)
		}
		ack, err := eventGuardReadAck(rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
		if err != nil || ack.State != "suppressed" || ack.AdmissionIdentity != refusal.AdmissionIdentity || ack.EventID != rig.event.ID() {
			t.Fatalf("refusal acknowledgement %+v (%v), want admission identity %q", ack, err, refusal.AdmissionIdentity)
		}
		stillRefused, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, probe)
		if err != nil || stillRefused != refusal {
			t.Fatalf("event replay rewrote the suppression row: %+v (%v)", stillRefused, err)
		}
		if _, err = rig.fixture.Service.ReadSharedProjectSummary(context.Background(), testsupport4datatug.MemberUID, rig.ref.SpaceID, rig.ref.ProjectID); err == nil {
			t.Fatal("acknowledged refusal restored content access")
		}
		// A second drain must skip the already acknowledged event without
		// rewriting the decision.
		if err = rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref); err != nil {
			t.Fatal("second drain", err)
		}
	})

	t.Run("blocked replay is acknowledged as a refusal", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		eventGuardSuppressContact(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID)
		probe := eventGuardAdmissionRef(rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		blocked := eventGuardRewriteAdmissionState(t, rig.fixture.DB, rig.ref, probe, "blocked")
		if err := rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref); err != nil {
			t.Fatal(err)
		}
		ack, err := eventGuardReadAck(rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
		if err != nil || ack.State != "blocked" || ack.AdmissionIdentity != blocked.AdmissionIdentity {
			t.Fatalf("blocked refusal acknowledgement %+v (%v), want identity %q", ack, err, blocked.AdmissionIdentity)
		}
		if _, err = rig.fixture.Service.ReadSharedProjectSummary(context.Background(), testsupport4datatug.MemberUID, rig.ref.SpaceID, rig.ref.ProjectID); err == nil {
			t.Fatal("blocked replay authorized content")
		}
	})

	t.Run("root lifecycle rotation does not revive suppression", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		eventGuardSuppressContact(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID)
		probe := eventGuardAdmissionRef(rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		refusal, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, probe)
		if err != nil {
			t.Fatal(err)
		}
		authority := eventGuardHostRootAuthority()
		ownerCtx := facade.NewContextWithUserID(facade.WithSneatDB(context.Background(), rig.fixture.DB), testsupport4datatug.OwnerUID)
		for _, status := range []string{"archived", "active"} {
			snapshot, e := authority.TransitionRootSpaceStatus(ownerCtx, eventGuardTransitionRequest(rig.team.ID, status))
			if e != nil {
				t.Fatal(e)
			}
			if snapshot.LifecycleEpoch == "" {
				t.Fatal("native root transition did not mint an epoch")
			}
		}
		if got := rootEpoch(t, rig.fixture, rig.team.ID); got == refusal.RootLifecycleEpoch {
			t.Fatal("root archive/restore did not rotate the bound root epoch")
		}
		if err = rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref); err != nil {
			t.Fatal(err)
		}
		ack, err := eventGuardReadAck(rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
		if err != nil || ack.State != "suppressed" || ack.AdmissionIdentity != refusal.AdmissionIdentity {
			t.Fatalf("root rotation revived suppression: %+v (%v)", ack, err)
		}
		if _, err = rig.fixture.Service.ReadSharedProjectSummary(context.Background(), testsupport4datatug.MemberUID, rig.ref.SpaceID, rig.ref.ProjectID); err == nil {
			t.Fatal("root lifecycle change restored suppressed access")
		}
	})

	t.Run("genuine native membership transition readmits automatically", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		eventGuardSuppressContact(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID)
		probe := eventGuardAdmissionRef(rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		refusal, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, probe)
		if err != nil || refusal.State != "suppressed" {
			t.Fatalf("suppression row = %+v (%v)", refusal, err)
		}
		rejoin := eventGuardArchiveAndRejoin(t, rig)
		if rejoin.MembershipGeneration == refusal.MembershipGeneration {
			t.Fatal("native rejoin reused the suppressed membership generation")
		}
		if err = rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref); err != nil {
			t.Fatal(err)
		}
		ack, err := eventGuardReadAck(rig.fixture.DB, rig.ref, rejoin, rig.grant.Generation)
		if err != nil || ack.State != "admitted" || ack.AdmissionIdentity == refusal.AdmissionIdentity {
			t.Fatalf("native transition acknowledgement %+v (%v)", ack, err)
		}
		if _, err = rig.fixture.Service.ReadSharedProjectSummary(context.Background(), testsupport4datatug.MemberUID, rig.ref.SpaceID, rig.ref.ProjectID); err != nil {
			t.Fatal("genuine native rejoin did not readmit", err)
		}
	})

	t.Run("corrupt current admission row fails closed without acknowledgement", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		probe := eventGuardAdmissionRef(rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		stored, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, probe)
		if err != nil {
			t.Fatal(err)
		}
		// Keep the corrupt identity raw: Key() would reseal the row and hide it.
		key := probe.Key()
		stored.AdmissionIdentity = "corrupt-admission-identity"
		if err = rig.fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, m.NewSpaceAccessRecordRaw(rig.ref.SpaceID, rig.ref.ProjectID, "spaceGrantAdmissions", key, &stored))
		}); err != nil {
			t.Fatal(err)
		}
		err = rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref)
		if code := eventGuardErrorCode(t, err); code != "conflict" {
			t.Fatalf("corrupt current row drain code = %q (%v), want conflict", code, err)
		}
		if _, ackErr := eventGuardReadAck(rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation); !record.IsNotFound(ackErr) {
			t.Fatalf("failed drain wrote an acknowledgement: %v", ackErr)
		}
		unchanged, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, probe)
		if err != nil || unchanged.AdmissionIdentity != "corrupt-admission-identity" {
			t.Fatalf("corrupt row was silently repaired: %+v (%v)", unchanged, err)
		}
	})

	t.Run("acknowledgement write fault leaves admission without ack", func(t *testing.T) {
		db := &eventGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		rig := eventGuardNewNativeRig(t, db)
		fault := errors.New("acknowledgement write fault")
		db.failSetKeys = eventGuardArmKey(nil, eventGuardAckKey(rig.ref, rig.event, rig.grant.Generation), fault)
		err := rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref)
		if !errors.Is(err, fault) {
			t.Fatalf("acknowledgement fault error = %v, want %v", err, fault)
		}
		expected := eventGuardExpectedAdmission(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		if stored, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected); e != nil || stored != expected {
			t.Fatalf("admission transaction rolled back with the acknowledgement: %+v (%v)", stored, e)
		}
		if _, e := eventGuardReadAck(rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation); !record.IsNotFound(e) {
			t.Fatalf("failed acknowledgement was persisted: %v", e)
		}
		db.failSetKeys = nil
		if err = rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref); err != nil {
			t.Fatal("retry after acknowledgement fault", err)
		}
		ack, err := eventGuardReadAck(rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
		if err != nil || ack.State != "admitted" || ack.AdmissionIdentity != expected.AdmissionIdentity {
			t.Fatalf("retried acknowledgement %+v (%v)", ack, err)
		}
	})

	t.Run("acknowledgement root proof conflict keeps event unacknowledged", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		authority := &eventGuardRootAuthority{delegate: eventGuardHostRootAuthority()}
		if err := rig.fixture.Service.ConfigureRootSpaceLifecycle(authority); err != nil {
			t.Fatal(err)
		}
		// Admission performs the first proof read; the separate acknowledgement
		// transaction then observes an unavailable root proof.
		authority.read = func(ctx context.Context, tx dal.ReadSession, spaceID coretypes.SpaceID) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
			if authority.reads > 1 {
				return contract4spaceus.RootSpaceLifecycleSnapshot{}, eventGuardRootUnavailable()
			}
			return authority.delegate.ReadRootSpaceLifecycleInSession(ctx, tx, spaceID)
		}
		err := rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref)
		if code := eventGuardErrorCode(t, err); code != "conflict" {
			t.Fatalf("ack root conflict code = %q (%v), want conflict", code, err)
		}
		expected := eventGuardExpectedAdmission(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		if stored, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected); e != nil || stored != expected {
			t.Fatalf("admission did not stay committed when ack failed: %+v (%v)", stored, e)
		}
		if _, e := eventGuardReadAck(rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation); !record.IsNotFound(e) {
			t.Fatalf("failed ack was persisted: %v", e)
		}
		if err = rig.fixture.Service.ConfigureRootSpaceLifecycle(eventGuardHostRootAuthority()); err != nil {
			t.Fatal(err)
		}
		if err = rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref); err != nil {
			t.Fatal("retry after ack conflict", err)
		}
		ack, err := eventGuardReadAck(rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
		if err != nil || ack.AdmissionIdentity != expected.AdmissionIdentity {
			t.Fatalf("retried acknowledgement %+v (%v)", ack, err)
		}
	})

	t.Run("metadata repair event does not revive suppression", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		seedLegacyBlankEpochGrantSpace(t, fixture, "sales")
		ref := grantProjectRef(fixture)
		grant := changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, "sales", []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_legacy_grant")
		contact := nativeContact(t, fixture.DB, "sales", testsupport4datatug.MemberContactID)
		if !validFixtureEpoch(contact.Data.MembershipGeneration) || !validFixtureEpoch(contact.Data.BindingGeneration) {
			t.Fatalf("legacy grant did not enroll the cohort contact: %+v", contact.Data)
		}
		probe := contract4contactus.ContactAuthorityEvent{V: 1, SpaceID: "sales", ContactID: testsupport4datatug.MemberContactID, UserID: testsupport4datatug.MemberUID, MembershipGeneration: contact.Data.MembershipGeneration, BindingGeneration: contact.Data.BindingGeneration, Status: "active", Member: true, ObservedAt: time.Now().UTC()}
		er, err := eventdal.NewAuthorityEventRecord(probe)
		if err != nil {
			t.Fatal(err)
		}
		if err = fixture.DB.Get(context.Background(), er); err != nil {
			t.Fatalf("native metadata repair event missing: %v", err)
		}
		original, ok := er.Data().(*contract4contactus.ContactAuthorityEvent)
		if !ok || original.TransitionKind != contract4contactus.ContactAuthorityTransitionMetadataRepair {
			t.Fatalf("native metadata event kind = %+v, want %q", original, contract4contactus.ContactAuthorityTransitionMetadataRepair)
		}
		eventGuardSuppressContact(t, fixture, ref, "sales", testsupport4datatug.MemberContactID)

		// Suppression is followed by loss of the enrolled epoch AND the derived
		// Contactus module index. A real native metadata repair then mints a NEW
		// tuple; draining that new event must still not readmit the contact.
		if err = fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			lost := dal4contactus.NewContactEntry("sales", testsupport4datatug.MemberContactID)
			if err = tx.Get(ctx, lost.Record); err != nil {
				return err
			}
			lost.Data.MembershipGeneration = ""
			lost.Data.BindingGeneration = ""
			module := dal4contactus.NewContactusSpaceEntry("sales")
			if err = tx.Get(ctx, module.Record); err != nil {
				return err
			}
			module.Data.UserIDs = slices.DeleteFunc(module.Data.UserIDs, func(userID string) bool { return userID == testsupport4datatug.MemberUID })
			return tx.SetMulti(ctx, []record.Record{lost.Record, module.Record})
		}); err != nil {
			t.Fatal(err)
		}
		if err = fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			plan, e := dal4contactus.PrepareContactAuthorityEnrollment(ctx, tx, coretypes.SpaceID("sales"), testsupport4datatug.MemberContactID, testsupport4datatug.MemberUID)
			if e != nil {
				return e
			}
			return plan.Apply(ctx)
		}); err != nil {
			t.Fatalf("native metadata repair: %v", err)
		}
		repaired := nativeContact(t, fixture.DB, "sales", testsupport4datatug.MemberContactID)
		newProbe := contract4contactus.ContactAuthorityEvent{V: 1, SpaceID: "sales", ContactID: testsupport4datatug.MemberContactID, UserID: testsupport4datatug.MemberUID, MembershipGeneration: repaired.Data.MembershipGeneration, BindingGeneration: repaired.Data.BindingGeneration, Status: "active", Member: true, ObservedAt: time.Now().UTC()}
		newRecord, err := eventdal.NewAuthorityEventRecord(newProbe)
		if err != nil {
			t.Fatal(err)
		}
		if err = fixture.DB.Get(context.Background(), newRecord); err != nil {
			t.Fatalf("new native metadata repair event missing: %v", err)
		}
		repair, ok := newRecord.Data().(*contract4contactus.ContactAuthorityEvent)
		if !ok || repair.TransitionKind != contract4contactus.ContactAuthorityTransitionMetadataRepair {
			t.Fatalf("new native metadata event kind = %+v, want %q", repair, contract4contactus.ContactAuthorityTransitionMetadataRepair)
		}
		if repair.ID() == original.ID() || repair.MembershipGeneration == original.MembershipGeneration {
			t.Fatalf("metadata repair did not mint a new tuple: old=%+v new=%+v", original, repair)
		}
		if err = fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, ref); err != nil {
			t.Fatal(err)
		}
		ack, err := eventGuardReadAck(fixture.DB, ref, *repair, grant.Generation)
		if err != nil || ack.State != "suppressed" {
			t.Fatalf("metadata repair acknowledgement %+v (%v)", ack, err)
		}
		if _, err = fixture.Service.ReadSharedProjectSummary(context.Background(), testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err == nil {
			t.Fatal("new metadata repair event restored suppressed access")
		}
	})

	t.Run("revoked grant has no delivery and a regrant acks new generation", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		changeSpaceGrant(t, rig.fixture, testsupport4datatug.OwnerUID, rig.team.ID, nil, m.SpaceAccessClearRoles, "event_guard_clear")
		if err := rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref); err != nil {
			t.Fatal(err)
		}
		if _, err := eventGuardReadAck(rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation); !record.IsNotFound(err) {
			t.Fatalf("revoked grant was acknowledged: %v", err)
		}
		regrant := changeSpaceGrant(t, rig.fixture, testsupport4datatug.OwnerUID, rig.team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "event_guard_regrant")
		if regrant.Generation == rig.grant.Generation {
			t.Fatalf("regrant reused generation %d", regrant.Generation)
		}
		if err := rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref); err != nil {
			t.Fatal(err)
		}
		ack, err := eventGuardReadAck(rig.fixture.DB, rig.ref, rig.event, regrant.Generation)
		if err != nil || ack.State != "admitted" || ack.GrantGeneration != regrant.Generation {
			t.Fatalf("regrant acknowledgement %+v (%v)", ack, err)
		}
	})

	t.Run("archived project and invalid arguments deliver nothing", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		projectRecord, project := m.NewSharedLinkedProjectRecord(rig.ref.SpaceID, rig.ref.ProjectID)
		if err := rig.fixture.DB.Get(context.Background(), projectRecord); err != nil {
			t.Fatal(err)
		}
		project.Archived = &m.Created{At: time.Now().UTC()}
		if err := rig.fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, projectRecord)
		}); err != nil {
			t.Fatal(err)
		}
		if err := rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref); err != nil {
			t.Fatal(err)
		}
		if _, err := eventGuardReadAck(rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation); !record.IsNotFound(err) {
			t.Fatalf("archived project was acknowledged: %v", err)
		}
		for _, bad := range []struct {
			name   string
			actor  string
			update func(ref *m.TeamProjectRef)
		}{
			{name: "empty actor", actor: "", update: func(ref *m.TeamProjectRef) {}},
			{name: "wrong store", actor: testsupport4datatug.MemberUID, update: func(ref *m.TeamProjectRef) { ref.StoreID = "github" }},
			{name: "empty space", actor: testsupport4datatug.MemberUID, update: func(ref *m.TeamProjectRef) { ref.SpaceID = "" }},
			{name: "unsafe project id", actor: testsupport4datatug.MemberUID, update: func(ref *m.TeamProjectRef) { ref.ProjectID = "bad/project" }},
		} {
			t.Run(bad.name, func(t *testing.T) {
				ref := rig.ref
				bad.update(&ref)
				err := rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), bad.actor, ref)
				if code := eventGuardErrorCode(t, err); code != "denied" {
					t.Fatalf("drain code = %q (%v), want denied", code, err)
				}
			})
		}
		err := rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: rig.ref.SpaceID, ProjectID: "absent_project"})
		if err == nil {
			t.Fatal("drain for a missing project reported success")
		}
	})
}
