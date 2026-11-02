package facade4datatug

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/linkage/facade4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

type spaceAccessPreviewRecord struct {
	Actor    string               `firestore:"actor"`
	Request  m.SpaceAccessRequest `firestore:"request"`
	Snapshot string               `firestore:"snapshot"`
	Preview  m.SpaceAccessPreview `firestore:"preview"`
}
type spaceAccessCommandRecord struct {
	Actor, OperationID, Payload string
	Result                      m.SpaceAccessCommit
}
type spaceAccessAudit struct {
	AdmissionTuples                        []m.SpaceGrantAdmission `firestore:"admissionTuples,omitempty"`
	AdmissionIdentities                    []string                `firestore:"admissionIdentities,omitempty"`
	Actor, Intent, SpaceID, Policy, Reason string
	Before, After                          []string
	Revision, Generation                   int64
	At                                     time.Time
}
type spaceAccessSnapshot struct {
	Request              m.SpaceAccessRequest
	Ref                  contract4linkage.RelationshipEntityRef
	Project              *m.SharedLinkedProject
	StateRecord          record.Record
	State                *spaceGrantState
	SpaceEndpoint        contract4linkage.ProjectSpaceEndpoint
	Cohort               []spaceAccessMember
	Admissions           map[string]*m.SpaceGrantAdmission
	Roles                []string
	Before               []string
	Funding              spaceAccessFunding
	Counts               m.SpaceAccessCounts
	Digest               string
	ContactRecord        record.Record
	ContactGraph         *contract4linkage.WithRelatedAndIDs
	ContactRef           contract4linkage.RelationshipEntityRef
	ProposedProjectGraph contract4linkage.WithRelatedAndIDs
	ProposedContactGraph contract4linkage.WithRelatedAndIDs
	ReadmitAdmission     *m.SpaceGrantAdmission
	OrphanReduction      bool
}

