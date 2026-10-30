// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

// CloudProjectJoinCommand locates one invite to one cloud project.
type CloudProjectJoinCommand struct {
	SpaceID, ProjectID, InviteID, Pin string
}

func (c CloudProjectJoinCommand) validate(requirePin bool) error {
	for _, id := range []string{c.SpaceID, c.ProjectID, c.InviteID} {
		if models4datatug.ValidateSharedProjectIdentifier(id) != nil {
			return ErrCloudProjectSharingInvalid
		}
	}
	if requirePin && (c.Pin == "" || len(c.Pin) > 64) {
		return ErrCloudProjectSharingInvalid
	}
	return nil
}

// CloudProjectJoinEligibility is the join_eligibility response.
type CloudProjectJoinEligibility struct {
	Allowed    bool   `json:"allowed"`
	Basis      string `json:"basis,omitempty"`
	Reason     string `json:"reason,omitempty"`
	UpgradeURL string `json:"upgradeUrl,omitempty"`
	Title      string `json:"title,omitempty"`
}

// CloudProjectJoinResult is the project ref join_project returns.
type CloudProjectJoinResult struct {
	SpaceID   string `json:"spaceID"`
	ProjectID string `json:"projectID"`
	Role      string `json:"role"`
}

// cloudJoinTarget is what a join reads before deciding anything.
type cloudJoinTarget struct {
	title         string
	owner         *cloudProjectParty
	parties       map[string]*cloudProjectParty
	invite        *models4datatug.CloudProjectInvite
	joinedContact string
	joined        *models4datatug.CloudProjectMember
}

func (s *SharedProjectService) readCloudJoinTarget(ctx context.Context, tx dal.ReadTransaction, actorID string, command CloudProjectJoinCommand) (cloudJoinTarget, *models4datatug.SharedLinkedProject, error) {
	var target cloudJoinTarget
	_, project, err := readCloudProject(ctx, tx, command.SpaceID, command.ProjectID)
	if err != nil {
		return target, nil, err
	}
	owner, parties, err := s.readCloudProjectParties(ctx, tx, cloudProjectRef(command.SpaceID, command.ProjectID), project)
	if err != nil {
		return target, nil, err
	}
	if project.Archived != nil {
		// The pending invite is kept, so a caller who claimed it before the
		// archive can still be taken back out of the Space.
		target.owner, target.invite = owner, project.Invites[command.InviteID]
		return target, nil, ErrCloudProjectUnavailable
	}
	if owner.state.UserID == actorID {
		return target, nil, ErrCloudProjectInviteInvalid
	}
	target.title, target.owner, target.parties = project.Title, owner, parties
	if invite := project.Invites[command.InviteID]; invite != nil {
		target.invite = invite
		return target, project, nil
	}
	for contactID, member := range project.Members {
		// A member who has since left the Space, or was removed from it, is
		// no current party and is answered as for an unknown invite.
		if member != nil && member.InviteID == command.InviteID && member.UserID == actorID {
			if party := parties[actorID]; party == nil || party.contact.ItemRef.ItemID != contactID {
				break
			}
			target.joinedContact, target.joined = contactID, member
			return target, project, nil
		}
	}
	return target, nil, ErrCloudProjectInviteInvalid
}

type cloudJoinEvaluation struct {
	decision  cloudJoinDecision
	owner     cloudOwnerQuota
	admitted  bool
	slot      cloudSlotState
	allocated int64
}

// evaluateCloudJoin reads current plans and quota in tx. A Pro owner without a
// quota record yields errCloudOwnerQuotaMissing unless seeded supplies the
// complete-inventory basis.
func (s *SharedProjectService) evaluateCloudJoin(ctx context.Context, tx dal.ReadTransaction, actorID, joinerPayer, ownerPayer string, target cloudJoinTarget, project *models4datatug.SharedLinkedProject, command CloudProjectJoinCommand, at time.Time, seeded *InitialProtectedProjectBasis) (cloudJoinEvaluation, error) {
	var out cloudJoinEvaluation
	joiner, err := s.readCurrentProHolder(ctx, tx, actorID, joinerPayer, at)
	if err != nil {
		return out, err
	}
	if joiner != nil {
		out.decision = decideCloudJoin(true, out.owner, 0, 0, project.CloudProjectSharing, false, command.InviteID, at, s.sharing.ttl)
		return out, nil
	}
	if out.owner, err = s.readCloudOwnerQuota(ctx, tx, target.owner.state.UserID, ownerPayer, at); err != nil {
		return out, err
	}
	if out.admitted, err = cloudProjectAdmitted(ctx, tx, command.SpaceID, command.ProjectID); err != nil {
		return out, err
	}
	out.slot = s.cloudSlotState(project.CloudProjectSharing, out.admitted, command.InviteID, at)
	if out.owner.access != nil {
		switch {
		case out.owner.quota != nil:
			out.allocated = out.owner.quota.Allocated
			if out.slot.returnsQuota {
				out.allocated--
			}
		case seeded != nil:
			out.allocated = seeded.Allocated
		default:
			return out, errCloudOwnerQuotaMissing
		}
	}
	out.decision = decideCloudJoin(false, out.owner, out.allocated, currentOwnerQuotaMembers(project.CloudProjectSharing, target.parties), project.CloudProjectSharing, out.slot.held, command.InviteID, at, s.sharing.ttl)
	return out, nil
}

