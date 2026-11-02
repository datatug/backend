// Copyright 2026 Sneat.co
package facade4datatug_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

func integGuardTeamRef(projectID string) m.TeamProjectRef {
	return m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: projectID}
}

func integGuardSeedTeamProject(t *testing.T, db dal.DB, team string, ref m.TeamProjectRef, title string) {
	t.Helper()
	r, association, err := m.NewTeamProjectRecord(team, ref)
	if err != nil {
		t.Fatal(err)
	}
	association.Title = title
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
}

func integGuardTeamProjectExists(t *testing.T, db dal.DB, team string, ref m.TeamProjectRef) bool {
	t.Helper()
	r, _, err := m.NewTeamProjectRecord(team, ref)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Get(context.Background(), r)
	if err != nil && !record.IsNotFound(err) {
		t.Fatal(err)
	}
	return err == nil
}

// integGuardTeamReader is the host-provided readable-target proof. It never
// grants access; it returns current metadata or the supplied error.
type integGuardTeamReader struct {
	titles map[string]string
	errs   map[string]error
}

func (r integGuardTeamReader) read(_ context.Context, _ dal.ReadTransaction, _ string, ref m.TeamProjectRef) (string, error) {
	if err, ok := r.errs[ref.ProjectID]; ok {
		return "", err
	}
	return r.titles[ref.ProjectID], nil
}

func integGuardAsBusinessTeam(t *testing.T, db dal.DB) {
	t.Helper()
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(testsupport4datatug.SpaceID))
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := tx.Get(ctx, space.Record); err != nil {
			return err
		}
		space.Data.Type = "company"
		return tx.Set(ctx, space.Record)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSpaceAccessGuardCoverageIntegrationTeamProjectsReadBranches(t *testing.T) {
	p := testsupport4datatug.NewProtectedProject(t)
	integGuardAsBusinessTeam(t, p.DB)
	team := testsupport4datatug.SpaceID
	integGuardSeedTeamProject(t, p.DB, team, integGuardTeamRef("p1"), "Project one")
	integGuardSeedTeamProject(t, p.DB, team, integGuardTeamRef("p2"), "Project two")
	integGuardSeedTeamProject(t, p.DB, team, integGuardTeamRef("p4"), "Project four")
	reader := integGuardTeamReader{
		titles: map[string]string{"p1": "Project one", "p2": "Project two", "p4": ""},
		errs:   map[string]error{"p2": facade4datatug.ErrTeamDenied},
	}
	service := facade4datatug.TeamProjectsService{DB: p.DB, ReadProject: reader.read}
	rows, err := service.TeamProjects(context.Background(), testsupport4datatug.MemberUID, team)
	if err != nil {
		t.Fatalf("TeamProjects = %v", err)
	}
	if len(rows) != 1 || rows[0].Ref != integGuardTeamRef("p1") || rows[0].Title != "Project one" {
		t.Fatalf("rows = %+v", rows)
	}
	// A non-denied read failure is propagated.
	failing := integGuardTeamReader{errs: map[string]error{"p1": errIntegGuardInjected}}
	service.ReadProject = failing.read
	if _, err = service.TeamProjects(context.Background(), testsupport4datatug.MemberUID, team); !errors.Is(err, errIntegGuardInjected) {
		t.Fatalf("propagated read failure = %v", err)
	}
	// Missing host composition and refusals.
	if _, err = (facade4datatug.TeamProjectsService{}).TeamProjects(context.Background(), testsupport4datatug.MemberUID, team); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
		t.Fatalf("nil service = %v", err)
	}
	if _, err = (facade4datatug.TeamProjectsService{DB: p.DB}).TeamProjects(context.Background(), testsupport4datatug.MemberUID, team); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
		t.Fatalf("nil ReadProject = %v", err)
	}
	for name, tc := range map[string]struct {
		actor, team string
	}{
		"empty actor": {"", team},
		"empty team":  {testsupport4datatug.MemberUID, ""},
		"missing":     {testsupport4datatug.MemberUID, "missingteam"},
		"stranger":    {"stranger", team},
	} {
		if _, err = service.TeamProjects(context.Background(), tc.actor, tc.team); !errors.Is(err, facade4datatug.ErrTeamDenied) {
			t.Errorf("%s = %v", name, err)
		}
	}
}

