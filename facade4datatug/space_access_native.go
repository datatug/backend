package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

type SpaceAccessError struct{ Code string }

func (e *SpaceAccessError) Error() string { return e.Code }
func spaceAccessError(code string) error  { return &SpaceAccessError{Code: code} }

// No roles or user IDs are stored in the private lifecycle/capacity ledger.
// Current roles are exclusively read from the reciprocal native graph.
type spaceGrantSlot struct {
	Generation int64 `firestore:"generation"`
	Revoked    bool  `firestore:"revoked"`
}
type spaceGrantState struct {
	Policy   string                    `firestore:"policy"`
	Revision int64                     `firestore:"revision"`
	Slots    map[string]spaceGrantSlot `firestore:"slots"`
}
type spaceLinkageEndpoint struct {
	contract4linkage.WithRelatedAndIDs
	Version int64 `json:"projectSpaceVersion" firestore:"projectSpaceVersion"`
}
type spaceAccessMember struct{ SpaceID, ContactID, UserID, MembershipGeneration, BindingGeneration string }

type nativeProjectSpaceAdapter struct{ spaceFields map[string]map[string]any }

func (adapter nativeProjectSpaceAdapter) LoadProjectSpaceEndpoint(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (contract4linkage.ProjectSpaceEndpoint, error) {
	var out contract4linkage.ProjectSpaceEndpoint
	out.Ref = ref
	if ref.ItemRef.ExtID == "datatug" && ref.ItemRef.Collection == "projects" {
		r, p := m.NewSharedLinkedProjectRecord(string(ref.SpaceID), ref.ItemRef.ItemID)
		if err := tx.Get(ctx, r); err != nil {
			return out, err
		}
		out.RecordPath = r.Key().String()
		out.Version = p.LinkageRevision
		out.Linkage = p.WithRelatedAndIDs
		return out, nil
	}
	if ref.ItemRef.ExtID != "spaceus" || ref.ItemRef.Collection != "spaces" || ref.ItemRef.ItemID != string(ref.SpaceID) {
		return out, spaceAccessError("unsupported_ref")
	}
	key := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", string(ref.SpaceID)), "ext", "linkage")
	data := new(spaceLinkageEndpoint)
	fields := map[string]any{}
	r := record.NewRecordWithData(key, &fields)
	if err := tx.Get(ctx, r); err != nil && !record.IsNotFound(err) {
		return out, err
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return out, err
	}
	if err = json.Unmarshal(body, data); err != nil {
		return out, err
	}
	if adapter.spaceFields != nil {
		adapter.spaceFields[string(ref.SpaceID)] = fields
	}
	if len(data.RelatedIDs) == 0 {
		data.RelatedIDs = []string{contract4linkage.NoRelatedID}
	}
	out.RecordPath = key.String()
	out.Version = data.Version
	out.Linkage = data.WithRelatedAndIDs
	return out, nil
}
func (adapter nativeProjectSpaceAdapter) UpdateProjectSpaceEndpoint(ctx context.Context, tx dal.ReadwriteTransaction, before contract4linkage.ProjectSpaceEndpoint, expected int64, graph contract4linkage.WithRelatedAndIDs) error {
	if before.Version != expected {
		return spaceAccessError("conflict")
	}
	// The read in the same Firestore transaction supplies the provider CAS. Only
	// graph fields and their revision are updated, preserving every product field.
	if before.Ref.ItemRef.ExtID == "datatug" {
		r, _ := m.NewSharedLinkedProjectRecord(string(before.Ref.SpaceID), before.Ref.ItemRef.ItemID)
		return tx.Update(ctx, r.Key(), []update.Update{update.ByFieldName("related", graph.Related), update.ByFieldName("relatedIDs", graph.RelatedIDs), update.ByFieldName("linkageRevision", expected+1)})
	}
	key := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", string(before.Ref.SpaceID)), "ext", "linkage")
	fields, ok := adapter.spaceFields[string(before.Ref.SpaceID)]
	if !ok {
		return spaceAccessError("conflict")
	}
	fields["related"], fields["relatedIDs"], fields["projectSpaceVersion"] = graph.Related, graph.RelatedIDs, expected+1
	return tx.Set(ctx, record.NewRecordWithData(key, &fields))
}

func nativeSpaceMember(ctx context.Context, tx dal.ReadTransaction, spaceID, userID string) (spaceAccessMember, error) {
	return nativeBoundSpaceMember(ctx, tx, spaceID, userID, true, true)
}
func nativeDirectoryMember(ctx context.Context, tx dal.ReadTransaction, spaceID, userID string) (spaceAccessMember, error) {
	return nativeBoundSpaceMember(ctx, tx, spaceID, userID, false, false)
}
func nativeBoundSpaceMember(ctx context.Context, tx dal.ReadTransaction, spaceID, userID string, businessOnly, requireEpochs bool) (spaceAccessMember, error) {
	var out spaceAccessMember
	if m.ValidateSharedProjectIdentifier(spaceID) != nil || userID == "" {
		return out, spaceAccessError("denied")
	}
	user := dbo4userus.NewUserEntry(userID)
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(spaceID))
	if err := tx.GetMulti(ctx, []record.Record{user.Record, space.Record}); err != nil {
		return out, err
	}
	brief := user.Data.Spaces[spaceID]
	if user.Data.Status != dbmodels.StatusActive || user.Data.MergedIntoUserID != "" || space.Data.Status != dbmodels.StatusActive || businessOnly && !m.IsBusinessTeamSpaceType(string(space.Data.Type)) || !slices.Contains(space.Data.UserIDs, userID) || !slices.Contains(user.Data.SpaceIDs, spaceID) || brief == nil || m.ValidateSharedProjectIdentifier(brief.UserContactID) != nil {
		return out, spaceAccessError("denied")
	}
	contact := dal4contactus.NewContactEntry(space.ID, brief.UserContactID)
	if err := tx.Get(ctx, contact.Record); err != nil {
		return out, err
	}
	if contact.Data.Status != dbmodels.StatusActive || contact.Data.UserID != userID || (businessOnly && !slices.Contains(contact.Data.Roles, "member") || !businessOnly && !slices.Contains(contact.Data.Roles, "member") && !slices.Contains(contact.Data.Roles, "owner") && !slices.Contains(contact.Data.Roles, "admin")) || requireEpochs && (contact.Data.MembershipGeneration == "" || contact.Data.BindingGeneration == "") {
		return out, spaceAccessError("membership_unavailable")
	}
	return spaceAccessMember{SpaceID: spaceID, ContactID: brief.UserContactID, UserID: userID, MembershipGeneration: contact.Data.MembershipGeneration, BindingGeneration: contact.Data.BindingGeneration}, nil
}