// cloudSlotState is the one reading of a project's quotaSlot that deciding,
// reserving and releasing share.
type cloudSlotState struct {
	// held: the project's shared-project slot is consumed (an admission or an
	// owner-quota member exists) or held by a live join.
	held bool
	// stale: another join's slot expired unfinalized; the next join clears it.
	stale bool
	// returnsQuota: clearing the stale slot returns its count to the owner's
	// quota, because no admission took it over.
	returnsQuota bool
	// consumed: an admission or an owner-quota member already took the slot.
	consumed bool
}

func (s *SharedProjectService) cloudSlotState(sharing models4datatug.CloudProjectSharing, admitted bool, inviteID string, at time.Time) cloudSlotState {
	consumed := admitted || sharing.OwnerQuotaMembers() > 0
	slot := sharing.QuotaSlot
	stale := slot != nil && slot.InviteID != inviteID && !at.Before(slot.ReservedAt.Add(s.sharing.ttl))
	return cloudSlotState{held: consumed || slot != nil && !stale, stale: stale, returnsQuota: stale && !consumed, consumed: consumed}
}

// withSeededOwnerQuota runs attempt and, when the owner's Pro quota record is
// missing, seeds the complete-inventory basis once and runs it again with it.
func (s *SharedProjectService) withSeededOwnerQuota(ctx context.Context, ownerPayer string, attempt func(seeded *InitialProtectedProjectBasis) error) error {
	err := attempt(nil)
	if !errors.Is(err, errCloudOwnerQuotaMissing) {
		return err
	}
	basis, err := s.seedCloudOwnerBasis(ctx, ownerPayer)
	if err != nil {
		return err
	}
	return attempt(&basis)
}

// seedCloudOwnerBasis computes the owner's complete protected-project basis.
func (s *SharedProjectService) seedCloudOwnerBasis(ctx context.Context, payerID string) (InitialProtectedProjectBasis, error) {
	basis, err := s.sharing.inventory.CompleteProtectedProjectBasis(ctx, s.paid.Mode, s.paid.Product, payerID)
	if err != nil || basis.Digest == "" || basis.Allocated < 0 {
		return InitialProtectedProjectBasis{}, protectedProjectInventoryError("seed owner quota basis", err)
	}
	return basis, nil
}

// CloudProjectJoinEligibility answers join_eligibility. Reservations are never
// written and a stale one counts as free; its only write is the caller's pin
// attempt, because this answer tells a right pin from a wrong one just as a
// join does. Without the invite's valid pin it answers as for an unknown
// invite, so a caller who only knows the IDs learns nothing of the owner's plan
// or quota.
func (s *SharedProjectService) CloudProjectJoinEligibility(ctx context.Context, actorID string, command CloudProjectJoinCommand) (CloudProjectJoinEligibility, error) {
	var result CloudProjectJoinEligibility
	if !s.sharingReady() || sharedProjectPortAbsent(ctx) || actorID == "" {
		return result, ErrCloudProjectSharingUnavailable
	}
	if err := command.validate(false); err != nil {
		return result, err
	}
	at := s.now().UTC()
	var target cloudJoinTarget
	err := s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) (err error) {
		target, _, err = s.readCloudJoinTarget(txCtx, tx, actorID, command)
		return err
	})
	if errors.Is(err, ErrCloudProjectUnavailable) {
		return CloudProjectJoinEligibility{Reason: "project_unavailable"}, nil
	}
	if err != nil {
		return result, err
	}
	if target.joined != nil {
		return CloudProjectJoinEligibility{Allowed: true, Basis: target.joined.Basis, Title: target.title}, nil
	}
	if _, err := s.verifyCloudInvitePinAttempt(ctx, actorID, target.invite.ContactID, command, at); err != nil {
		return result, err
	}
	result.Title = target.title
	joinerPayer, ownerPayer := s.resolvePayer(ctx, actorID), s.resolvePayer(ctx, target.owner.state.UserID)
	var evaluation cloudJoinEvaluation
	err = s.withSeededOwnerQuota(ctx, ownerPayer, func(seeded *InitialProtectedProjectBasis) error {
		return s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
			_, project, err := readCloudProject(txCtx, tx, command.SpaceID, command.ProjectID)
			if err != nil {
				return err
			}
			evaluation, err = s.evaluateCloudJoin(txCtx, tx, actorID, joinerPayer, ownerPayer, target, project, command, at, seeded)
			return err
		})
	})
	if err != nil {
		return CloudProjectJoinEligibility{}, err
	}
	if evaluation.decision.allowed {
		result.Allowed, result.Basis = true, evaluation.decision.basis
	} else {
		result.Reason, result.UpgradeURL = "plan_required", s.paid.Config.UpgradeURL
	}
	return result, nil
}

