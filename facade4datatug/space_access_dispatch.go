package facade4datatug

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

// verifyQueryProjectWriteServiceFn and verifyCloudProjectWriteFn are test-only
// negative fault ports over the existing real service checks. Their defaults are
// the exact methods; tests replace them only to prove error propagation after a
// genuine access decision.
var (
	verifyQueryProjectWriteServiceFn = (*SharedProjectService).verifyQueryProjectWriteService
	verifyCloudProjectWriteFn        = (*SharedProjectService).verifyCloudProjectWrite
)

type spaceAccessDispatchRecord struct {
	Operation m.SpaceAccessOperation
	Authority string
	ExpiresAt time.Time
	Consumed  bool
}

func (s *SharedProjectService) spaceDispatchAuthority(ctx context.Context, tx dal.ReadTransaction, op m.SpaceAccessOperation) (string, bool, error) {
	if op.ActorID == "" || op.ProjectRef.Validate() != nil || op.ProjectRef.StoreID != m.FirestoreStoreID || op.ProjectRef.SpaceID == "" || op.SourceID == "" || len(op.SourceID) > 512 || m.ValidateSharedProjectIdentifier(op.OperationID) != nil || len(op.RequestDigest) != 64 {
		return "", false, spaceAccessError("denied")
	}
	ref := nativeProjectSpaceRef(op.ProjectRef)
	r, p := m.NewSharedLinkedProjectRecord(op.ProjectRef.SpaceID, op.ProjectRef.ProjectID)
	if err := tx.Get(ctx, r); err != nil {
		return "", false, err
	}
	if !managedSpaceProject(p) {
		access, err := s.readProjectAccessAdmittingPrivateOwner(ctx, tx, op.ActorID, op.ProjectRef.SpaceID, op.ProjectRef.ProjectID, op.RequiresWrite)
		if err != nil {
			return "", false, err
		}
		// readProjectAccessAdmittingPrivateOwner already refuses !CanRun and a
		// write without CanSave on this exact immutable access value.
		if op.RequiresWrite {
			if err = verifyQueryProjectWriteServiceFn(s, ctx, tx, access, s.now().UTC()); err != nil {
				return "", false, err
			}
		}
		return "", false, nil
	}
	// A malformed nonempty project incarnation is corruption, not legacy blank
	// evidence, and is never eligible for any managed route. A blank value is
	// deliberately NOT rejected here: the independent direct Cloud owner route
	// must remain executable until a real managed basis is activated.
	if p.ProjectLifecycleEpoch != "" && !validProjectLifecycleEpoch(p.ProjectLifecycleEpoch) {
		return "", true, spaceAccessError("denied")
	}
	access, roles, bases, err := s.nativeSpaceProjectAccessWithBases(ctx, tx, op.ActorID, ref, p, op.RequiresWrite)
	if err != nil {
		return "", true, err
	}
	_, state, err := readSpaceAccessState(ctx, tx, ref)
	if err != nil {
		return "", true, err
	}
	// Root lifecycle proofs and the project incarnation bind only the
	// Space-derived bases that actually contributed authority. A list-only
	// association, or an unrelated Space whose root is missing/corrupt, must
	// not veto an independently valid direct or other-Space basis.
	applicable := map[string]bool{}
	for _, basis := range bases {
		if basis.Kind == "space" && basis.SpaceID != "" && len(basis.Roles) > 0 {
			applicable[basis.SpaceID] = true
		}
	}
	spaces := make([]string, 0, len(applicable))
	for id := range applicable {
		spaces = append(spaces, id)
	}
	sort.Strings(spaces)
	rootProofs := []spaceRootLifecycleProof{}
	if len(spaces) > 0 {
		// Space-derived evidence is epoch-dependent. Only readSpaceDerivedRolesMode
		// appends Kind=space bases, and it returns none when the same immutable
		// project lifecycle epoch is invalid, so an applicable basis implies a
		// valid epoch here.
		if rootProofs, err = s.readSpaceRootProofs(ctx, tx, spaces...); err != nil {
			return "", true, err
		}
	}
	funding := spaceAccessFunding{Kind: "independent_direct"}
	if access.cloud != nil {
		if op.RequiresWrite {
			if err = verifyCloudProjectWriteFn(s, ctx, tx, access, s.now().UTC()); err != nil {
				return "", true, err
			}
		}
	} else {
		funding, err = s.spaceAccessFunding(ctx, tx, ref, p)
		if err != nil {
			return "", true, err
		}
	}
	b, _ := json.Marshal([]any{op, p.WithRelatedAndIDs, p.LinkageRevision, p.ProjectLifecycleEpoch, state, roles, bases, funding, rootProofs, m.SpaceAccessPolicyVersion})
	return m.SpaceAccessIdentity(string(b)), true, nil
}

