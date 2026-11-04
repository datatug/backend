// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"crypto/subtle"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

// Share-and-join errors (first-cloud-project-endpoints REQ share-and-join).
var (
	ErrCloudProjectSharingUnavailable      = errors.New("cloud project sharing is unavailable")
	ErrCloudProjectSharingInvalid          = errors.New("invalid cloud project sharing request")
	ErrCloudProjectUnavailable             = errors.New("cloud project is deleted or archived")
	ErrCloudProjectPlanRequired            = errors.New("joining this cloud project needs a Pro plan")
	ErrCloudProjectInviteInvalid           = errors.New("cloud project invite is invalid")
	ErrCloudProjectEmailInvitesUnavailable = errors.New("email invites are unavailable")
	// ErrCloudProjectInviteAttemptsExceeded refuses a caller who used up their
	// pin attempts on an invite, whatever pin this call carries.
	ErrCloudProjectInviteAttemptsExceeded = errors.New("too many pin attempts on this cloud project invite")
)

// CloudProjectPlanRequiredError is a 402 refusal that carries the plan's upgrade URL.
type CloudProjectPlanRequiredError struct{ UpgradeURL string }

func (e *CloudProjectPlanRequiredError) Error() string { return ErrCloudProjectPlanRequired.Error() }
func (e *CloudProjectPlanRequiredError) Unwrap() error { return ErrCloudProjectPlanRequired }

// errCloudOwnerQuotaMissing asks JoinCloudProject to seed the owner's quota
// from the complete inventory before it retries the reservation.
var errCloudOwnerQuotaMissing = errors.New("owner protected project quota is not initialized")

const defaultCloudReservationTTL = 10 * time.Minute

// CloudProjectInvitePort is satisfied in the host by the Sneat contactus and
// invitus facades, called in-process. No method grants project access: read
// authority needs a role edge, which only this domain writes.
type CloudProjectInvitePort interface {
	// CreateMemberInvite writes the Space contact request.ContactID, with no
	// user linked, and a personal link invite to it. It runs its own
	// transactions. Called again for the same contact it writes nothing new and
	// returns the same pending invite.
	CreateMemberInvite(ctx facade.ContextWithUser, request CloudProjectInviteRequest) (CloudProjectInviteTicket, error)
	// ReadInvite reads one invite of the Space without changing anything. It
	// returns ErrCloudProjectInviteInvalid for an unknown or foreign invite.
	ReadInvite(ctx context.Context, spaceID, inviteID string) (CloudProjectInviteState, error)
	// ClaimInvite claims the invite for the caller, who becomes a Space member
	// linked to the invited contact. Claiming an invite the caller already
	// accepted is a no-op.
	ClaimInvite(ctx facade.ContextWithUser, spaceID, inviteID, pin string) error
	// LeaveSpace ends the caller's Space membership through contactID, the
	// contact the caller claimed, when a join is refused after its claim. It
	// is a no-op when the caller is no longer a member through that contact,
	// so a refused join that is retried repeats it safely.
	LeaveSpace(ctx facade.ContextWithUser, spaceID, contactID string) error
}

// CloudProjectInviteRequest is built by the domain, never from request fields
// other than the validated Space and project IDs.
type CloudProjectInviteRequest struct {
	SpaceID, ProjectID, ProjectTitle string
	// ContactID is the contact to write, derived from the operation. When it
	// already exists the port adopts it and reuses its pending invite.
	ContactID string
	// Message is the DataTug invite text.
	Message string
}

// CloudProjectInviteTicket is the created invite. The pin leaves the domain
// only in the response to the inviting owner.
type CloudProjectInviteTicket struct {
	InviteID, Pin, ContactID string
}

// CloudProjectInviteState is the current invitus record of one invite.
type CloudProjectInviteState struct {
	ContactID, Pin, Status, FromUserID, ToUserID string
	Expires                                      time.Time
}

// CloudProjectSharingOptions are trusted host composition.
type CloudProjectSharingOptions struct {
	Invites CloudProjectInvitePort
	// AppOrigin is the configured DataTug app origin of join links, e.g. https://datatug.app.
	AppOrigin string
	// InventoryQuery seeds an owner's missing protected-project quota from the
	// complete inventory, exactly as paid creation does.
	InventoryQuery dal.QueryExecutor
	// ReservationTTL is how long an unfinalized owner-quota reservation holds
	// its slot before the next join on the project releases it.
	ReservationTTL time.Duration
}