// JoinCloudProject admits the caller through a pending invite (REQ
// share-and-join, Join). Before any write it refuses a deleted or archived
// project, validates the invite and pin, and decides eligibility: the joiner's
// own Pro (no owner quota), else the owner's Pro quota, else
// ErrCloudProjectPlanRequired with nothing written. Every step after the claim
// is resumable by invite ID. A join refused once the caller has claimed the
// invite, in this call or an earlier one, also ends the caller's Space
// membership and spends the pending invite (undoCloudJoinClaim), so no Space
// member is left without a role edge.
func (s *SharedProjectService) JoinCloudProject(ctx facade.ContextWithUser, command CloudProjectJoinCommand) (CloudProjectJoinResult, error) {
	var result CloudProjectJoinResult
	if !s.sharingReady() || sharedProjectPortAbsent(ctx) || sharedProjectPortAbsent(ctx.User()) || ctx.User().GetUserID() == "" {
		return result, ErrCloudProjectSharingUnavailable
	}
	actorID := ctx.User().GetUserID()
	if err := command.validate(true); err != nil {
		return result, err
	}
	at := s.now().UTC()
	var target cloudJoinTarget
	err := s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) (err error) {
		target, _, err = s.readCloudJoinTarget(txCtx, tx, actorID, command)
		return err
	})
	if errors.Is(err, ErrCloudProjectUnavailable) && target.invite != nil {
		// Archived after this caller claimed the invite in an earlier call
		// that did not finish. Not an attempt: every outcome here answers
		// project_unavailable unless the caller already claimed the invite.
		if claimed, pinErr := s.verifyCloudInvitePin(ctx, command.SpaceID, command.InviteID, command.Pin, actorID, target.invite.ContactID, at); pinErr == nil && claimed {
			return result, s.undoCloudJoinClaim(ctx, actorID, s.resolvePayer(ctx, target.owner.state.UserID), target.invite.ContactID, command, at, err)
		}
	}
	if err != nil {
		return result, err
	}
	if target.joined != nil {
		return s.finalizeCloudJoin(ctx, actorID, "", target.joined.Basis, command, at)
	}
	claimed, err := s.verifyCloudInvitePinAttempt(ctx, actorID, target.invite.ContactID, command, at)
	if err != nil {
		return result, err
	}
	joinerPayer, ownerPayer := s.resolvePayer(ctx, actorID), s.resolvePayer(ctx, target.owner.state.UserID)
	// Everything that can refuse without the claim is decided first, so a
	// refusal normally leaves no Space member behind.
	var basis string
	var reservedNow bool
	if !s.ownerLinks.catalog.allows(target.invite.Role) {
		err = ErrSharedProjectConflict
	} else {
		basis, reservedNow, err = s.reserveCloudJoin(ctx, actorID, joinerPayer, ownerPayer, command, at)
	}
	if err != nil {
		if claimed {
			return result, s.undoCloudJoinClaim(ctx, actorID, ownerPayer, target.invite.ContactID, command, at, err)
		}
		return result, s.cloudJoinRefusal(err)
	}
	if err := s.sharing.invites.ClaimInvite(ctx, command.SpaceID, command.InviteID, command.Pin); err != nil {
		if reservedNow {
			_ = s.releaseCloudReservation(ctx, actorID, ownerPayer, command, at)
		}
		return result, err
	}
	if result, err = s.finalizeCloudJoin(ctx, actorID, ownerPayer, basis, command, at); err != nil {
		// A project archived or deleted, or an owner plan or quota that lapsed,
		// between the reservation and the finalize.
		return CloudProjectJoinResult{}, s.undoCloudJoinClaim(ctx, actorID, ownerPayer, target.invite.ContactID, command, at, err)
	}
	return result, nil
}

