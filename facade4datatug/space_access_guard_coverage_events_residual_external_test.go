package facade4datatug_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contract4contactus"
	eventdal "github.com/sneat-co/sneat-ext-contracts/contactus/dal4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func eventGuardCorruptStoredEvent(t *testing.T, db dal.DB, event contract4contactus.ContactAuthorityEvent, mutate func(*contract4contactus.ContactAuthorityEvent)) {
	t.Helper()
	r, err := eventdal.NewAuthorityEventRecord(event)
	if err != nil {
		t.Fatal(err)
	}
	// The producer writer validates the event, so persist the bounded corrupt
	// stored shape directly instead of weakening that typed writer.
	raw := map[string]any{
		"v": 1, "spaceID": event.SpaceID, "contactID": event.ContactID, "userID": event.UserID,
		"membershipGeneration": event.MembershipGeneration, "bindingGeneration": event.BindingGeneration,
		"status": event.Status, "member": event.Member, "observedAt": event.ObservedAt,
	}
	mutate(&event)
	if event.V == 0 {
		raw["v"] = 0
	} else {
		t.Fatalf("unsupported corrupt event mutation")
	}
	if err = db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(r.Key(), &raw))
	}); err != nil {
		t.Fatal(err)
	}
}

func eventGuardAckAbsent(t *testing.T, db dal.DB, ref m.TeamProjectRef, event contract4contactus.ContactAuthorityEvent, generation int64) {
	t.Helper()
	if _, err := eventGuardReadAck(db, ref, event, generation); !record.IsNotFound(err) {
		t.Fatalf("failed delivery wrote an acknowledgement: %v", err)
	}
}

func eventGuardDeliveryCtx(db dal.DB) context.Context {
	return facade.WithSneatDB(context.Background(), db)
}

