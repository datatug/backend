package facade4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/stretchr/testify/require"
)

// Perimeter D29 (REQ:agent-sessions, REQ:approval-lifetimes): the fixture's
// sam can read (an owner-approved grant); his registered agent obtains a
// "This session" approval through sam's forward and the owner's decision.

func (f *accessUnitFixture) startSession(t *testing.T, agent AccessActor, harnessID string) (AccessActor, AgentSessionView) {
	t.Helper()
	view, err := f.service.StartAgentSession(context.Background(), agent, AgentSessionStartCommand{AccessProjectScope: f.scope.AccessProjectScope, Harness: "claude-code", HarnessSessionID: harnessID})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(view.Credential, view.AgentSessionID+"."))
	agent.AgentSessionCredential = view.Credential
	return agent, view
}

// sessionApproval files a request in the agent's session, has sam forward it
// and the owner approve it, and returns the approved grant.
func (f *accessUnitFixture) sessionApproval(t *testing.T, agent AccessActor) dataaccess.Grant {
	t.Helper()
	requested := f.agentRequest(t, agent)
	forwarded, err := f.service.ForwardAccess(context.Background(), f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: requested.Grant.ID, ExpectedRevision: requested.Grant.Revision})
	require.NoError(t, err)
	return f.decide(t, f.owner, forwarded, dataaccess.Approved).Grant
}

func (f *accessUnitFixture) samCanRead(t *testing.T) {
	t.Helper()
	f.protect(t, 0)
	f.decide(t, f.owner, f.request(t, ""), dataaccess.Approved)
}

func (f *accessUnitFixture) resolveAgentErr(agent AccessActor) error {
	_, _, _, err := f.service.ResolveAgentAccessWithExactSnapshot(context.Background(), agent, f.scope)
	return err
}

func (f *accessUnitFixture) endSession(agent AccessActor, id string) (AgentSessionEndView, error) {
	return f.service.EndAgentSession(context.Background(), agent, AgentSessionCommand{AccessProjectScope: f.scope.AccessProjectScope, SessionID: id, Reason: "harness-ended"})
}