// cloudJoinRefused reports whether err is a decision against the join, as
// opposed to a fault a retry resumes from.
func cloudJoinRefused(err error) bool {
	for _, refusal := range []error{ErrCloudProjectPlanRequired, ErrCloudProjectUnavailable, ErrCloudProjectInviteInvalid, ErrSharedProjectConflict, ErrSharedProjectUnauthorized, ErrProtectedProjectQuota} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

// cloudJoinRefusal is the error a refused join returns: a 402 carries the
// plan's upgrade URL.
func (s *SharedProjectService) cloudJoinRefusal(err error) error {
	if errors.Is(err, ErrCloudProjectPlanRequired) {
		return &CloudProjectPlanRequiredError{UpgradeURL: s.paid.Config.UpgradeURL}
	}
	return err
}

// undoCloudJoinClaim runs when a join is refused after the caller claimed the
// invite. The claim ran in invitus' own transaction and cannot be undone, so
// the caller leaves the Space through the claimed contact, then one DataTug
// transaction gives back the caller's reservation and its slot and removes
// the spent pending invite. Leaving first keeps the refusal retryable: until
// the pending invite is gone a retry claims again as a no-op, is refused
// again and repeats both steps. A fault (not a refusal) is returned as is,
// because a retry resumes the join instead.
func (s *SharedProjectService) undoCloudJoinClaim(ctx facade.ContextWithUser, actorID, ownerPayer, contactID string, command CloudProjectJoinCommand, at time.Time, cause error) error {
	if !cloudJoinRefused(cause) {
		return cause
	}
	if err := s.sharing.invites.LeaveSpace(ctx, command.SpaceID, contactID); err != nil {
		return err
	}
	if err := s.releaseCloudJoin(ctx, actorID, ownerPayer, command, at, true); err != nil {
		return err
	}
	return s.cloudJoinRefusal(cause)
}

// reserveCloudJoin decides the join and, on the owner's quota, reserves the
// slot in one transaction that rechecks the quota. It reports whether this
// call wrote the reservation.
func (s *SharedProjectService) reserveCloudJoin(ctx context.Context, actorID, joinerPayer, ownerPayer string, command CloudProjectJoinCommand, at time.Time) (basis string, reservedNow bool, err error) {
	err = s.withSeededOwnerQuota(ctx, ownerPayer, func(seeded *InitialProtectedProjectBasis) (err error) {
		basis, reservedNow, err = s.reserveCloudJoinOnce(ctx, actorID, joinerPayer, ownerPayer, command, at, seeded)
		return err
	})
	return basis, reservedNow, err
}

func (s *SharedProjectService) reserveCloudJoinOnce(ctx context.Context, actorID, joinerPayer, ownerPayer string, command CloudProjectJoinCommand, at time.Time, seeded *InitialProtectedProjectBasis) (basis string, reservedNow bool, err error) {
	var initialize *cloudOwnerQuota
	var staleOwn bool
	err = s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		initialize, basis, reservedNow, staleOwn = nil, "", false, false
		target, project, err := s.readCloudJoinTarget(txCtx, tx, actorID, command)
		if err != nil {
			return err
		}
		if target.joined != nil {
			basis = target.joined.Basis
			return nil
		}
		// Read before anything is decided, and written with the decision, so a
		// removed member's old contact grants nothing once the claim puts them
		// back in the Space's userIDs.
		earlier, err := readEarlierCloudMembers(txCtx, tx, project, actorID, target.invite.ContactID, command, at)
		if err != nil {
			return err
		}
		// A live reservation of the caller's own is reused. A stale one is
		// decided again from current plans, and rewritten if still allowed.
		mine := project.QuotaReservations[command.InviteID]
		if mine != nil && mine.UserID == actorID && at.Before(mine.ReservedAt.Add(s.sharing.ttl)) {
			basis = models4datatug.CloudJoinBasisOwnerQuota
			return earlier.write(txCtx, tx, command, nil)
		}
		evaluation, err := s.evaluateCloudJoin(txCtx, tx, actorID, joinerPayer, ownerPayer, target, project, command, at, seeded)
		if err != nil {
			return err
		}
		if !evaluation.decision.allowed {
			return ErrCloudProjectPlanRequired
		}
		basis = evaluation.decision.basis
		if basis == models4datatug.CloudJoinBasisJoinerPro {
			// A joiner who has their own Pro now takes no owner quota: a stale
			// reservation of theirs is given back below.
			staleOwn = mine != nil && mine.UserID == actorID
			return earlier.write(txCtx, tx, command, nil)
		}
		if evaluation.owner.quota == nil {
			// The complete-inventory basis allows this join: seed the owner's
			// quota first, then reserve in a fresh transaction, which also
			// drops any earlier member record.
			initialize = &evaluation.owner
			return nil
		}
		updates := []update.Update{update.ByFieldPath([]string{"quotaReservations", command.InviteID}, &models4datatug.CloudProjectQuotaReservation{UserID: actorID, ReservedAt: at})}
		for id, other := range project.QuotaReservations {
			if id != command.InviteID && other != nil && !at.Before(other.ReservedAt.Add(s.sharing.ttl)) {
				updates = append(updates, update.DeleteByFieldPath("quotaReservations", id))
			}
		}
		var delta int64
		if evaluation.slot.stale {
			released, refund := s.releaseSlotUpdates(project.CloudProjectSharing, evaluation.slot.consumed, project.QuotaSlot.InviteID, at, false)
			delta += refund
			if !evaluation.decision.projectSlot {
				updates = append(updates, released...) // Taking the slot below replaces it instead.
			}
		}
		slot := project.QuotaSlot
		if evaluation.decision.projectSlot || slot != nil && slot.InviteID == command.InviteID {
			if evaluation.decision.projectSlot {
				delta++
			}
			// The caller's own slot, retried after it went stale, is renewed.
			updates = append(updates, update.ByFieldPath([]string{"quotaSlot"}, &models4datatug.CloudProjectQuotaSlot{InviteID: command.InviteID, UserID: actorID, ReservedAt: at}))
		}
		if err := earlier.write(txCtx, tx, command, updates); err != nil {
			return err
		}
		if delta != 0 {
			quota := evaluation.owner.quota
			if err := tx.Update(txCtx, evaluation.owner.quotaRecord.Key(), []update.Update{update.ByFieldPath([]string{"Allocated"}, quota.Allocated+delta), update.ByFieldPath([]string{"Revision"}, quota.Revision+1)}); err != nil {
				return err
			}
		}
		reservedNow = true
		return nil
	})
	if err == nil && staleOwn {
		err = s.releaseCloudReservation(ctx, actorID, ownerPayer, command, at)
	}
	if err != nil || initialize == nil {
		return basis, reservedNow, err
	}
	authority := cloudOwnerBasisAuthority{service: s, ownerID: initialize.ownerID, payerID: initialize.payerID, at: at}
	if err := InitializeProtectedProjectQuota(ctx, s.db, *s.paid, initialize.ownerID, initialize.payerID, *seeded, authority); err != nil && !errors.Is(err, ErrSharedProjectConflict) {
		return "", false, err
	}
	return s.reserveCloudJoinOnce(ctx, actorID, joinerPayer, ownerPayer, command, at, nil)
}