func TestSpaceAccessGuardCoverageIntegrationTeamProjectsRowsAndLimits(t *testing.T) {
	p := testsupport4datatug.NewProtectedProject(t)
	integGuardAsBusinessTeam(t, p.DB)
	team := testsupport4datatug.SpaceID
	reader := integGuardTeamReader{titles: map[string]string{}}
	service := facade4datatug.TeamProjectsService{DB: p.DB, ReadProject: reader.read}
	// The limit is reached before the 201st association is accepted.
	for i := 0; i <= facade4datatug.MaxTeamProjects; i++ {
		id := "limit" + string(rune('A'+i/26)) + string(rune('a'+i%26))
		integGuardSeedTeamProject(t, p.DB, team, integGuardTeamRef(id), "Project")
	}
	if _, err := service.TeamProjects(context.Background(), testsupport4datatug.MemberUID, team); !errors.Is(err, facade4datatug.ErrTeamLimit) {
		t.Fatalf("team row limit = %v", err)
	}
	// A row whose stored ref does not match its key is corruption, not a grant.
	q := testsupport4datatug.NewProtectedProject(t)
	integGuardAsBusinessTeam(t, q.DB)
	qTeam := testsupport4datatug.SpaceID
	r, association, err := m.NewTeamProjectRecord(qTeam, integGuardTeamRef("good"))
	if err != nil {
		t.Fatal(err)
	}
	association.Ref = integGuardTeamRef("other")
	association.Title = "Project"
	if err = q.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	corrupt := facade4datatug.TeamProjectsService{DB: q.DB, ReadProject: reader.read}
	if _, err = corrupt.TeamProjects(context.Background(), testsupport4datatug.MemberUID, qTeam); !errors.Is(err, facade4datatug.ErrTeamDenied) {
		t.Fatalf("corrupt association = %v", err)
	}
}

func TestSpaceAccessGuardCoverageIntegrationProjectTeams(t *testing.T) {
	p := testsupport4datatug.NewProtectedProject(t)
	integGuardAsBusinessTeam(t, p.DB)
	team := testsupport4datatug.SpaceID
	ref := integGuardTeamRef("p1")
	integGuardSeedTeamProject(t, p.DB, team, ref, "Project one")
	reader := integGuardTeamReader{titles: map[string]string{"p1": "Project one"}}
	service := facade4datatug.TeamProjectsService{DB: p.DB, ReadProject: reader.read}
	if _, err := service.ProjectTeams(context.Background(), testsupport4datatug.OwnerUID, m.TeamProjectRef{StoreID: "bad/id"}); !errors.Is(err, facade4datatug.ErrSharedProjectInvalid) {
		t.Fatalf("invalid ref = %v", err)
	}
	if _, err := (facade4datatug.TeamProjectsService{}).ProjectTeams(context.Background(), testsupport4datatug.OwnerUID, ref); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
		t.Fatalf("nil service = %v", err)
	}
	if _, err := service.ProjectTeams(context.Background(), "", ref); !errors.Is(err, facade4datatug.ErrTeamDenied) {
		t.Fatalf("empty actor = %v", err)
	}
	failing := facade4datatug.TeamProjectsService{DB: p.DB, ReadProject: integGuardTeamReader{errs: map[string]error{"p1": errIntegGuardInjected}}.read}
	if _, err := failing.ProjectTeams(context.Background(), testsupport4datatug.OwnerUID, ref); !errors.Is(err, errIntegGuardInjected) {
		t.Fatalf("project read failure = %v", err)
	}
	admin, err := service.ProjectTeams(context.Background(), testsupport4datatug.OwnerUID, ref)
	if err != nil || len(admin.TeamIDs) != 1 || admin.TeamIDs[0] != team || len(admin.ManageableTeamIDs) != 1 || admin.ManageableTeamIDs[0] != team {
		t.Fatalf("admin teams = %+v, %v", admin, err)
	}
	member, err := service.ProjectTeams(context.Background(), testsupport4datatug.MemberUID, ref)
	if err != nil || len(member.TeamIDs) != 1 || len(member.ManageableTeamIDs) != 0 {
		t.Fatalf("member teams = %+v, %v", member, err)
	}
	// A user with more Spaces than the reverse-index bound is refused.
	if err = p.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		user := dbo4userus.NewUserEntry(testsupport4datatug.MemberUID)
		if err := tx.Get(ctx, user.Record); err != nil {
			return err
		}
		ids := append([]string{}, user.Data.SpaceIDs...)
		for i := 0; i <= facade4datatug.MaxProjectTeams; i++ {
			id := "extra" + string(rune('A'+i/26)) + string(rune('a'+i%26))
			ids = append(ids, id)
			user.Data.Spaces[id] = &dbo4userus.UserSpaceBrief{UserContactID: id, Type: "company", Roles: []string{"member"}}
		}
		user.Data.SpaceIDs = ids
		return tx.Set(ctx, user.Record)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = service.ProjectTeams(context.Background(), testsupport4datatug.MemberUID, ref); !errors.Is(err, facade4datatug.ErrTeamLimit) {
		t.Fatalf("team count limit = %v", err)
	}
}

