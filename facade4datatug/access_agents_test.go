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
	"github.com/stretchr/testify/require"
)

// Perimeter AI-agent access part 1 (AC:agent-asks-its-user, S-40, S-42,
// AC:agent-capped-by-user table part). The fixture's owner ("actor") holds
// approval authority through the owner role; sam is a viewer with no
// authority. The connection reads nothing by posture (ReadNone).

// web gives a person an interactive web sign-in, as decisions require.
func (f *accessUnitFixture) web(person AccessActor) AccessActor {
	person.CredentialFamily, person.ClientID = AccessCredentialFirebase, ""
	person.Decision = &AccessDecisionProof{AuthTime: f.at, ValidUntil: f.at.Add(5 * time.Minute), BindingID: "predelegation-pin", BindingRevision: 1}
	return person
}

func (f *accessUnitFixture) connectionScope() dataaccess.GrantScope {
	return dataaccess.GrantScope{Connection: models4datatug.AccessProtectionID(f.scope.ProjectID, f.scope.ConnectionID), Requires: []string{}}
}

func (f *accessUnitFixture) agentRequest(t *testing.T, actor AccessActor) AccessGrantView {
	t.Helper()
	view, err := f.service.RequestAgentAccess(context.Background(), actor, AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope,
		Request: dataaccess.AccessRequest{Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: f.connectionScope(), Reason: "Agent investigates the incident", ExpiresAt: f.at.Add(30 * time.Second)}})
	require.NoError(t, err)
	return view
}

func (f *accessUnitFixture) register(t *testing.T, actor AccessActor, name string) AccessActor {
	t.Helper()
	view, err := f.service.RegisterAccessAgent(context.Background(), f.web(actor), AccessAgentCommand{AccessProjectScope: f.scope.AccessProjectScope, Name: name})
	require.NoError(t, err)
	require.Equal(t, dataaccess.Agent, view.Subject.Kind)
	require.Equal(t, models4datatug.AccessAgentActive, view.State)
	actor.AgentID = view.ID
	return actor
}

func (f *accessUnitFixture) decideCommand(grant AccessGrantView) AccessDecisionCommand {
	return AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: grant.Grant.ID, ExpectedRevision: grant.Grant.Revision, Note: "own agent decision"}
}

// agentRead runs the agent's fresh resolution through Core, as a host does.
func (f *accessUnitFixture) agentRead(t *testing.T, agent AccessActor) string {
	t.Helper()
	resolution, snapshot, _, err := f.service.ResolveAgentAccessWithExactSnapshot(context.Background(), agent, f.scope)
	require.NoError(t, err)
	require.Equal(t, dataaccess.Agent, resolution.Subject.Kind)
	require.NotNil(t, resolution.AgentUser)
	require.Equal(t, agent.Subject, resolution.AgentUser.Subject)
	got, err := dataaccess.InspectTableRead(context.Background(), resolution, snapshot, dataaccess.ObjectRef{Namespace: "main", Name: "customers"})
	require.NoError(t, err)
	if got.Admitted {
		return "allowed"
	}
	return got.Code
}

func (f *accessUnitFixture) grantEvent(t *testing.T, action, grantID string) models4datatug.AccessEvent {
	t.Helper()
	for _, e := range f.events(t, action) {
		if e.GrantID == grantID {
			return e
		}
	}
	t.Fatalf("no %s event for %s", action, grantID)
	return models4datatug.AccessEvent{}
}

func (f *accessUnitFixture) events(t *testing.T, action string) []models4datatug.AccessEvent {
	t.Helper()
	var out []models4datatug.AccessEvent
	require.NoError(t, f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		reader, err := tx.ExecuteQueryToRecordsReader(ctx, dal.From(activationEventCollection(f.scope.SpaceID)).NewQuery().SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey("accessEvents", reflect.String, new(models4datatug.AccessEvent))
		}))
		if err != nil {
			return err
		}
		defer func() { _ = reader.Close() }()
		rows, err := dal.ReadAllToRecords(ctx, reader)
		for _, row := range rows {
			if e := row.Data().(*models4datatug.AccessEvent); e.Action == action {
				out = append(out, *e)
			}
		}
		return err
	}))
	return out
}