// cloudOwnerAdmission is the owner admission a project receives when its
// first owner-quota join finalizes, built from the owner's current plan and
// quota.
func (s *SharedProjectService) cloudOwnerAdmission(owner cloudOwnerQuota, ownerParty *cloudProjectParty, command CloudProjectJoinCommand, at time.Time, quotaRevision int64) *models4datatug.ProjectAdmission {
	return &models4datatug.ProjectAdmission{
		OwnerContact: models4datatug.ProjectOwnerContactProof{Version: 1, Contact: ownerParty.contact, Role: s.ownerLinks.catalog.owner, CatalogVersion: s.ownerLinks.catalog.version},
		Version:      1, Mode: s.paid.Mode, Product: s.paid.Product, PayerID: owner.payerID, ActorID: owner.ownerID,
		SpaceID: command.SpaceID, ProjectID: command.ProjectID, CommandID: command.InviteID,
		RequestDigest: models4datatug.CloudOwnerQuotaDigest(owner.ownerID, owner.payerID, command.SpaceID, command.ProjectID, command.InviteID),
		LimitsVersion: owner.access.limitsVersion, SubscriptionID: owner.access.fence.OwnerSubscriptionID, OwnerGeneration: owner.access.fence.OwnerGeneration,
		CreatedAt: at, ProfileVersion: s.paid.Version, QuotaBasisDigest: owner.quota.BasisDigest,
		ProtectedProjectsLimit: owner.access.projectLimit, ProtectedUsersLimit: owner.access.contactLimit, QuotaRevision: quotaRevision,
	}
}

// cloudOwnerBasisAuthority proves the owner's current Pro before the owner's
// quota is seeded from the complete inventory.
type cloudOwnerBasisAuthority struct {
	service          *SharedProjectService
	ownerID, payerID string
	at               time.Time
}

func (a cloudOwnerBasisAuthority) VerifyInitialProtectedProjectBasisInTransaction(ctx context.Context, tx dal.ReadwriteTransaction, actor, mode, product, payer string, basis InitialProtectedProjectBasis) error {
	if actor != a.ownerID || payer != a.payerID || mode != a.service.paid.Mode || product != a.service.paid.Product || basis.Digest == "" {
		return ErrProtectedProjectQuota
	}
	_, err := readCurrentPaidProjectAccess(ctx, tx, *a.service.paid, actor, payer, a.at)
	return err
}

// releaseSlotUpdates releases the project's quotaSlot held by inviteID. With
// handOff it passes to the earliest other live reservation; otherwise, or
// without one, it is cleared, and refund is -1 when its count returns to the
// owner's quota because no admission or owner-quota member consumed it.
// Release after a failed claim and the stale cleanup in reserve both use it.
func (s *SharedProjectService) releaseSlotUpdates(sharing models4datatug.CloudProjectSharing, consumed bool, inviteID string, at time.Time, handOff bool) (updates []update.Update, refund int64) {
	return cloudSlotReleaseUpdates(sharing, consumed, inviteID, at, handOff, s.sharing.ttl)
}

func cloudSlotReleaseUpdates(sharing models4datatug.CloudProjectSharing, consumed bool, inviteID string, at time.Time, handOff bool, ttl time.Duration) (updates []update.Update, refund int64) {
	if handOff && !consumed {
		heir := ""
		for id, other := range sharing.QuotaReservations {
			if id != inviteID && other != nil && at.Before(other.ReservedAt.Add(ttl)) && (heir == "" || id < heir) {
				heir = id
			}
		}
		if heir != "" {
			next := sharing.QuotaReservations[heir]
			return []update.Update{update.ByFieldPath([]string{"quotaSlot"}, &models4datatug.CloudProjectQuotaSlot{InviteID: heir, UserID: next.UserID, ReservedAt: next.ReservedAt})}, 0
		}
	}
	if !consumed {
		refund = -1
	}
	return []update.Update{update.DeleteByFieldPath("quotaSlot")}, refund
}

// releaseCloudReservation frees the caller's reservation after a failed claim
// or when the caller's own Pro replaces it. A project slot the caller held
// passes to another live reservation on the project, or returns to the
// owner's quota.
func (s *SharedProjectService) releaseCloudReservation(ctx context.Context, actorID, ownerPayer string, command CloudProjectJoinCommand, at time.Time) error {
	return s.releaseCloudJoin(ctx, actorID, ownerPayer, command, at, false)
}