// AC:session-bound-approval-ends-with-session, AC:other-agent-or-invented-session-refused,
// AC:session-never-revived (server half; CL-7, CL-8, CL-11).
func TestSessionApprovalEndsWithItsSessionAndIsNeverRevived(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.samCanRead(t)
	agent := f.register(t, f.sam, "a1")
	s1, started := f.startSession(t, agent, "harness-1")
	require.Len(t, f.events(t, "agent.session.started"), 1)
	require.Equal(t, 1800, started.IdleTimeoutSeconds)
	require.Equal(t, f.at.Add(12*time.Hour), started.MaxEndsAt)
	require.Equal(t, f.at.Add(15*time.Minute), started.CredentialExpiresAt)

	approval := f.sessionApproval(t, s1)
	require.Equal(t, dataaccess.LifetimeSession, approval.Lifetime, "This session is the agent default in a session")
	require.Equal(t, started.AgentSessionID, approval.AgentSessionID)
	requestedEvent := f.grantEvent(t, "access.requested", approval.ID)
	require.Equal(t, "session", requestedEvent.Lifetime)
	require.Equal(t, started.AgentSessionID, requestedEvent.AgentSessionID)
	require.Equal(t, started.AgentSessionID, f.grantEvent(t, "access.approved", approval.ID).AgentSessionID)

	require.Equal(t, "allowed", f.agentRead(t, s1))
	resolution, _, _, err := f.service.ResolveAgentAccessWithExactSnapshot(ctx, s1, f.scope)
	require.NoError(t, err)
	require.Equal(t, started.AgentSessionID, resolution.AgentSession.ID)
	// Without its session the agent has only its standing access (SQ-5).
	require.Equal(t, "READ_DENIED", f.agentRead(t, agent))

	// The same harness session gets the same session and a new credential; the
	// previous one keeps working until it expires but is never extended.
	again, restarted := f.startSession(t, agent, "harness-1")
	require.Equal(t, started.AgentSessionID, restarted.AgentSessionID)
	require.NotEqual(t, s1.AgentSessionCredential, again.AgentSessionCredential)
	require.Len(t, f.events(t, "agent.session.started"), 1)
	require.NoError(t, f.resolveAgentErr(s1), "an in-flight call is not cut by a restart")
	_, err = f.service.RefreshAgentSession(ctx, s1, AgentSessionCommand{AccessProjectScope: f.scope.AccessProjectScope, SessionID: started.AgentSessionID})
	require.ErrorIs(t, err, AgentSessionInvalid)
	require.Equal(t, "allowed", f.agentRead(t, again))

	// Another agent account, an invented credential, or a malformed one: refused.
	other := f.register(t, f.sam, "a2")
	_, err = f.service.StartAgentSession(ctx, other, AgentSessionStartCommand{AccessProjectScope: f.scope.AccessProjectScope, Harness: "claude-code", HarnessSessionID: "harness-1"})
	require.ErrorIs(t, err, AgentSessionInvalid)
	stolen := other
	stolen.AgentSessionCredential = again.AgentSessionCredential
	require.ErrorIs(t, f.resolveAgentErr(stolen), AgentSessionInvalid)
	for _, invented := range []string{"as-invented." + strings.Repeat("x", 52), started.AgentSessionID + "." + strings.Repeat("y", 52), "nope", "as-a.short"} {
		forged := agent
		forged.AgentSessionCredential = invented
		require.ErrorIs(t, f.resolveAgentErr(forged), AgentSessionInvalid, invented)
	}

	// The harness ends: the plugin's hook ends the session.
	f.at = f.at.Add(10 * time.Second)
	ended, err := f.endSession(again, started.AgentSessionID)
	require.NoError(t, err)
	require.Equal(t, f.at, ended.EndedAt)
	endEvents := f.events(t, "agent.session.ended")
	require.Len(t, endEvents, 1)
	require.Equal(t, "harness-ended", endEvents[0].Reason)
	cut := f.grantEvent(t, "access.session_approval.ended", approval.ID)
	require.Equal(t, started.AgentSessionID, cut.AgentSessionID)
	require.ErrorIs(t, f.resolveAgentErr(again), AgentSessionEnded)
	_, err = f.endSession(again, started.AgentSessionID)
	require.ErrorIs(t, err, AgentSessionEnded)
	_, err = f.service.RefreshAgentSession(ctx, again, AgentSessionCommand{AccessProjectScope: f.scope.AccessProjectScope, SessionID: started.AgentSessionID})
	require.ErrorIs(t, err, AgentSessionEnded)

	// Resumed with the same harness ID: a fresh session without the approval.
	fresh, second := f.startSession(t, agent, "harness-1")
	require.NotEqual(t, started.AgentSessionID, second.AgentSessionID)
	require.Equal(t, "READ_DENIED", f.agentRead(t, fresh))
	require.Len(t, f.events(t, "agent.session.started"), 2)
	stored, err := f.service.ListAgentRequests(ctx, f.web(f.sam), f.scope)
	require.NoError(t, err)
	for _, g := range stored.Grants {
		if g.Grant.ID == approval.ID {
			require.Equal(t, dataaccess.Expired, g.EffectiveState)
		}
	}
}

