// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"maps"
	"reflect"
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

// Whole-project archive and delete of Space-backed cloud projects
// (first-cloud-project-endpoints REQ space-project-delete-archive).
var (
	// ErrCloudProjectNotOwner refuses a project member who is not its owner.
	ErrCloudProjectNotOwner = errors.New("only the project owner can archive or delete it")
	// ErrCloudProjectConfirmTitleMismatch refuses a delete whose confirmTitle
	// is not the project title.
	ErrCloudProjectConfirmTitleMismatch = errors.New("confirmTitle does not match the project title")
	// ErrCloudProjectDeleted answers a replayed create_cloud_project command
	// whose project was deleted.
	ErrCloudProjectDeleted = errors.New("cloud project was deleted")
)

// CloudProjectSpaceInviteRevoker is a PORT. The host satisfies it with
// invitus' contract4invitus.SpaceInviteRevoker (facade4invitus.NewSpaceInvites()),
// whose method set it repeats. It revokes the dedicated Space's pending
// invites, acting as the authenticated owner in ctx.
type CloudProjectSpaceInviteRevoker interface {
	RevokePendingSpaceInvites(ctx facade.ContextWithUser, spaceID coretypes.SpaceID) (revoked int, err error)
}

// CloudProjectSpaceDeleter is a PORT. The host binds it to Core's
// delete_space facade (facade4spaceus.DeleteSpace), so this module never
// imports Space internals. It refuses whatever delete_space refuses.
type CloudProjectSpaceDeleter interface {
	DeleteCloudProjectSpace(ctx facade.ContextWithUser, spaceID string) error
}

// CloudProjectSpaceMemberRemover is a PORT. The host binds it to contactus'
// remove_space_member facade (facade4contactus.RemoveSpaceMember), which
// takes the member's Space contact. delete_space refuses while any user but
// the owner remains, so a dedicated Space's other members are removed first.
type CloudProjectSpaceMemberRemover interface {
	RemoveSpaceMember(ctx facade.ContextWithUser, spaceID, contactID string) error
}

// CloudProjectLifecycleOptions are the host's optional ports. Without them a
// delete still succeeds: it reports invitesRevokePending or
// membersRemovePending, and the Space stays.
type CloudProjectLifecycleOptions struct {
	Invites CloudProjectSpaceInviteRevoker
	Members CloudProjectSpaceMemberRemover
	Spaces  CloudProjectSpaceDeleter
}

const (
	// cloudPurgeBatch is the most records one purge transaction deletes.
	cloudPurgeBatch = 100
	// cloudPurgeBudget is the most purge reads one delete call makes; the rest
	// resumes on the next call.
	cloudPurgeBudget = 1000
)

type cloudProjectLifecycle struct {
	invites       CloudProjectSpaceInviteRevoker
	members       CloudProjectSpaceMemberRemover
	spaces        CloudProjectSpaceDeleter
	batch, budget int
}

// ConfigureCloudProjectLifecycle binds the host's invite-revoke and
// Space-delete ports. Either may be nil.
func (s *SharedProjectService) ConfigureCloudProjectLifecycle(options CloudProjectLifecycleOptions) error {
	if s == nil || s.ownerLinks == nil {
		return ErrSharedProjectUnavailable
	}
	lifecycle := &cloudProjectLifecycle{batch: cloudPurgeBatch, budget: cloudPurgeBudget}
	if !sharedProjectPortAbsent(options.Invites) {
		lifecycle.invites = options.Invites
	}
	if !sharedProjectPortAbsent(options.Members) {
		lifecycle.members = options.Members
	}
	if !sharedProjectPortAbsent(options.Spaces) {
		lifecycle.spaces = options.Spaces
	}
	s.lifecycle = lifecycle
	return nil
}

func (s *SharedProjectService) cloudLifecycle() cloudProjectLifecycle {
	if s.lifecycle == nil {
		return cloudProjectLifecycle{batch: cloudPurgeBatch, budget: cloudPurgeBudget}
	}
	return *s.lifecycle
}