// releaseCloudJoin is releaseCloudReservation that, with spendInvite, also
// removes the project's pending invite in the same transaction. A project
// already deleted has nothing left to release.
func (s *SharedProjectService) releaseCloudJoin(ctx context.Context, actorID, ownerPayer string, command CloudProjectJoinCommand, at time.Time, spendInvite bool) error {
	return s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(command.SpaceID, command.ProjectID)
		if err := tx.Get(txCtx, projectRecord); err != nil {
			if spendInvite && record.IsNotFound(err) {
				return nil
			}
			return err
		}
		var updates []update.Update
		if spendInvite && project.Invites[command.InviteID] != nil {
			updates = append(updates, update.DeleteByFieldPath("invites", command.InviteID))
		}
		mine := project.QuotaReservations[command.InviteID]
		if mine == nil || mine.UserID != actorID {
			if len(updates) == 0 {
				return nil
			}
			return tx.Update(txCtx, projectRecord.Key(), updates)
		}
		updates = append(updates, update.DeleteByFieldPath("quotaReservations", command.InviteID))
		slot := project.QuotaSlot
		if slot == nil || slot.InviteID != command.InviteID || slot.UserID != actorID {
			return tx.Update(txCtx, projectRecord.Key(), updates)
		}
		admitted, err := cloudProjectAdmitted(txCtx, tx, command.SpaceID, command.ProjectID)
		if err != nil {
			return err
		}
		released, refund := s.releaseSlotUpdates(project.CloudProjectSharing, admitted || project.OwnerQuotaMembers() > 0, command.InviteID, at, true)
		updates = append(updates, released...)
		if refund != 0 {
			quotaRecord, quota := models4datatug.NewProtectedProjectQuotaRecord(s.paid.Mode, s.paid.Product, ownerPayer)
			if err := tx.Get(txCtx, quotaRecord); err != nil {
				return err
			}
			if quota.Allocated > 0 {
				if err := tx.Update(txCtx, quotaRecord.Key(), []update.Update{update.ByFieldPath([]string{"Allocated"}, quota.Allocated+refund), update.ByFieldPath([]string{"Revision"}, quota.Revision+1)}); err != nil {
					return err
				}
			}
		}
		return tx.Update(txCtx, projectRecord.Key(), updates)
	})
}