// AC:session-idle-expiry, S-44: idle for 29 minutes the approval still works;
// after 30 the session expires once, its pending request is withdrawn, and a
// pending decision is refused with APPROVAL_ENDED. The 12-hour maximum ends a
// session in constant use.
func TestSessionIdleAndAbsoluteExpiry(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.sam.ValidUntil, f.owner.ValidUntil = f.at.Add(24*time.Hour), f.at.Add(24*time.Hour) // these tests outlive a one-hour sign-in
	ctx := context.Background()
	f.samCanRead(t)
	agent := f.register(t, f.sam, "a1")
	s1, started := f.startSession(t, agent, "harness-idle")
	pending := f.agentRequest(t, s1)
	forwarded, err := f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: pending.Grant.ID, ExpectedRevision: 1})
	require.NoError(t, err)

	// An expired credential is refused on calls but refreshed while the session lives.
	f.at = f.at.Add(16 * time.Minute)
	require.ErrorIs(t, f.resolveAgentErr(s1), AgentSessionInvalid)
	refreshed, err := f.service.RefreshAgentSession(ctx, s1, AgentSessionCommand{AccessProjectScope: f.scope.AccessProjectScope, SessionID: started.AgentSessionID})
	require.NoError(t, err)
	require.Equal(t, f.at.Add(15*time.Minute), refreshed.CredentialExpiresAt)
	require.Equal(t, s1.AgentSessionCredential, refreshed.Credential, "refresh extends; concurrent calls never cut each other")
	require.NoError(t, f.resolveAgentErr(s1))

	f.at = f.at.Add(29 * time.Minute)
	_, err = f.service.DecideAccess(ctx, f.web(f.owner), AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: forwarded.Grant.ID, ExpectedRevision: forwarded.Grant.Revision}, dataaccess.Approved)
	require.ErrorIs(t, err, ErrAccessControlConflict, "29 minutes idle: the session lives, but the request's own deadline passed")
	f.at = f.at.Add(2 * time.Minute)
	_, err = f.service.DecideAccess(ctx, f.web(f.owner), AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: forwarded.Grant.ID, ExpectedRevision: forwarded.Grant.Revision}, dataaccess.Approved)
	require.ErrorIs(t, err, ApprovalEnded)
	require.ErrorIs(t, f.resolveAgentErr(s1), AgentSessionEnded)
	require.ErrorIs(t, f.resolveAgentErr(s1), AgentSessionEnded)
	expired := f.events(t, "agent.session.expired")
	require.Len(t, expired, 1, "written once")
	require.Equal(t, "idle", expired[0].Reason)
	require.Equal(t, dataaccess.Agent, expired[0].Actor.Kind, "expiry is the session's own doing")
	require.Len(t, f.events(t, "access.withdrawn"), 1)

	// Absolute maximum while in constant use.
	s2, second := f.startSession(t, agent, "harness-max")
	for i := 0; ; i++ {
		require.Less(t, i, 60)
		f.at = f.at.Add(14 * time.Minute)
		view, err := f.service.RefreshAgentSession(ctx, s2, AgentSessionCommand{AccessProjectScope: f.scope.AccessProjectScope, SessionID: second.AgentSessionID})
		if err != nil {
			require.ErrorIs(t, err, AgentSessionEnded)
			break
		}
		s2.AgentSessionCredential = view.Credential
	}
	expired = f.events(t, "agent.session.expired")
	require.Len(t, expired, 2)
	require.ElementsMatch(t, []string{"idle", "max-duration"}, []string{expired[0].Reason, expired[1].Reason})
}

// APPROVAL_ENDED: a forwarded "This session" request whose session timed out
// is not decided, even before the session's next touch.
func TestSessionRequestNotDecidedAfterItsSession(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.protect(t, 0)
	f.service.options.MaxReadSeconds = 7200
	f.changePolicy(t, func(p *models4datatug.AccessProtection) {
		p.Protection.MaxDuration = map[string]int{string(dataaccess.DataRead): 7200}
		p.Delegations[0].MaxReadSeconds = 7200
	})
	f.decide(t, f.owner, f.request(t, ""), dataaccess.Approved)
	agent := f.register(t, f.sam, "a1")
	s1, _ := f.startSession(t, agent, "harness-decide")
	view, err := f.service.RequestAgentAccess(ctx, s1, AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope,
		Request: dataaccess.AccessRequest{Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: f.connectionScope(), Reason: "Agent investigates", ExpiresAt: f.at.Add(time.Hour)}})
	require.NoError(t, err)
	forwarded, err := f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: view.Grant.ID, ExpectedRevision: 1})
	require.NoError(t, err)
	f.at = f.at.Add(31 * time.Minute)
	_, err = f.service.DecideAccess(ctx, f.web(f.owner), AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: forwarded.Grant.ID, ExpectedRevision: forwarded.Grant.Revision}, dataaccess.Approved)
	require.ErrorIs(t, err, ApprovalEnded)
}