func (s *SharedProjectService) readSpaceAccessSnapshot(ctx context.Context, tx dal.ReadTransaction, actor string, req m.SpaceAccessRequest) (*spaceAccessSnapshot, error) {
	if req.Validate() != nil {
		return nil, spaceAccessError("unsupported_ref")
	}
	if s == nil || s.now == nil || s.ownerLinks == nil {
		return nil, spaceAccessError("unavailable")
	}
	req.Roles, _ = m.NormalizeSpaceAccessRoles(req.Roles)
	ref := nativeProjectSpaceRef(req.ProjectRef)
	r, p := m.NewSharedLinkedProjectRecord(req.ProjectRef.SpaceID, req.ProjectRef.ProjectID)
	if err := tx.Get(ctx, r); err != nil {
		return nil, spaceAccessError("denied")
	}
	if p.Access != m.AccessProtected || p.Storage == m.GithubStoreID || p.GitHub != nil || len(p.UserIDs) != 0 || p.Archived != nil || p.Status == "archived" || p.Status == "deleted" {
		return nil, spaceAccessError("unsupported_ref")
	}
	roles, _, owners, err := s.spaceAccessRoles(ctx, tx, actor, ref, p)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(roles, "owner") {
		return nil, spaceAccessError("denied")
	}
	// A Space-only Owner mode requires a separately qualified trusted recovery
	// procedure. No creator or arbitrary Space admin is silently reinstated.
	if len(owners) == 0 {
		return nil, spaceAccessError("recovery_unavailable")
	}
	if req.ContactIntent() {
		return s.readContactAccessSnapshot(ctx, tx, actor, req, ref, p)
	}
	reducing := req.Intent == m.SpaceAccessClearRoles || req.Intent == m.SpaceAccessUnlink || req.Intent == m.SpaceAccessSetRoles && len(req.Roles) == 0
	var managerMember spaceAccessMember
	if !reducing {
		if managerMember, err = nativeBoundSpaceMember(ctx, tx, req.GranteeSpaceID, actor, true, false); err != nil {
			return nil, spaceAccessError("denied")
		}
	}
	if err = validateSpaceGrantEnvelope(p); err != nil && !reducing {
		return nil, err
	}
	stateRecord, state, err := readSpaceAccessState(ctx, tx, ref)
	if err != nil {
		return nil, err
	}
	adapter := nativeProjectSpaceAdapter{}
	spaceRef := facade4linkage.RootSpaceRelationshipRef(coretypes.SpaceID(req.GranteeSpaceID))
	endpoint, err := adapter.LoadProjectSpaceEndpoint(ctx, tx, spaceRef)
	if err != nil {
		return nil, err
	}
	before, associated, err := nativeReciprocalSpaceRoles(ctx, tx, ref, p, req.GranteeSpaceID)
	orphan := false
	if reducing && record.IsNotFound(err) {
		before, associated, err = nativeSpaceRoles(p, req.GranteeSpaceID)
		orphan = err == nil && associated
	}
	if err != nil {
		return nil, err
	}
	if reducing && !associated {
		return nil, spaceAccessError("conflict")
	}
	if !associated && len(p.Related["spaceus"]["spaces"]) >= m.SpaceAccessMaxGrants {
		return nil, spaceAccessError("grant_map_limit")
	}
	if req.Intent == m.SpaceAccessReadmit {
		if !associated || len(before) == 0 {
			return nil, spaceAccessError("conflict")
		}
		req.Roles = slices.Clone(before)
	}
	admissions := map[string]*m.SpaceGrantAdmission{}
	if !reducing {
		admissions, err = readActiveSpaceAdmissions(ctx, tx, ref)
		if err != nil {
			return nil, err
		}
	}
	cohort := []spaceAccessMember{}
	if !reducing && len(req.Roles) > 0 {
		cohort, err = nativeSpaceCohort(ctx, tx, req.GranteeSpaceID)
		if err != nil {
			return nil, err
		}
	}
	direct, err := readProjectContactRoles(ref.SpaceID, p.WithRelatedAndIDs, s.ownerLinks.catalog)
	if err != nil {
		return nil, err
	}
	contacts := admissionContactUnion(direct, admissions, req.GranteeSpaceID)
	// Nonempty role edits retain inactive reservations. Only explicit clear or
	// unlink releases this basis; leave/suspension never silently frees a slot.
	if len(req.Roles) > 0 && len(before) > 0 {
		for _, a := range admissions {
			if a.GranteeSpaceID == req.GranteeSpaceID {
				contacts[qualifiedContactKey(a.ContactSpaceID, a.ContactID)] = true
			}
		}
	}
	counts := m.SpaceAccessCounts{Eligible: len(cohort), Reserved: len(contacts), MaxCohort: m.SpaceAccessMaxCohort}
	funding := spaceAccessFunding{Kind: "none", ContactLimit: 0}
	if len(req.Roles) > 0 {
		// A normal role edit cannot silently undo a same-generation admission
		// block or explicit contact suppression. An Owner must use the separate
		// confirmed readmission intent (or a genuinely new lifecycle tuple).
		if len(before) > 0 && req.Intent != m.SpaceAccessReadmit {
			slot := state.Slots[req.GranteeSpaceID]
			for _, member := range cohort {
				a := m.SpaceGrantAdmission{OwningSpaceID: string(ref.SpaceID), ProjectID: ref.ItemRef.ItemID, GranteeSpaceID: req.GranteeSpaceID, GrantGeneration: slot.Generation, MembershipGeneration: member.MembershipGeneration, BindingGeneration: member.BindingGeneration, ContactSpaceID: member.SpaceID, ContactID: member.ContactID}
				stored := new(m.SpaceGrantAdmission)
				e := tx.Get(ctx, m.NewSpaceAccessRecord(string(ref.SpaceID), ref.ItemRef.ItemID, "spaceGrantAdmissions", a.Key(), stored))
				if e != nil && !record.IsNotFound(e) {
					return nil, e
				}
				if e == nil && stored.Identity() == a.Identity() && (stored.State == "suppressed" || stored.State == "blocked") {
					return nil, spaceAccessError("readmission_required")
				}
			}
		}
		funding, err = s.spaceAccessFunding(ctx, tx, ref, p)
		if err != nil {
			return nil, err
		}
		counts.ContactLimit = funding.ContactLimit
		for _, member := range cohort {
			key := qualifiedContactKey(member.SpaceID, member.ContactID)
			if !contacts[key] {
				counts.NewContacts++
			}
			contacts[key] = true
		}
		counts.Admitted = len(cohort)
		counts.Reserved = len(contacts)
		if funding.ContactLimit >= 0 && int64(len(contacts)) > funding.ContactLimit {
			return nil, spaceAccessError("capacity_exceeded")
		}
		currentKeys := map[string]bool{}
		for key := range admissions {
			currentKeys[key] = true
		}
		generation := state.Slots[req.GranteeSpaceID].Generation
		if len(before) == 0 || state.Slots[req.GranteeSpaceID].Revoked || generation == 0 {
			generation = state.Revision + 1
		}
		for _, member := range cohort {
			a := m.SpaceGrantAdmission{OwningSpaceID: string(ref.SpaceID), ProjectID: ref.ItemRef.ItemID, GranteeSpaceID: req.GranteeSpaceID, GrantGeneration: generation, ContactSpaceID: member.SpaceID, ContactID: member.ContactID}
			currentKeys[a.Key()] = true
		}
		if len(currentKeys) > maxSpaceGrantAdmissions {
			return nil, spaceAccessError("cohort_too_large")
		}

	}
	// Bind complete current authorities, including epochs, to confirmation.
	body, _ := json.Marshal([]any{req, p, state, endpoint.Linkage, endpoint.Version, orphan, managerMember, cohort, admissions, sortedContactKeys(contacts), funding, owners, m.SpaceAccessPolicyVersion})
	return &spaceAccessSnapshot{Request: req, Ref: ref, Project: p, StateRecord: stateRecord, State: state, SpaceEndpoint: endpoint, Cohort: cohort, Admissions: admissions, Roles: req.Roles, Before: before, Funding: funding, Counts: counts, Digest: m.SpaceAccessIdentity(string(body)), OrphanReduction: orphan}, nil
}

