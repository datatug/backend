package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"sort"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

const maxSpaceGrantAdmissions = m.SpaceAccessMaxCohort * m.SpaceAccessMaxGrants

func readActiveSpaceAdmissions(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (map[string]*m.SpaceGrantAdmission, error) {
	return readSpaceAdmissionsByState(ctx, tx, ref, "admitted")
}

// Query only each current nonrevoked grant's state index. Retained generations
// and blocked/suppressed history never consume the active technical envelope.
func readSpaceAdmissionsByState(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef, state string) (map[string]*m.SpaceGrantAdmission, error) {
	_, authority, err := readSpaceAccessState(ctx, tx, ref)
	if err != nil {
		return nil, err
	}
	activeSlots := 0
	for _, slot := range authority.Slots {
		if !slot.Revoked && slot.Generation > 0 {
			activeSlots++
		}
	}
	if activeSlots > m.SpaceAccessMaxGrants {
		return nil, spaceAccessError("grant_map_limit")
	}
	anchor := m.NewSpaceAccessRecord(string(ref.SpaceID), ref.ItemRef.ItemID, "spaceGrantAdmissions", "anchor", new(m.SpaceGrantAdmission))
	out := map[string]*m.SpaceGrantAdmission{}
	ids := make([]string, 0, len(authority.Slots))
	for id := range authority.Slots {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		slot := authority.Slots[id]
		if slot.Revoked || slot.Generation < 1 {
			continue
		}
		index := m.SpaceAdmissionGenerationIndex(string(ref.SpaceID), ref.ItemRef.ItemID, id, slot.Generation, state)
		q := dal.From(dal.NewCollectionRef("spaceGrantAdmissions", "", anchor.Key().Parent())).NewQuery().Where(dal.WhereField("generationIndex", dal.Equal, index)).Limit(maxSpaceGrantAdmissions + 1).SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey("spaceGrantAdmissions", reflect.String, new(m.SpaceGrantAdmission))
		})
		reader, e := tx.ExecuteQueryToRecordsReader(ctx, q)
		if e != nil {
			return nil, e
		}
		for {
			row, e := reader.Next()
			if errors.Is(e, dal.ErrNoMoreRecords) || errors.Is(e, io.EOF) {
				break
			}
			if e != nil {
				_ = reader.Close()
				return nil, e
			}
			a, ok := row.Data().(*m.SpaceGrantAdmission)
			if !ok || a.OwningSpaceID != string(ref.SpaceID) || a.ProjectID != ref.ItemRef.ItemID || a.GranteeSpaceID != id || a.GrantGeneration != slot.Generation || a.State != state || a.GenerationIndex != index || a.AdmissionIdentity != a.Identity() {
				_ = reader.Close()
				return nil, spaceAccessError("conflict")
			}
			if a.Key() != row.Key().ID {
				_ = reader.Close()
				return nil, spaceAccessError("conflict")
			}
			out[a.Key()] = a
			if len(out) > maxSpaceGrantAdmissions {
				_ = reader.Close()
				return nil, spaceAccessError("cohort_too_large")
			}
		}
		_ = reader.Close()
	}
	return out, nil
}

// readSpaceDerivedRoles is read-only and never creates an admission on first
// access. A broken/unavailable individual Space basis is discarded; direct
// authority and other independently verified bases can still succeed.
func (s *SharedProjectService) readSpaceDerivedRoles(ctx context.Context, tx dal.ReadTransaction, actor string, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject) ([]string, []m.SpaceAccessBasis) {
	return s.readSpaceDerivedRolesMode(ctx, tx, actor, ref, p, false)
}

// readSpaceDerivedLifecycleRoles is the narrow control-plane variant used only
// by whole-project archive/restore/delete. An archived project's derived grants
// are intentionally suppressed for content; lifecycle control still requires
// the same current native grant generation, member/binding, root and admission
// proof. It never makes archived content readable.
func (s *SharedProjectService) readSpaceDerivedLifecycleRoles(ctx context.Context, tx dal.ReadTransaction, actor string, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject) ([]string, []m.SpaceAccessBasis) {
	return s.readSpaceDerivedRolesMode(ctx, tx, actor, ref, p, true)
}

