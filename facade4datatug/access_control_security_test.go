package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

func (f *accessUnitFixture) protectionCommand() AccessProtectionCommand {
	return AccessProtectionCommand{AccessConnectionScope: f.scope, ReadPosture: dataaccess.ReadNone, MaxReadSeconds: 60,
		Delegations: []models4datatug.AccessDelegation{{RoleID: "owner", Permissions: []dataaccess.Permission{dataaccess.DataRead}, MaxReadSeconds: 60}}}
}

func (f *accessUnitFixture) requestCommand() AccessRequestCommand {
	return AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope, Request: dataaccess.AccessRequest{
		Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: dataaccess.GrantScope{Connection: models4datatug.AccessProtectionID(f.scope.ProjectID, f.scope.ConnectionID), Requires: []string{}},
		Reason: "Inspect connection", ExpiresAt: f.at.Add(30 * time.Second)}}
}

func (f *accessUnitFixture) changePolicy(t *testing.T, change func(*models4datatug.AccessProtection)) {
	t.Helper()
	err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, value := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, models4datatug.AccessProtectionID(f.scope.ProjectID, f.scope.ConnectionID))
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		change(value)
		return tx.Set(ctx, r)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *accessUnitFixture) changeGrant(t *testing.T, id string, change func(*models4datatug.AccessGrant)) {
	t.Helper()
	err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, value := models4datatug.NewAccessGrantRecord(f.scope.SpaceID, id)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		if err := value.DecodeGrant(); err != nil {
			return err
		}
		change(value)
		if err := value.EncodeGrant(); err != nil {
			return err
		}
		return tx.Set(ctx, r)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAccessControlRequiresVerifiedClosedCredentialFamilyAtEveryEntry(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*AccessActor)
	}{
		{"missing-subject", func(a *AccessActor) { a.Subject.ID = "" }},
		{"wrong-realm", func(a *AccessActor) { a.Subject.Realm = "other-project" }},
		{"agent", func(a *AccessActor) { a.Subject.Kind = dataaccess.Agent }},
		{"expired", func(a *AccessActor) { a.ValidUntil = sharedTestTime }},
		{"missing-family", func(a *AccessActor) { a.CredentialFamily = "" }},
		{"unknown-family", func(a *AccessActor) { a.CredentialFamily = "future" }},
		{"product-with-proof", func(a *AccessActor) { a.Decision = &AccessDecisionProof{} }},
		{"product-without-client", func(a *AccessActor) { a.ClientID = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAccessUnitFixture(t)
			actor := f.sam
			tc.edit(&actor)
			ctx := context.Background()
			_, e1 := f.service.ReadAccessProtection(ctx, actor, f.scope)
			_, e2 := f.service.SetAccessProtection(ctx, actor, f.protectionCommand())
			_, e3 := f.service.RequestAccess(ctx, actor, f.requestCommand())
			_, e4 := f.service.ListAccessRequests(ctx, actor, f.scope)
			_, e5 := f.service.ResolveAccess(ctx, actor, f.scope)
			_, e6 := f.service.DecideAccess(ctx, actor, AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope}, dataaccess.Revoked)
			for _, err := range []error{e1, e2, e3, e4, e5, e6} {
				if !errors.Is(err, ErrAccessControlDenied) {
					t.Fatalf("invalid credential admitted: %v", err)
				}
			}
		})
	}
}

type accessNilContext struct{ context.Context }