// Lifetimes on the request flow (D29 SQ-4, SQ-5, SQ-6; S-45 request half).
func TestRequestLifetimes(t *testing.T) {
	f := newAccessUnitFixture(t)
	ctx := context.Background()
	f.samCanRead(t)
	agent := f.register(t, f.sam, "a1")
	request := func(actor AccessActor, lifetime dataaccess.Lifetime, forAgent bool) (AccessGrantView, error) {
		command := AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope, Request: dataaccess.AccessRequest{Permissions: []dataaccess.Permission{dataaccess.DataRead},
			Scope: f.connectionScope(), Reason: "Agent investigates", ExpiresAt: f.at.Add(30 * time.Second), Lifetime: lifetime}}
		if forAgent {
			return f.service.RequestAgentAccess(ctx, actor, command)
		}
		return f.service.RequestAccess(ctx, actor, command)
	}
	for _, lifetime := range []dataaccess.Lifetime{dataaccess.LifetimeOnce, "always"} {
		_, err := request(agent, lifetime, true)
		require.ErrorIs(t, err, LifetimeNotOffered, lifetime)
		_, err = request(f.sam, lifetime, false)
		require.ErrorIs(t, err, LifetimeNotOffered, lifetime)
	}
	_, err := request(f.sam, dataaccess.LifetimeSession, false)
	require.ErrorIs(t, err, LifetimeNotOffered, "people have deadlines only")
	_, err = request(f.sam, dataaccess.LifetimeSession, true)
	require.ErrorIs(t, err, LifetimeNotOffered, "an agent on its human's login gets no session")
	_, err = request(agent, dataaccess.LifetimeSession, true)
	require.ErrorIs(t, err, AgentSessionInvalid, "no session, no session approval")
	view, err := request(agent, "", true)
	require.NoError(t, err)
	require.Equal(t, dataaccess.LifetimeDeadline, view.Grant.Lifetime, "without a session the default is a deadline")
	person, err := request(f.sam, "", false)
	require.NoError(t, err)
	require.Empty(t, person.Grant.Lifetime)

	// A deadline approval obtained in a session outlives it by design (SQ-5).
	s1, started := f.startSession(t, agent, "harness-life")
	deadline, err := request(s1, dataaccess.LifetimeDeadline, true)
	require.NoError(t, err)
	require.Empty(t, deadline.Grant.AgentSessionID)
	_, err = f.endSession(s1, started.AgentSessionID)
	require.NoError(t, err)
	_, err = request(s1, "", true)
	require.ErrorIs(t, err, AgentSessionEnded)
	require.Empty(t, f.events(t, "access.withdrawn"), "the deadline request survives the session")
}

