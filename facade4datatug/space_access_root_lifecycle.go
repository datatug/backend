package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

// spaceRootLifecycleProof is the ORIGINAL current native root proof used by
// previews and readonly comparisons. It deliberately records a missing legacy
// epoch as NeedsEnrollment instead of replacing it with random prepared values.
type spaceRootLifecycleProof struct {
	SpaceID         string `json:"spaceID"`
	SpaceType       string `json:"spaceType"`
	Status          string `json:"status"`
	LifecycleEpoch  string `json:"lifecycleEpoch"`
	NeedsEnrollment bool   `json:"needsEnrollment"`
}

func rootProofFromSnapshot(snapshot contract4spaceus.RootSpaceLifecycleSnapshot, needsEnrollment bool) spaceRootLifecycleProof {
	return spaceRootLifecycleProof{
		SpaceID:         string(snapshot.SpaceID),
		SpaceType:       string(snapshot.SpaceType),
		Status:          string(snapshot.Status),
		LifecycleEpoch:  snapshot.LifecycleEpoch,
		NeedsEnrollment: needsEnrollment,
	}
}

func knownRootSpaceStatus(status dbmodels.Status) bool {
	switch status {
	case dbmodels.StatusActive, dbmodels.StatusArchived, dbmodels.StatusDeleted, dbmodels.StatusDraft:
		return true
	default:
		return false
	}
}

// readRootLifecycleProof reads current native root lifecycle evidence in the
// supplied transaction. A missing legacy epoch is reported as an original
// proof state so previews remain eligible; it is never replaced with a random
// value here. A corrupt nonempty epoch fails closed.
func (s *SharedProjectService) readRootLifecycleProof(ctx context.Context, tx dal.ReadTransaction, spaceID string) (spaceRootLifecycleProof, error) {
	var proof spaceRootLifecycleProof
	if s == nil || s.rootLifecycle == nil || tx == nil || models4datatug.ValidateSharedProjectIdentifier(spaceID) != nil {
		return proof, spaceAccessError("unavailable")
	}
	snapshot, err := s.rootLifecycle.ReadRootSpaceLifecycleInSession(ctx, tx, coretypes.SpaceID(spaceID))
	if err == nil {
		if snapshot.Validate() != nil || string(snapshot.SpaceID) != spaceID {
			return proof, spaceAccessError("conflict")
		}
		return rootProofFromSnapshot(snapshot, false), nil
	}
	if !errors.Is(err, contract4spaceus.ErrRootSpaceLifecycleUnavailable) {
		return proof, err
	}
	// Legacy roots have no lifecycle epoch yet. Read only the raw native row so
	// the original absent-epoch state can be bound into preview/confirmation;
	// no minting policy is duplicated here.
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(spaceID))
	if readErr := tx.Get(ctx, space.Record); readErr != nil {
		return proof, readErr
	}
	if space.Data == nil || space.Data.LifecycleEpoch != "" {
		return proof, fmt.Errorf("%w: root Space lifecycle evidence is invalid", contract4spaceus.ErrRootSpaceLifecycleUnavailable)
	}
	spaceType := coretypes.CanonicalSpaceType(space.Data.Type)
	if !coretypes.IsValidSpaceType(spaceType) || !knownRootSpaceStatus(space.Data.Status) {
		return proof, fmt.Errorf("%w: root Space lifecycle evidence is invalid", contract4spaceus.ErrRootSpaceLifecycleUnavailable)
	}
	snapshot = contract4spaceus.RootSpaceLifecycleSnapshot{
		SpaceID:       coretypes.SpaceID(spaceID),
		SpaceType:     spaceType,
		ParentSpaceID: space.Data.ParentSpaceID,
		Status:        space.Data.Status,
	}
	return rootProofFromSnapshot(snapshot, true), nil
}

func (s *SharedProjectService) readSpaceRootProofs(ctx context.Context, tx dal.ReadTransaction, spaces ...string) ([]spaceRootLifecycleProof, error) {
	unique := map[string]bool{}
	for _, spaceID := range spaces {
		if models4datatug.ValidateSharedProjectIdentifier(spaceID) == nil {
			unique[spaceID] = true
		}
	}
	ids := make([]string, 0, len(unique))
	for spaceID := range unique {
		ids = append(ids, spaceID)
	}
	sort.Strings(ids)
	proofs := make([]spaceRootLifecycleProof, 0, len(ids))
	for _, spaceID := range ids {
		proof, err := s.readRootLifecycleProof(ctx, tx, spaceID)
		if err != nil {
			return nil, err
		}
		proofs = append(proofs, proof)
	}
	return proofs, nil
}

// spaceRootLifecyclePlanner prepares exactly one native legacy enrollment plan
// per distinct root in the ORIGINAL transaction, shares its Snapshot across the
// whole cohort, and applies it once after every read has completed.
type spaceRootLifecyclePlanner struct {
	authority contract4spaceus.RootSpaceLifecycleAuthority
	tx        dal.ReadwriteTransaction
	plans     map[string]contract4spaceus.PreparedRootSpaceLegacyLifecycleEnrollment
	snapshots map[string]contract4spaceus.RootSpaceLifecycleSnapshot
}

