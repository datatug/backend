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
	"github.com/sneat-co/sneat-core-modules/linkage/facade4linkage"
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

// CloudProjectDeleteResumeQueue is a PORT for the event-driven follow-up of a
// delete that could not finish in its request. The host binds it to its
// Cloud Tasks delayed work (as it does for watch changes) and, when the task
// runs, calls SharedProjectService.ResumeCloudProjectDelete with the same ids.
//
// ResumeCloudProjectDelete acts as the owner recorded on the receipt without
// any proof of its caller, so the host's task handler must be internal only:
// reachable solely by Cloud Tasks with its OIDC token verified, never as a
// public route. The handler's context must carry the Sneat DB
// (facade.WithSneatDB), which Core's facades read from it.
type CloudProjectDeleteResumeQueue interface {
	EnqueueCloudProjectDeleteResume(ctx context.Context, spaceID, projectID string, delay time.Duration) error
}

// CloudProjectLifecycleOptions are the host's optional ports. Without them a
// delete still succeeds: it reports the step as pending, and the Space stays.
type CloudProjectLifecycleOptions struct {
	Invites CloudProjectSpaceInviteRevoker
	Members CloudProjectSpaceMemberRemover
	Spaces  CloudProjectSpaceDeleter
	Resume  CloudProjectDeleteResumeQueue
}

const (
	// cloudPurgeBatch is the most records one purge transaction deletes.
	cloudPurgeBatch = 100
	// cloudPurgeBudget is the most purge reads one call makes.
	cloudPurgeBudget = 20000
	// cloudDeleteDeadline bounds the work after the core in one call, well
	// under the request timeout; what is left resumes through the queue.
	cloudDeleteDeadline = 20 * time.Second
	// cloudDeleteResumes bounds how many follow-up tasks one delete enqueues.
	cloudDeleteResumes = 10
	// cloudDeleteResumeDelay is the delay of each follow-up task.
	cloudDeleteResumeDelay = time.Minute
)

type cloudProjectLifecycle struct {
	invites       CloudProjectSpaceInviteRevoker
	members       CloudProjectSpaceMemberRemover
	spaces        CloudProjectSpaceDeleter
	resume        CloudProjectDeleteResumeQueue
	batch, budget int
	deadline      time.Duration
	clock         func() time.Time
}

func defaultCloudProjectLifecycle() *cloudProjectLifecycle {
	return &cloudProjectLifecycle{batch: cloudPurgeBatch, budget: cloudPurgeBudget, deadline: cloudDeleteDeadline, clock: time.Now}
}

// ConfigureCloudProjectLifecycle binds the host's invite-revoke and
// Space-delete ports. Either may be nil.
func (s *SharedProjectService) ConfigureCloudProjectLifecycle(options CloudProjectLifecycleOptions) error {
	if s == nil || s.ownerLinks == nil {
		return ErrSharedProjectUnavailable
	}
	lifecycle := defaultCloudProjectLifecycle()
	if !sharedProjectPortAbsent(options.Invites) {
		lifecycle.invites = options.Invites
	}
	if !sharedProjectPortAbsent(options.Members) {
		lifecycle.members = options.Members
	}
	if !sharedProjectPortAbsent(options.Spaces) {
		lifecycle.spaces = options.Spaces
	}
	if !sharedProjectPortAbsent(options.Resume) {
		lifecycle.resume = options.Resume
	}
	s.lifecycle = lifecycle
	return nil
}

