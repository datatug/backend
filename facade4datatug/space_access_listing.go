package facade4datatug

import (
	"context"
	"sort"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

// ListSpaceProjects projects only a reciprocal association's minimal identity
// and current title for an active bound member. It never exposes a raw project,
// Space graph, roster, payer, source or environment to a list-only member.
func (s *SharedProjectService) ListSpaceProjects(ctx context.Context, actor, space string) ([]m.SpaceProjectListing, error) {
	result := []m.SpaceProjectListing{}
	if s == nil || s.db == nil {
		return nil, spaceAccessError("unavailable")
	}
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := readTeam(ctx, tx, actor, space); err != nil {
			return spaceAccessError("denied")
		}
		key := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", space), "ext", "linkage")
		graph := new(spaceLinkageEndpoint)
		err := tx.Get(ctx, record.NewRecordWithData(key, graph))
		if record.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		entries := graph.Related["datatug"]["projects"]
		if len(entries) > MaxTeamProjects {
			return spaceAccessError("grant_map_limit")
		}
		result = []m.SpaceProjectListing{}
		for key, edge := range entries {
			if edge == nil || !edge.Associated {
				continue
			}
			id, owner, qualified := strings.Cut(key, "@")
			if !qualified {
				owner = space
			}
			if m.ValidateSharedProjectIdentifier(id) != nil || m.ValidateSharedProjectIdentifier(owner) != nil {
				return spaceAccessError("conflict")
			}
			ref := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: owner, ProjectID: id}
			r, p := m.NewSharedLinkedProjectRecord(owner, id)
			if tx.Get(ctx, r) != nil || p.Archived != nil || p.Status == "archived" || p.Status == "deleted" {
				continue
			}
			if m.ValidateSharedProjectTitle(p.Title) != nil {
				continue
			}
			native, associated, e := nativeReciprocalSpaceRoles(ctx, tx, nativeProjectSpaceRef(ref), p, space)
			if e != nil || !associated {
				continue
			}
			required := len(native) == 0
			if !required {
				_, _, e = s.nativeSpaceProjectAccess(ctx, tx, actor, nativeProjectSpaceRef(ref), p, false)
				required = e != nil
			}
			result = append(result, m.SpaceProjectListing{ProjectRef: ref, Title: p.Title, AccessRequired: required})
		}
		sort.Slice(result, func(i, j int) bool {
			if result[i].Title == result[j].Title {
				return result[i].ProjectRef.Key() < result[j].ProjectRef.Key()
			}
			return result[i].Title < result[j].Title
		})
		return nil
	})
	return result, err
}

func (s *SharedProjectService) GuardLegacySpaceAssociation(ctx context.Context, actor, space string, project m.TeamProjectRef) error {
	if project.StoreID != m.FirestoreStoreID || project.SpaceID == "" {
		return nil
	}
	return s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := readTeam(ctx, tx, actor, space); err != nil {
			return err
		}
		r, p := m.NewSharedLinkedProjectRecord(project.SpaceID, project.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			if record.IsNotFound(err) {
				return nil
			}
			return err
		}
		_, associated, err := nativeReciprocalSpaceRoles(ctx, tx, nativeProjectSpaceRef(project), p, space)
		if err != nil {
			return err
		}
		if associated {
			return spaceAccessError("typed_assignment_required")
		}
		return nil
	})
}