func TestAgentSessionRefusals(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.sam.ValidUntil, f.owner.ValidUntil = f.at.Add(24*time.Hour), f.at.Add(24*time.Hour) // these tests outlive a one-hour sign-in
	ctx := context.Background()
	f.samCanRead(t)
	agent := f.register(t, f.sam, "a1")
	start := func(actor AccessActor, harness, id string) error {
		_, err := f.service.StartAgentSession(ctx, actor, AgentSessionStartCommand{AccessProjectScope: f.scope.AccessProjectScope, Harness: harness, HarnessSessionID: id})
		return err
	}
	web := f.web(agent)
	web.Decision = nil
	for name, err := range map[string]error{
		"agent acting for a person": start(f.sam, "claude-code", "h"),
		"web credential":            start(web, "claude-code", "h"),
		"empty harness":             start(agent, "", "h"),
		"empty harness ID":          start(agent, "claude-code", ""),
		"spaced harness ID":         start(agent, "claude-code", "h 1"),
		"non-ASCII harness ID":      start(agent, "claude-code", "hé"),
		"long harness ID":           start(agent, "claude-code", strings.Repeat("h", 257)),
	} {
		require.ErrorIs(t, err, ErrAccessControlInvalid, name)
	}
	withCredential := agent
	withCredential.AgentSessionCredential = "as-x." + strings.Repeat("x", 40)
	require.ErrorIs(t, start(withCredential, "claude-code", "h"), ErrAccessControlInvalid)
	disabled := f.register(t, f.sam, "off")
	_, err := f.service.DisableAccessAgent(ctx, f.sam, AccessAgentStateCommand{AccessProjectScope: f.scope.AccessProjectScope, AgentID: disabled.AgentID, ExpectedRevision: 1})
	require.NoError(t, err)
	require.ErrorIs(t, start(disabled, "claude-code", "h"), ErrAccessControlDenied)

	s1, started := f.startSession(t, agent, "h-1")
	command := AgentSessionCommand{AccessProjectScope: f.scope.AccessProjectScope, SessionID: started.AgentSessionID, Reason: "harness-ended"}
	_, err = f.service.RefreshAgentSession(ctx, agent, AgentSessionCommand{AccessProjectScope: f.scope.AccessProjectScope, SessionID: started.AgentSessionID})
	require.ErrorIs(t, err, AgentSessionInvalid, "refresh needs the credential")
	_, err = f.service.RefreshAgentSession(ctx, s1, AgentSessionCommand{AccessProjectScope: f.scope.AccessProjectScope, SessionID: "as-other"})
	require.ErrorIs(t, err, AgentSessionInvalid)
	bad := command
	bad.Reason = "admin"
	_, err = f.service.EndAgentSession(ctx, s1, bad)
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	bad.Reason, bad.SessionID = "user", "not-a-session"
	_, err = f.service.EndAgentSession(ctx, s1, bad)
	require.ErrorIs(t, err, ErrAccessControlInvalid)
	other := command
	other.SessionID = "as-other"
	_, err = f.service.EndAgentSession(ctx, s1, other)
	require.ErrorIs(t, err, AgentSessionInvalid)
	// The user ends from the web; nobody else does, nor a product credential.
	_, err = f.service.EndAgentSession(ctx, f.sam, command)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	_, err = f.service.EndAgentSession(ctx, f.web(f.owner), command)
	require.ErrorIs(t, err, ErrAccessControlDenied)
	byUser := command
	byUser.Reason = "user"
	ended, err := f.service.EndAgentSession(ctx, f.web(f.sam), byUser)
	require.NoError(t, err)
	require.Equal(t, f.at, ended.EndedAt)
	_, err = f.service.EndAgentSession(ctx, f.web(f.sam), byUser)
	require.ErrorIs(t, err, AgentSessionEnded)
	// A timed-out session ended by its user is recorded as expired.
	_, second := f.startSession(t, agent, "h-2")
	f.at = f.at.Add(31 * time.Minute)
	byUser.SessionID = second.AgentSessionID
	_, err = f.service.EndAgentSession(ctx, f.web(f.sam), byUser)
	require.ErrorIs(t, err, AgentSessionEnded)
	require.Len(t, f.events(t, "agent.session.expired"), 1)
	// A timed-out session found by start is expired, then replaced.
	_, third := f.startSession(t, agent, "h-3")
	f.at = f.at.Add(31 * time.Minute)
	_, fourth := f.startSession(t, agent, "h-3")
	require.NotEqual(t, third.AgentSessionID, fourth.AgentSessionID)
	require.Len(t, f.events(t, "agent.session.expired"), 2)
}

// AC:session-idle-expiry: until the 30 minutes pass the session stays usable.
func TestSessionUsableAt29MinutesIdle(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.samCanRead(t)
	agent := f.register(t, f.sam, "a1")
	s1, started := f.startSession(t, agent, "h-29")
	f.at = f.at.Add(29*time.Minute + 59*time.Second)
	view, err := f.service.RefreshAgentSession(context.Background(), s1, AgentSessionCommand{AccessProjectScope: f.scope.AccessProjectScope, SessionID: started.AgentSessionID})
	require.NoError(t, err, "idle is never counted early")
	require.Equal(t, s1.AgentSessionCredential, view.Credential)
	require.NoError(t, f.resolveAgentErr(s1))
	require.Empty(t, f.events(t, "agent.session.expired"))
}