func (s *SharedProjectService) PreviewSpaceAccess(ctx context.Context, actor string, req m.SpaceAccessRequest) (m.SpaceAccessPreview, error) {
	var result m.SpaceAccessPreview
	if s == nil || s.db == nil {
		return result, spaceAccessError("unavailable")
	}
	if req.Validate() != nil {
		return result, spaceAccessError("unsupported_ref")
	}
	if err := s.ensureCloudSpaceQuota(ctx, actor, req); err != nil {
		return result, err
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return result, err
	}
	id := hex.EncodeToString(nonce)
	err := s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		snap, err := s.readSpaceAccessSnapshot(ctx, tx, actor, req)
		if err != nil {
			return err
		}
		result = m.SpaceAccessPreview{PreviewID: id, ExpiresAt: s.now().UTC().Add(5 * time.Minute), GranteeSpaceID: req.GranteeSpaceID, Roles: slices.Clone(snap.Roles), Intent: req.Intent, Revisions: m.SpaceAccessRevisions{Project: snap.Project.LinkageRevision, Space: snap.SpaceEndpoint.Version, Authority: snap.Digest, Policy: m.SpaceAccessPolicyVersion}, Counts: snap.Counts, Blockers: []m.SpaceAccessBlocker{}, PayerKind: snap.Funding.Kind, SourceCaveat: "Project roles grant no source credentials or permissions.", OwnerWarning: slices.Contains(snap.Roles, "owner")}
		if result.Roles == nil {
			result.Roles = []string{}
		}
		data := &spaceAccessPreviewRecord{Actor: actor, Request: snap.Request, Snapshot: snap.Digest, Preview: result}
		return tx.Set(ctx, m.NewSpaceAccessRecord(req.ProjectRef.SpaceID, req.ProjectRef.ProjectID, "spaceGrantCommands", "preview_"+id, data))
	})
	return result, err
}

