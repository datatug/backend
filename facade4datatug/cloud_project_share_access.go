// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"sort"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

// CloudProjectAccess is the project_access response. Members and Pending are
// returned to an owner only; any other member sees only You.
type CloudProjectAccess struct {
	You     string                                     `json:"you"`
	Members []CloudProjectAccessMember                 `json:"members,omitempty"`
	Pending []CloudProjectAccessPending                `json:"pending,omitempty"`
	Spaces  map[string]models4datatug.SpaceAccessGrant `json:"spaces,omitempty"`
	Bases   []models4datatug.SpaceAccessBasis          `json:"bases,omitempty"`
}

type CloudProjectAccessMember struct {
	ContactID string `json:"contactID"`
	Title     string `json:"title"`
	Role      string `json:"role"`
	Basis     string `json:"basis"`
}

type CloudProjectAccessPending struct {
	InviteID  string    `json:"inviteID"`
	ContactID string    `json:"contactID"`
	Title     string    `json:"title"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"createdAt"`
	// WouldJoin is computed when read, for a joiner without a plan, from the
	// owner's current plan and quota: allowed, needs_pro or owner_quota_full.
	WouldJoin string `json:"wouldJoin"`
}

// cloudProjectRole names a party's highest role of the v1 catalog.
func cloudProjectRole(party *cloudProjectParty) string {
	for _, role := range []models4datatug.ProjectRoleID{models4datatug.ProjectRoleOwner, models4datatug.ProjectRoleContributor} {
		if party.has(string(role)) {
			return string(role)
		}
	}
	return string(models4datatug.ProjectRoleViewer)
}

// ReadCloudProjectAccess answers project_access for a current project member.
func (s *SharedProjectService) ReadCloudProjectAccess(ctx context.Context, actorID, spaceID, projectID string) (CloudProjectAccess, error) {
	if result, found, err := s.readManagedCloudAccess(ctx, actorID, spaceID, projectID); found || err != nil {
		return result, err
	}
	var result CloudProjectAccess
	if !s.sharingReady() || sharedProjectPortAbsent(ctx) || actorID == "" || models4datatug.ValidateSharedProjectIdentifier(spaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(projectID) != nil {
		return result, ErrCloudProjectSharingUnavailable
	}
	at := s.now().UTC()
	var ownerID string
	err := s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, project, err := readCloudProject(txCtx, tx, spaceID, projectID)
		if err != nil {
			return err
		}
		owner, parties, err := s.readCloudProjectParties(txCtx, tx, cloudProjectRef(spaceID, projectID), project)
		if err != nil {
			return err
		}
		actor := parties[actorID]
		if actor == nil {
			return ErrSharedProjectUnauthorized
		}
		result.You, ownerID = cloudProjectRole(actor), owner.state.UserID
		return nil
	})
	if err != nil || ownerID != actorID {
		return result, err
	}
	ownerPayer := s.resolvePayer(ctx, ownerID)
	err = s.withSeededOwnerQuota(ctx, ownerPayer, func(seeded *InitialProtectedProjectBasis) error {
		result.Members, result.Pending = nil, nil
		return s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
			return s.readCloudProjectOwnerView(txCtx, tx, &result, spaceID, projectID, ownerPayer, at, seeded)
		})
	})
	return result, err
}