// finalizeCloudJoin runs after the claim: it writes the role edge from the
// pending record, removes the pending record, records the join basis, sets
// protected on the first join, turns the reservation into consumed quota and
// writes the joiner's brief. Rerunning it after a crash completes the
// remaining steps and never charges quota twice. It finalizes on basis, the
// decision the reservation step made, and refuses a project archived since.
func (s *SharedProjectService) finalizeCloudJoin(ctx context.Context, actorID, ownerPayer, basis string, command CloudProjectJoinCommand, at time.Time) (CloudProjectJoinResult, error) {
	var result CloudProjectJoinResult
	err := s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		projectRecord, project, err := readCloudProject(txCtx, tx, command.SpaceID, command.ProjectID)
		if err != nil {
			return err
		}
		userExtRecord, userExt, indexExists, err := readProjectIndex(txCtx, tx, actorID)
		if err != nil {
			return err
		}
		brief := func(role string) error {
			result = CloudProjectJoinResult{SpaceID: command.SpaceID, ProjectID: command.ProjectID, Role: role}
			return writeProjectBrief(txCtx, tx, userExtRecord, userExt, indexExists,
				storeIndex{ID: models4datatug.FirestoreStoreID, Type: models4datatug.FirestoreStoreID, Title: models4datatug.FirestoreStoreTitle},
				models4datatug.SpaceProjectBriefKey(command.SpaceID, command.ProjectID),
				&models4datatug.ProjectBrief{SpaceID: command.SpaceID, ProjectID: command.ProjectID, Role: role, Title: project.Title, Archived: project.Archived != nil})
		}
		for _, member := range project.Members {
			if member != nil && member.InviteID == command.InviteID && member.UserID == actorID {
				return brief(member.Role)
			}
		}
		// Archive and this transaction both write the project record, so an
		// archive that raced the join is seen here: it admits no one new.
		if project.Archived != nil {
			return ErrCloudProjectUnavailable
		}
		invite := project.Invites[command.InviteID]
		if invite == nil {
			return ErrCloudProjectInviteInvalid
		}
		contactRef := cloudContactRef(command.SpaceID, invite.ContactID)
		state, err := s.ownerLinks.contacts.ReadCurrentProjectContact(txCtx, sharedProjectReadTransaction{tx}, contactRef)
		if err != nil {
			return err
		}
		// The claim made the caller a user of the Space; a caller who is no
		// longer one (who left or was removed, as an undone join leaves them)
		// is admitted by nobody.
		if state.Ref != contactRef || !state.Exists || !state.Active || state.UserID != actorID {
			return ErrSharedProjectUnauthorized
		}
		spaceUsers, err := readCloudSpaceUsers(txCtx, tx, command.SpaceID)
		if err != nil {
			return err
		}
		if !slices.Contains(spaceUsers, actorID) {
			return ErrSharedProjectUnauthorized
		}
		contactRecord, contactGraph := models4datatug.NewProjectContactLinkageRecord(contactRef)
		if err := tx.Get(txCtx, contactRecord); err != nil {
			return err
		}
		if contactGraph.Validate() != nil || !s.ownerLinks.catalog.allows(invite.Role) {
			return ErrSharedProjectConflict
		}
		// Only the caller's own reservation is used or removed: a Pro user who
		// opens a forwarded link never takes over another joiner's reservation.
		// The reservation step's decision stands: a joiner it found holding
		// their own Pro finalizes as joiner_pro even over a stale reservation
		// of theirs, which is then removed. owner_quota needs the caller's own
		// reservation.
		reservation := project.QuotaReservations[command.InviteID]
		mine := reservation != nil && reservation.UserID == actorID
		if basis != models4datatug.CloudJoinBasisJoinerPro && (basis != models4datatug.CloudJoinBasisOwnerQuota || !mine) {
			// The reservation was released as stale; the join must decide again.
			return ErrSharedProjectConflict
		}
		admission, quotaUpdate, clearSlot, err := s.prepareCloudOwnerAdmission(txCtx, tx, project, basis, ownerPayer, command, at)
		if err != nil {
			return err
		}
		projectRef := cloudProjectRef(command.SpaceID, command.ProjectID)
		projectGraph := cloneProjectLinkage(project.WithRelatedAndIDs)
		_, _ = projectGraph.ApplyDirectedRelationshipAndID(at, actorID, coretypes.SpaceID(command.SpaceID), contract4linkage.RelationshipItemRolesCommand{ItemRef: contactRef.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{invite.Role}}})
		nextContactGraph := cloneProjectLinkage(*contactGraph)
		_, _ = nextContactGraph.ApplyDirectedRelationshipAndID(at, actorID, contactRef.SpaceID, contract4linkage.RelationshipItemRolesCommand{ItemRef: projectRef.ItemRef, Add: &contract4linkage.RolesCommand{RolesToItem: []string{invite.Role}}})
		updates := []update.Update{
			update.ByFieldPath([]string{"related"}, projectGraph.Related),
			update.ByFieldPath([]string{"relatedIDs"}, projectGraph.RelatedIDs),
			update.DeleteByFieldPath("invites", command.InviteID),
			update.ByFieldPath([]string{"members", invite.ContactID}, &models4datatug.CloudProjectMember{
				UserID: actorID, Role: invite.Role, Basis: basis, InviteID: command.InviteID, JoinedAt: at,
			}),
		}
		if mine {
			updates = append(updates, update.DeleteByFieldPath("quotaReservations", command.InviteID))
		}
		if clearSlot {
			updates = append(updates, update.DeleteByFieldPath("quotaSlot"))
		}
		if project.Access != models4datatug.AccessProtected {
			updates = append(updates, update.ByFieldPath([]string{"access"}, models4datatug.AccessProtected))
		}
		if err := tx.Update(txCtx, projectRecord.Key(), updates); err != nil {
			return err
		}
		if err := tx.Update(txCtx, contactRecord.Key(), []update.Update{update.ByFieldPath([]string{"related"}, nextContactGraph.Related), update.ByFieldPath([]string{"relatedIDs"}, nextContactGraph.RelatedIDs)}); err != nil {
			return err
		}
		if admission != nil {
			admissionRecord, value := models4datatug.NewProjectAdmissionRecord(command.SpaceID, command.ProjectID)
			*value = *admission
			if err := tx.Insert(txCtx, admissionRecord); err != nil {
				return err
			}
		}
		if quotaUpdate != nil {
			if err := quotaUpdate(); err != nil {
				return err
			}
		}
		return brief(invite.Role)
	})
	if err != nil {
		return CloudProjectJoinResult{}, err
	}
	return result, nil
}

// cloudEarlierMember is a member record of the joiner on another contact, and
// that contact's role edge with the project removed (graph is nil when the
// contact record is gone).
type cloudEarlierMember struct {
	contactID string
	key       *record.Key
	graph     *contract4linkage.WithRelatedAndIDs
}

// cloudEarlierMembers is what a join removes before its claim, and the
// project's role edges without them.
type cloudEarlierMembers struct {
	members      []cloudEarlierMember
	projectGraph contract4linkage.WithRelatedAndIDs
}