func (s *SharedProjectService) IssueSpaceAccessDispatchTicket(ctx context.Context, op m.SpaceAccessOperation) (m.SpaceAccessDispatchTicket, error) {
	s.drainSpaceAccessBeforeRead(ctx, op.ActorID, op.ProjectRef.SpaceID, op.ProjectRef.ProjectID)
	var out m.SpaceAccessDispatchTicket
	if s == nil || s.db == nil || s.now == nil {
		return out, spaceAccessError("unavailable")
	}
	id := m.SpaceAccessIdentity("dispatch", op.ActorID, op.ProjectRef.SpaceID, op.ProjectRef.ProjectID, op.SourceID, op.OperationID)
	err := s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		authority, fenced, err := s.spaceDispatchAuthority(ctx, tx, op)
		if err != nil {
			return err
		}
		if !fenced {
			out = m.SpaceAccessDispatchTicket{}
			return nil
		}
		existing := new(spaceAccessDispatchRecord)
		existingRecord := m.NewSpaceAccessRecord(op.ProjectRef.SpaceID, op.ProjectRef.ProjectID, "spaceGrantCommands", "dispatch_"+id, existing)
		if e := tx.Get(ctx, existingRecord); e == nil {
			if existing.Operation != op || existing.Authority != authority || existing.Consumed || !s.now().UTC().Before(existing.ExpiresAt) {
				return spaceAccessError("conflict")
			}
			out = m.SpaceAccessDispatchTicket{ID: id, Fenced: true}
			return nil
		} else if !record.IsNotFound(e) {
			return e
		}
		ticket := &spaceAccessDispatchRecord{Operation: op, Authority: authority, ExpiresAt: s.now().UTC().Add(5 * time.Second)}
		if err = tx.Set(ctx, m.NewSpaceAccessRecord(op.ProjectRef.SpaceID, op.ProjectRef.ProjectID, "spaceGrantCommands", "dispatch_"+id, ticket)); err != nil {
			return err
		}
		out = m.SpaceAccessDispatchTicket{ID: id, Fenced: true}
		return nil
	})
	return out, err
}

// Consumption is the final accepted-operation fence. It commits current role,
// membership, binding, capacity/grant and paid-source revisions immediately
// before the executing host dispatches its single native query. A ticket cannot
// authorize another actor/source/operation, be replayed, or survive revocation
// committed before this fence. Later revocation cannot cancel an accepted
// external operation; the existing Core result handoff still checks release.
func (s *SharedProjectService) ConsumeSpaceAccessDispatchTicket(ctx context.Context, op m.SpaceAccessOperation, ticket m.SpaceAccessDispatchTicket) error {
	return s.consumeSpaceAccessDispatchTicket(ctx, op, ticket, nil)
}

// consumeSpaceAccessDispatchTicket is the private source-bound variant. The
// source policy callback runs inside the ORIGINAL consuming transaction,
// before any write and before the Fenced:false early return, so a source,
// publication, environment, membership or plan change committed before the
// acceptance point denies the dispatch.
func (s *SharedProjectService) consumeSpaceAccessDispatchTicket(ctx context.Context, op m.SpaceAccessOperation, ticket m.SpaceAccessDispatchTicket, sourceCheck func(context.Context, dal.ReadwriteTransaction) error) error {
	if s == nil || s.db == nil || s.now == nil {
		return spaceAccessError("unavailable")
	}
	return s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		authority, fenced, err := s.spaceDispatchAuthority(ctx, tx, op)
		if err != nil {
			return err
		}
		if sourceCheck != nil {
			if err = sourceCheck(ctx, tx); err != nil {
				return err
			}
		}
		if !fenced {
			if ticket.Fenced || ticket.ID != "" {
				return spaceAccessError("conflict")
			}
			return nil
		}
		if !ticket.Fenced || m.ValidateSharedProjectIdentifier(ticket.ID) != nil {
			return spaceAccessError("denied")
		}
		stored := new(spaceAccessDispatchRecord)
		r := m.NewSpaceAccessRecord(op.ProjectRef.SpaceID, op.ProjectRef.ProjectID, "spaceGrantCommands", "dispatch_"+ticket.ID, stored)
		if err = tx.Get(ctx, r); err != nil {
			return spaceAccessError("denied")
		}
		if stored.Operation != op || stored.Authority != authority || stored.Consumed || !s.now().UTC().Before(stored.ExpiresAt) {
			return spaceAccessError("conflict")
		}
		// This shared authority write serializes the final acceptance with a grant
		// revocation/admission edit even when both started from an older snapshot.
		sr, state, err := readSpaceAccessState(ctx, tx, nativeProjectSpaceRef(op.ProjectRef))
		if err != nil {
			return err
		}
		stored.Consumed = true
		state.Revision++
		if err = tx.Set(ctx, sr); err != nil {
			return err
		}
		return tx.Set(ctx, r)
	})
}