// The done-definition journey on an agent's own account: refused, asks its
// user, the user forwards (no authority, no access), an approver approves, the
// agent is still capped until its user can read, reads, and loses access the
// moment its user does.
func TestAgentOwnAccountAsksItsUserAndIsCappedByThem(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.protect(t, 0)
	agent := f.register(t, f.sam, "investigator")
	require.Equal(t, "READ_DENIED", f.agentRead(t, agent))

	requested := f.agentRequest(t, agent)
	g := requested.Grant
	require.Equal(t, dataaccess.Agent, g.Subject.Kind)
	require.Equal(t, agent.AgentID, g.Subject.ID)
	require.Equal(t, g.Subject, g.RequestedBy)
	require.Equal(t, f.sam.Subject, *g.AgentUser)
	require.True(t, requested.ForOwnAgent)
	filed := f.events(t, "access.requested")
	require.Len(t, filed, 1)
	require.Equal(t, g.Subject, filed[0].Actor)
	require.Equal(t, f.sam.Subject, *filed[0].AgentUser)

	// Approvers see nothing until forwarded (D25).
	listed, err := f.service.ListAccessRequests(ctx, f.owner, f.scope)
	require.NoError(t, err)
	require.Empty(t, listed.Grants)
	_, err = f.service.DecideAccess(ctx, f.owner, f.decideCommand(requested), dataaccess.Approved)
	require.ErrorIs(t, err, ErrAccessControlDenied)

	// Sam's inbox: no authority and no access, so no approve action.
	sam := f.web(f.sam)
	inbox, err := f.service.ListAgentRequests(ctx, sam, f.scope)
	require.NoError(t, err)
	require.Len(t, inbox.Grants, 1)
	require.False(t, inbox.Grants[0].CanApprove)
	require.True(t, inbox.Grants[0].CanRefuse)
	require.True(t, inbox.Grants[0].CanForward)
	require.True(t, inbox.Grants[0].AgentUserLacksAccess)
	_, err = f.service.DecideAccess(ctx, sam, f.decideCommand(requested), dataaccess.Approved)
	require.ErrorIs(t, err, ErrAccessControlDenied)

	forwarded, err := f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: g.ID, ExpectedRevision: g.Revision, Note: "please review"})
	require.NoError(t, err)
	require.Equal(t, f.sam.Subject, forwarded.Grant.Forwarded.By)
	require.Len(t, f.events(t, "access.forwarded"), 1)
	_, err = f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: g.ID, ExpectedRevision: forwarded.Grant.Revision})
	require.ErrorIs(t, err, ErrAccessControlConflict)

	listed, err = f.service.ListAccessRequests(ctx, f.owner, f.scope)
	require.NoError(t, err)
	require.Len(t, listed.Grants, 1)
	require.True(t, listed.Grants[0].CanApprove)
	approved := f.decide(t, f.owner, forwarded, dataaccess.Approved)
	require.Equal(t, dataaccess.Approved, approved.Grant.State)
	require.False(t, approved.Grant.Decision.ForOwnAgent)

	// The agent's own approval admits nothing beyond its user (D27).
	require.Equal(t, "AGENT_USER_LACKS_ACCESS", f.agentRead(t, agent))
	own := f.request(t, "")
	ownApproved := f.decide(t, f.owner, own, dataaccess.Approved)
	require.Equal(t, "allowed", f.agentRead(t, agent))
	// Sam's own perimeter is unchanged by his agent's approval.
	resolution, err := f.service.ResolveAccess(ctx, f.sam, f.scope)
	require.NoError(t, err)
	require.Len(t, resolution.Grants, 1)
	require.Equal(t, ownApproved.Grant.ID, resolution.Grants[0].ID)

	// The user loses access: the agent loses it at its next authorization.
	f.decide(t, f.owner, ownApproved, dataaccess.Revoked)
	require.Equal(t, "AGENT_USER_LACKS_ACCESS", f.agentRead(t, agent))

	// Disabling the agent stops it entirely.
	agents, err := f.service.ListAccessAgents(ctx, f.sam, f.scope.AccessProjectScope)
	require.NoError(t, err)
	require.Len(t, agents.Agents, 1)
	disabled, err := f.service.DisableAccessAgent(ctx, f.sam, AccessAgentStateCommand{AccessProjectScope: f.scope.AccessProjectScope, AgentID: agent.AgentID, ExpectedRevision: 1})
	require.NoError(t, err)
	require.Equal(t, models4datatug.AccessAgentDisabled, disabled.State)
	_, _, _, err = f.service.ResolveAgentAccessWithExactSnapshot(ctx, agent, f.scope)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	require.Len(t, f.events(t, "agent.registered"), 1)
	require.Len(t, f.events(t, "agent.disabled"), 1)
}

// Lee's path (D27, D28 FQ-1): a user with approval authority but no access
// approves at once; the approval is dormant, the agent reads nothing until the
// user can, then the approval takes effect once with one audit event.
func TestOwnAgentApprovalByAuthorityIsDormantThenEffectiveOnce(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.selfApprovedGrant(t) // the owner may self-approve; revoke it below
	owner := f.web(f.owner)
	agent := f.register(t, f.owner, "lee-agent")
	requested := f.agentRequest(t, agent)

	// The owner holds a self-approved grant from the helper: revoke it so the
	// owner has authority but no access.
	mine, err := f.service.ResolveAccess(ctx, f.owner, f.scope)
	require.NoError(t, err)
	for _, g := range mine.Grants {
		f.decide(t, f.owner, AccessGrantView{Grant: g}, dataaccess.Revoked)
	}
	approved, err := f.service.DecideAccess(ctx, owner, f.decideCommand(requested), dataaccess.Approved)
	require.NoError(t, err)
	d := approved.Grant.Decision
	require.True(t, d.ForOwnAgent)
	require.True(t, d.Dormant)
	require.Equal(t, f.owner.Subject, d.By)
	last := f.grantEvent(t, "access.approved", requested.Grant.ID)
	require.True(t, last.ForOwnAgent)
	require.True(t, last.Dormant)

	require.Equal(t, "AGENT_USER_LACKS_ACCESS", f.agentRead(t, agent))
	require.Empty(t, f.events(t, "access.agent_grant.effective"))

	// The user gains access: the agent's next read takes effect, once.
	again, err := f.service.RequestAccess(ctx, f.owner, f.requestCommand())
	require.NoError(t, err)
	f.decide(t, f.owner, again, dataaccess.Approved)
	require.Equal(t, "allowed", f.agentRead(t, agent))
	require.Equal(t, "allowed", f.agentRead(t, agent))
	effective := f.events(t, "access.agent_grant.effective")
	require.Len(t, effective, 1)
	require.Equal(t, requested.Grant.Subject, effective[0].Actor)
	require.Equal(t, f.owner.Subject, *effective[0].AgentUser)
	require.Contains(t, effective[0].IdempotencyKey, requested.Grant.ID+"@")

	// A concurrent first read that saw the dormant grant writes nothing more.
	require.NoError(t, f.service.markAgentGrantEffective(ctx, f.owner, f.scope, approved.Grant))
	require.Len(t, f.events(t, "access.agent_grant.effective"), 1)
}