func (s *SharedProjectService) cloudLifecycleReady() bool {
	return s != nil && s.ownerLinks != nil && !sharedProjectPortAbsent(s.db) && s.now != nil
}

func validateCloudLifecycleIDs(spaceID, projectID string) error {
	if models4datatug.ValidateSharedProjectIdentifier(spaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(projectID) != nil {
		return ErrSharedProjectInvalid
	}
	return nil
}

// CloudProjectArchiveCommand archives (Archived) or restores a cloud project.
type CloudProjectArchiveCommand struct {
	SpaceID, ProjectID string
	Archived           bool
}

// CloudProjectDeleteCommand deletes a cloud project. ConfirmTitle must equal
// the project title.
type CloudProjectDeleteCommand struct {
	SpaceID, ProjectID, ConfirmTitle string
}

// CloudProjectDeleteResult is delete_project's 200 response on the Space path.
type CloudProjectDeleteResult struct {
	// SpaceDeleted: the project's dedicated Space was deleted with it.
	SpaceDeleted bool `json:"spaceDeleted"`
	// PurgePending: some of the project's records remain; calling
	// delete_project again resumes the purge.
	PurgePending bool `json:"purgePending"`
	// InvitesRevokePending: the dedicated Space's invitus invites are not yet
	// revoked (the host has not wired the port, or revoking failed).
	InvitesRevokePending bool `json:"invitesRevokePending"`
	// MembersRemovePending: some of the dedicated Space's other members are
	// not yet removed from it, so the Space stays.
	MembersRemovePending bool `json:"membersRemovePending"`
}

// readOwnedCloudProject reads the project and the caller's role. A missing
// project, a project not served here and a non-member all read as
// ErrProjectNotFound; a member without the owner role is ErrCloudProjectNotOwner.
func (s *SharedProjectService) readOwnedCloudProject(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string) (record.Record, *models4datatug.SharedLinkedProject, map[string]*cloudProjectParty, error) {
	projectRecord, project, err := readCloudProject(ctx, tx, spaceID, projectID)
	if errors.Is(err, ErrCloudProjectUnavailable) || errors.Is(err, ErrSharedProjectUnauthorized) {
		return nil, nil, nil, ErrProjectNotFound
	}
	if err != nil {
		return nil, nil, nil, err
	}
	_, byUser, err := s.readCloudProjectParties(ctx, tx, cloudProjectRef(spaceID, projectID), project)
	if errors.Is(err, ErrSharedProjectUnauthorized) {
		return nil, nil, nil, ErrProjectNotFound
	}
	if err != nil {
		return nil, nil, nil, err
	}
	party := byUser[actorID]
	if party == nil {
		return nil, nil, nil, ErrProjectNotFound
	}
	if !party.has(s.ownerLinks.catalog.owner) {
		return nil, nil, nil, ErrCloudProjectNotOwner
	}
	return projectRecord, project, byUser, nil
}

// cloudProjectUsers are the project's current parties and recorded members.
func cloudProjectUsers(project *models4datatug.SharedLinkedProject, byUser map[string]*cloudProjectParty) []string {
	users := make(map[string]bool, len(byUser)+len(project.Members))
	for user := range byUser {
		users[user] = true
	}
	for _, member := range project.Members {
		if member != nil && member.UserID != "" {
			users[member.UserID] = true
		}
	}
	return slices.Sorted(maps.Keys(users))
}

// cloudProjectMemberContacts are the Space contacts of every member but the
// owner: the recorded members and every other current party.
func cloudProjectMemberContacts(project *models4datatug.SharedLinkedProject, byUser map[string]*cloudProjectParty, ownerID string) []string {
	contacts := make(map[string]bool, len(project.Members))
	for contactID := range project.Members {
		contacts[contactID] = true
	}
	for userID, party := range byUser {
		if userID != ownerID {
			contacts[party.contact.ItemRef.ItemID] = true
		}
	}
	return slices.Sorted(maps.Keys(contacts))
}

// readCloudProjectBriefs returns the index keys of the users that hold the
// project's brief.
func readCloudProjectBriefs(ctx context.Context, tx dal.ReadwriteTransaction, users []string, briefKey string) ([]*record.Key, error) {
	var keys []*record.Key
	for _, user := range users {
		userExtRecord, userExt, exists, err := readProjectIndex(ctx, tx, user)
		if err != nil {
			return nil, err
		}
		if hasBrief(userExt, exists, briefKey) {
			keys = append(keys, userExtRecord.Key())
		}
	}
	return keys, nil
}

func cloudBriefPath(briefKey string) []string {
	return []string{"stores", models4datatug.FirestoreStoreID, "projects", briefKey}
}

// SetCloudProjectArchived archives or restores a Space-backed cloud project
// for its owner: it sets or clears the project's archived stamp and the
// archived flag on every member's brief. The Space, members, role edges,
// invites and quota stay as they are.
func (s *SharedProjectService) SetCloudProjectArchived(ctx context.Context, actorID string, command CloudProjectArchiveCommand) error {
	if !s.cloudLifecycleReady() || actorID == "" {
		return ErrSharedProjectUnavailable
	}
	if err := validateCloudLifecycleIDs(command.SpaceID, command.ProjectID); err != nil {
		return err
	}
	at := s.now().UTC()
	briefKey := models4datatug.SpaceProjectBriefKey(command.SpaceID, command.ProjectID)
	return s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		projectRecord, project, byUser, err := s.readOwnedCloudProject(txCtx, tx, actorID, command.SpaceID, command.ProjectID)
		if err != nil {
			return err
		}
		briefs, err := readCloudProjectBriefs(txCtx, tx, cloudProjectUsers(project, byUser), briefKey)
		if err != nil {
			return err
		}
		var stamp, flag any = update.DeleteField, update.DeleteField
		if command.Archived {
			flag, stamp = true, &models4datatug.Created{At: at}
			if project.Archived != nil {
				stamp = project.Archived // Archiving again keeps the first stamp.
			}
		}
		if err := tx.Update(txCtx, projectRecord.Key(), []update.Update{update.ByFieldName("archived", stamp)}); err != nil {
			return err
		}
		for _, key := range briefs {
			if err := tx.Update(txCtx, key, []update.Update{update.ByFieldPath(append(cloudBriefPath(briefKey), "archived"), flag)}); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteCloudProject deletes a Space-backed cloud project for its owner. One
// transaction removes the project record, both sides of every project-contact
// edge, every member's brief and the owner admission, releases the project's
// owner-quota slot, and marks the create receipt deleted. Then, outside it,
// the dedicated Space's invites are revoked, the project's remaining records
// are purged in bounded batches, and an emptied dedicated Space is deleted.
// A failure after the transaction is reported in the result, never as an
// error. Calling it again for a deleted project resumes what is left.
func (s *SharedProjectService) DeleteCloudProject(ctx facade.ContextWithUser, command CloudProjectDeleteCommand) (CloudProjectDeleteResult, error) {
	if !s.cloudLifecycleReady() || sharedProjectPortAbsent(ctx) || sharedProjectPortAbsent(ctx.User()) || ctx.User().GetUserID() == "" {
		return CloudProjectDeleteResult{}, ErrSharedProjectUnavailable
	}
	if err := validateCloudLifecycleIDs(command.SpaceID, command.ProjectID); err != nil {
		return CloudProjectDeleteResult{}, err
	}
	actorID := ctx.User().GetUserID()
	ownerPayer := ""
	if s.paid != nil {
		ownerPayer = s.resolvePayer(ctx, actorID)
	}
	at := s.now().UTC()
	var receiptKey *record.Key
	var deletion models4datatug.SharedProjectDeletion
	err := s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) (err error) {
		receiptKey, deletion, err = s.deleteCloudProjectCore(txCtx, tx, actorID, ownerPayer, command, at)
		return err
	})
	if errors.Is(err, ErrProjectNotFound) {
		receiptKey, deletion, err = s.readCloudProjectDeletion(ctx, actorID, command)
	}
	if err != nil {
		return CloudProjectDeleteResult{}, err
	}
	return s.finishCloudProjectDelete(ctx, command.SpaceID, command.ProjectID, receiptKey, deletion), nil
}

func (s *SharedProjectService) deleteCloudProjectCore(ctx context.Context, tx dal.ReadwriteTransaction, actorID, ownerPayer string, command CloudProjectDeleteCommand, at time.Time) (*record.Key, models4datatug.SharedProjectDeletion, error) {
	var deletion models4datatug.SharedProjectDeletion
	// Every read precedes the first write (Firestore transaction rule).
	projectRecord, project, byUser, err := s.readOwnedCloudProject(ctx, tx, actorID, command.SpaceID, command.ProjectID)
	if err != nil {
		return nil, deletion, err
	}
	if command.ConfirmTitle != project.Title {
		return nil, deletion, ErrCloudProjectConfirmTitleMismatch
	}
	// The dedicated mark is read before the project record is removed.
	deletion = models4datatug.SharedProjectDeletion{At: at, ActorID: actorID, DedicatedSpace: project.DedicatedSpace, Users: cloudProjectUsers(project, byUser)}
	if project.DedicatedSpace {
		deletion.MemberContacts = cloudProjectMemberContacts(project, byUser, actorID)
	}
	receipt, _, err := findCloudProjectReceipt(ctx, tx, command.SpaceID, command.ProjectID)
	if errors.Is(err, ErrProjectNotFound) {
		err = ErrSharedProjectConflict // A live cloud project always has its receipt.
	}
	if err != nil {
		return nil, deletion, err
	}
	edges, err := readCloudProjectEdgeRemovals(ctx, tx, command.SpaceID, command.ProjectID, project, actorID, at)
	if err != nil {
		return nil, deletion, err
	}
	briefKey := models4datatug.SpaceProjectBriefKey(command.SpaceID, command.ProjectID)
	briefs, err := readCloudProjectBriefs(ctx, tx, deletion.Users, briefKey)
	if err != nil {
		return nil, deletion, err
	}
	admissionKey, quotaKey, quota, err := s.readCloudProjectQuotaRelease(ctx, tx, command.SpaceID, command.ProjectID, project, ownerPayer)
	if err != nil {
		return nil, deletion, err
	}
	for _, edge := range edges {
		if err := tx.Update(ctx, edge.key, []update.Update{update.ByFieldPath([]string{"related"}, edge.graph.Related), update.ByFieldPath([]string{"relatedIDs"}, edge.graph.RelatedIDs)}); err != nil {
			return nil, deletion, err
		}
	}
	for _, key := range briefs {
		if err := tx.Update(ctx, key, []update.Update{update.DeleteByFieldPath(cloudBriefPath(briefKey)...)}); err != nil {
			return nil, deletion, err
		}
	}
	// The record's connections, invites, quotaReservations and quotaSlot go with it.
	if err := tx.Delete(ctx, projectRecord.Key()); err != nil {
		return nil, deletion, err
	}
	if admissionKey != nil {
		if err := tx.Delete(ctx, admissionKey); err != nil {
			return nil, deletion, err
		}
	}
	if quotaKey != nil {
		if err := tx.Update(ctx, quotaKey, []update.Update{update.ByFieldPath([]string{"Allocated"}, quota.Allocated-1), update.ByFieldPath([]string{"Revision"}, quota.Revision+1)}); err != nil {
			return nil, deletion, err
		}
	}
	if err := tx.Update(ctx, receipt.Key(), []update.Update{update.ByFieldPath([]string{"deleted"}, &deletion)}); err != nil {
		return nil, deletion, err
	}
	return receipt.Key(), deletion, nil
}

// findCloudProjectReceipt finds the project's create receipt. The receipt is
// keyed by its command, so it is found by its project field.
func findCloudProjectReceipt(ctx context.Context, executor dal.QueryExecutor, spaceID, projectID string) (record.Record, *models4datatug.SharedProjectCreateReceipt, error) {
	collection := models4datatug.SharedProjectCreateReceiptsCollection
	query := dal.From(dal.NewCollectionRef(collection, "", models4datatug.SharedProjectExtensionKey(spaceID))).NewQuery().
		WhereField("projectID", dal.Equal, projectID).Limit(2).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(collection, reflect.String, new(models4datatug.SharedProjectCreateReceipt))
	})
	rows, err := executeCompleteInventoryQuery(ctx, executor, query)
	if err != nil {
		return nil, nil, err
	}
	if len(rows) != 1 {
		return nil, nil, ErrProjectNotFound
	}
	receipt, _ := rows[0].Data().(*models4datatug.SharedProjectCreateReceipt)
	return rows[0], receipt, nil
}