type cloudProjectSharing struct {
	invites   CloudProjectInvitePort
	appOrigin string
	inventory *DALProtectedProjectInventory
	ttl       time.Duration
}

// EnableCloudProjectSharing adds the share-and-join commands to a paid
// service. It needs the paid options for plan reads (whose directory also
// reads inside a transaction, for a joined Pro member's gates) and the owner
// links for role edges.
func (s *SharedProjectService) EnableCloudProjectSharing(options CloudProjectSharingOptions) error {
	if s == nil || s.paid == nil || s.ownerLinks == nil || sharedProjectPortAbsent(options.Invites) {
		return ErrCloudProjectSharingUnavailable
	}
	origin := strings.TrimRight(options.AppOrigin, "/")
	if !strings.HasPrefix(origin, "https://") && !strings.HasPrefix(origin, "http://localhost") {
		return ErrCloudProjectSharingUnavailable
	}
	inventory, err := NewDALProtectedProjectInventory(options.InventoryQuery)
	if err != nil {
		return ErrCloudProjectSharingUnavailable
	}
	ttl := options.ReservationTTL
	if ttl <= 0 {
		ttl = defaultCloudReservationTTL
	}
	s.sharing = &cloudProjectSharing{invites: options.Invites, appOrigin: origin, inventory: inventory, ttl: ttl}
	return nil
}

func (s *SharedProjectService) sharingReady() bool {
	return s != nil && s.sharing != nil && s.paid != nil && s.ownerLinks != nil && !sharedProjectPortAbsent(s.db) && s.now != nil
}

func cloudProjectRef(spaceID, projectID string) contract4linkage.RelationshipEntityRef {
	return contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(spaceID), ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: projectID}}
}

// cloudProjectParty is one current, reciprocally linked project contact.
type cloudProjectParty struct {
	contact contract4linkage.RelationshipEntityRef
	state   ProjectContactState
	roles   []string
}

func (p *cloudProjectParty) has(role string) bool { return p != nil && slices.Contains(p.roles, role) }

func (p *cloudProjectParty) permissions() models4datatug.ProjectRoleDefinition {
	var out models4datatug.ProjectRoleDefinition
	if p == nil {
		return out
	}
	catalog := projectRolePermissions()
	for _, role := range p.roles {
		definition := catalog[role]
		out.CanBrowse = out.CanBrowse || definition.CanBrowse
		out.CanRunQueries = out.CanRunQueries || definition.CanRunQueries
		out.CanSaveShared = out.CanSaveShared || definition.CanSaveShared
		out.CanManageAssignments = out.CanManageAssignments || definition.CanManageAssignments
	}
	return out
}

// readCloudSpaceUsers reads the one field of the project's Sneat Space record
// DataTug relies on: userIDs, the users with access to the Space. Only the
// gated invite claim of join_project adds to it, and only contactus
// remove_space_member (an owner removing a member, or a member leaving)
// removes from it. A contact's roles are no evidence of membership: any
// member may add the member role to any contact through update_contact.
func readCloudSpaceUsers(ctx context.Context, tx dal.ReadTransaction, spaceID string) ([]string, error) {
	var space struct {
		UserIDs []string `json:"userIDs,omitempty" firestore:"userIDs,omitempty"`
	}
	err := tx.Get(ctx, record.NewRecordWithData(record.NewKeyWithID("spaces", spaceID), &space))
	if record.IsNotFound(err) {
		return nil, nil
	}
	return space.UserIDs, err
}

// sharedProjectQueryUnavailableError answers a failed read as
// ErrSharedProjectQueryUnavailable, with the sentinel's own message, while
// keeping the read's cause reachable through errors.Is and errors.As. A read
// aborted by contention (Firestore ABORTED, dalgo2memory
// ErrTransactionConflict) must stay recognisable to the transaction runner, so
// it re-runs the callback from a fresh snapshot instead of failing the call.
type sharedProjectQueryUnavailableError struct{ cause error }