func newSpaceRootLifecyclePlanner(authority contract4spaceus.RootSpaceLifecycleAuthority, tx dal.ReadwriteTransaction) *spaceRootLifecyclePlanner {
	return &spaceRootLifecyclePlanner{authority: authority, tx: tx, plans: map[string]contract4spaceus.PreparedRootSpaceLegacyLifecycleEnrollment{}, snapshots: map[string]contract4spaceus.RootSpaceLifecycleSnapshot{}}
}

func (p *spaceRootLifecyclePlanner) prepare(ctx context.Context, spaceID string) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
	if snapshot, ok := p.snapshots[spaceID]; ok {
		return snapshot, nil
	}
	if p == nil || p.authority == nil || p.tx == nil || models4datatug.ValidateSharedProjectIdentifier(spaceID) != nil {
		return contract4spaceus.RootSpaceLifecycleSnapshot{}, spaceAccessError("unavailable")
	}
	plan, err := p.authority.PrepareRootSpaceLegacyLifecycleEnrollmentInTransaction(ctx, p.tx, contract4spaceus.RootSpaceLegacyLifecycleEnrollmentRequest{SpaceID: coretypes.SpaceID(spaceID)})
	if err != nil {
		return contract4spaceus.RootSpaceLifecycleSnapshot{}, err
	}
	if plan == nil {
		return contract4spaceus.RootSpaceLifecycleSnapshot{}, spaceAccessError("conflict")
	}
	snapshot := plan.Snapshot()
	if snapshot.Validate() != nil || string(snapshot.SpaceID) != spaceID {
		return contract4spaceus.RootSpaceLifecycleSnapshot{}, spaceAccessError("conflict")
	}
	p.plans[spaceID] = plan
	p.snapshots[spaceID] = snapshot
	return snapshot, nil
}

func (p *spaceRootLifecyclePlanner) apply(ctx context.Context) error {
	if p == nil {
		return nil
	}
	ids := make([]string, 0, len(p.plans))
	for spaceID := range p.plans {
		ids = append(ids, spaceID)
	}
	sort.Strings(ids)
	for _, spaceID := range ids {
		if err := p.plans[spaceID].Apply(ctx, p.tx); err != nil {
			return err
		}
	}
	return nil
}

// spaceContactAuthorityPlanner prepares one canonical Contactus enrollment per
// distinct contact. Snapshot() of a prepared plan resets NeedsEnrollment, so
// callers must keep the ORIGINAL proof separately.
type spaceContactAuthorityPlanner struct {
	tx        dal.ReadwriteTransaction
	plans     map[string]*dal4contactus.PreparedContactAuthorityEnrollment
	snapshots map[string]dal4contactus.MemberAuthority
}

func newSpaceContactAuthorityPlanner(tx dal.ReadwriteTransaction) *spaceContactAuthorityPlanner {
	return &spaceContactAuthorityPlanner{tx: tx, plans: map[string]*dal4contactus.PreparedContactAuthorityEnrollment{}, snapshots: map[string]dal4contactus.MemberAuthority{}}
}

func contactPlanKey(spaceID, contactID string) string { return spaceID + "/" + contactID }

// prepareContactAuthorityEnrollment is a test-only fault port. Its default is
// the exact native Contactus prepare; tests replace it only to exercise the
// defensive prepare-error guard without changing the real default.
var prepareContactAuthorityEnrollment = dal4contactus.PrepareContactAuthorityEnrollment