func TestSpaceAccessGuardCoverageIntegrationSetProjectTeam(t *testing.T) {
	p := testsupport4datatug.NewProtectedProject(t)
	integGuardAsBusinessTeam(t, p.DB)
	team := testsupport4datatug.SpaceID
	reader := integGuardTeamReader{titles: map[string]string{"p1": "Project one"}}
	service := facade4datatug.TeamProjectsService{DB: p.DB, ReadProject: reader.read}
	if err := service.SetProjectTeam(context.Background(), testsupport4datatug.OwnerUID, team, m.TeamProjectRef{StoreID: "bad/id"}, true); !errors.Is(err, facade4datatug.ErrSharedProjectInvalid) {
		t.Fatalf("invalid ref = %v", err)
	}
	if err := (facade4datatug.TeamProjectsService{}).SetProjectTeam(context.Background(), testsupport4datatug.OwnerUID, team, integGuardTeamRef("p1"), true); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
		t.Fatalf("nil service = %v", err)
	}
	if err := service.SetProjectTeam(context.Background(), testsupport4datatug.MemberUID, team, integGuardTeamRef("p1"), true); !errors.Is(err, facade4datatug.ErrTeamDenied) {
		t.Fatalf("non-admin = %v", err)
	}
	// Removing a stale reference is allowed and is a no-op when missing.
	if err := service.SetProjectTeam(context.Background(), testsupport4datatug.OwnerUID, team, integGuardTeamRef("missing"), false); err != nil {
		t.Fatalf("unlink missing = %v", err)
	}
	if err := service.SetProjectTeam(context.Background(), testsupport4datatug.OwnerUID, team, integGuardTeamRef("p1"), true); err != nil {
		t.Fatalf("link = %v", err)
	}
	if !integGuardTeamProjectExists(t, p.DB, team, integGuardTeamRef("p1")) {
		t.Fatal("link did not write the association")
	}
	// Re-linking the same title is a no-op.
	if err := service.SetProjectTeam(context.Background(), testsupport4datatug.OwnerUID, team, integGuardTeamRef("p1"), true); err != nil {
		t.Fatalf("re-link = %v", err)
	}
	if err := service.SetProjectTeam(context.Background(), testsupport4datatug.OwnerUID, team, integGuardTeamRef("p1"), false); err != nil {
		t.Fatalf("unlink = %v", err)
	}
	if integGuardTeamProjectExists(t, p.DB, team, integGuardTeamRef("p1")) {
		t.Fatal("unlink did not delete the association")
	}
	// An invalid target title is refused rather than stored.
	invalid := facade4datatug.TeamProjectsService{DB: p.DB, ReadProject: integGuardTeamReader{titles: map[string]string{"p2": ""}}.read}
	if err := invalid.SetProjectTeam(context.Background(), testsupport4datatug.OwnerUID, team, integGuardTeamRef("p2"), true); !errors.Is(err, facade4datatug.ErrTeamDenied) {
		t.Fatalf("invalid title = %v", err)
	}
}

func integGuardReadCloudTeamProject(t *testing.T, p *testsupport4datatug.ProtectedProject, actor string, ref m.TeamProjectRef) (string, error) {
	t.Helper()
	var title string
	err := p.DB.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		title, e = p.Service.ReadCloudTeamProject(ctx, tx, actor, ref)
		return e
	})
	return title, err
}