func (s *SharedProjectService) readCloudProjectOwnerView(ctx context.Context, tx dal.ReadTransaction, result *CloudProjectAccess, spaceID, projectID, ownerPayer string, at time.Time, seeded *InitialProtectedProjectBasis) error {
	_, project, err := readCloudProject(ctx, tx, spaceID, projectID)
	if err != nil {
		return err
	}
	owner, parties, err := s.readCloudProjectParties(ctx, tx, cloudProjectRef(spaceID, projectID), project)
	if err != nil {
		return err
	}
	result.Members = make([]CloudProjectAccessMember, 0, len(parties))
	for _, party := range parties {
		member := CloudProjectAccessMember{ContactID: party.contact.ItemRef.ItemID, Title: party.state.Title, Role: cloudProjectRole(party), Basis: models4datatug.CloudJoinBasisOwner}
		if party != owner {
			joined := project.Members[member.ContactID]
			if joined == nil {
				continue
			}
			member.Basis = joined.Basis
		}
		result.Members = append(result.Members, member)
	}
	sort.Slice(result.Members, func(i, j int) bool { return result.Members[i].ContactID < result.Members[j].ContactID })
	result.Pending = make([]CloudProjectAccessPending, 0, len(project.Invites))
	if len(project.Invites) == 0 {
		return nil
	}
	quota, err := s.readCloudOwnerQuota(ctx, tx, owner.state.UserID, ownerPayer, at)
	if err != nil {
		return err
	}
	var allocated int64
	if quota.access != nil {
		switch {
		case quota.quota != nil:
			allocated = quota.quota.Allocated
		case seeded != nil:
			allocated = seeded.Allocated
		default:
			return errCloudOwnerQuotaMissing
		}
	}
	admitted, err := cloudProjectAdmitted(ctx, tx, spaceID, projectID)
	if err != nil {
		return err
	}
	for inviteID, invite := range project.Invites {
		if invite == nil {
			continue
		}
		state, err := s.ownerLinks.contacts.ReadCurrentProjectContact(ctx, sharedProjectReadTransaction{tx}, cloudContactRef(spaceID, invite.ContactID))
		if err != nil {
			return keepTxAbort(ErrSharedProjectQueryUnavailable, err)
		}
		slot := s.cloudSlotState(project.CloudProjectSharing, admitted, inviteID, at)
		effective := allocated
		if slot.returnsQuota {
			effective--
		}
		decision := decideCloudJoin(false, quota, effective, currentOwnerQuotaMembers(project.CloudProjectSharing, parties), project.CloudProjectSharing, slot.held, inviteID, at, s.sharing.ttl)
		wouldJoin := "allowed"
		if !decision.allowed {
			wouldJoin = decision.reason
		}
		result.Pending = append(result.Pending, CloudProjectAccessPending{InviteID: inviteID, ContactID: invite.ContactID, Title: state.Title, Role: invite.Role, CreatedAt: invite.CreatedAt, WouldJoin: wouldJoin})
	}
	sort.Slice(result.Pending, func(i, j int) bool { return result.Pending[i].InviteID < result.Pending[j].InviteID })
	return nil
}

// cloudWriteBasis is the plan a protected cloud project's member writes under.
type cloudWriteBasis struct {
	basis, userID string
}

// readCloudProjectQueryAccess is the read authority of a protected project
// created by create_cloud_project: its owner; a member admitted under the
// owner's quota, through the owner's admission; a member admitted on their own
// Pro, through that member's current paid plan. All need their role edge.
func (s *SharedProjectService) readCloudProjectQueryAccess(ctx context.Context, tx dal.ReadTransaction, actorID string, ref contract4linkage.RelationshipEntityRef, project *models4datatug.SharedLinkedProject, requireSave bool) (sharedProjectQueryAccess, error) {
	if managedSpaceProject(project) {
		access, _, err := s.nativeSpaceProjectAccess(ctx, tx, actorID, ref, project, requireSave)
		return access, err
	}
	return s.readLegacyCloudProjectQueryAccess(ctx, tx, actorID, ref, project, requireSave)
}
func (s *SharedProjectService) readLegacyCloudProjectQueryAccess(ctx context.Context, tx dal.ReadTransaction, actorID string, ref contract4linkage.RelationshipEntityRef, project *models4datatug.SharedLinkedProject, requireSave bool) (sharedProjectQueryAccess, error) {
	var zero sharedProjectQueryAccess
	owner, parties, err := s.readCloudProjectParties(ctx, tx, ref, project)
	if err != nil {
		return zero, err
	}
	actor := parties[actorID]
	if actor == nil {
		return zero, ErrSharedProjectUnauthorized
	}
	admission, err := readCloudOwnerAdmission(ctx, tx, ref)
	if err != nil {
		return zero, err
	}
	write := &cloudWriteBasis{basis: models4datatug.CloudJoinBasisOwner, userID: actorID}
	if actor != owner {
		member := project.Members[actor.contact.ItemRef.ItemID]
		// Only join_project records a member, with the role it granted; an
		// edge added or widened any other way admits nobody.
		if member == nil || member.UserID != actorID || len(actor.roles) != 1 || actor.roles[0] != member.Role {
			return zero, ErrSharedProjectUnauthorized
		}
		write.basis = member.Basis
		switch member.Basis {
		case models4datatug.CloudJoinBasisOwnerQuota:
			if admission == nil {
				return zero, ErrSharedProjectUnauthorized
			}
		case models4datatug.CloudJoinBasisJoinerPro:
			holder, err := s.readCurrentProHolderInTransaction(ctx, tx, actorID, s.now().UTC())
			if err != nil {
				return zero, err
			}
			if holder == nil {
				return zero, ErrSharedProjectUnauthorized
			}
		default:
			return zero, ErrSharedProjectUnauthorized
		}
	}
	permissions := actor.permissions()
	access := sharedProjectQueryAccess{Admission: admission, CoordinationByEnvironment: project.CoordinationByEnvironment, CanRun: permissions.CanRunQueries, CanSave: permissions.CanSaveShared, CanManageAssignments: permissions.CanManageAssignments, cloud: write}
	if !access.CanRun || requireSave && !access.CanSave {
		return zero, ErrSharedProjectUnauthorized
	}
	return access, nil
}

