package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"github.com/strongo/strongoapp/person"
)

func teamFixture(t *testing.T) (TeamProjectsService, m.TeamProjectRef) {
	t.Helper()
	db := sneatcoretesting.NewMemoryDB()
	ctx := context.Background()
	user := dbo4userus.NewUserEntry("actor")
	user.Data.Status = dbmodels.StatusActive
	user.Data.Type = "person"
	user.Data.Names = &person.NameFields{FirstName: "Team", LastName: "Actor"}
	user.Data.Gender, user.Data.AgeGroup, user.Data.CountryID = "unknown", "unknown", "IE"
	user.Data.CreatedAt, user.Data.CreatedBy = time.Now().UTC(), "actor"
	user.Data.Created = dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "test", RemoteAddr: "127.0.0.1"}}
	records := []record.Record{user.Record}
	for _, id := range []string{"team_a", "team_b"} {
		space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(id))
		space.Data.Type = "company"
		space.Data.Status = dbmodels.StatusActive
		space.Data.UserIDs = []string{"actor"}
		space.Data.Title = "Team"
		space.Data.CreatedAt, space.Data.UpdatedAt = time.Now().UTC(), time.Now().UTC()
		space.Data.CreatedBy, space.Data.UpdatedBy, space.Data.Version = "actor", "actor", 1
		user.Data.SetSpaceBrief(space.ID, &dbo4userus.UserSpaceBrief{SpaceBrief: space.Data.SpaceBrief, UserContactID: "contact", Roles: []string{"owner"}})
		contact := dal4contactus.NewContactEntry(space.ID, "contact")
		contact.Data.UserID = "actor"
		contact.Data.Status = dbmodels.StatusActive
		contact.Data.Roles = []string{"owner"}
		contact.Data.ContactBrief = user.Data.ContactBrief
		contact.Data.UserID, contact.Data.Roles = "actor", []string{"owner", "member"}
		contact.Data.CreatedAt, contact.Data.CreatedBy = time.Now().UTC(), "actor"
		contact.Data.RelatedIDs = []string{"-"}
		records = append(records, space.Record, contact.Record)
	}
	project, p := m.NewProjectRecord("project")
	p.Title = "Current project title"
	p.UserIDs = []string{"actor"}
	records = append(records, project)
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.SetMulti(ctx, records) }); err != nil {
		t.Fatal(err)
	}
	return TeamProjectsService{DB: db, ReadProject: (*SharedProjectService)(nil).ReadCloudTeamProject}, m.TeamProjectRef{StoreID: "firestore", ProjectID: "project"}
}
func TestTeamProjectsOrganizeWithoutGrantAndPreserveOtherTeams(t *testing.T) {
	s, ref := teamFixture(t)
	ctx := context.Background()
	for _, team := range []string{"team_a", "team_b", "team_a"} {
		if err := s.SetProjectTeam(ctx, "actor", team, ref, true); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ProjectTeams(ctx, "actor", ref)
	if err != nil || len(got.TeamIDs) != 2 || len(got.ManageableTeamIDs) != 2 {
		t.Fatalf("teams %+v %v", got, err)
	}
	rows, err := s.TeamProjects(ctx, "actor", "team_a")
	if err != nil || len(rows) != 1 || rows[0].Title != "Current project title" || rows[0].Ref != ref {
		t.Fatalf("rows %+v %v", rows, err)
	}
	project, p := m.NewProjectRecord(ref.ProjectID)
	if err = s.DB.Get(ctx, project); err != nil {
		t.Fatal(err)
	}
	if len(p.UserIDs) != 1 || p.UserIDs[0] != "actor" || p.Access != "" || p.Storage != "" {
		t.Fatalf("organization changed project ACL %+v", p)
	}
	// Losing target access hides all metadata but still permits reference removal.
	p.UserIDs = []string{"different_actor"}
	if err = s.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, project) }); err != nil {
		t.Fatal(err)
	}
	rows, err = s.TeamProjects(ctx, "actor", "team_a")
	if err != nil || len(rows) != 0 {
		t.Fatalf("inaccessible metadata disclosed %+v %v", rows, err)
	}
	if err = s.SetProjectTeam(ctx, "actor", "team_a", ref, true); err == nil {
		t.Fatal("linked without project access")
	}
	for range 2 {
		if err = s.SetProjectTeam(ctx, "actor", "team_a", ref, false); err != nil {
			t.Fatal(err)
		}
	}
	r, _, _ := m.NewTeamProjectRecord("team_b", ref)
	if err = s.DB.Get(ctx, r); err != nil {
		t.Fatal("other team's association removed", err)
	}
}
func TestTeamProjectsRejectRevokedMembershipAndNonAdmin(t *testing.T) {
	for _, mode := range []string{"contact_revoked", "space_revoked", "member", "nonbusiness"} {
		t.Run(mode, func(t *testing.T) {
			s, ref := teamFixture(t)
			ctx := context.Background()
			if err := s.SetProjectTeam(ctx, "actor", "team_a", ref, true); err != nil {
				t.Fatal(err)
			}
			err := s.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				contact := dal4contactus.NewContactEntry("team_a", "contact")
				if err := tx.Get(ctx, contact.Record); err != nil {
					return err
				}
				space := dbo4spaceus.NewSpaceEntry("team_a")
				if err := tx.Get(ctx, space.Record); err != nil {
					return err
				}
				switch mode {
				case "contact_revoked":
					contact.Data.Status = dbmodels.StatusArchived
				case "space_revoked":
					space.Data.UserIDs = nil
				case "member":
					contact.Data.Roles = []string{"member"}
				case "nonbusiness":
					space.Data.Type = "family"
				}
				return tx.SetMulti(ctx, []record.Record{contact.Record, space.Record})
			})
			if err != nil {
				t.Fatal(err)
			}
			if err = s.SetProjectTeam(ctx, "actor", "team_a", ref, false); err == nil {
				t.Fatal("unauthorized mutation allowed")
			}
			rows, err := s.TeamProjects(ctx, "actor", "team_a")
			if mode != "member" && (err == nil || len(rows) != 0) {
				t.Fatalf("revoked team metadata %+v %v", rows, err)
			}
		})
	}
}
func TestTeamProjectsArchivedAndFreshTitles(t *testing.T) {
	s, ref := teamFixture(t)
	ctx := context.Background()
	if err := s.SetProjectTeam(ctx, "actor", "team_a", ref, true); err != nil {
		t.Fatal(err)
	}
	r, p := m.NewProjectRecord(ref.ProjectID)
	if err := s.DB.Get(ctx, r); err != nil {
		t.Fatal(err)
	}
	p.Title = "Renamed project"
	if err := s.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	rows, err := s.TeamProjects(ctx, "actor", "team_a")
	if err != nil || len(rows) != 1 || rows[0].Title != p.Title {
		t.Fatalf("stale title %+v %v", rows, err)
	}
	p.Archived = &m.Created{}
	if err := s.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
		t.Fatal(err)
	}
	rows, err = s.TeamProjects(ctx, "actor", "team_a")
	if err != nil || len(rows) != 0 {
		t.Fatalf("archive metadata %+v %v", rows, err)
	}
	if err = s.SetProjectTeam(ctx, "actor", "team_a", ref, true); !errors.Is(err, ErrTeamDenied) {
		t.Fatalf("archived link %v", err)
	}
}