func TestAccessControlConstructorProofAndContextBoundaries(t *testing.T) {
	f := newAccessUnitFixture(t)
	for _, edit := range []func(*AccessControlOptions){
		func(o *AccessControlOptions) { o.Project = nil },
		func(o *AccessControlOptions) { o.Connections = (*accessUnitConnections)(nil) },
		func(o *AccessControlOptions) { o.Realm = " bad " },
		func(o *AccessControlOptions) { o.MaxReadSeconds = 0 },
		func(o *AccessControlOptions) { o.MaxReadSeconds = 3601 },
	} {
		options := f.service.options
		edit(&options)
		if _, err := NewAccessControlService(options); !errors.Is(err, ErrAccessControlUnavailable) {
			t.Fatalf("invalid options: %v", err)
		}
	}
	for _, edit := range []func(*AccessDecisionProof){
		func(p *AccessDecisionProof) { p.BindingID = "" },
		func(p *AccessDecisionProof) { p.BindingRevision = 0 },
		func(p *AccessDecisionProof) { p.AuthTime = time.Time{} },
		func(p *AccessDecisionProof) { p.AuthTime = f.at.Add(time.Second) },
		func(p *AccessDecisionProof) { p.AuthTime = f.at.Add(-5 * time.Minute) },
		func(p *AccessDecisionProof) { p.ValidUntil = f.at },
		func(p *AccessDecisionProof) { p.ValidUntil = f.at.Add(5*time.Minute + time.Nanosecond) },
		func(p *AccessDecisionProof) { p.ValidUntil = f.owner.ValidUntil.Add(time.Second) },
	} {
		actor := snapshotAccessActor(f.owner)
		edit(actor.Decision)
		if _, err := f.service.SetAccessProtection(context.Background(), actor, f.protectionCommand()); !errors.Is(err, ErrAccessControlDenied) {
			t.Fatalf("invalid proof: %v", err)
		}
	}
	actor := f.owner
	actor.Decision = nil
	if _, err := f.service.SetAccessProtection(context.Background(), actor, f.protectionCommand()); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatal(err)
	}
	var missing *AccessControlService
	if _, err := missing.ReadAccessProtection(context.Background(), f.sam, f.scope); !errors.Is(err, ErrAccessControlUnavailable) {
		t.Fatal(err)
	}
	var unavailableContext *accessNilContext
	if _, err := f.service.ReadAccessProtection(unavailableContext, f.sam, f.scope); !errors.Is(err, ErrAccessControlUnavailable) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.service.ReadAccessProtection(ctx, f.sam, f.scope); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	bad := f.scope
	bad.SpaceID = "../escape"
	if _, err := f.service.ReadAccessProtection(context.Background(), f.sam, bad); !errors.Is(err, ErrAccessControlInvalid) {
		t.Fatal(err)
	}
}

func TestAccessControlProtectionBootstrapCASAndExplicitDelegation(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.service.options.OwnerBootstrapEnabled = false
	if _, err := f.service.SetAccessProtection(ctx, f.owner, f.protectionCommand()); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatal(err)
	}
	f.service.options.OwnerBootstrapEnabled = true
	for _, edit := range []func(*AccessProtectionCommand){
		func(c *AccessProtectionCommand) { c.ConnectionID = "../x" },
		func(c *AccessProtectionCommand) { c.ExpectedRevision = -1 },
		func(c *AccessProtectionCommand) { c.ReadPosture = "future" },
		func(c *AccessProtectionCommand) { c.MaxReadSeconds = 61 },
		func(c *AccessProtectionCommand) { c.AllowSelfApproval = true },
		func(c *AccessProtectionCommand) { c.Delegations[0].RoleID = "custom-root" },
		func(c *AccessProtectionCommand) { c.Delegations = append(c.Delegations, c.Delegations[0]) },
		func(c *AccessProtectionCommand) { c.Delegations[0].Permissions = nil },
		func(c *AccessProtectionCommand) { c.Delegations[0].MaxReadSeconds = 0 },
	} {
		command := f.protectionCommand()
		edit(&command)
		if _, err := f.service.SetAccessProtection(ctx, f.owner, command); !errors.Is(err, ErrAccessControlInvalid) {
			t.Fatalf("invalid protection accepted: %v", err)
		}
	}
	f.protect(t, 0)
	if _, err := f.service.SetAccessProtection(ctx, f.owner, f.protectionCommand()); !errors.Is(err, ErrAccessControlConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	command := f.protectionCommand()
	command.ExpectedRevision = 1
	command.MaxReadSeconds = 7
	command.Delegations = nil
	view, err := f.service.SetAccessProtection(ctx, f.owner, command)
	if err != nil || view.Protection.Revision != 2 || view.CanApprove || !reflect.DeepEqual(view.DurationChoicesSeconds, []int{5, 7}) {
		t.Fatalf("updated policy: %+v %v", view, err)
	}
	actor := snapshotAccessActor(f.owner)
	actor.Subject.ID = f.sam.Subject.ID
	if _, err := f.service.SetAccessProtection(ctx, actor, command); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatalf("viewer inferred configure authority: %v", err)
	}
	f.service.options.DecisionsEnabled = false
	view, err = f.service.ReadAccessProtection(ctx, f.owner, f.scope)
	if err != nil || view.CanConfigure || view.CanApprove {
		t.Fatalf("dormant decisions: %+v %v", view, err)
	}
	if _, err = f.service.ResolveAccess(ctx, f.sam, f.scope); err != nil {
		t.Fatalf("resolve stopped when decisions disabled: %v", err)
	}
}