// readCloudOwnerAdmission returns the owner admission a cloud project receives
// on its first owner-quota join, or nil before one.
func readCloudOwnerAdmission(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (*models4datatug.ProjectAdmission, error) {
	admissionRecord, admission := models4datatug.NewProjectAdmissionRecord(string(ref.SpaceID), ref.ItemRef.ItemID)
	if err := tx.Get(ctx, admissionRecord); err != nil {
		if record.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if admission.Validate() != nil || admission.Version != 1 || admission.SpaceID != string(ref.SpaceID) || admission.ProjectID != ref.ItemRef.ItemID ||
		admission.RequestDigest != models4datatug.CloudOwnerQuotaDigest(admission.ActorID, admission.PayerID, admission.SpaceID, admission.ProjectID, admission.CommandID) {
		return nil, ErrSharedProjectConflict
	}
	return admission, nil
}

// verifyCloudProjectWrite is the write-service check of a protected cloud
// project: the owner writes on their own authority, an owner-quota member
// under the owner's current plan, a Pro joiner under their own current Pro.
func (s *SharedProjectService) verifyCloudProjectWrite(ctx context.Context, tx dal.ReadTransaction, access sharedProjectQueryAccess, at time.Time) error {
	switch access.cloud.basis {
	case models4datatug.CloudJoinBasisOwner:
		return nil
	case models4datatug.CloudJoinBasisOwnerQuota:
		return s.verifyCurrentProjectService(ctx, tx, access.Admission, at)
	default:
		holder, err := s.readCurrentProHolderInTransaction(ctx, tx, access.cloud.userID, at)
		if err != nil {
			return err
		}
		if holder == nil {
			return ErrSharedProjectUnauthorized
		}
		return nil
	}
}

// readCloudProjectAIEligibility applies REQ ai-eligibility to a project
// created by create_cloud_project. found is false for any other project, which
// keeps the existing sponsor rule.
func (s *SharedProjectService) readCloudProjectAIEligibility(ctx context.Context, actorID, spaceID, projectID string) (result ProjectAIEligibility, found bool, err error) {
	if native, nativeFound, nativeErr := s.readManagedCloudAI(ctx, actorID, spaceID, projectID); nativeFound || nativeErr != nil {
		return native, nativeFound, nativeErr
	}
	at := s.now().UTC()
	var ownerID string
	var actorIsOwner bool
	var admission *models4datatug.ProjectAdmission
	err = s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(spaceID, projectID)
		if err := tx.Get(txCtx, projectRecord); err != nil {
			if record.IsNotFound(err) {
				return nil
			}
			return err
		}
		if !project.IsCloudProject() {
			return nil
		}
		found = true
		if _, _, err := readCloudProject(txCtx, tx, spaceID, projectID); err != nil {
			return err
		}
		ref := cloudProjectRef(spaceID, projectID)
		owner, parties, err := s.readCloudProjectParties(txCtx, tx, ref, project)
		if err != nil {
			return err
		}
		actor := parties[actorID]
		if actor == nil {
			return ErrSharedProjectUnauthorized
		}
		ownerID, actorIsOwner = owner.state.UserID, actor == owner
		admission, err = readCloudOwnerAdmission(txCtx, tx, ref)
		return err
	})
	if err != nil || !found {
		return ProjectAIEligibility{}, found, err
	}
	if actorIsOwner {
		// The owner is metered on their own personal plan: Free allowance or Pro.
		return ProjectAIEligibility{AIAllowed: true}, true, nil
	}
	actorPayer, ownerPayer := s.resolvePayer(ctx, actorID), ""
	if admission == nil {
		ownerPayer = s.resolvePayer(ctx, ownerID)
	}
	err = s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		own, err := s.readCurrentProHolder(txCtx, tx, actorID, actorPayer, at)
		if err != nil {
			return err
		}
		if own != nil {
			result = ProjectAIEligibility{AIAllowed: true}
			return nil
		}
		// Otherwise the owner's plan sponsors the member. A Free owner's plan
		// does not cover members.
		if admission != nil {
			result, err = s.projectAIEligibilityForAdmission(txCtx, tx, *s.paid, admission, at)
			return err
		}
		ownerPro, err := s.readCurrentProHolder(txCtx, tx, ownerID, ownerPayer, at)
		if err != nil {
			return err
		}
		result = ProjectAIEligibility{AIAllowed: ownerPro != nil}
		if ownerPro == nil {
			result.Reason = "plan_required"
		}
		return nil
	})
	return result, true, err
}