// readEarlierCloudMembers finds the joiner's member records on other contacts:
// they are left behind when Sneat removed the joiner from the Space (which
// keeps the contact, its user link and its role edge) and the joiner now comes
// back through a new invite and contact. It only reads; write removes them, so
// the person is one party, counts once against the owner's quota, and holds no
// old role or basis between the claim and the finalize.
func readEarlierCloudMembers(ctx context.Context, tx dal.ReadwriteTransaction, project *models4datatug.SharedLinkedProject, actorID, contactID string, command CloudProjectJoinCommand, at time.Time) (cloudEarlierMembers, error) {
	projectRef := cloudProjectRef(command.SpaceID, command.ProjectID)
	out := cloudEarlierMembers{projectGraph: cloneProjectLinkage(project.WithRelatedAndIDs)}
	for _, earlierID := range slices.Sorted(maps.Keys(project.Members)) {
		earlier := project.Members[earlierID]
		if earlier == nil || earlier.UserID != actorID || earlierID == contactID {
			continue
		}
		earlierRef := cloudContactRef(command.SpaceID, earlierID)
		_, _ = out.projectGraph.ApplyDirectedRelationshipAndID(at, actorID, coretypes.SpaceID(command.SpaceID), contract4linkage.RelationshipItemRolesCommand{ItemRef: earlierRef.ItemRef, Remove: &contract4linkage.RolesCommand{RolesOfItem: []string{earlier.Role}}})
		contactRecord, graph := models4datatug.NewProjectContactLinkageRecord(earlierRef)
		member := cloudEarlierMember{contactID: earlierID, key: contactRecord.Key()}
		if err := tx.Get(ctx, contactRecord); err != nil {
			if !record.IsNotFound(err) {
				return cloudEarlierMembers{}, err
			}
		} else {
			next := cloneProjectLinkage(*graph)
			_, _ = next.ApplyDirectedRelationshipAndID(at, actorID, earlierRef.SpaceID, contract4linkage.RelationshipItemRolesCommand{ItemRef: projectRef.ItemRef, Remove: &contract4linkage.RolesCommand{RolesToItem: []string{earlier.Role}}})
			member.graph = &next
		}
		out.members = append(out.members, member)
	}
	return out, nil
}

// write applies updates to the project record together with the removal of the
// earlier members, and removes those members' side of the role edge. With
// nothing to write it writes nothing.
func (e cloudEarlierMembers) write(ctx context.Context, tx dal.ReadwriteTransaction, command CloudProjectJoinCommand, updates []update.Update) error {
	if len(e.members) > 0 {
		updates = append(updates, update.ByFieldPath([]string{"related"}, e.projectGraph.Related), update.ByFieldPath([]string{"relatedIDs"}, e.projectGraph.RelatedIDs))
		for _, member := range e.members {
			updates = append(updates, update.DeleteByFieldPath("members", member.contactID))
		}
	}
	if len(updates) == 0 {
		return nil
	}
	projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord(command.SpaceID, command.ProjectID)
	if err := tx.Update(ctx, projectRecord.Key(), updates); err != nil {
		return err
	}
	for _, member := range e.members {
		if member.graph == nil {
			continue // That contact's record is gone; only the project side had an edge.
		}
		if err := tx.Update(ctx, member.key, []update.Update{update.ByFieldPath([]string{"related"}, member.graph.Related), update.ByFieldPath([]string{"relatedIDs"}, member.graph.RelatedIDs)}); err != nil {
			return err
		}
	}
	return nil
}

// prepareCloudOwnerAdmission reads, for an owner-quota join finalizing on a
// project without an admission, the owner's current Pro and quota, and builds
// the admission. Every such finalize inserts it, whether or not its own
// reservation held the slot: it takes over a held quotaSlot, and charges the
// owner's quota itself when the slot was already released. A later release
// or stale cleanup then finds no slot and returns nothing.
func (s *SharedProjectService) prepareCloudOwnerAdmission(ctx context.Context, tx dal.ReadwriteTransaction, project *models4datatug.SharedLinkedProject, basis, ownerPayer string, command CloudProjectJoinCommand, at time.Time) (admission *models4datatug.ProjectAdmission, quotaUpdate func() error, clearSlot bool, err error) {
	if basis != models4datatug.CloudJoinBasisOwnerQuota {
		return nil, nil, false, nil
	}
	admitted, err := cloudProjectAdmitted(ctx, tx, command.SpaceID, command.ProjectID)
	if err != nil || admitted {
		return nil, nil, false, err
	}
	ownerParty, _, err := s.readCloudProjectParties(ctx, tx, cloudProjectRef(command.SpaceID, command.ProjectID), project)
	if err != nil {
		return nil, nil, false, err
	}
	owner, err := s.readCloudOwnerQuota(ctx, tx, ownerParty.state.UserID, ownerPayer, at)
	if err != nil {
		return nil, nil, false, err
	}
	if owner.access == nil {
		return nil, nil, false, ErrCloudProjectPlanRequired
	}
	if owner.quota == nil {
		return nil, nil, false, ErrProtectedProjectQuota
	}
	revision := owner.quota.Revision
	if project.QuotaSlot == nil {
		if owner.quota.Allocated >= owner.access.projectLimit {
			return nil, nil, false, ErrCloudProjectPlanRequired
		}
		revision++
		quota, key := owner.quota, owner.quotaRecord.Key()
		quotaUpdate = func() error {
			return tx.Update(ctx, key, []update.Update{update.ByFieldPath([]string{"Allocated"}, quota.Allocated+1), update.ByFieldPath([]string{"Revision"}, revision)})
		}
	}
	return s.cloudOwnerAdmission(owner, ownerParty, command, at, revision), quotaUpdate, project.QuotaSlot != nil, nil
}

func cloudContactRef(spaceID, contactID string) contract4linkage.RelationshipEntityRef {
	return contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(spaceID), ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: contactID}}
}