func (s *SharedProjectService) readSpaceDerivedRolesMode(ctx context.Context, tx dal.ReadTransaction, actor string, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject, lifecycle bool) ([]string, []m.SpaceAccessBasis) {
	roles := []string{}
	bases := []m.SpaceAccessBasis{}
	if p.Access != m.AccessProtected || p.Storage == m.GithubStoreID || p.GitHub != nil {
		return roles, bases
	}
	if lifecycle {
		if p.Status == "deleted" {
			return roles, bases
		}
	} else if p.Archived != nil || p.Status == "archived" || p.Status == "deleted" {
		return roles, bases
	}
	if !validProjectLifecycleEpoch(p.ProjectLifecycleEpoch) {
		return roles, bases
	}
	_, state, err := readSpaceAccessState(ctx, tx, ref)
	if err != nil || state.Policy != m.SpaceAccessPolicyVersion {
		return roles, bases
	}
	ids, err := projectSpaceIDs(p)
	if err != nil {
		return roles, bases
	}
	for _, id := range ids {
		native, associated, e := nativeReciprocalSpaceRoles(ctx, tx, ref, p, id)
		if e != nil || !associated || len(native) == 0 {
			continue
		}
		slot := state.Slots[id]
		if slot.Generation < 1 || slot.Revoked {
			continue
		}
		member, e := nativeSpaceMember(ctx, tx, id, actor)
		if e != nil || member.NeedsEnrollment {
			continue
		}
		rootProof, e := s.readRootLifecycleProof(ctx, tx, id)
		if e != nil || rootProof.NeedsEnrollment || rootProof.LifecycleEpoch == "" {
			continue
		}
		if lifecycle && (rootProof.Status != string(dbmodels.StatusActive) || rootProof.SpaceType == "") {
			continue
		}
		admission := m.SpaceGrantAdmission{OwningSpaceID: string(ref.SpaceID), ProjectID: ref.ItemRef.ItemID, GranteeSpaceID: id, GrantGeneration: slot.Generation, RootLifecycleEpoch: rootProof.LifecycleEpoch, ProjectLifecycleEpoch: p.ProjectLifecycleEpoch, MembershipGeneration: member.MembershipGeneration, BindingGeneration: member.BindingGeneration, ContactSpaceID: id, ContactID: member.ContactID, State: "admitted"}
		admission.Seal()
		key := admission.Key()
		stored := new(m.SpaceGrantAdmission)
		r := m.NewSpaceAccessRecordRaw(string(ref.SpaceID), ref.ItemRef.ItemID, "spaceGrantAdmissions", key, stored)
		if tx.Get(ctx, r) != nil {
			continue
		}
		if stored.AdmissionIdentity != stored.Identity() || stored.GenerationIndex != m.SpaceAdmissionGenerationIndex(stored.OwningSpaceID, stored.ProjectID, stored.GranteeSpaceID, stored.GrantGeneration, stored.State) {
			continue
		}
		storedProbe := *stored
		if storedProbe.Key() != key || stored.State != "admitted" {
			continue
		}
		if lifecycle {
			// The PROJECT's own archive/restore rotates ProjectLifecycleEpoch,
			// which is the control-plane transition being authorized. Every other
			// part of the admission tuple (grant, root, member/binding, contact)
			// must still match the current native proof.
			expected := admission
			expected.ProjectLifecycleEpoch = stored.ProjectLifecycleEpoch
			expected.Seal()
			if *stored != expected {
				continue
			}
		} else if *stored != admission {
			continue
		}
		roles = append(roles, native...)
		bases = append(bases, m.SpaceAccessBasis{Kind: "space", SpaceID: id, Roles: native, State: "admitted"})
	}
	roles, _ = m.NormalizeSpaceAccessRoles(roles)
	return roles, bases
}

