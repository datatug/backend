package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"slices"
)

// ReadQuickSearchAccess checks current roles independently of the paid term so
// a current owner can always revoke consent and delete retained metadata.
func (s *SharedProjectService) ReadQuickSearchAccess(ctx context.Context, actor, space, project string, github bool) (manage, eligible bool, err error) {
	if s == nil || s.ownerLinks == nil || s.now == nil || s.db == nil || actor == "" || models4datatug.ValidateSharedProjectIdentifier(space) != nil || models4datatug.ValidateSharedProjectIdentifier(project) != nil {
		return false, false, qs.ErrDenied
	}
	err = s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		manage = false
		eligible = false
		rec, p := models4datatug.NewSharedLinkedProjectRecord(space, project)
		if tx.Get(ctx, rec) != nil {
			return qs.ErrDenied
		}
		ref := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(space), ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: project}}
		if managedSpaceProject(p) && !github {
			access, _, e := s.nativeSpaceProjectAccess(ctx, tx, actor, ref, p, false)
			if e != nil {
				return qs.ErrDenied
			}
			manage = access.CanManageAssignments
			_, e = s.spaceAccessFunding(ctx, tx, ref, p)
			eligible = e == nil
			return nil
		}
		admission, e := readCurrentProjectMemberForBusinessMode(ctx, tx, *s.ownerLinks, s.rootLifecycle, ref, p, actor, configuredBusinessMode(s))
		if e != nil {
			return qs.ErrDenied
		}
		if github {
			if verifyGitHubAdmissionSource(ctx, tx, admission, p) != nil {
				return qs.ErrDenied
			}
		} else if p.Storage == models4datatug.GithubStoreID || p.GitHub != nil {
			return qs.ErrDenied
		}
		roles, e := readProjectContactRoles(ref.SpaceID, p.WithRelatedAndIDs, s.ownerLinks.catalog)
		if e != nil {
			return qs.ErrDenied
		}
		for contact, assigned := range roles {
			current, e := s.ownerLinks.contacts.ReadCurrentProjectContact(ctx, sharedProjectReadTransaction{tx}, contact)
			if e != nil {
				return qs.ErrDenied
			}
			if current.Ref == contact && current.Exists && current.Active && current.UserID == actor {
				contactRecord, graph := models4datatug.NewProjectContactLinkageRecord(contact)
				if tx.Get(ctx, contactRecord) != nil || graph.Validate() != nil {
					return qs.ErrDenied
				}
				edge, e := graphItem(*graph, contact.SpaceID, ref)
				if e != nil || !slices.Equal(rolesOf(edge, false), assigned) {
					return qs.ErrDenied
				}
				for _, role := range assigned {
					if role == s.ownerLinks.catalog.owner {
						manage = true
					}
				}
			}
		}
		eligible = s.verifyCurrentProjectService(ctx, tx, admission, s.now().UTC()) == nil
		return nil
	})
	return
}

// AdmitQuickSearchItem uses the serving asset readers and current environment
// bindings. Metadata categories without an equivalent admission fail closed.
func (s *DetectiveService) AdmitQuickSearchItem(ctx context.Context, actor, space, project string, d qs.Document) error {
	if s == nil || s.project == nil || s.project.db == nil || d.Validate() != nil {
		return qs.ErrDenied
	}
	r := d.Reference
	switch d.Kind {
	case "dashboard":
		result, e := s.ReadProjectBoard(ctx, actor, space, project, r.EnvironmentID, r.ObjectID)
		if e != nil {
			return e
		}
		canonical := qs.NamedDocument("dashboard", result.Board.ID, result.Board.Title, result.Board.Tags, qs.Reference{EnvironmentID: r.EnvironmentID, ObjectID: result.Board.ID})
		if !qs.EqualMetadata(d, canonical) {
			return qs.ErrDenied
		}
		return nil
	case "entity":
		result, e := s.ReadProjectEntity(ctx, actor, space, project, r.EnvironmentID, r.ObjectID)
		if e != nil {
			return e
		}
		canonical := qs.NamedDocument("entity", result.Entity.ID, result.Entity.Title, result.Entity.Tags, qs.Reference{EnvironmentID: r.EnvironmentID, ObjectID: result.Entity.ID})
		if !qs.EqualMetadata(d, canonical) {
			return qs.ErrDenied
		}
		return nil
	}
	return s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		a, e := s.assetAccess(ctx, tx, actor, space, project, r.EnvironmentID, false)
		if e != nil {
			return qs.ErrDenied
		}
		switch d.Kind {
		case "query":
			rec, stored := models4datatug.NewSharedProjectQueryRecord(space, project, r.Folder, r.ObjectID)
			if tx.Get(ctx, rec) != nil || stored.Validate() != nil {
				return qs.ErrDenied
			}
			body, _ := json.Marshal(stored.Query)
			if e = s.admitAssetQuerySource(ctx, tx, space, project, r.EnvironmentID, body, a); e != nil {
				return e
			}
			folder := r.Folder
			id := r.ObjectID
			if folder != "" && folder != "~" {
				id = folder + "/" + id
			}
			canonical := qs.NamedDocument("query", id, stored.Query.Title, stored.Query.Tags, qs.Reference{ObjectID: r.ObjectID, Folder: folder, EnvironmentID: r.EnvironmentID})
			if !qs.EqualMetadata(d, canonical) {
				return qs.ErrDenied
			}
			return nil
		case "check":
			return s.admitQuickSearchCheck(ctx, tx, space, project, d)
		case "environment":
			// Bindings expose only the stable environment name, not a separate title or tags.
			canonical := qs.NamedDocument("environment", r.EnvironmentID, r.EnvironmentID, nil, qs.Reference{ObjectID: r.EnvironmentID, EnvironmentID: r.EnvironmentID})
			if qs.EqualMetadata(d, canonical) {
				return nil
			}
			// No hosted schema/server/check metadata reader currently supplies a canonical
			// projection. Source binding existence alone cannot authenticate client fields.
		}
		return qs.ErrDenied
	})
}