// Access path (D27): a user without authority who can read approves their own
// agent at once, for at most the connection's default maximum (D28 FQ-5).
func TestOwnAgentApprovalByAccessAndDecline(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.protect(t, 0)
	own := f.request(t, "")
	f.decide(t, f.owner, own, dataaccess.Approved)
	sam := f.web(f.sam)
	agent := f.register(t, f.sam, "helper")
	requested := f.agentRequest(t, agent)
	inbox, err := f.service.ListAgentRequests(ctx, sam, f.scope)
	require.NoError(t, err)
	require.True(t, inbox.Grants[0].CanApprove)
	require.False(t, inbox.Grants[0].AgentUserLacksAccess)
	approved, err := f.service.DecideAccess(ctx, sam, f.decideCommand(requested), dataaccess.Approved)
	require.NoError(t, err)
	require.True(t, approved.Grant.Decision.ForOwnAgent)
	require.False(t, approved.Grant.Decision.Dormant)
	require.False(t, approved.Grant.ExpiresAt.After(f.at.Add(60*time.Second)))
	require.Equal(t, "allowed", f.agentRead(t, agent))

	// Decline: access.refused flagged byAgentUser.
	second := f.agentRequest(t, agent)
	refused, err := f.service.DecideAccess(ctx, sam, f.decideCommand(second), dataaccess.Refused)
	require.NoError(t, err)
	require.True(t, refused.Grant.Decision.ByAgentUser)
	require.True(t, f.grantEvent(t, "access.refused", second.Grant.ID).ByAgentUser)

	// The user revokes their agent's approval; then a pending one is withdrawn.
	revoked, err := f.service.DecideAccess(ctx, f.sam, f.decideCommand(approved), dataaccess.Revoked)
	require.NoError(t, err)
	require.Equal(t, dataaccess.Revoked, revoked.Grant.State)
	third := f.agentRequest(t, agent)
	withdrawn, err := f.service.DecideAccess(ctx, f.sam, f.decideCommand(third), dataaccess.Revoked)
	require.NoError(t, err)
	require.Equal(t, dataaccess.Withdrawn, withdrawn.Grant.State)
	_, err = f.service.DecideAccess(ctx, f.sam, f.decideCommand(withdrawn), dataaccess.Revoked)
	require.ErrorIs(t, err, ErrAccessControlConflict)
	_, err = f.service.DecideAccess(ctx, sam, f.decideCommand(refused), dataaccess.Approved)
	require.ErrorIs(t, err, ErrAccessControlConflict)
}

// Kim's path (D28 FQ-3): on production with self-approval off the user cannot
// decide for their own agent; forwarding still works.
func TestOwnAgentApprovalRefusedOnProductionWithSelfApprovalOff(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.protect(t, 0)
	f.changePolicy(t, func(p *models4datatug.AccessProtection) { p.Protection.Environment = "production" })
	f.decide(t, f.owner, f.request(t, ""), dataaccess.Approved)
	sam := f.web(f.sam)
	agent := f.register(t, f.sam, "kim-agent")
	requested := f.agentRequest(t, agent)
	inbox, err := f.service.ListAgentRequests(ctx, sam, f.scope)
	require.NoError(t, err)
	require.False(t, inbox.Grants[0].CanApprove)
	_, err = f.service.DecideAccess(ctx, sam, f.decideCommand(requested), dataaccess.Approved)
	var denial *dataaccess.Denial
	require.ErrorAs(t, err, &denial)
	require.Equal(t, "OWN_AGENT_SELF_APPROVAL_OFF", denial.Code)
	forwarded, err := f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: requested.Grant.ID, ExpectedRevision: requested.Grant.Revision})
	require.NoError(t, err)
	f.decide(t, f.owner, forwarded, dataaccess.Approved)
	require.Equal(t, "allowed", f.agentRead(t, agent))
}

