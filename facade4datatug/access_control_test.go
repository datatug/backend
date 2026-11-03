package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

type accessUnitConnections struct {
	fingerprint dataaccess.Fingerprint
	err         error
}

func (p *accessUnitConnections) ResolveAccessConnection(_ context.Context, tx dal.ReadTransaction, project models4datatug.SharedProjectRef, catalog string) (dataaccess.ConnectionRef, error) {
	if _, writable := tx.(dal.WriteSession); writable {
		return dataaccess.ConnectionRef{}, errors.New("writable binding session")
	}
	return dataaccess.ConnectionRef{Space: project.SpaceID, ID: models4datatug.AccessProtectionID(project.ProjectID, catalog), Fingerprint: p.fingerprint}, p.err
}

type accessUnitFixture struct {
	db          dal.DB
	service     *AccessControlService
	scope       AccessConnectionScope
	owner, sam  AccessActor
	at          time.Time
	connections *accessUnitConnections
}

func newAccessUnitFixture(t *testing.T) *accessUnitFixture {
	t.Helper()
	db, project := sharedProjectQueryServiceFixture(t)
	return newAccessUnitFixtureWithProject(t, db, project)
}

func newAccessUnitFixtureWithProject(t *testing.T, db dal.DB, project *SharedProjectService) *accessUnitFixture {
	t.Helper()
	created, err := project.Create(context.Background(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	sam := contactFixtureRef(created.SpaceID, "sam-contact")
	seedProjectContact(t, db, sam, "sam", true)
	linkActivityContact(t, db, projectFixtureRef(created.SpaceID, created.ProjectID), sam, "viewer")
	f := &accessUnitFixture{db: db, at: sharedTestTime, scope: AccessConnectionScope{AccessProjectScope: AccessProjectScope{SpaceID: created.SpaceID, ProjectID: created.ProjectID}, ConnectionID: "catalog"}, connections: &accessUnitConnections{fingerprint: dataaccess.Fingerprint{Engine: "sqlite", Database: "controlled", EngineIdentity: "fixture-identity"}}}
	project.now = func() time.Time { return f.at }
	f.owner = AccessActor{CredentialFamily: AccessCredentialFirebase, Subject: dataaccess.Subject{Realm: "fixture-realm", Kind: dataaccess.User, ID: "actor"}, ValidUntil: f.at.Add(time.Hour), Decision: &AccessDecisionProof{AuthTime: f.at, ValidUntil: f.at.Add(5 * time.Minute), BindingID: "predelegation-pin", BindingRevision: 1}}
	f.sam = AccessActor{CredentialFamily: AccessCredentialProductDelegation, ClientID: "datatug-cli", Subject: dataaccess.Subject{Realm: "fixture-realm", Kind: dataaccess.User, ID: "sam"}, ValidUntil: f.at.Add(time.Hour)}
	// Existing journeys explicitly start with an enabled, existing native root.
	space := dbo4spaceus.NewSpaceEntryWithDbo(coretypes.SpaceID(created.SpaceID), guardRemainingSpace(created.SpaceID))
	space.Data.LifecycleEpoch = "11111111111111111111111111111111"
	space.Data.DataAccessDecisions = &contract4spaceus.DataAccessDecisionState{Enabled: true, Revision: 1}
	if e := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Insert(ctx, space.Record) }); e != nil {
		t.Fatal(e)
	}
	project.rootLifecycle = facade4spaceus.NewRootSpaceLifecycleAuthority()
	f.service, err = NewAccessControlService(AccessControlOptions{SpaceDecisions: facade4spaceus.NewDataAccessDecisionStore(), DecisionOperators: map[string][]dataaccess.Subject{created.SpaceID: {f.owner.Subject}}, Project: project, Connections: f.connections, Realm: "fixture-realm", MaxReadSeconds: 60, DecisionsEnabled: true, OwnerBootstrapEnabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *accessUnitFixture) protect(t *testing.T, revision int64) AccessProtectionView {
	t.Helper()
	view, err := f.service.SetAccessProtection(context.Background(), f.owner, AccessProtectionCommand{AccessConnectionScope: f.scope, ExpectedRevision: revision, ReadPosture: dataaccess.ReadNone, MaxReadSeconds: 60, Delegations: []models4datatug.AccessDelegation{{RoleID: "owner", Permissions: []dataaccess.Permission{dataaccess.DataRead}, MaxReadSeconds: 60}}})
	if err != nil {
		t.Fatal(err)
	}
	return view
}
func (f *accessUnitFixture) request(t *testing.T, prior string) AccessGrantView {
	t.Helper()
	view, err := f.service.RequestAccess(context.Background(), f.sam, AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope, Request: dataaccess.AccessRequest{Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: dataaccess.GrantScope{Connection: models4datatug.AccessProtectionID(f.scope.ProjectID, f.scope.ConnectionID), Requires: []string{}}, Reason: "Investigate controlled test data", ExpiresAt: f.at.Add(30 * time.Second), PriorGrant: prior}})
	if err != nil {
		t.Fatal(err)
	}
	return view
}
func (f *accessUnitFixture) decide(t *testing.T, actor AccessActor, grant AccessGrantView, state dataaccess.GrantState) AccessGrantView {
	t.Helper()
	view, err := f.service.DecideAccess(context.Background(), actor, AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: grant.Grant.ID, ExpectedRevision: grant.Grant.Revision, Note: "controlled unit decision"}, state)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func TestAccessControlConnectionReadJourneyUsesRealDomainStore(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	initial, err := f.service.ReadAccessProtection(ctx, f.owner, f.scope)
	if err != nil || initial.Protection.Revision != 0 || !initial.CanConfigure || initial.CanRequest {
		t.Fatalf("bootstrap view %+v %v", initial, err)
	}
	f.protect(t, 0)
	resolution, err := f.service.ResolveAccess(ctx, f.sam, f.scope)
	if err != nil || resolution.Protection.ReadPosture != dataaccess.ReadNone || len(resolution.Grants) != 0 {
		t.Fatalf("initial resolution %+v %v", resolution, err)
	}
	requested := f.request(t, "")
	if requested.CanApprove || !requested.CanRevoke {
		t.Fatal("requester capabilities widened")
	}
	refused := f.decide(t, f.owner, requested, dataaccess.Refused)
	if refused.Grant.State != dataaccess.Refused || !f.service.grantView(f.sam, models4datatug.AccessGrant{Grant: refused.Grant}, &models4datatug.AccessProtection{}, nil, f.at, true).CanRequestAgain {
		t.Fatal("refusal not terminal")
	}
	again := f.request(t, refused.Grant.ID)
	approved := f.decide(t, f.owner, again, dataaccess.Approved)
	resolution, err = f.service.ResolveAccess(ctx, f.sam, f.scope)
	if err != nil || len(resolution.Grants) != 1 || resolution.Grants[0].ID != approved.Grant.ID || resolution.ValidUntil.After(approved.Grant.ExpiresAt) {
		t.Fatalf("approved resolution %+v %v", resolution, err)
	}
	listed, err := f.service.ListAccessRequests(ctx, f.sam, f.scope)
	if err != nil || len(listed.Grants) != 2 {
		t.Fatalf("own list %+v %v", listed, err)
	}
	f.decide(t, f.sam, approved, dataaccess.Revoked)
	resolution, err = f.service.ResolveAccess(ctx, f.sam, f.scope)
	if err != nil || len(resolution.Grants) != 0 {
		t.Fatalf("revoked resolution %+v %v", resolution, err)
	}
	requested = f.request(t, approved.Grant.ID)
	approved = f.decide(t, f.owner, requested, dataaccess.Approved)
	f.at = f.at.Add(31 * time.Second)
	resolution, err = f.service.ResolveAccess(ctx, f.sam, f.scope)
	if err != nil || len(resolution.Grants) != 0 {
		t.Fatalf("expired resolution %+v %v", resolution, err)
	}
	r, stored := models4datatug.NewAccessGrantRecord(f.scope.SpaceID, approved.Grant.ID)
	if err = f.db.Get(ctx, r); err != nil || stored.DecodeGrant() != nil || stored.Grant.State != dataaccess.Approved {
		t.Fatalf("expiry was persisted %+v %v", stored, err)
	}
}
