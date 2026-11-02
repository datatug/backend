package facade4datatug

import (
	"context"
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
		if len(ids) > m.SpaceAccessMaxGrants {
			return spaceAccessError("grant_map_limit")
		}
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
			return err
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
		slot := authority.Slots[event.SpaceID]
		if slot.Revoked || slot.Generation != delivery.Generation {
			return spaceAccessError("conflict")
		}
		expected := m.SpaceGrantAdmission{OwningSpaceID: project.SpaceID, ProjectID: project.ProjectID, GranteeSpaceID: event.SpaceID, GrantGeneration: delivery.Generation, MembershipGeneration: event.MembershipGeneration, BindingGeneration: event.BindingGeneration, ContactSpaceID: event.SpaceID, ContactID: event.ContactID, State: result}
		key := expected.Key()
		stored := new(m.SpaceGrantAdmission)
		if err = tx.Get(ctx, m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantAdmissions", key, stored)); err != nil {
			return err
		}
		if *stored != expected {
			return spaceAccessError("conflict")
		}
		ack := &spaceAuthorityAck{EventID: event.ID(), AdmissionIdentity: expected.AdmissionIdentity, State: result, GrantGeneration: delivery.Generation}
		return tx.Set(ctx, m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantCommands", m.SpaceAccessIdentity("authority_event", event.ID(), fmtGeneration(delivery.Generation)), ack))
	})
}

// Best-effort delivery does not weaken the readonly authorization that follows:
// an unavailable basis stays denied while independent direct/other bases work.
func (s *SharedProjectService) drainSpaceAccessBeforeRead(ctx context.Context, actor, space, project string) {
	_ = s.DrainSpaceAccessEvents(ctx, actor, m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: space, ProjectID: project})
}