func (s *SharedProjectService) cloudLifecycle() cloudProjectLifecycle {
	if s.lifecycle == nil {
		return *defaultCloudProjectLifecycle()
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
// Every *Pending flag names a step that is left; the server resumes it.
type CloudProjectDeleteResult struct {
	// SpaceDeleted: the project's dedicated Space was deleted with it.
	SpaceDeleted bool `json:"spaceDeleted"`
	// SpaceKept: the dedicated Space still holds another DataTug project or
	// live DataTug data, so it is treated as shared: no invite is revoked, no
	// member removed, and the Space stays.
	SpaceKept bool `json:"spaceKept"`
	// PurgePending: some of the project's records remain; calling
	// delete_project again resumes the purge.
	PurgePending bool `json:"purgePending"`
	// InvitesRevokePending: the dedicated Space's invitus invites are not yet
	// revoked (the host has not wired the port, or revoking failed).
	InvitesRevokePending bool `json:"invitesRevokePending"`
	// MembersRemovePending: some of the dedicated Space's other members are
	// not yet removed from it, so the Space stays.
	MembersRemovePending bool `json:"membersRemovePending"`
	// SpaceDeletePending: the dedicated Space is not yet deleted (the port is
	// unwired, an earlier step is pending, or delete_space refused).
	SpaceDeletePending bool `json:"spaceDeletePending"`
	// ResumeQueued: a server follow-up is queued for the pending steps. When a
	// step is pending and none is queued, calling delete_project again is the
	// only way to advance it.
	ResumeQueued bool `json:"resumeQueued"`
}

// Pending reports whether any step is left.
func (r CloudProjectDeleteResult) Pending() bool {
	return r.PurgePending || r.InvitesRevokePending || r.MembersRemovePending || r.SpaceDeletePending
}

// ownedCloudProject is the current project plus the separate cleanup roster.
// Permission is decided by the native effective-Owner union for managed
// projects; byUser is directory/cleanup bookkeeping only and is never used to
// derive or widen permission.
type ownedCloudProject struct {
	record  record.Record
	project *models4datatug.SharedLinkedProject
	byUser  map[string]*cloudProjectParty
}

// readCloudProjectLifecycleRoles returns the current effective roles for a
// managed protected Cloud project. Archive/restore of the PROJECT itself stays
// a narrow control-plane operation: content evaluators keep suppressing
// archived grants, while lifecycle authorization still proves the current
// native grant generation, member/binding, root and admission tuple.
func (s *SharedProjectService) readCloudProjectLifecycleRoles(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string, project *models4datatug.SharedLinkedProject) ([]string, error) {
	if project.Status == "deleted" {
		return nil, ErrProjectNotFound
	}
	ref := cloudProjectRef(spaceID, projectID)
	if project.Archived == nil && project.Status != "archived" {
		roles, _, _, err := s.spaceAccessRoles(ctx, tx, actorID, ref, project)
		return roles, err
	}
	if !validProjectLifecycleEpoch(project.ProjectLifecycleEpoch) {
		return nil, ErrProjectNotFound
	}
	direct, _, err := s.currentDirectRoles(ctx, tx, actorID, ref, project)
	if err != nil {
		return nil, err
	}
	derived, _ := s.readSpaceDerivedLifecycleRoles(ctx, tx, actorID, ref, project)
	return models4datatug.NormalizeSpaceAccessRoles(append(direct, derived...))
}

// readCloudProjectDirectParties is the cleanup/directory roster of genuinely
// current direct project contact edges. It deliberately does not require a
// singleton Owner: multiple direct Owners and a Space-derived acting Owner are
// allowed, and a derived Owner simply has no direct party entry.
func (s *SharedProjectService) readCloudProjectDirectParties(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef, project *models4datatug.SharedLinkedProject) (map[string]*cloudProjectParty, error) {
	rolesByContact, err := readProjectContactRoles(ref.SpaceID, project.WithRelatedAndIDs, s.ownerLinks.catalog)
	if err != nil {
		return nil, err
	}
	byUser := make(map[string]*cloudProjectParty)
	for contactRef, roles := range rolesByContact {
		if contactRef.SpaceID != ref.SpaceID || len(roles) == 0 {
			continue
		}
		state, err := s.ownerLinks.contacts.ReadCurrentProjectContact(ctx, sharedProjectReadTransaction{tx}, contactRef)
		if err != nil {
			return nil, keepTxAbort(ErrSharedProjectQueryUnavailable, err)
		}
		if state.Ref != contactRef || !state.Exists || !state.Active || state.UserID == "" {
			continue
		}
		contactRecord, contactGraph := models4datatug.NewProjectContactLinkageRecord(contactRef)
		if err := tx.Get(ctx, contactRecord); err != nil || contactGraph.Validate() != nil {
			return nil, keepTxAbort(ErrSharedProjectQueryUnavailable, err)
		}
		edge, err := graphItem(*contactGraph, contactRef.SpaceID, ref)
		if err != nil || !reflect.DeepEqual(rolesOf(edge, false), roles) {
			return nil, ErrSharedProjectConflict
		}
		if _, duplicate := byUser[state.UserID]; duplicate {
			return nil, ErrSharedProjectUnauthorized
		}
		byUser[state.UserID] = &cloudProjectParty{contact: contactRef, state: state, roles: roles}
	}
	return byUser, nil
}

// readOwnedCloudProject reads the project and proves the caller's effective
// Owner role. Managed protected projects use the current native direct+Space
// union; the legacy singleton party reader remains unchanged for
// private/unmanaged projects. The cleanup roster is read separately so a
// Space-derived Owner cannot cause a nil party lookup or a forged party entry.
func (s *SharedProjectService) readOwnedCloudProject(ctx context.Context, tx dal.ReadTransaction, actorID, spaceID, projectID string) (*ownedCloudProject, error) {
	projectRecord, project, err := readCloudProject(ctx, tx, spaceID, projectID)
	if errors.Is(err, ErrCloudProjectUnavailable) || errors.Is(err, ErrSharedProjectUnauthorized) {
		return nil, ErrProjectNotFound
	}
	if err != nil {
		return nil, err
	}
	if managedSpaceProject(project) {
		roles, err := s.readCloudProjectLifecycleRoles(ctx, tx, actorID, spaceID, projectID, project)
		if err != nil {
			if errors.Is(err, ErrSharedProjectUnauthorized) {
				return nil, ErrProjectNotFound
			}
			return nil, err
		}
		if len(roles) == 0 {
			return nil, ErrProjectNotFound
		}
		if !slices.Contains(roles, s.ownerLinks.catalog.owner) {
			return nil, ErrCloudProjectNotOwner
		}
		byUser, err := s.readCloudProjectDirectParties(ctx, tx, cloudProjectRef(spaceID, projectID), project)
		if err != nil {
			return nil, err
		}
		return &ownedCloudProject{record: projectRecord, project: project, byUser: byUser}, nil
	}
	_, byUser, err := s.readCloudProjectParties(ctx, tx, cloudProjectRef(spaceID, projectID), project)
	if errors.Is(err, ErrSharedProjectUnauthorized) {
		return nil, ErrProjectNotFound
	}
	if err != nil {
		return nil, err
	}
	party := byUser[actorID]
	if party == nil {
		return nil, ErrProjectNotFound
	}
	if !party.has(s.ownerLinks.catalog.owner) {
		return nil, ErrCloudProjectNotOwner
	}
	return &ownedCloudProject{record: projectRecord, project: project, byUser: byUser}, nil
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
// acting owner: the recorded members and every other current direct party. An
// inherited/Space-derived Owner has no direct party here, so there is no
// singleton party assumption and no nil dereference.
func cloudProjectMemberContacts(project *models4datatug.SharedLinkedProject, byUser map[string]*cloudProjectParty, ownerID string) []string {
	contacts := make(map[string]bool, len(project.Members))
	for contactID, member := range project.Members {
		if member != nil && member.UserID != "" && member.UserID != ownerID {
			contacts[contactID] = true
		}
	}
	for userID, party := range byUser {
		if userID == ownerID || party == nil {
			continue
		}
		if contactID := party.contact.ItemRef.ItemID; contactID != "" {
			contacts[contactID] = true
		}
	}
	// The acting owner's own direct contact is never removed.
	if ownerParty := byUser[ownerID]; ownerParty != nil {
		delete(contacts, ownerParty.contact.ItemRef.ItemID)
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
		owned, err := s.readOwnedCloudProject(txCtx, tx, actorID, command.SpaceID, command.ProjectID)
		if err != nil {
			return err
		}
		projectRecord, project, byUser := owned.record, owned.project, owned.byUser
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
		// Only an actual archive/restore transition advances the opaque
		// incarnation. Repeated archive/restore is a no-op for admissions and an
		// ordinary title/profile edit never touches it. The fresh epoch is
		// written in the same transaction as the archived stamp, and a malformed
		// previous value fails closed instead of being accepted/repaired.
		transition := command.Archived && project.Archived == nil || !command.Archived && project.Archived != nil
		updates := []update.Update{update.ByFieldName("archived", stamp)}
		if transition {
			if err := rotateProjectLifecycleEpoch(project); err != nil {
				return err
			}
			updates = append(updates, update.ByFieldName("projectLifecycleEpoch", project.ProjectLifecycleEpoch))
		}
		if err := tx.Update(txCtx, projectRecord.Key(), updates); err != nil {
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
	payer := cloudOwnerPayer{}
	if s.paid != nil {
		payer = s.resolveCloudOwnerPayer(ctx, actorID)
	}
	at := s.now().UTC()
	var receiptKey *record.Key
	var deletion models4datatug.SharedProjectDeletion
	err := s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) (err error) {
		receiptKey, deletion, err = s.deleteCloudProjectCore(txCtx, tx, actorID, payer, command, at)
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

func (s *SharedProjectService) deleteCloudProjectCore(ctx context.Context, tx dal.ReadwriteTransaction, actorID string, payer cloudOwnerPayer, command CloudProjectDeleteCommand, at time.Time) (*record.Key, models4datatug.SharedProjectDeletion, error) {
	var deletion models4datatug.SharedProjectDeletion
	// Every read precedes the first write (Firestore transaction rule).
	owned, err := s.readOwnedCloudProject(ctx, tx, actorID, command.SpaceID, command.ProjectID)
	if err != nil {
		return nil, deletion, err
	}
	projectRecord, project, byUser := owned.record, owned.project, owned.byUser
	if command.ConfirmTitle != project.Title {
		return nil, deletion, ErrCloudProjectConfirmTitleMismatch
	}
	// The dedicated mark is read before the project record is removed.
	deletion = models4datatug.SharedProjectDeletion{At: at, ActorID: actorID, Title: project.Title, DedicatedSpace: project.DedicatedSpace, Users: cloudProjectUsers(project, byUser)}
	if project.DedicatedSpace {
		deletion.MemberContacts = cloudProjectMemberContacts(project, byUser, actorID)
	}
	receipt, receiptData, err := findCloudProjectReceipt(ctx, tx, command.SpaceID, command.ProjectID)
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
	spaceEdges, err := readCloudProjectSpaceEdgeRemovals(ctx, tx, command.SpaceID, command.ProjectID, project, actorID, at)
	if err != nil {
		return nil, deletion, err
	}
	briefKey := models4datatug.SpaceProjectBriefKey(command.SpaceID, command.ProjectID)
	briefs, err := readCloudProjectBriefs(ctx, tx, deletion.Users, briefKey)
	if err != nil {
		return nil, deletion, err
	}
	admissionKey, quotaKey, quota, err := s.readCloudProjectQuotaRelease(ctx, tx, command.SpaceID, command.ProjectID, project, receiptData, payer)
	if err != nil {
		return nil, deletion, err
	}
	for _, edge := range edges {
		if err := tx.Update(ctx, edge.key, []update.Update{update.ByFieldPath([]string{"related"}, edge.graph.Related), update.ByFieldPath([]string{"relatedIDs"}, edge.graph.RelatedIDs)}); err != nil {
			return nil, deletion, err
		}
	}
	for _, edge := range spaceEdges {
		if err := edge.adapter.UpdateProjectSpaceEndpoint(ctx, tx, edge.before, edge.before.Version, edge.graph); err != nil {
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
	if receipt.Deleted.Title != command.ConfirmTitle {
		return nil, models4datatug.SharedProjectDeletion{}, ErrCloudProjectConfirmTitleMismatch
	}
	return receiptRecord.Key(), *receipt.Deleted, nil
}

type cloudContactEdgeRemoval struct {
	key   *record.Key
	graph contract4linkage.WithRelatedAndIDs
}

type cloudSpaceEdgeRemoval struct {
	adapter nativeProjectSpaceAdapter
	before  contract4linkage.ProjectSpaceEndpoint
	graph   contract4linkage.WithRelatedAndIDs
}

// cloudProjectRemovalItemRef returns the project item ref exactly as it is keyed
// in a graph owned by ownerSpace: bare when the graph's Space owns the project,
// and qualified as projectID@owningSpace otherwise. The removal must name the
// same key graphItem matched, or a foreign grantee's roles survive untouched.
func cloudProjectRemovalItemRef(ownerSpace coretypes.SpaceID, projectRef contract4linkage.RelationshipEntityRef) coretypes.ItemRef {
	itemRef := projectRef.ItemRef
	if ownerSpace != projectRef.SpaceID {
		itemRef.ItemID = projectRef.ItemRef.ItemID + coretypes.SpaceItemIDSeparator + string(projectRef.SpaceID)
	}
	return itemRef
}

// readCloudProjectSpaceEdgeRemovals reads the grantee Space side of every
// project-to-Space association so deleting the project also removes its stale
// reciprocal reference. The project side disappears with the project record.
func readCloudProjectSpaceEdgeRemovals(ctx context.Context, tx dal.ReadwriteTransaction, spaceID, projectID string, project *models4datatug.SharedLinkedProject, actorID string, at time.Time) ([]cloudSpaceEdgeRemoval, error) {
	projectRef := cloudProjectRef(spaceID, projectID)
	spaceIDs, err := projectSpaceIDs(project)
	if err != nil {
		return nil, err
	}
	adapter := nativeProjectSpaceAdapter{spaceFields: map[string]map[string]any{}}
	var out []cloudSpaceEdgeRemoval
	for _, id := range spaceIDs {
		spaceRef := facade4linkage.RootSpaceRelationshipRef(coretypes.SpaceID(id))
		before, err := adapter.LoadProjectSpaceEndpoint(ctx, tx, spaceRef)
		if err != nil {
			return nil, err
		}
		item, err := graphItem(before.Linkage, coretypes.SpaceID(id), projectRef)
		if err != nil {
			return nil, err
		}
		if item == nil {
			continue
		}
		next := cloneProjectLinkage(before.Linkage)
		removeRef := cloudProjectRemovalItemRef(coretypes.SpaceID(id), projectRef)
		if _, err = applyDirectedRelationshipAndID(&next, at, actorID, coretypes.SpaceID(id), contract4linkage.RelationshipItemRolesCommand{ItemRef: removeRef, Remove: &contract4linkage.RolesCommand{RolesToItem: rolesOf(item, false), RolesOfItem: rolesOf(item, true)}}); err != nil {
			return nil, err
		}
		out = append(out, cloudSpaceEdgeRemoval{adapter: adapter, before: before, graph: next})
	}
	return out, nil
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
		removeRef := cloudProjectRemovalItemRef(contactRef.SpaceID, projectRef)
		if _, err = applyDirectedRelationshipAndID(&next, at, actorID, contactRef.SpaceID, contract4linkage.RelationshipItemRolesCommand{ItemRef: removeRef, Remove: &contract4linkage.RolesCommand{RolesToItem: rolesOf(item, false), RolesOfItem: rolesOf(item, true)}}); err != nil {
			return nil, err
		}
		out = append(out, cloudContactEdgeRemoval{key: contactRecord.Key(), graph: next})
	}
	return out, nil
}

// cloudOwnerPayer is the owner's personal account: an id, none (no account),
// or a directory failure.
type cloudOwnerPayer struct {
	id  string
	err error
}

// resolveCloudOwnerPayer asks the directory directly: ResolvePersonalPayer
// folds every directory error into ErrPersonalAccountUnavailable, which here
// must stay distinct from a transient failure. The directory answers
// ErrPersonalAccountUnavailable when the user has no personal account.
func (s *SharedProjectService) resolveCloudOwnerPayer(ctx context.Context, userID string) cloudOwnerPayer {
	if s.paid.Directory == nil {
		return cloudOwnerPayer{}
	}
	account, err := s.paid.Directory.PersonalAccount(ctx, userID)
	switch {
	case errors.Is(err, ErrPersonalAccountUnavailable):
		return cloudOwnerPayer{}
	case err != nil:
		return cloudOwnerPayer{err: err}
	case models4datatug.ValidateSharedProjectIdentifier(account.ID) != nil:
		return cloudOwnerPayer{}
	}
	return cloudOwnerPayer{id: account.ID}
}

// readCloudProjectQuotaRelease reads what deleting the project gives back to
// the owner's protected-project quota: an owner admission releases its slot;
// an unadmitted, unconsumed quotaSlot returns its count to the owner's quota.
// A Business project has no counter, so its quota record is absent.
//
// Refund identity is immutable funding provenance, never the CURRENT binding of
// the original owner contact. The r8 fallback resolved receipt.OwnerContact to
// the contact's current UserID and then to that user's current payer; a contact
// rebind or account change therefore redirected the release to another
// account. An admission carries the exact mode/product/payer. An immutable paid
// create receipt carries the same fields for a funded project without an
// admission. With neither, a held slot is unprovable and fails closed; the
// acting user, the current contact payer and the creator are never substitutes.
// Legacy projects with no payer evidence and no held owner slot keep their
// existing no-refund semantics.
func (s *SharedProjectService) readCloudProjectQuotaRelease(ctx context.Context, tx dal.ReadwriteTransaction, spaceID, projectID string, project *models4datatug.SharedLinkedProject, receipt *models4datatug.SharedProjectCreateReceipt, payer cloudOwnerPayer) (admissionKey, quotaKey *record.Key, quota *models4datatug.ProtectedProjectQuota, err error) {
	admissionRecord, admission := models4datatug.NewProjectAdmissionRecord(spaceID, projectID)
	var mode, product, payerID string
	switch err = tx.Get(ctx, admissionRecord); {
	case err == nil:
		admissionKey = admissionRecord.Key()
		mode, product, payerID = admission.Mode, admission.Product, admission.PayerID
	case !record.IsNotFound(err):
		return nil, nil, nil, err
	case project.QuotaSlot == nil || project.OwnerQuotaMembers() > 0 || s.paid == nil:
		return nil, nil, nil, nil
	case receipt != nil && receipt.PayerID != "":
		// Immutable paid-create funding. It is independent of the current
		// owner-contact binding and of the acting user's payer.
		if models4datatug.ValidateSharedProjectIdentifier(receipt.PayerID) != nil || models4datatug.ValidateSharedProjectIdentifier(receipt.Product) != nil || (receipt.Mode != "test" && receipt.Mode != "live") {
			return nil, nil, nil, ErrSharedProjectUnavailable
		}
		mode, product, payerID = receipt.Mode, receipt.Product, receipt.PayerID
	case receipt != nil && receipt.OwnerContact.Present():
		// An owner-contact proof names the contact, not its immutable payer. A
		// later rebind must not redirect the old slot's refund.
		return nil, nil, nil, ErrSharedProjectUnavailable
	case payer.err != nil:
		// A directory failure is retried, never turned into a skipped refund.
		return nil, nil, nil, ErrSharedProjectUnavailable
	case payer.id == "":
		return nil, nil, nil, nil // An owner without an account holds no quota to refund.
	default:
		// A nonempty acting-user payer is still not proof of the original
		// allocation. Fail closed rather than release someone else's slot.
		return nil, nil, nil, ErrSharedProjectUnavailable
	}
	quotaRecord, value := models4datatug.NewProtectedProjectQuotaRecord(mode, product, payerID)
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

// ResumeCloudProjectDelete is the event-driven follow-up of a delete: the
// host's task calls it with the ids it enqueued. It acts as the owner who
// deleted the project, as recorded on the receipt, and enqueues itself again
// while a step it can do is left, at most cloudDeleteResumes times.
func (s *SharedProjectService) ResumeCloudProjectDelete(ctx context.Context, spaceID, projectID string) (CloudProjectDeleteResult, error) {
	if !s.cloudLifecycleReady() || sharedProjectPortAbsent(ctx) {
		return CloudProjectDeleteResult{}, ErrSharedProjectUnavailable
	}
	if err := validateCloudLifecycleIDs(spaceID, projectID); err != nil {
		return CloudProjectDeleteResult{}, err
	}
	receiptRecord, receipt, err := findCloudProjectReceipt(ctx, s.db, spaceID, projectID)
	if err != nil {
		return CloudProjectDeleteResult{}, err
	}
	if receipt.Deleted == nil {
		return CloudProjectDeleteResult{}, ErrProjectNotFound
	}
	owner := facade.NewContextWithUserID(ctx, receipt.Deleted.ActorID)
	return s.finishCloudProjectDelete(owner, spaceID, projectID, receiptRecord.Key(), *receipt.Deleted), nil
}

// finishCloudProjectDelete runs the resumable steps after the transactional
// core, until done or until the call's deadline: purge; then, for a dedicated
// Space that holds no other DataTug project or live data, revoke its invites,
// remove its other members and delete it. Each finished step is recorded on
// the receipt; a step whose record fails stops the call, so it stays pending.
// What is left is handed to the resume queue.
func (s *SharedProjectService) finishCloudProjectDelete(ctx facade.ContextWithUser, spaceID, projectID string, receiptKey *record.Key, deletion models4datatug.SharedProjectDeletion) CloudProjectDeleteResult {
	lifecycle := s.cloudLifecycle()
	kept := s.runCloudProjectDeleteSteps(ctx, lifecycle, spaceID, projectID, receiptKey, &deletion)
	dedicated := deletion.DedicatedSpace && !kept
	result := CloudProjectDeleteResult{
		SpaceDeleted:         deletion.SpaceDeleted,
		SpaceKept:            kept,
		PurgePending:         !deletion.PurgeDone,
		InvitesRevokePending: dedicated && !deletion.InvitesRevoked,
		MembersRemovePending: dedicated && len(deletion.MemberContacts) > 0,
		SpaceDeletePending:   dedicated && !deletion.SpaceDeleted,
	}
	actionable := result.PurgePending || result.InvitesRevokePending && lifecycle.invites != nil ||
		result.MembersRemovePending && lifecycle.members != nil || result.SpaceDeletePending && lifecycle.spaces != nil
	// The follow-up is counted before it is queued, so a lost counter write
	// can never make the resumes unbounded; a failed enqueue gives it back.
	if actionable && lifecycle.resume != nil && deletion.Resumes < cloudDeleteResumes &&
		s.updateCloudDeletion(ctx, receiptKey, "resumes", deletion.Resumes+1) == nil {
		if lifecycle.resume.EnqueueCloudProjectDeleteResume(ctx, spaceID, projectID, cloudDeleteResumeDelay) == nil {
			result.ResumeQueued = true
		} else {
			_ = s.updateCloudDeletion(ctx, receiptKey, "resumes", deletion.Resumes)
		}
	}
	return result
}

// runCloudProjectDeleteSteps advances deletion in place. It reports whether
// the Space was found to hold other DataTug data and so is kept.
func (s *SharedProjectService) runCloudProjectDeleteSteps(ctx facade.ContextWithUser, lifecycle cloudProjectLifecycle, spaceID, projectID string, receiptKey *record.Key, deletion *models4datatug.SharedProjectDeletion) (kept bool) {
	deadline := lifecycle.clock().Add(lifecycle.deadline)
	// One cheap read, the cleanup participant's own, before any irreversible
	// Space step: another project or live DataTug data keeps the Space. An
	// unreadable answer runs no Space step in this call.
	spaceSteps := func() bool {
		if !deletion.DedicatedSpace || deletion.SpaceDeleted {
			return false
		}
		live, err := spaceHoldsLiveDataTugProjects(ctx, s.db, spaceID)
		kept = kept || live
		return err == nil && !live
	}
	// Invites are revoked first, so nobody joins the Space while the purge runs.
	if !deletion.InvitesRevoked && lifecycle.invites != nil && spaceSteps() {
		if _, err := lifecycle.invites.RevokePendingSpaceInvites(ctx, coretypes.SpaceID(spaceID)); err == nil && s.updateCloudDeletion(ctx, receiptKey, "invitesRevoked", true) == nil {
			deletion.InvitesRevoked = true
		}
	}
	if !deletion.PurgeDone {
		deletion.PurgeDone = s.purgeCloudProject(ctx, lifecycle, deadline, receiptKey, spaceID, projectID, *deletion)
	}
	// A failed revoke keeps the remaining Space steps pending. The live check
	// runs again: a project could have been added during the purge.
	if kept || !deletion.PurgeDone || !deletion.InvitesRevoked && lifecycle.invites != nil || !spaceSteps() {
		return kept
	}
	if lifecycle.members != nil {
		for len(deletion.MemberContacts) > 0 {
			rest := deletion.MemberContacts[1:]
			if lifecycle.members.RemoveSpaceMember(ctx, spaceID, deletion.MemberContacts[0]) != nil || s.updateCloudDeletion(ctx, receiptKey, "memberContacts", rest) != nil {
				return false
			}
			deletion.MemberContacts = rest
		}
	}
	if len(deletion.MemberContacts) == 0 && lifecycle.spaces != nil && lifecycle.spaces.DeleteCloudProjectSpace(ctx, spaceID) == nil {
		deletion.SpaceDeleted = s.updateCloudDeletion(ctx, receiptKey, "spaceDeleted", true) == nil
	}
	return false
}