func nativeSpaceCohort(ctx context.Context, tx dal.ReadTransaction, spaceID string) ([]spaceAccessMember, error) {
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(spaceID))
	if err := tx.Get(ctx, space.Record); err != nil {
		return nil, err
	}
	if len(space.Data.UserIDs) > m.SpaceAccessMaxCohort {
		return nil, spaceAccessError("cohort_too_large")
	}
	result := make([]spaceAccessMember, 0)
	seen := map[string]bool{}
	for _, uid := range space.Data.UserIDs {
		member, err := nativeBoundSpaceMember(ctx, tx, spaceID, uid, true, false)
		if err != nil {
			var denied *SpaceAccessError
			if errors.As(err, &denied) || record.IsNotFound(err) {
				continue
			}
			return nil, err
		}
		key := member.SpaceID + "/" + member.ContactID
		if seen[key] {
			return nil, spaceAccessError("conflict")
		}
		seen[key] = true
		result = append(result, member)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ContactID < result[j].ContactID })
	return result, nil
}

func nativeSpaceRoles(project *m.SharedLinkedProject, space string) ([]string, bool, error) {
	edge := project.Related["spaceus"]["spaces"][space+"@"+space]
	if edge == nil {
		return []string{}, false, nil
	}
	if !edge.Associated || len(edge.SubPaths) != 0 || len(edge.RolesToItem) != 0 {
		return nil, false, spaceAccessError("conflict")
	}
	roles, err := m.NormalizeSpaceAccessRoles(rolesOf(edge, true))
	return roles, true, err
}
func projectSpaceIDs(project *m.SharedLinkedProject) ([]string, error) {
	ids := make([]string, 0)
	for key := range project.Related["spaceus"]["spaces"] {
		id, suffix, ok := strings.Cut(key, "@")
		if !ok || id != suffix || m.ValidateSharedProjectIdentifier(id) != nil {
			return nil, spaceAccessError("conflict")
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) > m.SpaceAccessMaxGrants {
		return nil, spaceAccessError("grant_map_limit")
	}
	return ids, nil
}
func nativeReciprocalSpaceRoles(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef, p *m.SharedLinkedProject, space string) ([]string, bool, error) {
	roles, associated, err := nativeSpaceRoles(p, space)
	if err != nil || !associated {
		return roles, associated, err
	}
	key := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", space), "ext", "linkage")
	data := new(spaceLinkageEndpoint)
	if err = tx.Get(ctx, record.NewRecordWithData(key, data)); err != nil {
		return nil, false, err
	}
	edge, err := graphItem(data.WithRelatedAndIDs, coretypes.SpaceID(space), ref)
	if err != nil || edge == nil || !edge.Associated || len(edge.RolesOfItem) != 0 || !slices.Equal(roles, rolesOf(edge, false)) {
		return nil, false, spaceAccessError("conflict")
	}
	return roles, true, nil
}

func spaceAccessStateRecord(ref contract4linkage.RelationshipEntityRef) (record.Record, *spaceGrantState) {
	data := &spaceGrantState{Slots: map[string]spaceGrantSlot{}}
	return m.NewSpaceAccessRecord(string(ref.SpaceID), ref.ItemRef.ItemID, "spaceGrantCommands", "authority", data), data
}
func readSpaceAccessState(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (record.Record, *spaceGrantState, error) {
	r, state := spaceAccessStateRecord(ref)
	err := tx.Get(ctx, r)
	if record.IsNotFound(err) {
		return r, state, nil
	}
	if err != nil {
		return r, nil, err
	}
	if state.Policy != m.SpaceAccessPolicyVersion || state.Slots == nil || state.Revision < 1 {
		return r, nil, spaceAccessError("conflict")
	}
	return r, state, nil
}

func validateSpaceGrantEnvelope(project *m.SharedLinkedProject) error {
	b, err := json.Marshal(project)
	if err != nil || len(b) > m.SpaceAccessMaxGraphBytes {
		return spaceAccessError("grant_map_limit")
	}
	_, err = projectSpaceIDs(project)
	return err
}
func nativeProjectSpaceRef(ref m.TeamProjectRef) contract4linkage.RelationshipEntityRef {
	return contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(ref.SpaceID), ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: ref.ProjectID}}
}
func qualifiedContactKey(space, contact string) string { return fmt.Sprintf("%s/%s", space, contact) }