// An agent acting for a person shares the person's ID with kind agent; the
// person's own requests and resolution never see it.
func TestAgentActingForPersonIsSeparateFromThem(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.protect(t, 0)
	requested := f.agentRequest(t, f.sam)
	require.Equal(t, dataaccess.Subject{Realm: f.sam.Subject.Realm, Kind: dataaccess.Agent, ID: f.sam.Subject.ID}, requested.Grant.Subject)
	listed, err := f.service.ListAccessRequests(ctx, f.sam, f.scope)
	require.NoError(t, err)
	require.Empty(t, listed.Grants)
	resolution, err := f.service.ResolveAccess(ctx, f.sam, f.scope)
	require.NoError(t, err)
	require.Empty(t, resolution.Grants)
	forwarded, err := f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: requested.Grant.ID, ExpectedRevision: 1})
	require.NoError(t, err)
	f.decide(t, f.owner, forwarded, dataaccess.Approved)
	require.Equal(t, "AGENT_USER_LACKS_ACCESS", f.agentRead(t, f.sam))
	resolution, err = f.service.ResolveAccess(ctx, f.sam, f.scope)
	require.NoError(t, err)
	require.Empty(t, resolution.Grants, "an agent grant never reaches its person")
}

func TestAgentRegistryAndBindingRefusals(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.protect(t, 0)
	scope := f.scope.AccessProjectScope
	_, err := f.service.RegisterAccessAgent(ctx, f.web(f.sam), AccessAgentCommand{AccessProjectScope: scope, Name: " bad"})
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	withID := f.sam
	withID.AgentID = "x"
	_, err = f.service.RegisterAccessAgent(ctx, withID, AccessAgentCommand{AccessProjectScope: scope, Name: "ok"})
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	_, err = f.service.RequestAccess(ctx, withID, f.requestCommand())
	require.ErrorIs(t, err, ErrAccessControlInvalid)

	agent := f.register(t, f.sam, "mine")
	// Another person cannot bind sam's agent.
	stolen := f.owner
	stolen.AgentID = agent.AgentID
	_, _, _, err = f.service.ResolveAgentAccessWithExactSnapshot(ctx, stolen, f.scope)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	_, err = f.service.RequestAgentAccess(ctx, stolen, AccessRequestCommand{AccessProjectScope: scope, Request: f.requestCommand().Request})
	require.ErrorIs(t, err, ErrAccessControlDenied)
	_, err = f.service.DisableAccessAgent(ctx, f.owner, AccessAgentStateCommand{AccessProjectScope: scope, AgentID: agent.AgentID, ExpectedRevision: 1})
	require.ErrorIs(t, err, ErrAccessControlDenied)
	unknown := f.sam
	unknown.AgentID = "no-such-agent"
	_, _, _, err = f.service.ResolveAgentAccessWithExactSnapshot(ctx, unknown, f.scope)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	bad := f.sam
	bad.AgentID = "bad id"
	_, _, _, err = f.service.ResolveAgentAccessWithExactSnapshot(ctx, bad, f.scope)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	_, err = f.service.DisableAccessAgent(ctx, f.sam, AccessAgentStateCommand{AccessProjectScope: scope, AgentID: agent.AgentID})
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	_, err = f.service.DisableAccessAgent(ctx, f.sam, AccessAgentStateCommand{AccessProjectScope: scope, AgentID: agent.AgentID, ExpectedRevision: 9})
	require.ErrorIs(t, err, ErrAccessControlConflict)

	// Only the agent's user forwards, with a valid command.
	requested := f.agentRequest(t, agent)
	forward := AccessForwardCommand{AccessProjectScope: scope, GrantID: requested.Grant.ID, ExpectedRevision: 1}
	_, err = f.service.ForwardAccess(ctx, f.owner, forward)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	_, err = f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: scope, GrantID: requested.Grant.ID})
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	_, err = f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: scope, GrantID: requested.Grant.ID, ExpectedRevision: 1, Note: " x"})
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	human := f.request(t, "")
	_, err = f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: scope, GrantID: human.Grant.ID, ExpectedRevision: 1})
	require.ErrorIs(t, err, ErrAccessControlDenied)
	// An agent cannot be bound in another project.
	other := f.sam
	other.AgentID = agent.AgentID
	_, err = f.service.ListAgentRequests(ctx, other, AccessConnectionScope{AccessProjectScope: AccessProjectScope{SpaceID: scope.SpaceID, ProjectID: "missing"}, ConnectionID: "catalog"})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrAccessControlDenied) || errors.Is(err, ErrAccessControlUnavailable))
}