func TestSpaceAccessGuardCoverageIntegrationReadCloudTeamProject(t *testing.T) {
	p := testsupport4datatug.NewProtectedProject(t)
	ref := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: testsupport4datatug.SpaceID, ProjectID: p.ProjectID}
	if _, err := integGuardReadCloudTeamProject(t, p, testsupport4datatug.OwnerUID, m.TeamProjectRef{StoreID: "bad/id"}); !errors.Is(err, facade4datatug.ErrSharedProjectInvalid) {
		t.Fatalf("invalid ref = %v", err)
	}
	if _, err := integGuardReadCloudTeamProject(t, p, testsupport4datatug.OwnerUID, m.TeamProjectRef{StoreID: "other", ProjectID: p.ProjectID}); !errors.Is(err, facade4datatug.ErrSharedProjectInvalid) {
		t.Fatalf("invalid store = %v", err)
	}
	title, err := integGuardReadCloudTeamProject(t, p, testsupport4datatug.OwnerUID, ref)
	if err != nil || title != "Protected project" {
		t.Fatalf("owner read = %q, %v", title, err)
	}
	// Archived and deleted projects are team-denied even for the owner.
	archived := &m.Created{At: time.Now().UTC()}
	integGuardUpdateProject(t, p, update.ByFieldName("archived", archived))
	if _, err = integGuardReadCloudTeamProject(t, p, testsupport4datatug.OwnerUID, ref); !errors.Is(err, facade4datatug.ErrTeamDenied) {
		t.Fatalf("archived read = %v", err)
	}
	integGuardUpdateProject(t, p, update.ByFieldName("archived", update.DeleteField), update.ByFieldName("status", "deleted"))
	if _, err = integGuardReadCloudTeamProject(t, p, testsupport4datatug.OwnerUID, ref); !errors.Is(err, facade4datatug.ErrTeamDenied) {
		t.Fatalf("deleted read = %v", err)
	}
	// The private-project path is served by its own membership reader.
	if _, err = integGuardReadCloudTeamProject(t, p, testsupport4datatug.OwnerUID, m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "missing"}); err == nil {
		t.Fatal("missing private project read succeeded")
	}
}

func TestSpaceAccessGuardCoverageIntegrationQuickSearchAccess(t *testing.T) {
	p := testsupport4datatug.NewProtectedProject(t)
	var none *facade4datatug.SharedProjectService
	if _, _, err := none.ReadQuickSearchAccess(context.Background(), testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, p.ProjectID, false); !errors.Is(err, qs.ErrDenied) {
		t.Fatalf("nil service = %v", err)
	}
	for name, tc := range map[string]struct{ actor, space, project string }{
		"empty actor": {"", testsupport4datatug.SpaceID, p.ProjectID},
		"bad space":   {testsupport4datatug.OwnerUID, "bad/id", p.ProjectID},
		"bad project": {testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, "bad/id"},
		"missing":     {testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, "missing"},
	} {
		if _, _, err := p.Service.ReadQuickSearchAccess(context.Background(), tc.actor, tc.space, tc.project, false); !errors.Is(err, qs.ErrDenied) {
			t.Errorf("%s = %v", name, err)
		}
	}
	manage, eligible, err := p.Service.ReadQuickSearchAccess(context.Background(), testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, p.ProjectID, false)
	if err != nil || !manage || !eligible {
		t.Fatalf("owner quick search = %v/%v, %v", manage, eligible, err)
	}
	// A direct viewer can authorize the retained metadata but not manage it.
	p.LinkMemberAsViewer(t)
	manage, eligible, err = p.Service.ReadQuickSearchAccess(context.Background(), testsupport4datatug.MemberUID, testsupport4datatug.SpaceID, p.ProjectID, false)
	if err != nil || manage || !eligible {
		t.Fatalf("viewer quick search = %v/%v, %v", manage, eligible, err)
	}
}