// readCloudProjectDeletion resumes a deleted project for the owner who
// deleted it, with the same confirmTitle. Anyone else reads ErrProjectNotFound.
func (s *SharedProjectService) readCloudProjectDeletion(ctx context.Context, actorID string, command CloudProjectDeleteCommand) (*record.Key, models4datatug.SharedProjectDeletion, error) {
	receiptRecord, receipt, err := findCloudProjectReceipt(ctx, s.db, command.SpaceID, command.ProjectID)
	if err != nil {
		return nil, models4datatug.SharedProjectDeletion{}, err
	}
	if receipt.Deleted == nil || receipt.Deleted.ActorID != actorID {
		return nil, models4datatug.SharedProjectDeletion{}, ErrProjectNotFound
	}
	if receipt.Title != command.ConfirmTitle {
		return nil, models4datatug.SharedProjectDeletion{}, ErrCloudProjectConfirmTitleMismatch
	}
	return receiptRecord.Key(), *receipt.Deleted, nil
}

type cloudContactEdgeRemoval struct {
	key   *record.Key
	graph contract4linkage.WithRelatedAndIDs
}

// readCloudProjectEdgeRemovals reads the contact side of every project-contact
// edge and returns the contact graphs without the project. The project side
// goes with the project record.
func readCloudProjectEdgeRemovals(ctx context.Context, tx dal.ReadwriteTransaction, spaceID, projectID string, project *models4datatug.SharedLinkedProject, actorID string, at time.Time) ([]cloudContactEdgeRemoval, error) {
	projectRef := cloudProjectRef(spaceID, projectID)
	var out []cloudContactEdgeRemoval
	for _, key := range slices.Sorted(maps.Keys(project.Related["contactus"]["contacts"])) {
		// readCloudProjectParties has already validated every graph key.
		contactRef, _ := contactRefFromGraphKey(coretypes.SpaceID(spaceID), key)
		contactRecord, graph := models4datatug.NewProjectContactLinkageRecord(contactRef)
		if err := tx.Get(ctx, contactRecord); err != nil {
			if record.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		item, err := graphItem(*graph, contactRef.SpaceID, projectRef)
		if err != nil || item == nil {
			continue
		}
		next := cloneProjectLinkage(*graph)
		_, _ = next.ApplyDirectedRelationshipAndID(at, actorID, contactRef.SpaceID, contract4linkage.RelationshipItemRolesCommand{ItemRef: projectRef.ItemRef, Remove: &contract4linkage.RolesCommand{RolesToItem: rolesOf(item, false), RolesOfItem: rolesOf(item, true)}})
		out = append(out, cloudContactEdgeRemoval{key: contactRecord.Key(), graph: next})
	}
	return out, nil
}

// readCloudProjectQuotaRelease reads what deleting the project gives back to
// the owner's protected-project quota: an owner admission releases its slot;
// an unadmitted, unconsumed quotaSlot returns its count to the owner's quota.
// A Business project has no counter, so its quota record is absent.
func (s *SharedProjectService) readCloudProjectQuotaRelease(ctx context.Context, tx dal.ReadwriteTransaction, spaceID, projectID string, project *models4datatug.SharedLinkedProject, ownerPayer string) (admissionKey, quotaKey *record.Key, quota *models4datatug.ProtectedProjectQuota, err error) {
	admissionRecord, admission := models4datatug.NewProjectAdmissionRecord(spaceID, projectID)
	var mode, product, payer string
	switch err = tx.Get(ctx, admissionRecord); {
	case err == nil:
		admissionKey = admissionRecord.Key()
		mode, product, payer = admission.Mode, admission.Product, admission.PayerID
	case !record.IsNotFound(err):
		return nil, nil, nil, err
	case project.QuotaSlot == nil || project.OwnerQuotaMembers() > 0 || s.paid == nil || ownerPayer == "":
		return nil, nil, nil, nil
	default:
		mode, product, payer = s.paid.Mode, s.paid.Product, ownerPayer
	}
	quotaRecord, value := models4datatug.NewProtectedProjectQuotaRecord(mode, product, payer)
	if err := tx.Get(ctx, quotaRecord); err != nil {
		if record.IsNotFound(err) {
			return admissionKey, nil, nil, nil
		}
		return nil, nil, nil, err
	}
	if value.Allocated <= 0 {
		return admissionKey, nil, nil, nil
	}
	return admissionKey, quotaRecord.Key(), value, nil
}

// updateCloudDeletion records one finished step on the receipt's deletion mark.
func (s *SharedProjectService) updateCloudDeletion(ctx context.Context, receiptKey *record.Key, field string, value any) error {
	return s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(txCtx, receiptKey, []update.Update{update.ByFieldPath([]string{"deleted", field}, value)})
	})
}

