package facade4datatug

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"sort"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

const MaxTeamProjects = 200
const MaxProjectTeams = 100

var ErrTeamDenied = errors.New("team access denied")
var ErrTeamLimit = errors.New("team project limit reached")

// newTeamProjectRecord is a test-only fault port. Its default is the exact real
// model constructor; tests replace it only to exercise the defensive
// constructor-error return, never to fabricate a stored association.
var newTeamProjectRecord = m.NewTeamProjectRecord

// TeamProjectReader must prove current target readability in the supplied
// transaction and return current server-owned metadata. It never grants access.
type TeamProjectReader func(context.Context, dal.ReadTransaction, string, m.TeamProjectRef) (string, error)
type TeamProjectsService struct {
	DB          dal.DB
	ReadProject TeamProjectReader
}
type ProjectTeams struct {
	TeamIDs           []string `json:"teamIDs"`
	ManageableTeamIDs []string `json:"manageableTeamIDs"`
}

func readTeamActor(ctx context.Context, tx dal.ReadTransaction, actor string) (dbo4userus.UserEntry, error) {
	user := dbo4userus.NewUserEntry(actor)
	if actor == "" {
		return user, ErrTeamDenied
	}
	if err := tx.Get(ctx, user.Record); err != nil {
		if record.IsNotFound(err) {
			return user, ErrTeamDenied
		}
		return user, err
	}
	if user.Data.Status != dbmodels.StatusActive || user.Data.MergedIntoUserID != "" {
		return user, ErrTeamDenied
	}
	return user, nil
}

// readTeam proves reciprocal current Space membership and active Contactus
// identity. Cached client briefs and association documents cannot grant roles.
func readTeam(ctx context.Context, tx dal.ReadTransaction, actor, team string) (bool, error) {
	if m.ValidateSharedProjectIdentifier(team) != nil {
		return false, ErrTeamDenied
	}
	user, err := readTeamActor(ctx, tx, actor)
	if err != nil {
		return false, err
	}
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(team))
	if err = tx.Get(ctx, space.Record); err != nil {
		if record.IsNotFound(err) {
			return false, ErrTeamDenied
		}
		return false, err
	}
	brief := user.Data.Spaces[team]
	if space.Data.Status != dbmodels.StatusActive || !m.IsBusinessTeamSpaceType(string(space.Data.Type)) || !slices.Contains(space.Data.UserIDs, actor) || !slices.Contains(user.Data.SpaceIDs, team) || brief == nil || m.ValidateSharedProjectIdentifier(brief.UserContactID) != nil {
		return false, ErrTeamDenied
	}
	contact := dal4contactus.NewContactEntry(coretypes.SpaceID(team), brief.UserContactID)
	if err = tx.Get(ctx, contact.Record); err != nil {
		if record.IsNotFound(err) {
			return false, ErrTeamDenied
		}
		return false, err
	}
	if contact.Data.UserID != actor || contact.Data.Status != dbmodels.StatusActive || !slices.Contains(contact.Data.Roles, "member") {
		return false, ErrTeamDenied
	}
	admin := (brief.HasRole("owner") || brief.HasRole("admin")) && (slices.Contains(contact.Data.Roles, "owner") || slices.Contains(contact.Data.Roles, "admin"))
	return admin, nil
}

func teamRows(ctx context.Context, tx dal.ReadTransaction, team string) ([]m.TeamProjectAssociation, error) {
	anchor, _, _ := m.NewTeamProjectRecord(team, m.TeamProjectRef{StoreID: "firestore", ProjectID: "anchor"})
	q := dal.From(dal.NewCollectionRef(m.TeamProjectsCollection, "", anchor.Key().Parent())).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(MaxTeamProjects + 1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(m.TeamProjectsCollection, reflect.String, new(m.TeamProjectAssociation))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, q)
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	rows := make([]m.TeamProjectAssociation, 0)
	for {
		row, e := reader.Next()
		if errors.Is(e, dal.ErrNoMoreRecords) || errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			return nil, e
		}
		if len(rows) >= MaxTeamProjects {
			return nil, ErrTeamLimit
		}
		a, ok := row.Data().(*m.TeamProjectAssociation)
		if !ok || a.Validate() != nil || row.Key().ID != a.Ref.Key() {
			return nil, ErrTeamDenied
		}
		rows = append(rows, *a)
	}
	return rows, nil
}

func (s TeamProjectsService) TeamProjects(ctx context.Context, actor, team string) ([]m.TeamProjectAssociation, error) {
	result := make([]m.TeamProjectAssociation, 0)
	if s.DB == nil || s.ReadProject == nil {
		return nil, ErrSharedProjectUnavailable
	}
	err := s.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := readTeam(ctx, tx, actor, team); err != nil {
			return err
		}
		rows, err := teamRows(ctx, tx, team)
		if err != nil {
			return err
		}
		result = make([]m.TeamProjectAssociation, 0)
		for _, row := range rows {
			title, e := s.ReadProject(ctx, tx, actor, row.Ref)
			if e != nil {
				if teamTargetDenied(e) {
					continue
				}
				return e
			}
			if m.ValidateSharedProjectTitle(title) != nil {
				continue
			}
			row.Title = title
			result = append(result, row)
		}
		sort.Slice(result, func(i, j int) bool {
			if result[i].Title == result[j].Title {
				return result[i].Ref.Key() < result[j].Ref.Key()
			}
			return result[i].Title < result[j].Title
		})
		return nil
	})
	return result, err
}