func TestTeamProjectsDoNotReportOutagesAsEmptyTeams(t *testing.T) {
	s, ref := teamFixture(t)
	ctx := context.Background()
	if err := s.SetProjectTeam(ctx, "actor", "team_a", ref, true); err != nil {
		t.Fatal(err)
	}
	unavailable := errors.New("reader unavailable")
	s.ReadProject = func(context.Context, dal.ReadTransaction, string, m.TeamProjectRef) (string, error) {
		return "", unavailable
	}
	if _, err := s.TeamProjects(ctx, "actor", "team_a"); !errors.Is(err, unavailable) {
		t.Fatalf("reader outage masked: %v", err)
	}
}

func TestTeamProjectsContactRoleMembershipGuard(t *testing.T) {
	s, ref := teamFixture(t)
	ctx := context.Background()
	if err := s.SetProjectTeam(ctx, "actor", "team_a", ref, true); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		contact := dal4contactus.NewContactEntry("team_a", "contact")
		if err := tx.Get(ctx, contact.Record); err != nil {
			return err
		}
		contact.Data.Roles = []string{"viewer"}
		return tx.Set(ctx, contact.Record)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TeamProjects(ctx, "actor", "team_a"); !errors.Is(err, ErrTeamDenied) {
		t.Fatalf("contact without member role = %v, want ErrTeamDenied", err)
	}
	r, _, _ := m.NewTeamProjectRecord("team_a", ref)
	if err := s.DB.Get(ctx, r); err != nil {
		t.Fatalf("denied read removed the association: %v", err)
	}
}