// Every agent operation fails closed on any storage fault, publishing nothing.
func TestAgentOperationsFailClosedOnStorageFaults(t *testing.T) {
	operations := []string{"register", "list-agents", "disable", "agent-request", "inbox", "forward", "own-approve", "own-refuse", "own-revoke", "resolve", "wake"}
	for _, operation := range operations {
		t.Run(operation, func(t *testing.T) {
			for failAt := 1; failAt <= 40; failAt++ {
				f := newAccessUnitFixture(t)
				ctx := context.Background()
				f.protect(t, 0)
				f.decide(t, f.owner, f.request(t, ""), dataaccess.Approved)
				agent := f.register(t, f.sam, "helper")
				requested := f.agentRequest(t, agent)
				sam := f.web(f.sam)
				var dormant dataaccess.Grant
				if operation == "wake" {
					ownerAgent := f.register(t, f.owner, "owner-agent")
					pending := f.agentRequest(t, ownerAgent)
					approved, err := f.service.DecideAccess(ctx, f.web(f.owner), f.decideCommand(pending), dataaccess.Approved)
					require.NoError(t, err)
					dormant = approved.Grant
					require.True(t, dormant.Decision.Dormant)
					f.service.options.AllowSelfApproval = true
					f.changePolicy(t, func(p *models4datatug.AccessProtection) {
						p.AllowSelfApproval = true
						p.Delegations[0].AllowSelfApproval = true
					})
					again, err := f.service.RequestAccess(ctx, f.owner, f.requestCommand())
					require.NoError(t, err)
					f.decide(t, f.owner, again, dataaccess.Approved)
					agent = ownerAgent
				}
				fault := &cloudFaultDB{DB: f.db, failAt: failAt, err: errors.New("storage fault")}
				f.service.options.Project.db = fault
				var err error
				switch operation {
				case "register":
					_, err = f.service.RegisterAccessAgent(ctx, f.web(f.sam), AccessAgentCommand{AccessProjectScope: f.scope.AccessProjectScope, Name: "second"})
				case "list-agents":
					_, err = f.service.ListAccessAgents(ctx, f.sam, f.scope.AccessProjectScope)
				case "disable":
					_, err = f.service.DisableAccessAgent(ctx, f.sam, AccessAgentStateCommand{AccessProjectScope: f.scope.AccessProjectScope, AgentID: agent.AgentID, ExpectedRevision: 1})
				case "agent-request":
					_, err = f.service.RequestAgentAccess(ctx, agent, AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope, Request: f.requestCommand().Request})
				case "inbox":
					_, err = f.service.ListAgentRequests(ctx, sam, f.scope)
				case "forward":
					_, err = f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: requested.Grant.ID, ExpectedRevision: 1})
				case "own-approve":
					_, err = f.service.DecideAccess(ctx, sam, f.decideCommand(requested), dataaccess.Approved)
				case "own-refuse":
					_, err = f.service.DecideAccess(ctx, sam, f.decideCommand(requested), dataaccess.Refused)
				case "own-revoke":
					_, err = f.service.DecideAccess(ctx, f.sam, f.decideCommand(requested), dataaccess.Revoked)
				case "resolve":
					_, _, _, err = f.service.ResolveAgentAccessWithExactSnapshot(ctx, agent, f.scope)
				case "wake":
					_, _, _, err = f.service.ResolveAgentAccessWithExactSnapshot(ctx, agent, f.scope)
				}
				if fault.seen < failAt {
					require.NoError(t, err, "unfaulted %s", operation)
					if operation == "wake" {
						require.NotNil(t, dormant.Decision)
					}
					return
				}
				require.Error(t, err, "%s ignored fault %d", operation, failAt)
			}
			t.Fatal("fault sweep did not terminate")
		})
	}
}

func TestAgentOperationsRefuseIDFaultsAndBadScopes(t *testing.T) {
	ctx := context.Background()
	for at := 1; at <= 2; at++ {
		f := newAccessUnitFixture(t)
		f.protect(t, 0)
		f.service.options.IDs = &accessFaultIDs{at: at}
		_, err := f.service.RegisterAccessAgent(ctx, f.web(f.sam), AccessAgentCommand{AccessProjectScope: f.scope.AccessProjectScope, Name: "x"})
		require.ErrorIs(t, err, ErrAccessControlUnavailable)
	}
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	agent := f.register(t, f.sam, "helper")
	requested := f.agentRequest(t, agent)
	f.service.options.IDs = &accessFaultIDs{at: 1}
	_, err := f.service.DisableAccessAgent(ctx, f.sam, AccessAgentStateCommand{AccessProjectScope: f.scope.AccessProjectScope, AgentID: agent.AgentID, ExpectedRevision: 1})
	require.ErrorIs(t, err, ErrAccessControlUnavailable)
	f.service.options.IDs = &accessFaultIDs{at: 1}
	_, err = f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: requested.Grant.ID, ExpectedRevision: 1})
	require.ErrorIs(t, err, ErrAccessControlUnavailable)
	// Review M1: a product (CLI or agent) credential never registers or forwards.
	f.service.options.IDs = fakeIDGenerator{next: "agent-id"}
	_, err = f.service.RegisterAccessAgent(ctx, f.sam, AccessAgentCommand{AccessProjectScope: f.scope.AccessProjectScope, Name: "x"})
	require.ErrorIs(t, err, ErrAccessControlDenied)
	_, err = f.service.ForwardAccess(ctx, f.sam, AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: requested.Grant.ID, ExpectedRevision: 1})
	require.ErrorIs(t, err, ErrAccessControlDenied)

	bad := AccessProjectScope{SpaceID: "../x", ProjectID: "p"}
	badConnection := AccessConnectionScope{AccessProjectScope: bad, ConnectionID: "c"}
	_, err = f.service.RegisterAccessAgent(ctx, f.web(f.sam), AccessAgentCommand{AccessProjectScope: bad, Name: "x"})
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	_, err = f.service.ListAccessAgents(ctx, f.sam, bad)
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	_, err = f.service.DisableAccessAgent(ctx, f.sam, AccessAgentStateCommand{AccessProjectScope: bad, AgentID: "a", ExpectedRevision: 1})
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	_, err = f.service.ListAgentRequests(ctx, f.sam, badConnection)
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	_, err = f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: bad, GrantID: "g", ExpectedRevision: 1})
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	_, _, _, err = f.service.ResolveAgentAccessWithExactSnapshot(ctx, agent, badConnection)
	require.ErrorIs(t, err, ErrAccessControlInvalid)
}