func (e sharedProjectQueryUnavailableError) Error() string {
	return ErrSharedProjectQueryUnavailable.Error()
}

func (e sharedProjectQueryUnavailableError) Unwrap() []error {
	return []error{ErrSharedProjectQueryUnavailable, e.cause}
}

// sharedProjectQueryUnavailable wraps a non-nil read error cause.
func sharedProjectQueryUnavailable(cause error) error {
	return sharedProjectQueryUnavailableError{cause: cause}
}

// readCloudProjectParties reads every assigned contact of the project that is
// current, active and bound to a user of the project's Space, verifying both
// sides of its role edge. The owner is the single party holding the catalog's
// owner role. A member removed from the Space through Sneat keeps their
// contact, user link and role edge, so without the userIDs check they would
// keep DataTug access. The Space is read once per call.
func (s *SharedProjectService) readCloudProjectParties(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef, project *models4datatug.SharedLinkedProject) (owner *cloudProjectParty, byUser map[string]*cloudProjectParty, err error) {
	rolesByContact, err := readProjectContactRoles(ref.SpaceID, project.WithRelatedAndIDs, s.ownerLinks.catalog)
	if err != nil {
		return nil, nil, err
	}
	spaceUsers, err := readCloudSpaceUsers(ctx, tx, string(ref.SpaceID))
	if err != nil {
		return nil, nil, sharedProjectQueryUnavailable(err)
	}
	byUser = make(map[string]*cloudProjectParty)
	strayOwners := 0
	for contactRef, roles := range rolesByContact {
		if contactRef.SpaceID != ref.SpaceID || len(roles) == 0 {
			continue
		}
		state, err := s.ownerLinks.contacts.ReadCurrentProjectContact(ctx, sharedProjectReadTransaction{tx}, contactRef)
		if err != nil {
			return nil, nil, sharedProjectQueryUnavailable(err)
		}
		if state.Ref != contactRef || !state.Exists || !state.Active || state.UserID == "" {
			continue
		}
		contactRecord, contactGraph := models4datatug.NewProjectContactLinkageRecord(contactRef)
		if err := tx.Get(ctx, contactRecord); err != nil {
			return nil, nil, sharedProjectQueryUnavailable(err)
		}
		if contactGraph.Validate() != nil {
			return nil, nil, ErrSharedProjectQueryUnavailable
		}
		edge, err := graphItem(*contactGraph, contactRef.SpaceID, ref)
		if err != nil || !reflect.DeepEqual(rolesOf(edge, false), roles) {
			return nil, nil, ErrSharedProjectConflict
		}
		// Checked after the edge, so a broken edge still fails closed; a
		// second owner fails closed too, Space user or not.
		if !slices.Contains(spaceUsers, state.UserID) {
			if slices.Contains(roles, s.ownerLinks.catalog.owner) {
				strayOwners++
			}
			continue
		}
		if _, duplicate := byUser[state.UserID]; duplicate {
			return nil, nil, ErrSharedProjectUnauthorized
		}
		party := &cloudProjectParty{contact: contactRef, state: state, roles: roles}
		byUser[state.UserID] = party
		if party.has(s.ownerLinks.catalog.owner) {
			if owner != nil {
				return nil, nil, ErrSharedProjectConflict
			}
			owner = party
		}
	}
	if owner == nil {
		return nil, nil, ErrSharedProjectUnauthorized
	}
	if strayOwners > 0 {
		return nil, nil, ErrSharedProjectConflict
	}
	return owner, byUser, nil
}

// readCloudProject reads a project created by create_cloud_project. A missing
// (deleted) project is ErrCloudProjectUnavailable; any other Space project is
// not served by these commands. Joins separately refuse an archived project.
func readCloudProject(ctx context.Context, tx dal.ReadTransaction, spaceID, projectID string) (record.Record, *models4datatug.SharedLinkedProject, error) {
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(spaceID, projectID)
	if err := tx.Get(ctx, projectRecord); err != nil {
		if record.IsNotFound(err) {
			return nil, nil, ErrCloudProjectUnavailable
		}
		return nil, nil, err
	}
	if !project.IsCloudProject() || len(project.UserIDs) != 0 || project.GitHub != nil || project.Storage == models4datatug.GithubStoreID ||
		(project.Access != models4datatug.AccessPrivate && project.Access != models4datatug.AccessProtected) {
		return nil, nil, ErrSharedProjectUnauthorized
	}
	return projectRecord, project, nil
}