type authorizedSpaceMutation struct {
	Snapshot *spaceAccessSnapshot
	Actor    string
}

func (p authorizedSpaceMutation) AuthorizeRelationshipMutation(ctx context.Context, tx dal.ReadTransaction, b contract4linkage.RelationshipMutationBatch) error {
	if p.Snapshot == nil || b.ActorUserID != p.Actor || b.Source != p.Snapshot.Ref {
		return spaceAccessError("denied")
	}
	if len(b.Entities) != 2 && !(p.Snapshot.OrphanReduction && len(b.Entities) == 1 && len(p.Snapshot.Roles) == 0) {
		return spaceAccessError("denied")
	}
	found := false
	for _, e := range b.Entities {
		if e.Ref != p.Snapshot.Ref {
			continue
		}
		found = true
		before := p.Snapshot.Project.WithRelatedAndIDs
		left, _ := json.Marshal(before)
		right, _ := json.Marshal(e.Before)
		if string(left) != string(right) {
			return spaceAccessError("conflict")
		}
		candidate := *p.Snapshot.Project
		candidate.WithRelatedAndIDs = e.Proposed
		if err := validateSpaceGrantEnvelope(&candidate); err != nil && len(p.Snapshot.Roles) > 0 {
			return err
		}
		roles, associated, err := nativeSpaceRoles(&candidate, p.Snapshot.Request.GranteeSpaceID)
		if err != nil {
			return err
		}
		if p.Snapshot.Request.Intent == m.SpaceAccessUnlink {
			if associated {
				return spaceAccessError("conflict")
			}
		} else if !associated || !slices.Equal(roles, p.Snapshot.Roles) {
			return spaceAccessError("conflict")
		}
	}
	if !found {
		return spaceAccessError("denied")
	}
	return nil
}