func TestAccessControlRejectsUnsupportedAndBadRequestsWithoutStorage(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	for _, edit := range []func(*dataaccess.AccessRequest){
		func(r *dataaccess.AccessRequest) { r.Reason = "" },
		func(r *dataaccess.AccessRequest) { r.Permissions = []dataaccess.Permission{dataaccess.DataWrite} },
		func(r *dataaccess.AccessRequest) {
			r.Scope.Objects = []dataaccess.ObjectRef{{Name: "customer*"}}
			r.Scope.Requires = []string{dataaccess.ObjectsExact}
		},
		func(r *dataaccess.AccessRequest) { r.Scope.Requires = []string{"future"} },
		func(r *dataaccess.AccessRequest) { r.Scope.Connection = "../escaped" },
		func(r *dataaccess.AccessRequest) { r.PriorGrant = "../escaped" },
		func(r *dataaccess.AccessRequest) { r.ExpiresAt = f.at },
		func(r *dataaccess.AccessRequest) { r.ExpiresAt = f.at.Add(61 * time.Second) },
	} {
		command := f.requestCommand()
		edit(&command.Request)
		if _, err := f.service.RequestAccess(context.Background(), f.sam, command); err == nil {
			t.Fatal("invalid request accepted")
		}
	}
	list, err := f.service.ListAccessRequests(context.Background(), f.sam, f.scope)
	if err != nil || len(list.Grants) != 0 {
		t.Fatalf("invalid request persisted: %+v %v", list, err)
	}
}

func TestAccessControlLineagePrivacyCurrentMembershipAndFingerprint(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	first := f.request(t, "")
	command := f.requestCommand()
	command.Request.PriorGrant = first.Grant.ID
	if _, err := f.service.RequestAccess(context.Background(), f.sam, command); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatalf("nonterminal lineage accepted: %v", err)
	}
	f.decide(t, f.owner, first, dataaccess.Refused)
	other := f.sam
	other.Subject = f.owner.Subject
	if _, err := f.service.RequestAccess(context.Background(), other, command); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatalf("other subject lineage accepted: %v", err)
	}
	ownerRequest, err := f.service.RequestAccess(context.Background(), f.owner, f.requestCommand())
	if err != nil {
		t.Fatal(err)
	}
	list, err := f.service.ListAccessRequests(context.Background(), f.sam, f.scope)
	if err != nil || len(list.Grants) != 1 || list.Grants[0].Grant.Subject != f.sam.Subject {
		t.Fatalf("list privacy: %+v %v", list, err)
	}
	list, err = f.service.ListAccessRequests(context.Background(), f.owner, f.scope)
	if err != nil || len(list.Grants) != 2 {
		t.Fatalf("approver list: %+v %v", list, err)
	}
	if _, err = f.service.DecideAccess(context.Background(), f.owner, AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: ownerRequest.Grant.ID, ExpectedRevision: 1}, dataaccess.Approved); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatalf("self approval enabled by owner: %v", err)
	}
	if err = f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		keyRecord, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef(f.scope.SpaceID, "sam-contact"))
		value := new(projectContactFixture)
		r := record.NewRecordWithData(keyRecord.Key(), value)
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		value.Active = false
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.service.ResolveAccess(context.Background(), f.sam, f.scope); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatalf("stale membership admitted: %v", err)
	}
	f.connections.fingerprint.EngineIdentity = "replaced-source"
	if _, err = f.service.ReadAccessProtection(context.Background(), f.owner, f.scope); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatalf("changed source admitted: %v", err)
	}
}