// resolvePayer returns the user's personal account, or "" when the user has
// none. A user without a personal account holds no personal plan.
func (s *SharedProjectService) resolvePayer(ctx context.Context, userID string) string {
	account, err := ResolvePersonalPayer(ctx, userID, "", s.paid.Directory)
	if err != nil || models4datatug.ValidateSharedProjectIdentifier(account.ID) != nil {
		return ""
	}
	return account.ID
}

// resolvePayerInTransaction is resolvePayer for a gate already inside tx,
// where the directory's own transaction would be a nested one. It reads the
// account through tx; "" is a user without a personal account. A failed read
// leaves the payer unproved: an error, never a guess either way.
func (s *SharedProjectService) resolvePayerInTransaction(ctx context.Context, tx dal.ReadTransaction, userID string) (string, error) {
	account, err := s.paid.Directory.ReadPersonalAccount(ctx, tx, userID)
	if errors.Is(err, ErrPersonalAccountUnavailable) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if models4datatug.ValidateSharedProjectIdentifier(account.ID) != nil {
		return "", nil
	}
	return account.ID, nil
}

// readCurrentProHolderInTransaction is readCurrentProHolder with the payer
// resolved through tx.
func (s *SharedProjectService) readCurrentProHolderInTransaction(ctx context.Context, tx dal.ReadTransaction, userID string, at time.Time) (*currentPaidProjectAccess, error) {
	payerID, err := s.resolvePayerInTransaction(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	return s.readCurrentProHolder(ctx, tx, userID, payerID, at)
}

// readCurrentProHolder returns the user's current personal Pro grants, or nil
// when the user holds no current Pro. Malformed plan evidence is an error.
func (s *SharedProjectService) readCurrentProHolder(ctx context.Context, tx dal.ReadTransaction, userID, payerID string, at time.Time) (*currentPaidProjectAccess, error) {
	if payerID == "" {
		return nil, nil
	}
	access, err := readCurrentPaidProjectAccess(ctx, sharedProjectReadTransaction{tx}, *s.paid, userID, payerID, at)
	if errors.Is(err, ErrSharedProjectUnauthorized) {
		return nil, nil
	}
	return access, err
}

// cloudOwnerQuota is the owner's plan and quota as one join sees it.
type cloudOwnerQuota struct {
	ownerID, payerID string
	access           *currentPaidProjectAccess
	quotaRecord      record.Record
	quota            *models4datatug.ProtectedProjectQuota
}

// readCloudOwnerQuota reads the owner's current Pro and quota record. A
// missing quota record is returned as quota == nil.
func (s *SharedProjectService) readCloudOwnerQuota(ctx context.Context, tx dal.ReadTransaction, ownerID, payerID string, at time.Time) (cloudOwnerQuota, error) {
	owner := cloudOwnerQuota{ownerID: ownerID, payerID: payerID}
	access, err := s.readCurrentProHolder(ctx, tx, ownerID, payerID, at)
	if err != nil || access == nil {
		return owner, err
	}
	owner.access = access
	quotaRecord, quota := models4datatug.NewProtectedProjectQuotaRecord(s.paid.Mode, s.paid.Product, payerID)
	if err := tx.Get(ctx, quotaRecord); err != nil {
		if record.IsNotFound(err) {
			return owner, nil
		}
		return owner, err
	}
	if quota.Validate() != nil || quota.Mode != s.paid.Mode || quota.Product != s.paid.Product || quota.PayerID != payerID {
		return owner, ErrProtectedProjectQuota
	}
	owner.quotaRecord, owner.quota = quotaRecord, quota
	return owner, nil
}

// cloudJoinDecision is the plan check of one join (REQ share-and-join, (a)–(c)).
type cloudJoinDecision struct {
	allowed     bool
	basis       string
	reason      string // needs_pro or owner_quota_full when refused
	projectSlot bool
}

// decideCloudJoin applies the counting rule of plans-and-ai-metering REQ
// plan-record: protectedProjects counts the owner's projects with at least one
// collaborator admitted under the owner's plan, and protectedProjectUsers the
// people on this project including the owner. Pro joiners never count. Fresh
// reservations by other joiners count as consumed; stale ones are free.
// members is currentOwnerQuotaMembers: the collaborators on the owner's plan
// who are still current parties of the project.
func decideCloudJoin(joinerPro bool, owner cloudOwnerQuota, allocated, members int64, sharing models4datatug.CloudProjectSharing, slotHeld bool, inviteID string, at time.Time, ttl time.Duration) cloudJoinDecision {
	if joinerPro {
		return cloudJoinDecision{allowed: true, basis: models4datatug.CloudJoinBasisJoinerPro}
	}
	if owner.access == nil {
		return cloudJoinDecision{reason: "needs_pro"}
	}
	var reserved int64
	for id, reservation := range sharing.QuotaReservations {
		if id == inviteID || reservation == nil || !at.Before(reservation.ReservedAt.Add(ttl)) {
			continue
		}
		reserved++
	}
	if !slotHeld && allocated >= owner.access.projectLimit {
		return cloudJoinDecision{reason: "owner_quota_full"}
	}
	if 1+members+reserved+1 > owner.access.contactLimit {
		return cloudJoinDecision{reason: "owner_quota_full"}
	}
	return cloudJoinDecision{allowed: true, basis: models4datatug.CloudJoinBasisOwnerQuota, projectSlot: !slotHeld}
}

func cloudProjectAdmitted(ctx context.Context, tx dal.ReadTransaction, spaceID, projectID string) (bool, error) {
	admissionRecord, _ := models4datatug.NewProjectAdmissionRecord(spaceID, projectID)
	if err := tx.Get(ctx, admissionRecord); err != nil {
		if record.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// verifyCloudInvitePin checks the invite and pin through invitus before any
// write. The invite must target the pending record's contact and still be
// claimable by the caller. claimed reports that the caller already accepted
// it, so the caller is a Space member through its contact.
func (s *SharedProjectService) verifyCloudInvitePin(ctx context.Context, spaceID, inviteID, pin, actorID, contactID string, at time.Time) (claimed bool, err error) {
	state, err := s.sharing.invites.ReadInvite(ctx, spaceID, inviteID)
	if err != nil {
		return false, ErrCloudProjectInviteInvalid
	}
	return checkCloudInvitePin(state, pin, actorID, contactID, at)
}

// checkCloudInvitePin decides an invite read from invitus against the caller's
// pin.
func checkCloudInvitePin(state CloudProjectInviteState, pin, actorID, contactID string, at time.Time) (claimed bool, err error) {
	if pin == "" || subtle.ConstantTimeCompare([]byte(state.Pin), []byte(pin)) != 1 || state.ContactID != contactID {
		return false, ErrCloudProjectInviteInvalid
	}
	if !state.Expires.IsZero() && !at.Before(state.Expires) {
		return false, ErrCloudProjectInviteInvalid
	}
	switch state.Status {
	case "pending", "sending", "sent":
		return false, nil
	case "accepted":
		if state.ToUserID == actorID {
			return true, nil
		}
	}
	return false, ErrCloudProjectInviteInvalid
}

// currentOwnerQuotaMembers counts the collaborators admitted under the owner's
// plan who are still current parties through the contact they joined with. A
// member removed from the Space, or one whose contact went inactive, frees
// their collaborator place; a person removed and invited again counts once,
// on the new contact. The project's own slot is unaffected: it stays consumed
// by its owner admission (cloudSlotState, the protected-project inventory).
func currentOwnerQuotaMembers(sharing models4datatug.CloudProjectSharing, parties map[string]*cloudProjectParty) int64 {
	var count int64
	for contactID, member := range sharing.Members {
		if member == nil || member.Basis != models4datatug.CloudJoinBasisOwnerQuota {
			continue
		}
		if party := parties[member.UserID]; party != nil && party.contact.ItemRef.ItemID == contactID {
			count++
		}
	}
	return count
}