func TestAgentSessionHelpers(t *testing.T) {
	_, ok := parseAgentSessionCredential("as-1." + strings.Repeat("s", 600))
	require.False(t, ok)
	_, ok = parseAgentSessionCredential("x-1." + strings.Repeat("s", 40))
	require.False(t, ok)
	id, ok := parseAgentSessionCredential("as-1." + strings.Repeat("s", 40))
	require.True(t, ok)
	require.Equal(t, "as-1", id)
	require.Len(t, agentSessionSecret(), 52)
	at := time.Unix(1000, 0)
	value := &models4datatug.AccessAgentSession{LastUsedAt: at, MaxEndsAt: at.Add(10 * time.Minute)}
	require.Equal(t, at.Add(10*time.Minute), agentSessionEndsAt(value))
	value.MaxEndsAt = at.Add(time.Hour)
	require.Equal(t, at.Add(31*time.Minute), agentSessionEndsAt(value), "idle end includes the touch interval")
	require.NoError(t, sessionStillActive(context.Background(), nil, "s", nil), "no session: nothing to check")
}

func TestAgentSessionStorageFaults(t *testing.T) {
	operations := []string{"start", "restart", "restart-expired", "resolve", "touch", "request", "refresh", "end", "end-user", "end-user-expired", "expire", "decide"}
	for _, operation := range operations {
		t.Run(operation, func(t *testing.T) {
			for failAt := 1; failAt <= 40; failAt++ {
				f := newAccessUnitFixture(t)
				ctx := context.Background()
				f.samCanRead(t)
				agent := f.register(t, f.sam, "a1")
				s1, started := f.startSession(t, agent, "h-1")
				approval := f.sessionApproval(t, s1)
				pending := f.agentRequest(t, s1)
				command := AgentSessionCommand{AccessProjectScope: f.scope.AccessProjectScope, SessionID: started.AgentSessionID, Reason: "harness-ended"}
				switch operation {
				case "expire", "restart-expired", "end-user-expired":
					f.at = f.at.Add(31 * time.Minute)
				case "touch":
					f.at = f.at.Add(2 * time.Minute)
				}
				fault := &cloudFaultDB{DB: f.db, failAt: failAt, err: errors.New("storage fault")}
				f.service.options.Project.db = fault
				var err error
				switch operation {
				case "start":
					_, err = f.service.StartAgentSession(ctx, agent, AgentSessionStartCommand{AccessProjectScope: f.scope.AccessProjectScope, Harness: "claude-code", HarnessSessionID: "h-2"})
				case "restart", "restart-expired":
					_, err = f.service.StartAgentSession(ctx, agent, AgentSessionStartCommand{AccessProjectScope: f.scope.AccessProjectScope, Harness: "claude-code", HarnessSessionID: "h-1"})
				case "resolve", "touch":
					err = f.resolveAgentErr(s1)
				case "request":
					_, err = f.service.RequestAgentAccess(ctx, s1, AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope, Request: f.requestCommand().Request})
				case "refresh":
					_, err = f.service.RefreshAgentSession(ctx, s1, command)
				case "end":
					_, err = f.service.EndAgentSession(ctx, s1, command)
				case "end-user", "end-user-expired":
					command.Reason = "user"
					_, err = f.service.EndAgentSession(ctx, f.web(f.sam), command)
					if operation == "end-user-expired" && errors.Is(err, AgentSessionEnded) {
						err = nil
					}
				case "expire":
					err = f.resolveAgentErr(s1)
					if errors.Is(err, AgentSessionEnded) {
						err = nil
					}
				case "decide":
					forwarded, e := f.service.ForwardAccess(ctx, f.web(f.sam), AccessForwardCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: pending.Grant.ID, ExpectedRevision: 1})
					err = e
					if e == nil {
						_, err = f.service.DecideAccess(ctx, f.owner, f.decideCommand(forwarded), dataaccess.Approved)
					}
				}
				_ = approval
				if fault.seen < failAt {
					require.NoError(t, err, "unfaulted %s", operation)
					return
				}
				require.Error(t, err, "%s ignored fault %d", operation, failAt)
			}
			t.Fatal("fault sweep did not terminate")
		})
	}
}

// sessionReaderFailDB fails readers of one collection inside read-write
// transactions, which the storage fault sweep cannot reach.
type sessionReaderFailDB struct {
	dal.DB
	collection string
}