func TestSpaceAccessGuardCoverageIntegrationAIEligibility(t *testing.T) {
	p := testsupport4datatug.NewProtectedProject(t)
	var none *facade4datatug.SharedProjectService
	if _, err := none.ReadSharedProjectAIEligibility(context.Background(), testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, p.ProjectID); !errors.Is(err, facade4datatug.ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("nil service = %v", err)
	}
	for name, tc := range map[string]struct{ actor, space, project string }{
		"empty actor": {"", testsupport4datatug.SpaceID, p.ProjectID},
		"bad space":   {testsupport4datatug.OwnerUID, "bad/id", p.ProjectID},
		"bad project": {testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, "bad/id"},
	} {
		if _, err := p.Service.ReadSharedProjectAIEligibility(context.Background(), tc.actor, tc.space, tc.project); !errors.Is(err, facade4datatug.ErrProjectAIEligibilityUnavailable) {
			t.Errorf("%s = %v", name, err)
		}
	}
	// The Business admission is not a Pro AI admission.
	if _, err := p.Service.ReadSharedProjectAIEligibility(context.Background(), testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, p.ProjectID); !errors.Is(err, facade4datatug.ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("business AI eligibility = %v", err)
	}
}

type integGuardServiceReader struct{}

func (integGuardServiceReader) Mode() subscriptions.Mode { return subscriptions.ModeLive }
func (integGuardServiceReader) ReadCurrentSpaceServiceAccess(context.Context, dal.ReadTransaction, contract4paymentus.ServicePurchaseScope) (contract4paymentus.CurrentSpaceServiceAccess, error) {
	return contract4paymentus.CurrentSpaceServiceAccess{}, facade4datatug.ErrSharedProjectUnauthorized
}

type integGuardContactPort struct{}

func (integGuardContactPort) ReadCurrentProjectContact(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (facade4datatug.ProjectContactState, error) {
	return facade4datatug.ProjectContactState{}, nil
}

type integGuardManagerPort struct{}

func (integGuardManagerPort) AuthorizeProjectRoleMutation(context.Context, dal.ReadTransaction, facade4datatug.ProjectRoleMutationAuthorization) error {
	return nil
}

type integGuardTargetPort struct{}

func (integGuardTargetPort) AuthorizeProjectContactRoleChange(context.Context, dal.ReadTransaction, facade4datatug.ProjectRoleMutationAuthorization, facade4datatug.ProjectContactRoleChange) error {
	return nil
}

func integGuardPolicy(t *testing.T) *facade4datatug.PaidProjectLinkagePolicy {
	t.Helper()
	verifier, err := facade4datatug.NewBusinessProjectAccessVerifier(integGuardServiceReader{},
		facade4datatug.BusinessProjectAccessPolicy{GrantVersion: "integ-guard-business", Mode: contract4paymentus.ModeLive}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := facade4datatug.NewPaidProjectLinkagePolicy(facade4datatug.PaidProjectLinkageOptions{
		Roles:    facade4datatug.ProjectRoleCatalog{Version: "1", Roles: []string{"viewer", "owner"}, OwnerRole: "owner"},
		Contacts: integGuardContactPort{}, Manager: integGuardManagerPort{}, Targets: integGuardTargetPort{},
		Business: verifier, Now: time.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func integGuardProjectEntity(t *testing.T, p *testsupport4datatug.ProtectedProject) contract4linkage.RelationshipMutationBatch {
	t.Helper()
	ref := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(testsupport4datatug.SpaceID), ItemRef: p.ProjectItemRef()}
	return contract4linkage.RelationshipMutationBatch{
		ActorUserID: testsupport4datatug.OwnerUID,
		ObservedAt:  time.Now().UTC().Add(-time.Minute),
		Source:      ref,
		Entities:    []contract4linkage.RelationshipEntityMutation{{Ref: ref}},
	}
}

func TestSpaceAccessGuardCoverageIntegrationLinkagePolicy(t *testing.T) {
	p := testsupport4datatug.NewProtectedProject(t)
	policy := integGuardPolicy(t)
	batch := integGuardProjectEntity(t, p)
	if err := policy.AuthorizeRelationshipMutation(context.Background(), nil, batch); !errors.Is(err, facade4datatug.ErrSharedProjectInvalid) {
		t.Fatalf("nil tx = %v", err)
	}
	empty := batch
	empty.ActorUserID = ""
	if err := p.DB.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		return policy.AuthorizeRelationshipMutation(ctx, tx, empty)
	}); !errors.Is(err, facade4datatug.ErrSharedProjectInvalid) {
		t.Fatalf("empty actor batch = %v", err)
	}
	// A private, non-cloud project keeps its existing platform ACL.
	integGuardUpdateProject(t, p, update.ByFieldName("access", m.AccessPrivate), update.ByFieldName("linkageRevision", int64(0)))
	if err := p.DB.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		return policy.AuthorizeRelationshipMutation(ctx, tx, batch)
	}); err != nil {
		t.Fatalf("private project policy = %v", err)
	}
	// A cloud project's role edges are never written by the generic policy.
	integGuardUpdateProject(t, p, update.ByFieldName("connectionCatalog", m.ConnectionCatalogOwn))
	if err := p.DB.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		return policy.AuthorizeRelationshipMutation(ctx, tx, batch)
	}); !errors.Is(err, facade4datatug.ErrSharedProjectConflict) {
		t.Fatalf("cloud project policy = %v", err)
	}
	// A managed project requires the typed preview/commit endpoint.
	integGuardPromoteToCloud(t, p)
	err := p.DB.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		return policy.AuthorizeRelationshipMutation(ctx, tx, batch)
	})
	var accessErr *facade4datatug.SpaceAccessError
	if !errors.As(err, &accessErr) || accessErr.Code != "typed_assignment_required" {
		t.Fatalf("managed project policy = %v", err)
	}
}

