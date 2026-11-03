package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contract4contactus"
	contactdal "github.com/sneat-co/sneat-ext-contracts/contactus/dal4contactus"
	"github.com/sneat-co/sneat-go-core/facade"
	"strconv"
)

type spaceAuthorityDelivery struct {
	Event      contract4contactus.ContactAuthorityEvent
	Generation int64
}
type spaceAuthorityAck struct {
	EventID, AdmissionIdentity, State string
	GrantGeneration                   int64
}

// DrainSpaceAccessEvents is a bounded, replay-safe product delivery boundary.
// Native events are immutable evidence, never permissions. Admissions commit
// in their own transaction BEFORE a separate durable product acknowledgement.
func (s *SharedProjectService) DrainSpaceAccessEvents(ctx context.Context, actor string, project m.TeamProjectRef) error {
	if s == nil || s.db == nil || actor == "" || project.Validate() != nil || project.SpaceID == "" || project.StoreID != m.FirestoreStoreID {
		return spaceAccessError("denied")
	}
	deliveries := []spaceAuthorityDelivery{}
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, p := m.NewSharedLinkedProjectRecord(project.SpaceID, project.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		if !managedSpaceProject(p) || p.Archived != nil {
			return nil
		}
		ref := nativeProjectSpaceRef(project)
		_, state, err := readSpaceAccessState(ctx, tx, ref)
		if err != nil {
			return err
		}
		ids, err := projectSpaceIDs(p)
		if err != nil {
			return err
		}
		// projectSpaceIDs already rejects a grant map above the same bound, so
		// no successful read can return an oversized ids slice here.
		for _, id := range ids {
			slot := state.Slots[id]
			if slot.Revoked || slot.Generation < 1 {
				continue
			}
			member, e := nativeSpaceMember(ctx, tx, id, actor)
			if e != nil {
				continue
			}
			event := contract4contactus.ContactAuthorityEvent{V: 1, SpaceID: id, ContactID: member.ContactID, UserID: actor, MembershipGeneration: member.MembershipGeneration, BindingGeneration: member.BindingGeneration, Status: "active", Member: true, ObservedAt: s.now().UTC()}
			er, e := contactdal.NewAuthorityEventRecord(event)
			if e != nil {
				continue
			}
			if e = tx.Get(ctx, er); e != nil {
				continue
			}
			stored, ok := er.Data().(*contract4contactus.ContactAuthorityEvent)
			if !ok || stored.Validate() != nil || stored.ID() != event.ID() {
				return spaceAccessError("conflict")
			}
			ack := new(spaceAuthorityAck)
			ar := m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantCommands", m.SpaceAccessIdentity("authority_event", event.ID(), fmtGeneration(slot.Generation)), ack)
			if tx.Get(ctx, ar) == nil && ack.EventID == event.ID() && ack.GrantGeneration == slot.Generation {
				continue
			}
			deliveries = append(deliveries, spaceAuthorityDelivery{Event: *stored, Generation: slot.Generation})
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, delivery := range deliveries {
		commandCtx := facade.NewContextWithUserID(ctx, actor)
		state, err := s.admitSpaceAccessEvent(commandCtx, actor, project, delivery.Event.SpaceID, &delivery.Event, delivery.Generation)
		if err != nil {
			var refused *SpaceAccessError
			if errors.As(err, &refused) && refused.Code == "readmission_required" {
				// A refused replay is a terminal delivery outcome for this event:
				// preserve the refusal decision and keep the event acknowledged so a
				// suppressed row cannot make ordinary independent bases fail.
				if ackErr := s.ackSpaceAuthorityRefusal(ctx, actor, project, delivery); ackErr != nil {
					return ackErr
				}
				continue
			}
			return err
		}
		if state == "suppressed" || state == "blocked" {
			// The replay matched the CURRENT refusal row. Acknowledge the event
			// while preserving the refusal decision; never ack it as access.
			if ackErr := s.ackSpaceAuthorityRefusal(ctx, actor, project, delivery); ackErr != nil {
				return ackErr
			}
			continue
		}
		// A crash here leaves the event unacknowledged. The next delivery reuses
		// the same current row, preserving blocked/suppressed states and capacity.
		err = s.ackSpaceAuthorityEvent(ctx, actor, project, delivery, state)
		if err != nil {
			return err
		}
	}
	return nil
}

func fmtGeneration(generation int64) string { return strconv.FormatInt(generation, 10) }
func (s *SharedProjectService) ackSpaceAuthorityEvent(ctx context.Context, actor string, project m.TeamProjectRef, delivery spaceAuthorityDelivery, result string) error {
	return s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		event := delivery.Event
		member, err := nativeSpaceMember(ctx, tx, event.SpaceID, actor)
		if err != nil {
			return err
		}
		if member.ContactID != event.ContactID || member.MembershipGeneration != event.MembershipGeneration || member.BindingGeneration != event.BindingGeneration {
			return spaceAccessError("conflict")
		}
		_, authority, err := readSpaceAccessState(ctx, tx, nativeProjectSpaceRef(project))
		if err != nil {
			return err
		}
		projectRecord, projectData := m.NewSharedLinkedProjectRecord(project.SpaceID, project.ProjectID)
		if err = tx.Get(ctx, projectRecord); err != nil {
			return err
		}
		if !validProjectLifecycleEpoch(projectData.ProjectLifecycleEpoch) {
			return spaceAccessError("conflict")
		}
		rootProof, err := s.readRootLifecycleProof(ctx, tx, event.SpaceID)
		if err != nil || rootProof.NeedsEnrollment || rootProof.LifecycleEpoch == "" {
			return spaceAccessError("conflict")
		}
		slot := authority.Slots[event.SpaceID]
		if slot.Revoked || slot.Generation != delivery.Generation {
			return spaceAccessError("conflict")
		}
		expected := m.SpaceGrantAdmission{OwningSpaceID: project.SpaceID, ProjectID: project.ProjectID, GranteeSpaceID: event.SpaceID, GrantGeneration: delivery.Generation, RootLifecycleEpoch: rootProof.LifecycleEpoch, ProjectLifecycleEpoch: projectData.ProjectLifecycleEpoch, MembershipGeneration: event.MembershipGeneration, BindingGeneration: event.BindingGeneration, ContactSpaceID: event.SpaceID, ContactID: event.ContactID, State: result}
		// Seal the EXPECTED admission explicitly before it is compared with the
		// raw stored row. Key() would otherwise seal it implicitly later.
		expected.Seal()
		key := expected.Key()
		stored := new(m.SpaceGrantAdmission)
		if err = tx.Get(ctx, m.NewSpaceAccessRecordRaw(project.SpaceID, project.ProjectID, "spaceGrantAdmissions", key, stored)); err != nil {
			return err
		}
		// Validate the RAW persisted identity/index before Key() can seal it.
		if stored.AdmissionIdentity != stored.Identity() || stored.GenerationIndex != m.SpaceAdmissionGenerationIndex(stored.OwningSpaceID, stored.ProjectID, stored.GranteeSpaceID, stored.GrantGeneration, stored.State) {
			return spaceAccessError("conflict")
		}
		storedProbe := *stored
		if storedProbe.Key() != key || stored.AdmissionIdentity != expected.AdmissionIdentity {
			return spaceAccessError("conflict")
		}
		if *stored != expected {
			return spaceAccessError("conflict")
		}
		ack := &spaceAuthorityAck{EventID: event.ID(), AdmissionIdentity: expected.AdmissionIdentity, State: result, GrantGeneration: delivery.Generation}
		return tx.Set(ctx, m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantCommands", m.SpaceAccessIdentity("authority_event", event.ID(), fmtGeneration(delivery.Generation)), ack))
	})
}

// ackSpaceAuthorityRefusal records a refused replay without changing the
// suppressed/blocked admission. It never converts the refusal into access and
// keeps the same event/generation acknowledgement key, so a later real native
// transition (which has a different event ID) is still delivered.
func (s *SharedProjectService) ackSpaceAuthorityRefusal(ctx context.Context, actor string, project m.TeamProjectRef, delivery spaceAuthorityDelivery) error {
	return s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		event := delivery.Event
		member, err := nativeSpaceMember(ctx, tx, event.SpaceID, actor)
		if err != nil {
			return err
		}
		if member.ContactID != event.ContactID {
			return spaceAccessError("conflict")
		}
		_, authority, err := readSpaceAccessState(ctx, tx, nativeProjectSpaceRef(project))
		if err != nil {
			return err
		}
		slot := authority.Slots[event.SpaceID]
		if slot.Revoked || slot.Generation != delivery.Generation {
			return spaceAccessError("conflict")
		}
		probe := m.SpaceGrantAdmission{OwningSpaceID: project.SpaceID, ProjectID: project.ProjectID, GranteeSpaceID: event.SpaceID, GrantGeneration: delivery.Generation, ContactSpaceID: event.SpaceID, ContactID: event.ContactID}
		key := probe.Key()
		stored := new(m.SpaceGrantAdmission)
		if err = tx.Get(ctx, m.NewSpaceAccessRecordRaw(project.SpaceID, project.ProjectID, "spaceGrantAdmissions", key, stored)); err != nil {
			return err
		}
		if stored.AdmissionIdentity != stored.Identity() || stored.GenerationIndex != m.SpaceAdmissionGenerationIndex(stored.OwningSpaceID, stored.ProjectID, stored.GranteeSpaceID, stored.GrantGeneration, stored.State) {
			return spaceAccessError("conflict")
		}
		storedProbe := *stored
		if storedProbe.Key() != key || stored.State != "suppressed" && stored.State != "blocked" {
			return spaceAccessError("conflict")
		}
		ack := &spaceAuthorityAck{EventID: event.ID(), AdmissionIdentity: stored.AdmissionIdentity, State: stored.State, GrantGeneration: delivery.Generation}
		return tx.Set(ctx, m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantCommands", m.SpaceAccessIdentity("authority_event", event.ID(), fmtGeneration(delivery.Generation)), ack))
	})
}

// Best-effort delivery does not weaken the readonly authorization that follows:
// an unavailable basis stays denied while independent direct/other bases work.
func (s *SharedProjectService) drainSpaceAccessBeforeRead(ctx context.Context, actor, space, project string) {
	_ = s.DrainSpaceAccessEvents(ctx, actor, m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: space, ProjectID: project})
}