func TestAccessControlDecisionCASNarrowingWithdrawalAndLiveCaps(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	ctx := context.Background()
	first := f.request(t, "")
	withdrawn := f.decide(t, f.sam, first, dataaccess.Revoked)
	if withdrawn.Grant.State != dataaccess.Withdrawn || !withdrawn.CanRequestAgain {
		t.Fatalf("withdrawal: %+v", withdrawn)
	}
	first = f.request(t, first.Grant.ID)
	decision := AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: first.Grant.ID, ExpectedRevision: 1}
	for _, edit := range []func(*AccessDecisionCommand){
		func(c *AccessDecisionCommand) { c.GrantID = "../x" },
		func(c *AccessDecisionCommand) { c.ExpectedRevision = 0 },
		func(c *AccessDecisionCommand) { c.Note = "\n" },
		func(c *AccessDecisionCommand) { at := f.at; c.ExpiresAt = &at },
		func(c *AccessDecisionCommand) { at := f.at.Add(time.Hour); c.ExpiresAt = &at },
	} {
		command := decision
		edit(&command)
		if _, err := f.service.DecideAccess(ctx, f.owner, command, dataaccess.Approved); !errors.Is(err, ErrAccessControlInvalid) {
			t.Fatalf("invalid decision: %v", err)
		}
	}
	stale := decision
	stale.ExpectedRevision = 2
	if _, err := f.service.DecideAccess(ctx, f.owner, stale, dataaccess.Approved); !errors.Is(err, ErrAccessControlConflict) {
		t.Fatalf("CAS did not fence: %v", err)
	}
	expiry := f.at.Add(20 * time.Second)
	decision.ExpiresAt = &expiry
	approved, err := f.service.DecideAccess(ctx, f.owner, decision, dataaccess.Approved)
	if err != nil || !approved.Grant.ExpiresAt.Equal(expiry) || !approved.Grant.Decision.Narrowed {
		t.Fatalf("narrowing: %+v %v", approved, err)
	}
	if _, err = f.service.DecideAccess(ctx, f.owner, decision, dataaccess.Approved); !errors.Is(err, ErrAccessControlConflict) {
		t.Fatalf("replay changed decision: %v", err)
	}
	f.changePolicy(t, func(p *models4datatug.AccessProtection) {
		p.Protection.MaxDuration[string(dataaccess.DataRead)] = 10
		p.Delegations[0].MaxReadSeconds = 10
	})
	f.at = f.at.Add(11 * time.Second)
	list, err := f.service.ListAccessRequests(ctx, f.sam, f.scope)
	if err != nil || list.Grants[1].EffectiveState != dataaccess.Expired || !list.Grants[1].CanRequestAgain {
		t.Fatalf("narrowed effective lifetime: %+v %v", list, err)
	}
	command := f.requestCommand()
	command.Request.PriorGrant, command.Request.ExpiresAt = first.Grant.ID, f.at.Add(5*time.Second)
	if _, err = f.service.RequestAccess(ctx, f.sam, command); err != nil {
		t.Fatalf("expired narrowed grant cannot be re-requested: %v", err)
	}
	resolution, err := f.service.ResolveAccess(ctx, f.sam, f.scope)
	if err != nil || len(resolution.Grants) != 0 {
		t.Fatalf("current TTL cap ignored: %+v %v", resolution, err)
	}
}