func (s TeamProjectsService) ProjectTeams(ctx context.Context, actor string, ref m.TeamProjectRef) (ProjectTeams, error) {
	result := ProjectTeams{TeamIDs: []string{}, ManageableTeamIDs: []string{}}
	if ref.Validate() != nil {
		return result, ErrSharedProjectInvalid
	}
	if s.DB == nil || s.ReadProject == nil {
		return result, ErrSharedProjectUnavailable
	}
	err := s.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		result = ProjectTeams{TeamIDs: []string{}, ManageableTeamIDs: []string{}}
		user, err := readTeamActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if _, err = s.ReadProject(ctx, tx, actor, ref); err != nil {
			return err
		}
		if len(user.Data.SpaceIDs) > MaxProjectTeams {
			return ErrTeamLimit
		}
		for _, team := range user.Data.SpaceIDs {
			admin, e := readTeam(ctx, tx, actor, team)
			if e != nil {
				if errors.Is(e, ErrTeamDenied) {
					continue
				}
				return e
			}
			if admin {
				result.ManageableTeamIDs = append(result.ManageableTeamIDs, team)
			}
			r, a, e := newTeamProjectRecord(team, ref)
			if e != nil {
				return e
			}
			e = tx.Get(ctx, r)
			if record.IsNotFound(e) {
				continue
			}
			if e != nil {
				return e
			}
			if a.Ref != ref || a.Validate() != nil {
				return ErrTeamDenied
			}
			result.TeamIDs = append(result.TeamIDs, team)
		}
		sort.Strings(result.TeamIDs)
		sort.Strings(result.ManageableTeamIDs)
		return nil
	})
	return result, err
}

func teamTargetDenied(err error) bool {
	return record.IsNotFound(err) || errors.Is(err, ErrTeamDenied) || errors.Is(err, ErrProjectNotFound) || errors.Is(err, ErrSharedProjectUnauthorized) || errors.Is(err, ErrGitHubProjectNotRegistered)
}

// SetProjectTeam changes one association only. Removing a stale reference needs
// team administration but deliberately does not need target access. No invite,
// role, admission, entitlement or project record is written by this service.
func (s TeamProjectsService) SetProjectTeam(ctx context.Context, actor, team string, ref m.TeamProjectRef, linked bool) error {
	if ref.Validate() != nil {
		return ErrSharedProjectInvalid
	}
	if s.DB == nil || s.ReadProject == nil {
		return ErrSharedProjectUnavailable
	}
	return s.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		admin, err := readTeam(ctx, tx, actor, team)
		if err != nil {
			return err
		}
		if !admin {
			return ErrTeamDenied
		}
		r, a, err := newTeamProjectRecord(team, ref)
		if err != nil {
			return err
		}
		err = tx.Get(ctx, r)
		missing := record.IsNotFound(err)
		if err != nil && !missing {
			return err
		}
		if !missing && (a.Ref != ref || a.Validate() != nil) {
			return ErrTeamDenied
		}
		if !linked {
			if missing {
				return nil
			}
			return tx.Delete(ctx, r.Key())
		}
		title, err := s.ReadProject(ctx, tx, actor, ref)
		if err != nil {
			return err
		}
		if m.ValidateSharedProjectTitle(title) != nil {
			return ErrTeamDenied
		}
		rows, err := teamRows(ctx, tx, team)
		if err != nil {
			return err
		}
		if missing && len(rows) >= MaxTeamProjects {
			return ErrTeamLimit
		}
		if !missing && a.Title == title {
			return nil
		}
		a.Title = title
		return tx.Set(ctx, r)
	})
}

// ReadCloudTeamProject uses the existing project read gate in the owning
// association transaction, retaining its membership and archive fences.
func (s *SharedProjectService) ReadCloudTeamProject(ctx context.Context, tx dal.ReadTransaction, actor string, ref m.TeamProjectRef) (string, error) {
	if ref.Validate() != nil || ref.StoreID != m.FirestoreStoreID {
		return "", ErrSharedProjectInvalid
	}
	if ref.SpaceID == "" {
		_, p, err := readMemberProject(ctx, tx, actor, ref.ProjectID)
		if err != nil {
			return "", err
		}
		if p.Archived != nil {
			return "", ErrTeamDenied
		}
		return p.Title, nil
	}
	if s == nil {
		return "", ErrSharedProjectUnavailable
	}
	if _, err := s.readProjectAccessAdmittingPrivateOwner(ctx, tx, actor, ref.SpaceID, ref.ProjectID, false); err != nil {
		return "", err
	}
	r, p := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
	if err := tx.Get(ctx, r); err != nil {
		return "", err
	}
	if p.Archived != nil || p.Status == "archived" || p.Status == "deleted" {
		return "", ErrTeamDenied
	}
	return p.Title, nil
}