// currentDirectRoles proves each genuine contact edge and reciprocal graph;
// distinct qualified contacts remain distinct capacity identities, while their
// effective permissions for a bound principal are unioned.
func (s *SharedProjectService) currentDirectRoles(ctx context.Context, tx dal.ReadTransaction, actor string, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject) ([]string, map[string]bool, error) {
	roles := []string{}
	principals := map[string]bool{}
	if s == nil || s.ownerLinks == nil {
		return nil, nil, ErrSharedProjectUnavailable
	}
	entries, err := readProjectContactRoles(ref.SpaceID, p.WithRelatedAndIDs, s.ownerLinks.catalog)
	if err != nil {
		return nil, nil, err
	}
	for contact, assigned := range entries {
		if len(assigned) == 0 {
			continue
		}
		state, e := s.ownerLinks.contacts.ReadCurrentProjectContact(ctx, sharedProjectReadTransaction{tx}, contact)
		if e != nil {
			return nil, nil, e
		}
		if !state.Exists || !state.Active || state.UserID == "" {
			continue
		}
		space := dbo4spaceus.NewSpaceEntry(contact.SpaceID)
		user := dbo4userus.NewUserEntry(state.UserID)
		if tx.GetMulti(ctx, []record.Record{space.Record, user.Record}) != nil {
			continue
		}
		brief := user.Data.Spaces[string(contact.SpaceID)]
		if space.Data.Status != dbmodels.StatusActive || user.Data.Status != dbmodels.StatusActive || user.Data.MergedIntoUserID != "" || !slices.Contains(space.Data.UserIDs, state.UserID) || !slices.Contains(user.Data.SpaceIDs, string(contact.SpaceID)) || brief == nil || brief.UserContactID != contact.ItemRef.ItemID {
			continue
		}
		cr, cg := m.NewProjectContactLinkageRecord(contact)
		if e = tx.Get(ctx, cr); e != nil {
			return nil, nil, e
		}
		edge, e := graphItem(*cg, contact.SpaceID, ref)
		if e != nil || !slices.Equal(rolesOf(edge, false), assigned) {
			return nil, nil, spaceAccessError("conflict")
		}
		if slices.Contains(assigned, "owner") {
			principals[state.UserID] = true
		}
		if state.UserID == actor {
			roles = append(roles, assigned...)
		}
	}
	roles, err = m.NormalizeSpaceAccessRoles(roles)
	return roles, principals, err
}

type spaceAccessFunding struct {
	Kind, Fence      string
	ContactLimit     int64
	PendingAdmission *m.ProjectAdmission      `json:"-"`
	QuotaRecord      record.Record            `json:"-"`
	Quota            *m.ProtectedProjectQuota `json:"-"`
	ChargeQuota      bool                     `json:"-"`
	ClearSlot        bool                     `json:"-"`
}

func (s *SharedProjectService) spaceAccessFunding(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject) (spaceAccessFunding, error) {
	var out spaceAccessFunding
	var admission *m.ProjectAdmission
	var err error
	if p.IsCloudProject() {
		admission, err = readCloudOwnerAdmission(ctx, tx, ref)
		if err == nil && admission == nil {
			return s.pendingCloudSpaceFunding(ctx, tx, ref, p)
		}
	} else {
		admission, err = readLinkedProjectAdmissionForBusinessMode(ctx, tx, ref, p, configuredBusinessMode(s))
	}
	if err != nil || admission == nil {
		return out, spaceAccessError("entitlement_unavailable")
	}
	switch admission.Version {
	case 1:
		if s.paid == nil {
			return out, spaceAccessError("entitlement_unavailable")
		}
		paid, e := readCurrentPaidProjectAccess(ctx, tx, *s.paid, admission.ActorID, admission.PayerID, s.now().UTC())
		if e != nil {
			return out, spaceAccessError("entitlement_unavailable")
		}
		if paid.contactLimit != 5 {
			return out, spaceAccessError("entitlement_unavailable")
		}
		b, _ := json.Marshal(paid.fence)
		out = spaceAccessFunding{Kind: "pro", Fence: m.SpaceAccessIdentity(string(b), paid.limitsVersion), ContactLimit: paid.contactLimit}
	case 2:
		// A Version-2 admission only validates when configuredBusinessMode(s)
		// matches its live/test mode, which requires the business verifier.
		// The nil-verifier case therefore cannot reach this branch.
		access, e := s.business.ReadCurrent(ctx, tx, admission.PayerID)
		if e != nil || verifyBusinessProjectAccessAfterRead(access, s.now().UTC(), s.now) != nil || !access.UnlimitedContacts {
			return out, spaceAccessError("entitlement_unavailable")
		}
		b, _ := json.Marshal(access)
		out = spaceAccessFunding{Kind: "business", Fence: m.SpaceAccessIdentity(string(b)), ContactLimit: -1}
	}
	return out, nil
}