func TestAccessControlMalformedPrivateStateFailsClosed(t *testing.T) {
	for _, edit := range []func(*models4datatug.AccessProtection){
		func(p *models4datatug.AccessProtection) { p.ProjectID = "other" },
		func(p *models4datatug.AccessProtection) { p.Protection.Revision = 0 },
		func(p *models4datatug.AccessProtection) { p.Protection.ReadOnly = false },
		func(p *models4datatug.AccessProtection) { p.Protection.AgentRead = "future" },
		func(p *models4datatug.AccessProtection) { p.Protection.ReadPosture = "future" },
		func(p *models4datatug.AccessProtection) { p.Delegations[0].Permissions = nil },
	} {
		f := newAccessUnitFixture(t)
		f.protect(t, 0)
		f.changePolicy(t, edit)
		if _, err := f.service.ResolveAccess(context.Background(), f.sam, f.scope); !errors.Is(err, ErrAccessControlDenied) {
			t.Fatalf("bad private protection: %v", err)
		}
	}
	for _, edit := range []func(*models4datatug.AccessGrant){
		func(g *models4datatug.AccessGrant) { g.Grant.ID = "wrong" },
		func(g *models4datatug.AccessGrant) { g.SubjectID = "wrong" },
		func(g *models4datatug.AccessGrant) { g.Grant.RequestedBy = dataaccess.Subject{} },
		func(g *models4datatug.AccessGrant) { g.Grant.Permissions = nil },
		func(g *models4datatug.AccessGrant) { g.CreatedAt = time.Time{} },
		func(g *models4datatug.AccessGrant) { g.Grant.State = dataaccess.Approved },
		func(g *models4datatug.AccessGrant) { g.Fingerprint.EngineIdentity = "changed" },
	} {
		f := newAccessUnitFixture(t)
		f.protect(t, 0)
		g := f.request(t, "")
		f.changeGrant(t, g.Grant.ID, edit)
		if result, err := f.service.ResolveAccess(context.Background(), f.sam, f.scope); err != nil && !errors.Is(err, ErrAccessControlDenied) || len(result.Grants) != 0 {
			t.Fatalf("bad private grant: %+v %v", result, err)
		}
	}
}

type accessAfterIOConnections struct {
	*accessUnitConnections
	after func()
}

func (p accessAfterIOConnections) ResolveAccessConnection(ctx context.Context, tx dal.ReadTransaction, project models4datatug.SharedProjectRef, id string) (dataaccess.ConnectionRef, error) {
	result, err := p.accessUnitConnections.ResolveAccessConnection(ctx, tx, project, id)
	p.after()
	return result, err
}

func TestAccessControlRechecksActorAfterSlowBindingAndFreezesCallerAliases(t *testing.T) {
	f := newAccessUnitFixture(t)
	command := f.protectionCommand()
	f.service.options.Connections = accessAfterIOConnections{f.connections, func() {
		command.Delegations[0].MaxReadSeconds = 1
		f.owner.Decision.BindingID = ""
	}}
	view, err := f.service.SetAccessProtection(context.Background(), f.owner, command)
	if err != nil || view.Delegations[0].MaxReadSeconds != 60 {
		t.Fatalf("caller alias changed private policy: %+v %v", view, err)
	}
	f = newAccessUnitFixture(t)
	f.service.options.Connections = accessAfterIOConnections{f.connections, func() { f.at = f.owner.Decision.ValidUntil }}
	if _, err = f.service.SetAccessProtection(context.Background(), f.owner, f.protectionCommand()); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatalf("expired during binding: %v", err)
	}
	r, _ := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, models4datatug.AccessProtectionID(f.scope.ProjectID, f.scope.ConnectionID))
	if err = f.db.Get(context.Background(), r); !record.IsNotFound(err) {
		t.Fatalf("expired proof persisted policy: %v", err)
	}
	f = newAccessUnitFixture(t)
	f.protect(t, 0)
	f.service.options.Connections = accessAfterIOConnections{f.connections, func() { f.at = f.sam.ValidUntil }}
	if _, err = f.service.ResolveAccess(context.Background(), f.sam, f.scope); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatalf("expired credential result returned: %v", err)
	}
}