func (s *SharedProjectService) CommitSpaceAccess(ctx facade.ContextWithUser, actor string, project m.TeamProjectRef, previewID, operationID string) (m.SpaceAccessCommit, error) {
	var result m.SpaceAccessCommit
	if s == nil || s.db == nil || project.Validate() != nil || project.SpaceID == "" || project.StoreID != m.FirestoreStoreID || m.ValidateSharedProjectIdentifier(previewID) != nil || m.ValidateSharedProjectIdentifier(operationID) != nil || ctx == nil || ctx.User() == nil || ctx.User().GetUserID() != actor {
		return result, spaceAccessError("denied")
	}
	ref := nativeProjectSpaceRef(project)
	commandKey := m.SpaceAccessIdentity(actor, project.SpaceID, project.ProjectID, operationID)
	payload := m.SpaceAccessIdentity(actor, project.SpaceID, project.ProjectID, previewID, operationID)
	err := s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		pr, p := m.NewSharedLinkedProjectRecord(project.SpaceID, project.ProjectID)
		if err := tx.Get(txCtx, pr); err != nil {
			return spaceAccessError("denied")
		}
		roles, _, _, err := s.spaceAccessRoles(txCtx, tx, actor, ref, p)
		if err != nil || !slices.Contains(roles, "owner") {
			return spaceAccessError("denied")
		}
		command := new(spaceAccessCommandRecord)
		cr := m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantCommands", commandKey, command)
		err = tx.Get(txCtx, cr)
		if err == nil {
			if command.Actor != actor || command.OperationID != operationID || command.Payload != payload {
				return spaceAccessError("conflict")
			}
			result = command.Result
			return nil
		}
		if !record.IsNotFound(err) {
			return err
		}
		preview := new(spaceAccessPreviewRecord)
		if err = tx.Get(txCtx, m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantCommands", "preview_"+previewID, preview)); err != nil {
			return spaceAccessError("conflict")
		}
		if preview.Actor != actor || preview.Request.ProjectRef != project || preview.Preview.PreviewID != previewID {
			return spaceAccessError("denied")
		}
		if !s.now().UTC().Before(preview.Preview.ExpiresAt) {
			return spaceAccessError("expired")
		}
		snap, err := s.readSpaceAccessSnapshot(txCtx, tx, actor, preview.Request)
		if err != nil {
			return err
		}
		for _, member := range snap.Cohort {
			if member.MembershipGeneration == "" || member.BindingGeneration == "" {
				return spaceAccessError("membership_unavailable")
			}
		}
		if snap.Digest != preview.Snapshot {
			return spaceAccessError("conflict")
		}
		if snap.Request.ContactIntent() {
			result, err = s.commitContactAccess(txCtx, tx, actor, snap, commandKey)
			if err != nil {
				return err
			}
			*command = spaceAccessCommandRecord{Actor: actor, OperationID: operationID, Payload: payload, Result: result}
			return tx.Set(txCtx, cr)
		}
		slot := snap.State.Slots[snap.Request.GranteeSpaceID]
		if slot.Generation == 0 || slot.Revoked || len(snap.Roles) == 0 {
			slot.Generation = snap.State.Revision + 1
		}
		slot.Revoked = len(snap.Roles) == 0
		if snap.Request.Intent == m.SpaceAccessUnlink {
			delete(snap.State.Slots, snap.Request.GranteeSpaceID)
		} else {
			snap.State.Slots[snap.Request.GranteeSpaceID] = slot
		}
		snap.State.Policy = m.SpaceAccessPolicyVersion
		snap.State.Revision++
		// Preload every new admission before the first write. Receipt history has
		// no roles and no authority without the current reciprocal native edge.
		admissions := map[string]*m.SpaceGrantAdmission{}
		for key, a := range snap.Admissions {
			if a.GranteeSpaceID == snap.Request.GranteeSpaceID && len(snap.Roles) == 0 {
				copy := *a
				copy.State = "revoked"
				admissions[key] = &copy
			}
		}
		if len(snap.Roles) > 0 {
			for _, member := range snap.Cohort {
				a := &m.SpaceGrantAdmission{OwningSpaceID: project.SpaceID, ProjectID: project.ProjectID, GranteeSpaceID: snap.Request.GranteeSpaceID, GrantGeneration: slot.Generation, MembershipGeneration: member.MembershipGeneration, BindingGeneration: member.BindingGeneration, ContactSpaceID: member.SpaceID, ContactID: member.ContactID, State: "admitted"}
				admissions[a.Key()] = a
			}
		}
		if snap.OrphanReduction {
			if err = s.applyOrphanSpaceReduction(txCtx, tx, actor, snap); err != nil {
				return err
			}
		} else {
			lf, e := facade4linkage.NewProjectSpaceFacade(nativeProjectSpaceAdapter{spaceFields: map[string]map[string]any{}}, authorizedSpaceMutation{Snapshot: snap, Actor: actor})
			if e != nil {
				return e
			}
			caller := facade.NewContextWithUser(txCtx, ctx.User())
			if err = lf.ApplyTx(caller, tx, contract4linkage.ProjectSpaceCommand{Project: ref, SpaceID: coretypes.SpaceID(snap.Request.GranteeSpaceID), Roles: snap.Roles, Unlink: snap.Request.Intent == m.SpaceAccessUnlink, ExpectedProjectVersion: snap.Project.LinkageRevision, ExpectedSpaceVersion: snap.SpaceEndpoint.Version}); err != nil {
				return err
			}
		}
		for key, a := range admissions {
			if err = tx.Set(txCtx, m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantAdmissions", key, a)); err != nil {
				return err
			}
		}
		if err = applyPendingSpaceFunding(txCtx, tx, ref, snap.Funding); err != nil {
			return err
		}
		if err = tx.Set(txCtx, snap.StateRecord); err != nil {
			return err
		}
		result = m.SpaceAccessCommit{GranteeSpaceID: snap.Request.GranteeSpaceID, Generation: slot.Generation, Revision: snap.State.Revision, AdmissionCounts: snap.Counts, AuditReceipt: commandKey}
		tuples := []m.SpaceGrantAdmission{}
		identities := []string{}
		for _, a := range admissions {
			identities = append(identities, a.AdmissionIdentity)
			tuples = append(tuples, *a)
		}
		slices.Sort(identities)
		slices.SortFunc(tuples, func(a, b m.SpaceGrantAdmission) int { return strings.Compare(a.AdmissionIdentity, b.AdmissionIdentity) })
		audit := &spaceAccessAudit{AdmissionTuples: tuples, AdmissionIdentities: identities, Actor: actor, Intent: string(snap.Request.Intent), SpaceID: snap.Request.GranteeSpaceID, Policy: m.SpaceAccessPolicyVersion, Reason: "confirmed", Before: snap.Before, After: snap.Roles, Revision: snap.State.Revision, Generation: slot.Generation, At: s.now().UTC()}
		if err = tx.Set(txCtx, m.NewSpaceAccessRecord(project.SpaceID, project.ProjectID, "spaceGrantAudit", commandKey, audit)); err != nil {
			return err
		}
		*command = spaceAccessCommandRecord{Actor: actor, OperationID: operationID, Payload: payload, Result: result}
		return tx.Set(txCtx, cr)
	})
	return result, err
}