type integGuardIDs struct{}

func (integGuardIDs) NewID(context.Context) (string, error) { return "integ-guard-id", nil }

type integGuardAuthority struct{ err error }

func (a integGuardAuthority) PrepareSharedProjectCreate(context.Context, facade4datatug.SharedProjectCreateBinding) (facade4datatug.PreparedSharedProjectCreate, error) {
	return facade4datatug.PreparedSharedProjectCreate{}, a.err
}

func TestSpaceAccessGuardCoverageIntegrationSharedProjectCreateErrors(t *testing.T) {
	p := testsupport4datatug.NewProtectedProject(t)
	if _, err := new(facade4datatug.SharedProjectService).Create(context.Background(), facade4datatug.SharedProjectCreateCommand{}); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
		t.Fatalf("zero service = %v", err)
	}
	service, err := facade4datatug.NewSharedProjectService(p.DB, integGuardIDs{}, integGuardAuthority{err: errIntegGuardInjected}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	command := facade4datatug.SharedProjectCreateCommand{ActorID: testsupport4datatug.OwnerUID, SpaceID: testsupport4datatug.SpaceID, CommandID: "integ-cmd", Title: "Integ project"}
	if _, err = service.Create(context.Background(), facade4datatug.SharedProjectCreateCommand{}); !errors.Is(err, facade4datatug.ErrSharedProjectInvalid) {
		t.Fatalf("invalid command = %v", err)
	}
	if _, err = service.Create(context.Background(), command); !errors.Is(err, errIntegGuardInjected) {
		t.Fatalf("create authority failure = %v", err)
	}
}

func TestSpaceAccessGuardCoverageIntegrationQueryCapabilities(t *testing.T) {
	p := testsupport4datatug.NewProtectedProject(t)
	if _, err := p.Service.SharedProjectQueryCapabilities(context.Background(), "", testsupport4datatug.SpaceID, p.ProjectID); !errors.Is(err, facade4datatug.ErrSharedProjectQueryInvalid) {
		t.Fatalf("empty actor = %v", err)
	}
	if _, err := p.Service.SharedProjectQueryCapabilities(context.Background(), testsupport4datatug.OwnerUID, "bad/id", p.ProjectID); !errors.Is(err, facade4datatug.ErrSharedProjectQueryInvalid) {
		t.Fatalf("bad space = %v", err)
	}
	if _, err := p.Service.SharedProjectQueryCapabilities(context.Background(), testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, "missing"); err == nil {
		t.Fatal("missing project capabilities succeeded")
	}
	if _, err := p.Service.SharedProjectQueryCapabilities(context.Background(), "stranger", testsupport4datatug.SpaceID, p.ProjectID); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("stranger capabilities = %v", err)
	}
	result, err := p.Service.SharedProjectQueryCapabilities(context.Background(), testsupport4datatug.OwnerUID, testsupport4datatug.SpaceID, p.ProjectID)
	if err != nil || !result.QueryRead {
		t.Fatalf("owner capabilities = %+v, %v", result, err)
	}
}