func TestSpaceAccessGuardCoverageEventsResidual(t *testing.T) {
	t.Run("corrupt_stored_authority_event_is_conflict", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		eventGuardCorruptStoredEvent(t, rig.fixture.DB, rig.event, func(e *contract4contactus.ContactAuthorityEvent) { e.V = 0 })
		expected := eventGuardExpectedAdmission(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		before, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected)
		if e != nil {
			t.Fatal(e)
		}
		err := rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref)
		if code := eventGuardErrorCode(t, err); code != "conflict" {
			t.Fatalf("corrupt stored event drain = %q (%v), want conflict", code, err)
		}
		if stored, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected); e != nil || stored != before {
			t.Fatalf("corrupt event changed the committed admission: %+v (%v), want %+v", stored, e, before)
		}
		eventGuardAckAbsent(t, rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
	})

	t.Run("readmission_required_refusal_ack_fault_preserves_row", func(t *testing.T) {
		db := &eventGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		rig := eventGuardNewNativeRig(t, db)
		eventGuardSuppressContact(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID)
		probe := eventGuardAdmissionRef(rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		stored, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, probe)
		if err != nil {
			t.Fatal(err)
		}
		// Make the stored refusal carry an unreliable anchor so admit returns
		// readmission_required instead of the same-tuple suppressed result.
		evalGuardMutateProject(t, rig.fixture.DB, rig.ref, func(project *m.SharedLinkedProject) {
			project.ProjectLifecycleEpoch = ""
		})
		stored.RefusalAnchorReliable = false
		stored.Seal()
		if err = rig.fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, m.NewSpaceAccessRecordRaw(rig.ref.SpaceID, rig.ref.ProjectID, "spaceGrantAdmissions", stored.Key(), &stored))
		}); err != nil {
			t.Fatal(err)
		}
		fault := errors.New("readmission refusal ack fault")
		db.failSetKeys = eventGuardArmKey(nil, eventGuardAckKey(rig.ref, rig.event, rig.grant.Generation), fault)
		err = rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref)
		if !errors.Is(err, fault) {
			t.Fatalf("readmission refusal ack error = %v, want %v", err, fault)
		}
		after, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, probe)
		if e != nil || after != stored {
			t.Fatalf("failed refusal ack changed the refusal row: %+v (%v)", after, e)
		}
		eventGuardAckAbsent(t, rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
	})

	t.Run("suppressed_refusal_ack_fault_preserves_row", func(t *testing.T) {
		db := &eventGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		rig := eventGuardNewNativeRig(t, db)
		eventGuardSuppressContact(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID)
		probe := eventGuardAdmissionRef(rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		refusal, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, probe)
		if err != nil || refusal.State != "suppressed" {
			t.Fatalf("suppression row = %+v (%v)", refusal, err)
		}
		fault := errors.New("suppressed refusal ack fault")
		db.failSetKeys = eventGuardArmKey(nil, eventGuardAckKey(rig.ref, rig.event, rig.grant.Generation), fault)
		err = rig.fixture.Service.DrainSpaceAccessEvents(context.Background(), testsupport4datatug.MemberUID, rig.ref)
		if !errors.Is(err, fault) {
			t.Fatalf("suppressed refusal ack error = %v, want %v", err, fault)
		}
		after, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, probe)
		if e != nil || after != refusal {
			t.Fatalf("failed suppressed ack changed the refusal row: %+v (%v)", after, e)
		}
		eventGuardAckAbsent(t, rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
	})

	t.Run("successful_ack_member_proof_read_fault", func(t *testing.T) {
		db := &eventGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		rig := eventGuardNewNativeRig(t, db)
		expected := eventGuardExpectedAdmission(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		ctx := eventGuardDeliveryCtx(rig.fixture.DB)
		sentinel := errors.New("ack member proof read sentinel")
		userKey := m.NewSpaceAccessRecord(rig.ref.SpaceID, rig.ref.ProjectID, "x", "x", &struct{}{}).Key()
		_ = userKey
		db.failGetKeys = map[string]error{}
		for _, id := range []string{testsupport4datatug.MemberUID} {
			key := record.NewKeyWithID("users", id)
			db.failGetKeys[key.String()] = sentinel
		}
		err := facade4datatug.GuardAckAuthorityEvent(ctx, rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation, expected.State)
		if !errors.Is(err, sentinel) {
			t.Fatalf("ack member proof fault = %v, want sentinel", err)
		}
		eventGuardAckAbsent(t, rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
	})

	t.Run("ack_membership_and_binding_mismatch", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		ctx := eventGuardDeliveryCtx(rig.fixture.DB)
		for _, mode := range []struct {
			name   string
			mutate func(*contract4contactus.ContactAuthorityEvent)
		}{
			{name: "binding", mutate: func(e *contract4contactus.ContactAuthorityEvent) {
				e.BindingGeneration = fixtureEpoch("ack", "binding", "other")
			}},
			{name: "membership", mutate: func(e *contract4contactus.ContactAuthorityEvent) {
				e.MembershipGeneration = fixtureEpoch("ack", "membership", "other")
			}},
			{name: "contact", mutate: func(e *contract4contactus.ContactAuthorityEvent) { e.ContactID = "different_contact" }},
		} {
			t.Run(mode.name, func(t *testing.T) {
				event := rig.event
				mode.mutate(&event)
				err := facade4datatug.GuardAckAuthorityEvent(ctx, rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, event, rig.grant.Generation, "admitted")
				if code := eventGuardErrorCode(t, err); code != "conflict" {
					t.Fatalf("ack %s mismatch = %q (%v), want conflict", mode.name, code, err)
				}
				eventGuardAckAbsent(t, rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
			})
		}
	})

	t.Run("ack_authority_and_project_read_faults", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			key  func(*eventGuardNativeRig) *record.Key
		}{
			{name: "authority", key: func(rig *eventGuardNativeRig) *record.Key {
				return m.NewSpaceAccessRecord(rig.ref.SpaceID, rig.ref.ProjectID, "spaceGrantCommands", "authority", &struct{}{}).Key()
			}},
			{name: "project", key: func(rig *eventGuardNativeRig) *record.Key {
				r, _ := m.NewSharedLinkedProjectRecord(rig.ref.SpaceID, rig.ref.ProjectID)
				return r.Key()
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db := &eventGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
				rig := eventGuardNewNativeRig(t, db)
				sentinel := errors.New("ack read sentinel")
				db.failGetKeys = eventGuardArmKey(nil, tc.key(rig), sentinel)
				err := facade4datatug.GuardAckAuthorityEvent(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation, "admitted")
				if !errors.Is(err, sentinel) {
					t.Fatalf("ack %s read fault = %v, want sentinel", tc.name, err)
				}
				eventGuardAckAbsent(t, rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
			})
		}
	})

	t.Run("ack_corrupt_project_epoch_and_root_blank", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		ctx := eventGuardDeliveryCtx(rig.fixture.DB)
		setProjectLifecycleEpoch(t, rig.fixture, "not-a-canonical-epoch")
		err := facade4datatug.GuardAckAuthorityEvent(ctx, rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation, "admitted")
		if code := eventGuardErrorCode(t, err); code != "conflict" {
			t.Fatalf("corrupt project epoch ack = %q (%v), want conflict", code, err)
		}
		eventGuardAckAbsent(t, rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)

		rig2 := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		admitGuardBlankRoot(t, rig2.fixture, rig2.team.ID)
		err = facade4datatug.GuardAckAuthorityEvent(eventGuardDeliveryCtx(rig2.fixture.DB), rig2.fixture.Service, testsupport4datatug.MemberUID, rig2.ref, rig2.event, rig2.grant.Generation, "admitted")
		if code := eventGuardErrorCode(t, err); code != "conflict" {
			t.Fatalf("blank root ack = %q (%v), want conflict", code, err)
		}
		eventGuardAckAbsent(t, rig2.fixture.DB, rig2.ref, rig2.event, rig2.grant.Generation)
	})

	t.Run("ack_slot_revoked_or_generation_mismatch", func(t *testing.T) {
		rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
		evalGuardMutateState(t, rig.fixture.DB, rig.ref, func(state *evalGuardGrantState) {
			slot := state.Slots[rig.team.ID]
			slot.Revoked = true
			state.Slots[rig.team.ID] = slot
		})
		err := facade4datatug.GuardAckAuthorityEvent(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation, "admitted")
		if code := eventGuardErrorCode(t, err); code != "conflict" {
			t.Fatalf("revoked slot ack = %q (%v), want conflict", code, err)
		}
		eventGuardAckAbsent(t, rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
	})

	t.Run("ack_current_row_corruptions", func(t *testing.T) {
		probe := func(rig *eventGuardNativeRig) m.SpaceGrantAdmission {
			return eventGuardExpectedAdmission(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
		}
		// Raw admission Get fault.
		t.Run("get_fault", func(t *testing.T) {
			db := &eventGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
			rig := eventGuardNewNativeRig(t, db)
			expected := probe(rig)
			sentinel := errors.New("ack admission get sentinel")
			db.failGetKeys = eventGuardArmKey(nil, m.NewSpaceAccessRecordRaw(rig.ref.SpaceID, rig.ref.ProjectID, "spaceGrantAdmissions", expected.Key(), &m.SpaceGrantAdmission{}).Key(), sentinel)
			err := facade4datatug.GuardAckAuthorityEvent(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation, "admitted")
			if !errors.Is(err, sentinel) {
				t.Fatalf("ack admission get error = %v, want sentinel", err)
			}
			eventGuardAckAbsent(t, rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
		})
		t.Run("corrupt_identity", func(t *testing.T) {
			rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
			expected := probe(rig)
			stored, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected)
			if err != nil {
				t.Fatal(err)
			}
			stored.AdmissionIdentity = "corrupt-ack-identity"
			if err = rig.fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return tx.Set(ctx, m.NewSpaceAccessRecordRaw(rig.ref.SpaceID, rig.ref.ProjectID, "spaceGrantAdmissions", expected.Key(), &stored))
			}); err != nil {
				t.Fatal(err)
			}
			err = facade4datatug.GuardAckAuthorityEvent(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation, "admitted")
			if code := eventGuardErrorCode(t, err); code != "conflict" {
				t.Fatalf("corrupt identity ack = %q (%v), want conflict", code, err)
			}
			after, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected)
			if e != nil || after.AdmissionIdentity != "corrupt-ack-identity" {
				t.Fatalf("failed ack repaired the corrupt row: %+v (%v)", after, e)
			}
		})
		t.Run("rewritten_membership_tuple", func(t *testing.T) {
			rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
			expected := probe(rig)
			stored, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected)
			if err != nil {
				t.Fatal(err)
			}
			key := expected.Key()
			stored.MembershipGeneration = fixtureEpoch("ack", "rewritten", "membership")
			stored.Seal()
			if err = rig.fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return tx.Set(ctx, m.NewSpaceAccessRecordRaw(rig.ref.SpaceID, rig.ref.ProjectID, "spaceGrantAdmissions", key, &stored))
			}); err != nil {
				t.Fatal(err)
			}
			err = facade4datatug.GuardAckAuthorityEvent(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation, "admitted")
			if code := eventGuardErrorCode(t, err); code != "conflict" {
				t.Fatalf("rewritten tuple ack = %q (%v), want conflict", code, err)
			}
		})
		t.Run("stored_state_differs_from_expected_tuple", func(t *testing.T) {
			rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
			expected := probe(rig)
			// Persist the exact expected current tuple first so only the decision
			// state can differ at the full-record comparison.
			if err := rig.fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return tx.Set(ctx, m.NewSpaceAccessRecordRaw(rig.ref.SpaceID, rig.ref.ProjectID, "spaceGrantAdmissions", expected.Key(), &expected))
			}); err != nil {
				t.Fatal(err)
			}
			stored := expected
			stored.State = "blocked"
			stored.Seal()
			if err := rig.fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return tx.Set(ctx, m.NewSpaceAccessRecordRaw(rig.ref.SpaceID, rig.ref.ProjectID, "spaceGrantAdmissions", expected.Key(), &stored))
			}); err != nil {
				t.Fatal(err)
			}
			err := facade4datatug.GuardAckAuthorityEvent(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation, "admitted")
			if code := eventGuardErrorCode(t, err); code != "conflict" {
				t.Fatalf("full-record mismatch ack = %q (%v), want conflict", code, err)
			}
			after, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected)
			if e != nil || after != stored {
				t.Fatalf("full-record refused ack changed the blocked row: %+v (%v)", after, e)
			}
		})

		t.Run("stored_blocked_state", func(t *testing.T) {
			rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
			expected := probe(rig)
			stored, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected)
			if err != nil {
				t.Fatal(err)
			}
			stored.State = "blocked"
			stored.Seal()
			if err = rig.fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return tx.Set(ctx, m.NewSpaceAccessRecordRaw(rig.ref.SpaceID, rig.ref.ProjectID, "spaceGrantAdmissions", expected.Key(), &stored))
			}); err != nil {
				t.Fatal(err)
			}
			written, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected)
			if e != nil || written.State != "blocked" {
				t.Fatalf("blocked row was not persisted: %+v (%v)", written, e)
			}
			err = facade4datatug.GuardAckAuthorityEvent(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation, "admitted")
			if code := eventGuardErrorCode(t, err); code != "conflict" {
				t.Fatalf("blocked stored state ack = %q (%v), want conflict", code, err)
			}
			after, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected)
			if e != nil || after.State != "blocked" {
				t.Fatalf("failed ack changed the blocked row: %+v (%v)", after, e)
			}
		})
	})

	t.Run("refusal_ack_residuals", func(t *testing.T) {
		setup := func(t *testing.T) (*eventGuardNativeRig, m.SpaceGrantAdmission) {
			rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
			eventGuardSuppressContact(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID)
			probe := eventGuardAdmissionRef(rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
			refusal, err := eventGuardReadAdmission(rig.fixture.DB, rig.ref, probe)
			if err != nil {
				t.Fatal(err)
			}
			return rig, refusal
		}

		t.Run("member_proof_read_fault", func(t *testing.T) {
			db := &eventGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
			rig := eventGuardNewNativeRig(t, db)
			eventGuardSuppressContact(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID)
			sentinel := errors.New("refusal member read sentinel")
			db.failGetKeys = eventGuardArmKey(nil, record.NewKeyWithID("users", testsupport4datatug.MemberUID), sentinel)
			err := facade4datatug.GuardAckAuthorityRefusal(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation)
			if !errors.Is(err, sentinel) {
				t.Fatalf("refusal member fault = %v, want sentinel", err)
			}
			eventGuardAckAbsent(t, rig.fixture.DB, rig.ref, rig.event, rig.grant.Generation)
		})

		t.Run("contact_mismatch", func(t *testing.T) {
			rig, _ := setup(t)
			event := rig.event
			event.ContactID = "different_contact"
			err := facade4datatug.GuardAckAuthorityRefusal(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, event, rig.grant.Generation)
			if code := eventGuardErrorCode(t, err); code != "conflict" {
				t.Fatalf("refusal contact mismatch = %q (%v)", code, err)
			}
		})

		t.Run("authority_read_fault", func(t *testing.T) {
			db := &eventGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
			rig := eventGuardNewNativeRig(t, db)
			eventGuardSuppressContact(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID)
			sentinel := errors.New("refusal authority read sentinel")
			authorityKey := m.NewSpaceAccessRecord(rig.ref.SpaceID, rig.ref.ProjectID, "spaceGrantCommands", "authority", &struct{}{}).Key()
			db.failGetKeys = eventGuardArmKey(nil, authorityKey, sentinel)
			err := facade4datatug.GuardAckAuthorityRefusal(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation)
			if !errors.Is(err, sentinel) {
				t.Fatalf("refusal authority fault = %v, want sentinel", err)
			}
		})

		t.Run("slot_revoked", func(t *testing.T) {
			rig, refusal := setup(t)
			evalGuardMutateState(t, rig.fixture.DB, rig.ref, func(state *evalGuardGrantState) {
				slot := state.Slots[rig.team.ID]
				slot.Revoked = true
				state.Slots[rig.team.ID] = slot
			})
			err := facade4datatug.GuardAckAuthorityRefusal(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation)
			if code := eventGuardErrorCode(t, err); code != "conflict" {
				t.Fatalf("revoked slot refusal ack = %q (%v)", code, err)
			}
			after, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, refusal)
			if e != nil || after != refusal {
				t.Fatalf("failed slot refusal changed the row: %+v (%v)", after, e)
			}
		})

		t.Run("current_row_get_fault", func(t *testing.T) {
			db := &eventGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
			rig := eventGuardNewNativeRig(t, db)
			eventGuardSuppressContact(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID)
			probe := eventGuardAdmissionRef(rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
			sentinel := errors.New("refusal row read sentinel")
			failureKey := eventGuardAdmissionRef(rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
			_ = failureKey
			db.failGetKeys = eventGuardArmKey(nil, m.NewSpaceAccessRecordRaw(rig.ref.SpaceID, rig.ref.ProjectID, "spaceGrantAdmissions", probe.Key(), &m.SpaceGrantAdmission{}).Key(), sentinel)
			err := facade4datatug.GuardAckAuthorityRefusal(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation)
			if !errors.Is(err, sentinel) {
				t.Fatalf("refusal row read fault = %v, want sentinel", err)
			}
		})

		t.Run("corrupt_raw_identity", func(t *testing.T) {
			rig, refusal := setup(t)
			refusalProbe := eventGuardAdmissionRef(rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
			key := refusalProbe.Key()
			refusal.AdmissionIdentity = "corrupt-refusal-identity"
			if err := rig.fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return tx.Set(ctx, m.NewSpaceAccessRecordRaw(rig.ref.SpaceID, rig.ref.ProjectID, "spaceGrantAdmissions", key, &refusal))
			}); err != nil {
				t.Fatal(err)
			}
			err := facade4datatug.GuardAckAuthorityRefusal(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation)
			if code := eventGuardErrorCode(t, err); code != "conflict" {
				t.Fatalf("corrupt refusal identity = %q (%v)", code, err)
			}
		})

		t.Run("admitted_row_is_not_a_refusal", func(t *testing.T) {
			rig := eventGuardNewNativeRig(t, sneatcoretesting.NewMemoryDB())
			expected := eventGuardExpectedAdmission(t, rig.fixture, rig.ref, rig.team.ID, rig.team.MemberContactID, rig.grant.Generation)
			before, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected)
			if e != nil {
				t.Fatal(e)
			}
			err := facade4datatug.GuardAckAuthorityRefusal(eventGuardDeliveryCtx(rig.fixture.DB), rig.fixture.Service, testsupport4datatug.MemberUID, rig.ref, rig.event, rig.grant.Generation)
			if code := eventGuardErrorCode(t, err); code != "conflict" {
				t.Fatalf("admitted row refusal ack = %q (%v)", code, err)
			}
			after, e := eventGuardReadAdmission(rig.fixture.DB, rig.ref, expected)
			if e != nil || after != before {
				t.Fatalf("refused admitted row changed: %+v (%v)", after, e)
			}
		})
	})

	t.Run("change_contact_retained_owner_read_fault", func(t *testing.T) {
		fixture := testsupport4datatug.NewProtectedProject(t)
		ref := grantProjectRef(fixture)
		sentinel := errors.New("retained owner contact read sentinel")
		ownerRef := evalGuardContactRef(testsupport4datatug.SpaceID, testsupport4datatug.OwnerContactID)
		req := evalGuardContactRequest(ref, m.SpaceAccessSetContactRoles, testsupport4datatug.SpaceID, testsupport4datatug.MemberContactID, []string{"viewer"})
		err := facade4datatug.GuardRunWithContactRefFault(t, fixture.Service, ownerRef, 2, sentinel, func() error {
			_, e := fixture.Service.PreviewSpaceAccess(evalGuardOwnerContext(), testsupport4datatug.OwnerUID, req)
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("retained owner read fault = %v, want sentinel", err)
		}
	})
}

var _ = slices.Contains[[]string, string]
var _ = coretypes.SpaceID("")
var _ = time.Now