func (s *SharedProjectService) ReadSpaceAccess(ctx context.Context, actor string, project m.TeamProjectRef) (m.SpaceAccessView, error) {
	s.drainSpaceAccessBeforeRead(ctx, actor, project.SpaceID, project.ProjectID)
	out := m.SpaceAccessView{ProjectRef: project, Spaces: map[string]m.SpaceAccessGrant{}, EffectiveRoles: []string{}, Bases: []m.SpaceAccessBasis{}, Blockers: []m.SpaceAccessBlocker{}}
	if project.Validate() != nil || project.SpaceID == "" || project.StoreID != m.FirestoreStoreID {
		return out, spaceAccessError("unsupported_ref")
	}
	if s == nil || s.db == nil {
		return out, spaceAccessError("unavailable")
	}
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		out.Spaces = map[string]m.SpaceAccessGrant{}
		ref := nativeProjectSpaceRef(project)
		r, p := m.NewSharedLinkedProjectRecord(project.SpaceID, project.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return spaceAccessError("denied")
		}
		roles, bases, _, err := s.spaceAccessRoles(ctx, tx, actor, ref, p)
		if err != nil {
			return err
		}
		if len(roles) == 0 {
			return spaceAccessError("denied")
		}
		out.EffectiveRoles, out.Bases, out.CanManage = roles, bases, slices.Contains(roles, "owner")
		_, state, err := readSpaceAccessState(ctx, tx, ref)
		if err != nil {
			return err
		}
		ids, err := projectSpaceIDs(p)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, e := nativeBoundSpaceMember(ctx, tx, id, actor, true, false); e != nil {
				continue
			}
			assigned, associated, e := nativeReciprocalSpaceRoles(ctx, tx, ref, p, id)
			if e != nil || !associated {
				continue
			}
			slot := state.Slots[id]
			out.Spaces[id] = m.SpaceAccessGrant{Roles: assigned, Generation: slot.Generation, Revision: state.Revision, State: "active"}
		}
		if out.CanManage {
			out.Contacts, err = s.spaceAccessContactProjection(ctx, tx, actor, ref, p)
			if err != nil {
				return err
			}
		}
		out.Blockers = []m.SpaceAccessBlocker{{Code: "recovery_unavailable", Message: "Space-only ownership is unavailable until trusted recovery is qualified."}}
		return nil
	})
	return out, err
}