type sessionReaderFailTx struct {
	dal.ReadwriteTransaction
	collection string
}

func (d sessionReaderFailDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, options ...dal.TransactionOption) error {
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, sessionReaderFailTx{tx, d.collection})
	}, options...)
}

func (t sessionReaderFailTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if structured, ok := q.(dal.StructuredQuery); ok && structured.From().Base().Name() == t.collection {
		return &accessRows{err: errors.New("reader failed")}, nil
	}
	return t.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

func TestAgentSessionEdgeFailures(t *testing.T) {
	ctx := context.Background()
	f := newAccessUnitFixture(t)
	f.samCanRead(t)
	agent := f.register(t, f.sam, "a1")
	s1, started := f.startSession(t, agent, "h-1")
	command := AgentSessionCommand{AccessProjectScope: f.scope.AccessProjectScope, SessionID: started.AgentSessionID, Reason: "harness-ended"}

	// Admission refuses a stale sign-in before any storage.
	stale := s1
	stale.ValidUntil = f.at
	_, err := f.service.StartAgentSession(ctx, stale, AgentSessionStartCommand{AccessProjectScope: f.scope.AccessProjectScope, Harness: "claude-code", HarnessSessionID: "h-9"})
	require.Error(t, err)
	_, err = f.service.RefreshAgentSession(ctx, stale, command)
	require.Error(t, err)
	_, err = f.service.EndAgentSession(ctx, stale, command)
	require.Error(t, err)

	// An unavailable ID generator.
	ids := f.service.options.IDs
	f.service.options.IDs = &accessFaultIDs{at: 1}
	_, err = f.service.StartAgentSession(ctx, agent, AgentSessionStartCommand{AccessProjectScope: f.scope.AccessProjectScope, Harness: "claude-code", HarnessSessionID: "h-9"})
	require.ErrorIs(t, err, ErrAccessControlUnavailable)
	f.service.options.IDs = ids

	// Failing readers of sessions and of a session's grants.
	db := f.service.options.Project.db
	f.service.options.Project.db = sessionReaderFailDB{db, "accessAgentSessions"}
	_, err = f.service.StartAgentSession(ctx, agent, AgentSessionStartCommand{AccessProjectScope: f.scope.AccessProjectScope, Harness: "claude-code", HarnessSessionID: "h-1"})
	require.Error(t, err)
	f.service.options.Project.db = sessionReaderFailDB{db, "accessGrants"}
	_, err = f.endSession(s1, started.AgentSessionID)
	require.Error(t, err)
	f.service.options.Project.db = db

	// A session holding more grants than one close cuts still ends: the kill
	// switch never fails on volume, and the rest stay inert.
	approval := f.sessionApproval(t, s1)
	f.agentRequest(t, s1)
	f.agentRequest(t, s1)
	agentSessionScan = 1
	defer func() { agentSessionScan = 100 }()
	f.at = f.at.Add(16 * time.Minute)
	_, err = f.endSession(s1, started.AgentSessionID)
	require.NoError(t, err, "an expired credential of a live session still ends it")
	agentSessionScan = 100
	require.Len(t, f.events(t, "agent.session.ended"), 1)
	require.ErrorIs(t, f.resolveAgentErr(s1), AgentSessionEnded)
	_ = approval
	s1, started = f.startSession(t, agent, "h-1")

	// A use after a minute touches lastUsedAt; a missing session ends approvals.
	f.at = f.at.Add(2 * time.Minute)
	require.NoError(t, f.resolveAgentErr(s1))
	require.NoError(t, f.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, value := models4datatug.NewAccessAgentSessionRecord(f.scope.SpaceID, started.AgentSessionID)
		require.NoError(t, tx.Get(ctx, r))
		require.WithinDuration(t, f.at, value.LastUsedAt, time.Millisecond, "storage keeps microseconds")
		require.ErrorIs(t, sessionGrantDecidable(ctx, tx, f.scope.SpaceID, dataaccess.Grant{Lifetime: dataaccess.LifetimeSession, AgentSessionID: "as-missing"}, f.at), ApprovalEnded)
		return nil
	}))
}