// agentTxFaultDB faults only inside its target transaction (1-based, counting both
// kinds), so a sweep reaches the later transactions of a multi-step operation.
type agentTxFaultDB struct {
	dal.DB
	target, n int
	inner     *cloudFaultDB
}

func (d *agentTxFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, options ...dal.TransactionOption) error {
	if d.n++; d.n == d.target {
		return d.inner.RunReadwriteTransaction(ctx, f, options...)
	}
	return d.DB.RunReadwriteTransaction(ctx, f, options...)
}

func (d *agentTxFaultDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, options ...dal.TransactionOption) error {
	if d.n++; d.n == d.target {
		return d.inner.RunReadonlyTransaction(ctx, f, options...)
	}
	return d.DB.RunReadonlyTransaction(ctx, f, options...)
}

// dormantOwnerAgent returns the owner's agent holding a dormant own-agent
// approval that the owner can now back, so its next resolve wakes it.
func dormantOwnerAgent(t *testing.T, f *accessUnitFixture) (AccessActor, dataaccess.Grant) {
	t.Helper()
	ctx := context.Background()
	f.protect(t, 0)
	agent := f.register(t, f.owner, "owner-agent")
	pending := f.agentRequest(t, agent)
	approved, err := f.service.DecideAccess(ctx, f.web(f.owner), f.decideCommand(pending), dataaccess.Approved)
	require.NoError(t, err)
	require.True(t, approved.Grant.Decision.Dormant)
	f.service.options.AllowSelfApproval = true
	f.changePolicy(t, func(p *models4datatug.AccessProtection) {
		p.AllowSelfApproval = true
		p.Delegations[0].AllowSelfApproval = true
	})
	again, err := f.service.RequestAccess(ctx, f.owner, f.requestCommand())
	require.NoError(t, err)
	f.decide(t, f.owner, again, dataaccess.Approved)
	return agent, approved.Grant
}

func TestAgentWakeFaultsInEveryTransactionFailClosed(t *testing.T) {
	for target := 1; target <= 3; target++ {
		for failAt := 1; failAt <= 20; failAt++ {
			f := newAccessUnitFixture(t)
			agent, _ := dormantOwnerAgent(t, f)
			inner := &cloudFaultDB{DB: f.db, failAt: failAt, err: errors.New("storage fault")}
			f.service.options.Project.db = &agentTxFaultDB{DB: f.db, target: target, inner: inner}
			_, _, _, err := f.service.ResolveAgentAccessWithExactSnapshot(context.Background(), agent, f.scope)
			if inner.seen < failAt {
				require.NoError(t, err)
				break
			}
			require.Error(t, err, "tx %d fault %d", target, failAt)
		}
	}
	f := newAccessUnitFixture(t)
	agent, seen := dormantOwnerAgent(t, f)
	stale := seen
	stale.Revision = 99
	require.NoError(t, f.service.markAgentGrantEffective(context.Background(), f.owner, f.scope, stale))
	require.Empty(t, f.events(t, "access.agent_grant.effective"), "a grant that moved on does not wake")
	notDormant := seen
	notDormant.Decision = nil
	require.NoError(t, f.service.markAgentGrantEffective(context.Background(), f.owner, f.scope, notDormant))
	require.Equal(t, "allowed", f.agentRead(t, agent))
	require.Len(t, f.events(t, "access.agent_grant.effective"), 1)
}