func (p *spaceContactAuthorityPlanner) prepare(ctx context.Context, spaceID, contactID, userID string) (dal4contactus.MemberAuthority, error) {
	key := contactPlanKey(spaceID, contactID)
	if snapshot, ok := p.snapshots[key]; ok {
		if snapshot.UserID != userID {
			return dal4contactus.MemberAuthority{}, spaceAccessError("conflict")
		}
		return snapshot, nil
	}
	if p == nil || p.tx == nil || models4datatug.ValidateSharedProjectIdentifier(spaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(contactID) != nil || userID == "" {
		return dal4contactus.MemberAuthority{}, spaceAccessError("denied")
	}
	plan, err := prepareContactAuthorityEnrollment(ctx, p.tx, coretypes.SpaceID(spaceID), contactID, userID)
	if err != nil {
		return dal4contactus.MemberAuthority{}, err
	}
	if plan == nil {
		return dal4contactus.MemberAuthority{}, spaceAccessError("conflict")
	}
	snapshot := plan.Snapshot()
	if snapshot.SpaceID != spaceID || snapshot.ContactID != contactID || snapshot.UserID != userID || snapshot.NeedsEnrollment {
		return dal4contactus.MemberAuthority{}, spaceAccessError("conflict")
	}
	p.plans[key] = plan
	p.snapshots[key] = snapshot
	return snapshot, nil
}

func (p *spaceContactAuthorityPlanner) apply(ctx context.Context) error {
	if p == nil {
		return nil
	}
	keys := make([]string, 0, len(p.plans))
	for key := range p.plans {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	plans := make([]*dal4contactus.PreparedContactAuthorityEnrollment, 0, len(keys))
	for _, key := range keys {
		plans = append(plans, p.plans[key])
	}
	// Native batch: plans for the same Contactus space module are unioned and
	// written once. Independent Apply calls would lose every earlier member of
	// the cohort because each plan holds its own pre-write module snapshot.
	return dal4contactus.ApplyContactAuthorityEnrollmentPlans(ctx, plans...)
}

type spaceAccessEnrollment struct {
	roots    *spaceRootLifecyclePlanner
	contacts *spaceContactAuthorityPlanner
}

func newSpaceAccessEnrollment(s *SharedProjectService, tx dal.ReadwriteTransaction) *spaceAccessEnrollment {
	return &spaceAccessEnrollment{roots: newSpaceRootLifecyclePlanner(s.rootLifecycle, tx), contacts: newSpaceContactAuthorityPlanner(tx)}
}

// applySpaceAccessEnrollment is a test-only fault port over the real native
// apply. Its default is the exact method; tests replace it only to exercise
// the defensive apply-error guard.
var applySpaceAccessEnrollment = (*spaceAccessEnrollment).apply

func (e *spaceAccessEnrollment) apply(ctx context.Context) error {
	if e == nil {
		return nil
	}
	if err := e.roots.apply(ctx); err != nil {
		return err
	}
	return e.contacts.apply(ctx)
}

// validProjectLifecycleEpoch accepts only the canonical opaque 128-bit
// lowercase epoch produced by supported native project creation. A blank
// legacy value is not authorized as evidence; callers initialize it explicitly
// only inside a managed create/grant/admission write path.
func validProjectLifecycleEpoch(epoch string) bool {
	return models4datatug.ValidateProjectLifecycleEpoch(epoch) == nil
}

func (p *spaceRootLifecyclePlanner) snapshot(spaceID string) (contract4spaceus.RootSpaceLifecycleSnapshot, bool) {
	if p == nil {
		return contract4spaceus.RootSpaceLifecycleSnapshot{}, false
	}
	snapshot, ok := p.snapshots[spaceID]
	return snapshot, ok
}

func (p *spaceContactAuthorityPlanner) contactSnapshot(spaceID, contactID string) (dal4contactus.MemberAuthority, bool) {
	if p == nil {
		return dal4contactus.MemberAuthority{}, false
	}
	snapshot, ok := p.snapshots[contactPlanKey(spaceID, contactID)]
	return snapshot, ok
}

// prepareSpaceAccessEnrollment performs every metadata-enrollment read before
// the caller starts writing. It never applies a plan.
func (s *SharedProjectService) prepareSpaceAccessEnrollment(ctx context.Context, tx dal.ReadwriteTransaction, snap *spaceAccessSnapshot) error {
	enrollment := newSpaceAccessEnrollment(s, tx)
	if snap.Request.ContactIntent() {
		if snap.Request.Intent == models4datatug.SpaceAccessReadmitContact && snap.ReadmitMember != nil {
			member := *snap.ReadmitMember
			if _, err := enrollment.roots.prepare(ctx, member.SpaceID); err != nil {
				return err
			}
			if _, err := enrollment.contacts.prepare(ctx, member.SpaceID, member.ContactID, member.UserID); err != nil {
				return err
			}
		}
	} else if len(snap.Roles) > 0 {
		spaces := []string{snap.Request.GranteeSpaceID}
		for _, member := range snap.Cohort {
			spaces = append(spaces, member.SpaceID)
		}
		for _, spaceID := range spaces {
			if _, err := enrollment.roots.prepare(ctx, spaceID); err != nil {
				return err
			}
		}
		for _, member := range snap.Cohort {
			if _, err := enrollment.contacts.prepare(ctx, member.SpaceID, member.ContactID, member.UserID); err != nil {
				return err
			}
		}
	}
	snap.Enrollment = enrollment
	return nil
}

func (s *SharedProjectService) writeProjectLifecycleEpoch(ctx context.Context, tx dal.ReadwriteTransaction, ref contract4linkage.RelationshipEntityRef, project *models4datatug.SharedLinkedProject) error {
	r, _ := models4datatug.NewSharedLinkedProjectRecord(string(ref.SpaceID), ref.ItemRef.ItemID)
	return tx.Update(ctx, r.Key(), []update.Update{update.ByFieldName("projectLifecycleEpoch", project.ProjectLifecycleEpoch)})
}

// ConfigureRootSpaceLifecycle binds Core's typed native root lifecycle
// authority. It is host composition, not a product lifecycle implementation.
func (s *SharedProjectService) ConfigureRootSpaceLifecycle(authority contract4spaceus.RootSpaceLifecycleAuthority) error {
	if s == nil || sharedProjectPortAbsent(authority) {
		return ErrSharedProjectUnavailable
	}
	s.rootLifecycle = authority
	return nil
}