func (s *SharedProjectService) spaceAccessRoles(ctx context.Context, tx dal.ReadTransaction, actor string, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject) ([]string, []m.SpaceAccessBasis, map[string]bool, error) {
	direct, owners, err := s.currentDirectRoles(ctx, tx, actor, ref, p)
	if err != nil {
		return nil, nil, nil, err
	}
	derived, bases := s.readSpaceDerivedRoles(ctx, tx, actor, ref, p)
	if len(direct) > 0 {
		bases = append(bases, m.SpaceAccessBasis{Kind: "direct", Roles: direct, State: "active"})
	}
	roles, err := m.NormalizeSpaceAccessRoles(append(direct, derived...))
	return roles, bases, owners, err
}

func admissionContactUnion(direct projectContactRoles, admissions map[string]*m.SpaceGrantAdmission, exclude string) map[string]bool {
	out := map[string]bool{}
	for ref, roles := range direct {
		if len(roles) > 0 {
			out[qualifiedContactKey(string(ref.SpaceID), ref.ItemRef.ItemID)] = true
		}
	}
	for _, a := range admissions {
		if a.State == "admitted" && a.GranteeSpaceID != exclude {
			out[qualifiedContactKey(a.ContactSpaceID, a.ContactID)] = true
		}
	}
	return out
}

func spaceRolesPermit(roles []string, write bool) bool {
	if write {
		return slices.Contains(roles, "contributor") || slices.Contains(roles, "owner")
	}
	return len(roles) > 0
}
func sortedContactKeys(contacts map[string]bool) []string {
	out := make([]string, 0, len(contacts))
	for key := range contacts {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func managedSpaceProject(p *m.SharedLinkedProject) bool {
	return p != nil && p.LinkageRevision > 0 && p.Access == m.AccessProtected && p.Storage != m.GithubStoreID && p.GitHub == nil
}

func (s *SharedProjectService) nativeSpaceProjectAccess(ctx context.Context, tx dal.ReadTransaction, actor string, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject, requireSave bool) (sharedProjectQueryAccess, []string, error) {
	out, roles, _, err := s.nativeSpaceProjectAccessWithBases(ctx, tx, actor, ref, p, requireSave)
	return out, roles, err
}

// nativeSpaceProjectAccessWithBases keeps the actual authority bases that
// produced the decision. Callers that fence an operation must bind only those
// bases, not every list-only or unrelated association on the project.
func (s *SharedProjectService) nativeSpaceProjectAccessWithBases(ctx context.Context, tx dal.ReadTransaction, actor string, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject, requireSave bool) (sharedProjectQueryAccess, []string, []m.SpaceAccessBasis, error) {
	var out sharedProjectQueryAccess
	if !managedSpaceProject(p) || p.Archived != nil || p.Status == "archived" || p.Status == "deleted" {
		return out, nil, nil, ErrSharedProjectUnauthorized
	}
	roles, bases, _, err := s.spaceAccessRoles(ctx, tx, actor, ref, p)
	if err != nil {
		return out, nil, nil, err
	}
	if !spaceRolesPermit(roles, requireSave) {
		return out, nil, nil, ErrSharedProjectUnauthorized
	}
	// A role-free organization link must not turn the existing direct Cloud
	// owner's independent write authority into a paid Space grant. Once a
	// native privilege generation or immutable funding exists, use the typed
	// grant policy permanently (even after grants are cleared).
	if p.IsCloudProject() {
		admission, e := readCloudOwnerAdmission(ctx, tx, ref)
		if e != nil {
			return out, nil, nil, e
		}
		_, state, e := readSpaceAccessState(ctx, tx, ref)
		if e != nil {
			return out, nil, nil, e
		}
		activated := admission != nil
		for _, slot := range state.Slots {
			if slot.Generation > 0 && !slot.Revoked {
				activated = true
			}
		}
		if !activated {
			legacy, e := s.readLegacyCloudProjectQueryAccess(ctx, tx, actor, ref, p, requireSave)
			return legacy, roles, bases, e
		}
	}
	out = sharedProjectQueryAccess{CoordinationByEnvironment: p.CoordinationByEnvironment, CanRun: true, CanSave: spaceRolesPermit(roles, true), CanManageAssignments: slices.Contains(roles, "owner"), spaceGrantProject: &m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: string(ref.SpaceID), ProjectID: ref.ItemRef.ItemID}}
	return out, roles, bases, nil
}