func TestAgentEdgeBranches(t *testing.T) {
	ctx := context.Background()
	t.Run("own decision window and narrowing", func(t *testing.T) {
		f := newAccessUnitFixture(t)
		f.protect(t, 0)
		f.decide(t, f.owner, f.request(t, ""), dataaccess.Approved)
		agent := f.register(t, f.sam, "helper")
		requested := f.agentRequest(t, agent)
		sam := f.web(f.sam)
		command := f.decideCommand(requested)
		past := f.at
		command.ExpiresAt = &past
		_, err := f.service.DecideAccess(ctx, sam, command, dataaccess.Approved)
		require.ErrorIs(t, err, ErrAccessControlInvalid)
		narrowed := f.at.Add(10 * time.Second)
		command.ExpiresAt = &narrowed
		approved, err := f.service.DecideAccess(ctx, sam, command, dataaccess.Approved)
		require.NoError(t, err)
		require.True(t, approved.Grant.Decision.Narrowed)
		require.Equal(t, narrowed, approved.Grant.ExpiresAt)
		late := f.agentRequest(t, agent)
		f.at = f.at.Add(31 * time.Second)
		_, err = f.service.DecideAccess(ctx, f.web(f.sam), f.decideCommand(late), dataaccess.Approved)
		require.ErrorIs(t, err, ErrAccessControlConflict)
		_, err = f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: late.Grant.ID, ExpectedRevision: 1})
		require.ErrorIs(t, err, ErrAccessControlConflict)
	})
	t.Run("source offline and fingerprint drift", func(t *testing.T) {
		f := newAccessUnitFixture(t)
		f.protect(t, 0)
		agent := f.register(t, f.sam, "helper")
		requested := f.agentRequest(t, agent)
		forwarded, err := f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: requested.Grant.ID, ExpectedRevision: 1})
		require.NoError(t, err)
		f.decide(t, f.owner, forwarded, dataaccess.Approved)
		second := f.agentRequest(t, agent)
		f.connections.err = errors.New("source offline")
		_, err = f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: second.Grant.ID, ExpectedRevision: 1})
		require.ErrorIs(t, err, ErrAccessControlDenied)
		f.connections.err = nil
		for _, id := range []string{requested.Grant.ID, second.Grant.ID} {
			require.NoError(t, f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				r, value := models4datatug.NewAccessGrantRecord(f.scope.SpaceID, id)
				if err := tx.Get(ctx, r); err != nil {
					return err
				}
				value.Fingerprint.EngineIdentity = "other-source"
				return tx.Set(ctx, r)
			}))
		}
		_, err = f.service.ListAgentRequests(ctx, f.web(f.sam), f.scope)
		require.ErrorIs(t, err, ErrAccessControlDenied)
		_, _, _, err = f.service.ResolveAgentAccessWithExactSnapshot(ctx, agent, f.scope)
		require.ErrorIs(t, err, ErrAccessControlDenied)
	})
	t.Run("agent registry is bounded", func(t *testing.T) {
		f := newAccessUnitFixture(t)
		f.protect(t, 0)
		for i := 0; i <= accessAgentLimit; i++ {
			f.register(t, f.sam, "agent")
		}
		_, err := f.service.ListAccessAgents(ctx, f.sam, f.scope.AccessProjectScope)
		require.ErrorIs(t, err, ErrAccessControlUnavailable)
	})
	t.Run("agent read none refuses an exact agent", func(t *testing.T) {
		f := newAccessUnitFixture(t)
		installHostedExact(t, f)
		agent := f.register(t, f.sam, "helper")
		b := dataaccess.ObjectRef{Namespace: "main", Name: "B"}
		scope := dataaccess.GrantScope{Connection: models4datatug.AccessProtectionID(f.scope.ProjectID, f.scope.ConnectionID), Objects: []dataaccess.ObjectRef{b}, Requires: []string{dataaccess.ObjectsExact}}
		request := dataaccess.AccessRequest{Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: scope, Reason: "Agent needs B", ExpiresAt: f.at.Add(30 * time.Second)}
		requested, err := f.service.RequestAgentAccess(ctx, agent, AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope, Request: request})
		require.NoError(t, err)
		forwarded, err := f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: requested.Grant.ID, ExpectedRevision: 1})
		require.NoError(t, err)
		f.decide(t, f.owner, forwarded, dataaccess.Approved)
		resolution, snapshot, _, err := f.service.ResolveAgentAccessWithExactSnapshot(ctx, agent, f.scope)
		require.NoError(t, err)
		got, err := dataaccess.InspectTableRead(ctx, resolution, snapshot, b)
		require.NoError(t, err)
		require.Equal(t, "AGENT_USER_LACKS_ACCESS", got.Code, "sam lacks B: the agent's approval is capped")
		got, err = dataaccess.InspectTableRead(ctx, resolution, snapshot, dataaccess.ObjectRef{Namespace: "main", Name: "A"})
		require.NoError(t, err)
		require.True(t, got.Admitted, "sam's standing A reaches his agent")
		own, err := f.service.RequestAccess(ctx, f.sam, AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope, Request: request})
		require.NoError(t, err)
		f.decide(t, f.owner, own, dataaccess.Approved)
		resolution, snapshot, _, err = f.service.ResolveAgentAccessWithExactSnapshot(ctx, agent, f.scope)
		require.NoError(t, err)
		got, err = dataaccess.InspectTableRead(ctx, resolution, snapshot, b)
		require.NoError(t, err)
		require.True(t, got.Admitted)
		stored := storedHostedExact(t, f)
		stored.Protection.AgentRead = dataaccess.AgentNone
		writeHostedExact(t, f, stored)
		_, _, _, err = f.service.ResolveAgentAccessWithExactSnapshot(ctx, agent, f.scope)
		require.ErrorIs(t, err, ErrAccessControlDenied)
	})
}

// agentQueryFailDB fails reading the agent registry query's rows only.
type agentQueryFailDB struct{ dal.DB }

type agentQueryFailTx struct{ dal.ReadTransaction }

func (d agentQueryFailDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, options ...dal.TransactionOption) error {
	return d.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(ctx, agentQueryFailTx{tx})
	}, options...)
}