// finishCloudProjectDelete runs the resumable steps after the transactional
// core: revoke the dedicated Space's invites, purge, then delete the emptied
// dedicated Space. Each step that finished is recorded on the receipt.
func (s *SharedProjectService) finishCloudProjectDelete(ctx facade.ContextWithUser, spaceID, projectID string, receiptKey *record.Key, deletion models4datatug.SharedProjectDeletion) CloudProjectDeleteResult {
	lifecycle := s.cloudLifecycle()
	if deletion.DedicatedSpace && !deletion.InvitesRevoked && lifecycle.invites != nil {
		if _, err := lifecycle.invites.RevokePendingSpaceInvites(ctx, coretypes.SpaceID(spaceID)); err == nil {
			deletion.InvitesRevoked = true
			_ = s.updateCloudDeletion(ctx, receiptKey, "invitesRevoked", true)
		}
	}
	if !deletion.PurgeDone {
		deletion.PurgeDone = s.purgeCloudProject(ctx, lifecycle, receiptKey, spaceID, projectID, deletion)
	}
	if deletion.DedicatedSpace && deletion.PurgeDone && len(deletion.MemberContacts) > 0 && lifecycle.members != nil {
		deletion.MemberContacts = s.removeCloudSpaceMembers(ctx, lifecycle.members, receiptKey, spaceID, deletion.MemberContacts)
	}
	if deletion.DedicatedSpace && deletion.PurgeDone && len(deletion.MemberContacts) == 0 && !deletion.SpaceDeleted && lifecycle.spaces != nil {
		if lifecycle.spaces.DeleteCloudProjectSpace(ctx, spaceID) == nil {
			deletion.SpaceDeleted = true
			_ = s.updateCloudDeletion(ctx, receiptKey, "spaceDeleted", true)
		}
	}
	return CloudProjectDeleteResult{
		SpaceDeleted:         deletion.SpaceDeleted,
		PurgePending:         !deletion.PurgeDone,
		InvitesRevokePending: deletion.DedicatedSpace && !deletion.InvitesRevoked,
		MembersRemovePending: len(deletion.MemberContacts) > 0,
	}
}

// removeCloudSpaceMembers removes the dedicated Space's other members one by
// one, recording the rest on the receipt after each, and stops at the first
// failure. It returns the contacts still to remove.
func (s *SharedProjectService) removeCloudSpaceMembers(ctx facade.ContextWithUser, members CloudProjectSpaceMemberRemover, receiptKey *record.Key, spaceID string, contacts []string) []string {
	for len(contacts) > 0 {
		if members.RemoveSpaceMember(ctx, spaceID, contacts[0]) != nil {
			break
		}
		contacts = contacts[1:]
		_ = s.updateCloudDeletion(ctx, receiptKey, "memberContacts", contacts)
	}
	return contacts
}