func (t agentQueryFailTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if structured, ok := q.(dal.StructuredQuery); ok && structured.From().Base().Name() == "accessAgents" {
		return &accessRows{err: errors.New("reader failed")}, nil
	}
	return t.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

func TestAgentRegistryReadFailureFailsClosed(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	f.register(t, f.sam, "helper")
	f.service.options.Project.db = agentQueryFailDB{f.db}
	_, err := f.service.ListAccessAgents(context.Background(), f.sam, f.scope.AccessProjectScope)
	require.Error(t, err)
}

func TestAccessActorAgentSubject(t *testing.T) {
	person := AccessActor{Subject: dataaccess.Subject{Realm: "r", Kind: dataaccess.User, ID: "sam"}}
	require.Equal(t, dataaccess.Subject{Realm: "r", Kind: dataaccess.Agent, ID: "sam"}, person.AgentSubject())
	person.AgentID = "a1"
	require.Equal(t, dataaccess.Subject{Realm: "r", Kind: dataaccess.Agent, ID: "a1"}, person.AgentSubject())
}

func TestAgentUserGrantsCarryNoHumanContext(t *testing.T) {
	at := time.Now()
	in := []dataaccess.Grant{{ID: "g", Reason: "private reason", CaseRef: &dataaccess.CaseRef{Kind: "incident", ID: "1"}, Decision: &dataaccess.Decision{At: at}, PriorGrant: "p",
		Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: dataaccess.GrantScope{Objects: []dataaccess.ObjectRef{{Name: "t"}}, Requires: []string{dataaccess.ObjectsExact}}, ExpiresAt: at}}
	out := AgentUserGrants(in)
	require.Equal(t, "read authority", out[0].Reason)
	require.Nil(t, out[0].CaseRef)
	require.Nil(t, out[0].Decision)
	require.Empty(t, out[0].PriorGrant)
	require.Equal(t, at, out[0].ExpiresAt)
	out[0].Scope.Objects[0].Name = "changed"
	require.Equal(t, "t", in[0].Scope.Objects[0].Name)
	require.Equal(t, "private reason", in[0].Reason)
}

// Review M2: like a self-approved grant, an own-agent approval goes inert the
// moment the production floor would refuse it, and works again when lifted.
func TestOwnAgentApprovalInertUnderProductionFloor(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.protect(t, 0)
	f.decide(t, f.owner, f.request(t, ""), dataaccess.Approved)
	agent := f.register(t, f.sam, "helper")
	requested := f.agentRequest(t, agent)
	_, err := f.service.DecideAccess(ctx, f.web(f.sam), f.decideCommand(requested), dataaccess.Approved)
	require.NoError(t, err)
	require.Equal(t, "allowed", f.agentRead(t, agent))
	f.changePolicy(t, func(p *models4datatug.AccessProtection) { p.Protection.Environment = "production" })
	require.Equal(t, "READ_DENIED", f.agentRead(t, agent))
	f.changePolicy(t, func(p *models4datatug.AccessProtection) { p.Protection.Environment = "" })
	require.Equal(t, "allowed", f.agentRead(t, agent))
}

// Review M3 and L2: agents cannot crowd the bounded listings, agent grants are
// stored apart from their person's, and approvers cannot end an unforwarded
// request they may not see.
func TestAgentRequestsAreBoundedAndKeyedApart(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.protect(t, 0)
	agent := f.register(t, f.sam, "helper")
	var first AccessGrantView
	for i := 0; i < accessAgentPendingLimit; i++ {
		view := f.agentRequest(t, agent)
		if i == 0 {
			first = view
		}
	}
	_, err := f.service.RequestAgentAccess(ctx, agent, AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope, Request: f.requestCommand().Request})
	require.ErrorIs(t, err, ErrAccessControlConflict)
	r, stored := models4datatug.NewAccessGrantRecord(f.scope.SpaceID, first.Grant.ID)
	require.NoError(t, f.db.Get(ctx, r))
	require.Equal(t, "agent:"+agent.AgentID, stored.SubjectID)
	require.Equal(t, f.sam.Subject.ID, stored.AgentUserID)
	_, err = f.service.DecideAccess(ctx, f.owner, f.decideCommand(first), dataaccess.Revoked)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	listed, err := f.service.ListAccessRequests(ctx, f.owner, f.scope)
	require.NoError(t, err)
	require.Empty(t, listed.Grants)
	// Expired requests no longer count against the limit.
	f.at = f.at.Add(31 * time.Second)
	_, err = f.service.RequestAgentAccess(ctx, agent, AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope, Request: dataaccess.AccessRequest{Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: f.connectionScope(), Reason: "Again", ExpiresAt: f.at.Add(30 * time.Second)}})
	require.NoError(t, err)
}

// The approver of a forwarded and approved agent grant may revoke it; the
// agent's user sees revoke on their agent's open grants.
func TestAgentGrantViewsMatchTheServer(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.protect(t, 0)
	agent := f.register(t, f.sam, "helper")
	requested := f.agentRequest(t, agent)
	forwarded, err := f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: requested.Grant.ID, ExpectedRevision: 1})
	require.NoError(t, err)
	approved := f.decide(t, f.owner, forwarded, dataaccess.Approved)
	require.True(t, approved.CanRevoke)
	revoked := f.decide(t, f.owner, approved, dataaccess.Revoked)
	require.Equal(t, dataaccess.Revoked, revoked.Grant.State)
	require.False(t, revoked.CanRevoke)
}
