package facade4datatug

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"reflect"
	"strings"
	"time"
	"unicode"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

// Agent sessions (Perimeter REQ:agent-sessions, D29 SQ-1). The harness session
// ID only finds a session; authority comes from the server-minted credential.
const (
	agentSessionCredentialTTL = 15 * time.Minute
	agentSessionIdle          = 30 * time.Minute
	agentSessionMax           = 12 * time.Hour
	// agentSessionTouch bounds lastUsedAt writes to one a minute per session.
	agentSessionTouch = time.Minute
)

// agentSessionScan bounds the sessions per harness ID and the grants per
// session that one transaction reads; beyond it the call fails closed.
var agentSessionScan = 100

var (
	AgentSessionInvalid = &dataaccess.Denial{Capability: dataaccess.DataRead, Code: "AGENT_SESSION_INVALID"}
	AgentSessionEnded   = &dataaccess.Denial{Capability: dataaccess.DataRead, Code: "AGENT_SESSION_ENDED"}
	LifetimeNotOffered  = &dataaccess.Denial{Capability: dataaccess.DataRead, Code: "LIFETIME_NOT_OFFERED"}
	ApprovalEnded       = &dataaccess.Denial{Capability: dataaccess.DataRead, Code: "APPROVAL_ENDED"}
)

// agentSessionSecret is the credential's secret part: 256 bits from crypto/rand.
var agentSessionSecret = func() string { return rand.Text() + rand.Text() }

type AgentSessionStartCommand struct {
	AccessProjectScope
	Harness          string `json:"harness"`
	HarnessSessionID string `json:"harnessSessionId"`
}

type AgentSessionCommand struct {
	AccessProjectScope
	SessionID string `json:"-"`
	Reason    string `json:"reason,omitempty"`
}

type AgentSessionCredentialView struct {
	Credential          string    `json:"credential"`
	CredentialExpiresAt time.Time `json:"credentialExpiresAt"`
}

type AgentSessionView struct {
	AgentSessionID string `json:"agentSessionId"`
	AgentSessionCredentialView
	IdleTimeoutSeconds int       `json:"idleTimeoutSeconds"`
	MaxEndsAt          time.Time `json:"maxEndsAt"`
}

type AgentSessionEndView struct {
	EndedAt time.Time `json:"endedAt"`
}

func agentSessionDigest(kind, value string) string {
	sum := sha256.Sum256([]byte("datatug-agent-session/1\x00" + kind + "\x00" + value))
	return hex.EncodeToString(sum[:])
}

func derivedEventID(prefix string, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return prefix + hex.EncodeToString(sum[:16])
}

// harnessSessionID admits an opaque printable harness ID of bounded length.
func harnessSessionID(value string) bool {
	if value == "" || len(value) > 256 {
		return false
	}
	for _, r := range value {
		if r > unicode.MaxASCII || !unicode.IsPrint(r) || r == ' ' {
			return false
		}
	}
	return true
}

// parseAgentSessionCredential splits "<sessionId>.<secret>".
func parseAgentSessionCredential(credential string) (string, bool) {
	id, secret, ok := strings.Cut(credential, ".")
	return id, ok && strings.HasPrefix(id, "as-") && models4datatug.ValidateSharedProjectIdentifier(id) == nil && len(secret) >= 32 && len(credential) <= 512
}

// agentSessionIdleEnd is never early: touches are recorded at most once a
// minute, so idleness is counted from the stored touch plus that minute.
func agentSessionIdleEnd(value *models4datatug.AccessAgentSession) time.Time {
	return value.LastUsedAt.Add(agentSessionIdle + agentSessionTouch)
}

func agentSessionEndsAt(value *models4datatug.AccessAgentSession) time.Time {
	ends := agentSessionIdleEnd(value)
	if value.MaxEndsAt.Before(ends) {
		return value.MaxEndsAt
	}
	return ends
}

func agentSessionView(id, credential string, value *models4datatug.AccessAgentSession) AgentSessionView {
	return AgentSessionView{AgentSessionID: id, AgentSessionCredentialView: AgentSessionCredentialView{Credential: credential, CredentialExpiresAt: value.CredentialExpiresAt},
		IdleTimeoutSeconds: int(agentSessionIdle / time.Second), MaxEndsAt: value.MaxEndsAt}
}

// agentSessionOwned reports whether the session belongs to this verified
// person's registered agent in this project.
func agentSessionOwned(actor AccessActor, scope AccessProjectScope, value *models4datatug.AccessAgentSession) bool {
	return actor.AgentID != "" && value.AgentID == actor.AgentID && value.UserRealm == actor.Subject.Realm && value.UserID == actor.Subject.ID && value.ProjectID == scope.ProjectID
}

// sessionClose is the read phase of ending a session: Firestore transactions
// read everything before their first write.
type sessionClose struct {
	id     string
	record record.Record
	value  *models4datatug.AccessAgentSession
	grants []models4datatug.AccessGrant
}

func (s *AccessControlService) readSessionClose(ctx context.Context, tx dal.ReadTransaction, space, id string, r record.Record, value *models4datatug.AccessAgentSession) (*sessionClose, error) {
	// Enforcement does not depend on this cut: an ended session's grants are
	// dropped at resolution and refused at decision. So a close processes at
	// most agentSessionScan grants and never fails on volume (the user's kill
	// switch must always work); any rest stay inert.
	query := dal.From(models4datatug.AccessGrantsCollection(space)).NewQuery().WhereField("agentSessionId", dal.Equal, id).
		OrderBy(dal.Ascending(dal.DocumentID())).Limit(agentSessionScan)
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query.SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey("accessGrants", reflect.String, new(models4datatug.AccessGrant))
	}))
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	rows, err := dal.ReadAllToRecords(ctx, reader)
	if err != nil {
		return nil, err
	}
	closing := &sessionClose{id: id, record: r, value: value}
	for _, row := range rows {
		grantID, _ := row.Key().ID.(string)
		gr, grant := models4datatug.NewAccessGrantRecord(space, grantID)
		if err = tx.Get(ctx, gr); err != nil || grant.DecodeGrant() != nil || grant.AgentSessionID != id || grant.Grant.ID != grantID {
			return nil, keepTxAbort(ErrAccessControlDenied, err)
		}
		closing.grants = append(closing.grants, *grant)
	}
	return closing, nil
}

// close ends the session once (the state compare-and-set is the transaction's
// read of an active session), withdraws its pending "This session" requests,
// cuts its approvals at the end instant, and writes one session event.
func (s *AccessControlService) close(ctx context.Context, tx dal.ReadwriteTransaction, space string, actor AccessActor, c *sessionClose, state, reason string, at time.Time) error {
	end := at
	if state == models4datatug.AccessAgentSessionExpired {
		end = agentSessionEndsAt(c.value)
	}
	c.value.State, c.value.EndedAt, c.value.EndReason, c.value.Revision = state, &end, reason, c.value.Revision+1
	if err := tx.Set(ctx, c.record); err != nil {
		return err
	}
	for i := range c.grants {
		stored := &c.grants[i]
		g := &stored.Grant
		action := ""
		switch {
		case g.Lifetime == dataaccess.LifetimeSession && g.State == dataaccess.Requested:
			g.State, action = dataaccess.Withdrawn, "access.withdrawn"
		case g.Lifetime == dataaccess.LifetimeSession && g.State == dataaccess.Approved && g.ExpiresAt.After(end):
			g.ExpiresAt, action = end, "access.session_approval.ended"
		default:
			continue
		}
		g.Revision++
		r, saved := models4datatug.NewAccessGrantRecord(space, g.ID)
		*saved = *stored
		if err := persistAccessGrant(ctx, tx, r, saved, false); err != nil {
			return err
		}
		if err := s.event(ctx, tx, space, derivedEventID("sg-", action, g.ID, c.id), stored.ProjectID, g.Scope.Connection, g.ID, action, actor, g.Revision, at,
			withAgent(g.Subject, *g.AgentUser), withLifetime(*g)); err != nil {
			return err
		}
	}
	agent := s.agentSubject(c.value.AgentID)
	user := dataaccess.Subject{Realm: c.value.UserRealm, Kind: dataaccess.User, ID: c.value.UserID}
	action := "agent.session.ended"
	if state == models4datatug.AccessAgentSessionExpired {
		action = "agent.session.expired"
	}
	return s.event(ctx, tx, space, derivedEventID("se-", action, c.id), c.value.ProjectID, "", "", action, actor, c.value.Revision, at,
		withAgent(agent, user), func(e *models4datatug.AccessEvent) {
			e.AgentSessionID, e.Reason = c.id, reason
			if state == models4datatug.AccessAgentSessionExpired {
				// Expiry is the session timing out, whoever's call noticed it.
				e.Actor = agent
			}
		})
}

// withLifetime records a grant's lifetime and session on its event.
func withLifetime(g dataaccess.Grant) func(*models4datatug.AccessEvent) {
	return func(e *models4datatug.AccessEvent) {
		e.Lifetime, e.AgentSessionID = string(g.Lifetime), g.AgentSessionID
	}
}

// sessionTimedOut reports idle (30 min) or absolute (12 h) expiry.
func sessionTimedOut(value *models4datatug.AccessAgentSession, at time.Time) (bool, string) {
	if !at.Before(value.MaxEndsAt) {
		return true, "max-duration"
	}
	if !at.Before(agentSessionIdleEnd(value)) {
		return true, "idle"
	}
	return false, ""
}

// StartAgentSession mints an agent session for one harness session (D29 SQ-2,
// SQ-7): the same agent and harness ID get the same live session with a fresh
// credential; another agent is refused; an ended session is never revived.
func (s *AccessControlService) StartAgentSession(ctx context.Context, actor AccessActor, command AgentSessionStartCommand) (AgentSessionView, error) {
	actor = snapshotAccessActor(actor)
	if err := s.admit(ctx, actor, command.AccessProjectScope, false); err != nil {
		return AgentSessionView{}, err
	}
	// Sessions belong to registered agents on product-delegation credentials;
	// a person's own CLI and web sessions are unaffected (REQ:agent-sessions).
	if actor.AgentID == "" || actor.CredentialFamily != AccessCredentialProductDelegation || actor.AgentSessionCredential != "" ||
		!accessText(command.Harness, 64) || !harnessSessionID(command.HarnessSessionID) {
		return AgentSessionView{}, ErrAccessControlInvalid
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	generated, err := s.newID(ctx)
	if err != nil {
		return AgentSessionView{}, err
	}
	// Agents are registered per project, so a harness session is looked up per
	// project: one conversation may run agents in two projects of one space.
	harness := agentSessionDigest("harness", command.ProjectID+"\x00"+command.HarnessSessionID)
	secret := agentSessionSecret()
	var result AgentSessionView
	err = s.options.Project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if _, _, e := s.projectRoles(ctx, tx, actor, command.AccessProjectScope); e != nil {
			return e
		}
		if _, e := s.bindAgent(ctx, tx, actor, command.AccessProjectScope); e != nil {
			return e
		}
		at := s.options.Project.now().UTC()
		query := dal.From(models4datatug.AccessAgentSessionsCollection(command.SpaceID)).NewQuery().WhereField("harnessDigest", dal.Equal, harness).
			WhereField("state", dal.Equal, models4datatug.AccessAgentSessionActive).OrderBy(dal.Ascending(dal.DocumentID())).Limit(agentSessionScan)
		reader, e := tx.ExecuteQueryToRecordsReader(ctx, query.SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey("accessAgentSessions", reflect.String, new(models4datatug.AccessAgentSession))
		}))
		if e != nil {
			return e
		}
		rows, e := dal.ReadAllToRecords(ctx, reader)
		_ = reader.Close()
		if e != nil {
			return e
		}
		var live *sessionClose
		var closing []*sessionClose
		for _, row := range rows {
			id, _ := row.Key().ID.(string)
			r, value := models4datatug.NewAccessAgentSessionRecord(command.SpaceID, id)
			if e = tx.Get(ctx, r); e != nil || value.HarnessDigest != harness || value.State != models4datatug.AccessAgentSessionActive {
				return keepTxAbort(ErrAccessControlUnavailable, e)
			}
			if timedOut, _ := sessionTimedOut(value, at); timedOut {
				c, e := s.readSessionClose(ctx, tx, command.SpaceID, id, r, value)
				if e != nil {
					return e
				}
				closing = append(closing, c)
				continue
			}
			if !agentSessionOwned(actor, command.AccessProjectScope, value) {
				// One harness session belongs to one agent account (SQ-2).
				return AgentSessionInvalid
			}
			live = &sessionClose{id: id, record: r, value: value}
		}
		for _, c := range closing {
			_, why := sessionTimedOut(c.value, at)
			if e = s.close(ctx, tx, command.SpaceID, actor, c, models4datatug.AccessAgentSessionExpired, why, at); e != nil {
				return e
			}
		}
		if live != nil {
			credential := live.id + "." + secret
			// In-flight calls of the same harness keep their credential until
			// it expires: a resumed or compacted conversation never cuts them.
			live.value.PreviousCredentialDigest, live.value.PreviousCredentialExpiresAt = live.value.CredentialDigest, live.value.CredentialExpiresAt
			live.value.CredentialDigest, live.value.CredentialExpiresAt = agentSessionDigest("credential", credential), at.Add(agentSessionCredentialTTL)
			live.value.LastUsedAt, live.value.Revision = at, live.value.Revision+1
			if e = tx.Set(ctx, live.record); e != nil {
				return e
			}
			result = agentSessionView(live.id, credential, live.value)
			return s.currentActor(actor, false)
		}
		id := "as-" + generated
		credential := id + "." + secret
		r, value := models4datatug.NewAccessAgentSessionRecord(command.SpaceID, id)
		*value = models4datatug.AccessAgentSession{ProjectID: command.ProjectID, AgentID: actor.AgentID, UserRealm: actor.Subject.Realm, UserID: actor.Subject.ID,
			Harness: command.Harness, HarnessDigest: harness, CredentialDigest: agentSessionDigest("credential", credential), CredentialExpiresAt: at.Add(agentSessionCredentialTTL),
			StartedAt: at, LastUsedAt: at, MaxEndsAt: at.Add(agentSessionMax), State: models4datatug.AccessAgentSessionActive, Revision: 1}
		if e = tx.Insert(ctx, r); e != nil {
			return e
		}
		if e = s.event(ctx, tx, command.SpaceID, derivedEventID("se-", "agent.session.started", id), command.ProjectID, "", "", "agent.session.started", actor, 1, at,
			withAgent(actor.AgentSubject(), actor.Subject), func(e *models4datatug.AccessEvent) { e.AgentSessionID = id }); e != nil {
			return e
		}
		result = agentSessionView(id, credential, value)
		return s.currentActor(actor, false)
	})
	if err == nil {
		err = s.currentActor(actor, false)
	}
	if err != nil {
		return AgentSessionView{}, err
	}
	return result, nil
}

// sessionUse is how a session credential is being presented.
type sessionUse int

const (
	sessionUseCall    sessionUse = iota // a data or request call: the credential must be current
	sessionUseRefresh                   // refresh: the current credential, even expired, while the session lives
	sessionUseEnd                       // end by the agent: likewise
)

// useAgentSession checks a presented credential, applies lazy idle/absolute
// expiry (committed even though the call is refused), and touches the session.
// Expiry is applied at the session's next touch: there is no scheduled job.
func (s *AccessControlService) useAgentSession(ctx context.Context, actor AccessActor, scope AccessProjectScope, use sessionUse, mutate func(context.Context, dal.ReadwriteTransaction, *sessionClose, time.Time) error) (*models4datatug.AccessAgentSession, string, error) {
	id, ok := parseAgentSessionCredential(actor.AgentSessionCredential)
	if !ok {
		return nil, "", AgentSessionInvalid
	}
	var refusal error
	var result *models4datatug.AccessAgentSession
	err := s.options.Project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		refusal, result = nil, nil
		r, value := models4datatug.NewAccessAgentSessionRecord(scope.SpaceID, id)
		if e := tx.Get(ctx, r); e != nil {
			if accessMissing(e, r) {
				refusal = AgentSessionInvalid
				return nil
			}
			return e
		}
		at := s.options.Project.now().UTC()
		presented := []byte(agentSessionDigest("credential", actor.AgentSessionCredential))
		current := subtle.ConstantTimeCompare([]byte(value.CredentialDigest), presented) == 1
		previous := value.PreviousCredentialDigest != "" && subtle.ConstantTimeCompare([]byte(value.PreviousCredentialDigest), presented) == 1 && at.Before(value.PreviousCredentialExpiresAt)
		if (!current && !previous) || !agentSessionOwned(actor, scope, value) {
			refusal = AgentSessionInvalid
			return nil
		}
		if value.State != models4datatug.AccessAgentSessionActive {
			refusal = AgentSessionEnded
			return nil
		}
		if timedOut, why := sessionTimedOut(value, at); timedOut {
			c, e := s.readSessionClose(ctx, tx, scope.SpaceID, id, r, value)
			if e != nil {
				return e
			}
			refusal = AgentSessionEnded
			return s.close(ctx, tx, scope.SpaceID, actor, c, models4datatug.AccessAgentSessionExpired, why, at)
		}
		// Refresh and end accept the current credential after it expired, while
		// the session lives: ending only narrows access.
		if use == sessionUseCall && current && !at.Before(value.CredentialExpiresAt) {
			refusal = AgentSessionInvalid
			return nil
		}
		if mutate != nil {
			copy := *value
			result = &copy
			return mutate(ctx, tx, &sessionClose{id: id, record: r, value: value}, at)
		}
		if at.Sub(value.LastUsedAt) >= agentSessionTouch {
			value.LastUsedAt, value.Revision = at, value.Revision+1
			if e := tx.Set(ctx, r); e != nil {
				return e
			}
		}
		copy := *value
		result = &copy
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	if refusal != nil {
		return nil, "", refusal
	}
	return result, id, nil
}

// liveAgentSession returns the call's live agent session, or nil without a
// session credential (standing and deadline access only, D29 SQ-5).
func (s *AccessControlService) liveAgentSession(ctx context.Context, actor AccessActor, scope AccessProjectScope) (*dataaccess.AgentSession, error) {
	if actor.AgentSessionCredential == "" {
		return nil, nil
	}
	value, id, err := s.useAgentSession(ctx, actor, scope, sessionUseCall, nil)
	if err != nil {
		return nil, err
	}
	return &dataaccess.AgentSession{ID: id, EndsAt: agentSessionEndsAt(value)}, nil
}

// sessionStillActive re-reads the session inside a later transaction, so an
// end that raced the call is seen by that call.
func sessionStillActive(ctx context.Context, tx dal.ReadTransaction, space string, session *dataaccess.AgentSession) error {
	if session == nil {
		return nil
	}
	r, value := models4datatug.NewAccessAgentSessionRecord(space, session.ID)
	if err := tx.Get(ctx, r); err != nil || value.State != models4datatug.AccessAgentSessionActive {
		return keepTxAbort(AgentSessionEnded, err)
	}
	return nil
}

// RefreshAgentSession rotates the credential of a live session.
func (s *AccessControlService) RefreshAgentSession(ctx context.Context, actor AccessActor, command AgentSessionCommand) (AgentSessionCredentialView, error) {
	actor = snapshotAccessActor(actor)
	if err := s.admit(ctx, actor, command.AccessProjectScope, false); err != nil {
		return AgentSessionCredentialView{}, err
	}
	if id, ok := parseAgentSessionCredential(actor.AgentSessionCredential); !ok || id != command.SessionID {
		return AgentSessionCredentialView{}, AgentSessionInvalid
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	var result AgentSessionCredentialView
	_, _, err := s.useAgentSession(ctx, actor, command.AccessProjectScope, sessionUseRefresh, func(ctx context.Context, tx dal.ReadwriteTransaction, c *sessionClose, at time.Time) error {
		// Refresh extends the presented credential rather than rotating it, so
		// concurrent calls of one harness never invalidate each other. Only
		// the current credential is extended; a previous one just runs out.
		if subtle.ConstantTimeCompare([]byte(c.value.CredentialDigest), []byte(agentSessionDigest("credential", actor.AgentSessionCredential))) != 1 {
			return AgentSessionInvalid
		}
		c.value.CredentialExpiresAt = at.Add(agentSessionCredentialTTL)
		c.value.LastUsedAt, c.value.Revision = at, c.value.Revision+1
		result = AgentSessionCredentialView{Credential: actor.AgentSessionCredential, CredentialExpiresAt: c.value.CredentialExpiresAt}
		return tx.Set(ctx, c.record)
	})
	if err == nil {
		err = s.currentActor(actor, false)
	}
	if err != nil {
		return AgentSessionCredentialView{}, err
	}
	return result, nil
}

// EndAgentSession ends a session at the agent's request (its credential) or
// its user's (web sign-in), ending its "This session" approvals (D29 SQ-3).
func (s *AccessControlService) EndAgentSession(ctx context.Context, actor AccessActor, command AgentSessionCommand) (AgentSessionEndView, error) {
	actor = snapshotAccessActor(actor)
	if err := s.admit(ctx, actor, command.AccessProjectScope, false); err != nil {
		return AgentSessionEndView{}, err
	}
	if !strings.HasPrefix(command.SessionID, "as-") || models4datatug.ValidateSharedProjectIdentifier(command.SessionID) != nil ||
		(command.Reason != "harness-ended" && command.Reason != "user") {
		return AgentSessionEndView{}, ErrAccessControlInvalid
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	var result AgentSessionEndView
	closeIt := func(ctx context.Context, tx dal.ReadwriteTransaction, c *sessionClose, at time.Time) error {
		full, e := s.readSessionClose(ctx, tx, command.SpaceID, c.id, c.record, c.value)
		if e != nil {
			return e
		}
		result.EndedAt = at
		return s.close(ctx, tx, command.SpaceID, actor, full, models4datatug.AccessAgentSessionEnded, command.Reason, at)
	}
	var err error
	if actor.AgentSessionCredential != "" {
		if id, ok := parseAgentSessionCredential(actor.AgentSessionCredential); !ok || id != command.SessionID {
			return AgentSessionEndView{}, AgentSessionInvalid
		}
		_, _, err = s.useAgentSession(ctx, actor, command.AccessProjectScope, sessionUseEnd, closeIt)
	} else {
		err = s.endByUser(ctx, actor, command, closeIt)
	}
	if err == nil {
		err = s.currentActor(actor, false)
	}
	if err != nil {
		return AgentSessionEndView{}, err
	}
	return result, nil
}

// endByUser lets the agent's user end its session from a web sign-in.
func (s *AccessControlService) endByUser(ctx context.Context, actor AccessActor, command AgentSessionCommand, closeIt func(context.Context, dal.ReadwriteTransaction, *sessionClose, time.Time) error) error {
	if actor.CredentialFamily != AccessCredentialFirebase || actor.AgentID != "" {
		return ErrAccessControlDenied
	}
	var refusal error
	err := s.options.Project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		refusal = nil
		if _, _, e := s.projectRoles(ctx, tx, actor, command.AccessProjectScope); e != nil {
			return e
		}
		r, value := models4datatug.NewAccessAgentSessionRecord(command.SpaceID, command.SessionID)
		if e := tx.Get(ctx, r); e != nil || value.UserRealm != actor.Subject.Realm || value.UserID != actor.Subject.ID || value.ProjectID != command.ProjectID {
			return keepTxAbort(ErrAccessControlDenied, e)
		}
		at := s.options.Project.now().UTC()
		if value.State != models4datatug.AccessAgentSessionActive {
			refusal = AgentSessionEnded
			return nil
		}
		if timedOut, why := sessionTimedOut(value, at); timedOut {
			c, e := s.readSessionClose(ctx, tx, command.SpaceID, command.SessionID, r, value)
			if e != nil {
				return e
			}
			refusal = AgentSessionEnded
			return s.close(ctx, tx, command.SpaceID, actor, c, models4datatug.AccessAgentSessionExpired, why, at)
		}
		return closeIt(ctx, tx, &sessionClose{id: command.SessionID, record: r, value: value}, at)
	})
	if err != nil {
		return err
	}
	return refusal
}

// requestLifetime settles a request's lifetime (Perimeter REQ:approval-lifetimes,
// D29 SQ-4, SQ-6): agents default to "This session" and may choose a deadline;
// people have deadlines only; Once and Always are not request lifetimes here.
// A "This session" request needs the call's live agent session.
func (s *AccessControlService) requestLifetime(ctx context.Context, actor AccessActor, scope AccessProjectScope, request *dataaccess.AccessRequest, forAgent bool) (*dataaccess.AgentSession, error) {
	switch request.Lifetime {
	case "", dataaccess.LifetimeDeadline, dataaccess.LifetimeSession:
	default:
		return nil, LifetimeNotOffered
	}
	if !forAgent {
		if request.Lifetime == dataaccess.LifetimeSession {
			return nil, LifetimeNotOffered
		}
		return nil, nil
	}
	// "This session" is the agent default where it can exist: a registered
	// agent presenting its session credential. Otherwise the default is a
	// deadline, as a session approval cannot be obtained without a session.
	if request.Lifetime == "" {
		request.Lifetime = dataaccess.LifetimeDeadline
		if actor.AgentID != "" && actor.AgentSessionCredential != "" {
			request.Lifetime = dataaccess.LifetimeSession
		}
	}
	// An agent acting for a person on its human's login gets no session binding.
	if request.Lifetime == dataaccess.LifetimeSession && actor.AgentID == "" {
		return nil, LifetimeNotOffered
	}
	session, err := s.liveAgentSession(ctx, actor, scope)
	if err != nil {
		return nil, err
	}
	if request.Lifetime == dataaccess.LifetimeSession && session == nil {
		return nil, AgentSessionInvalid
	}
	if request.Lifetime != dataaccess.LifetimeSession {
		// A deadline approval obtained in a session outlives it by design (SQ-5).
		return nil, nil
	}
	return session, nil
}

// sessionGrantDecidable refuses deciding a "This session" request whose
// session has ended or timed out (APPROVAL_ENDED).
func sessionGrantDecidable(ctx context.Context, tx dal.ReadTransaction, space string, g dataaccess.Grant, at time.Time) error {
	if g.Lifetime != dataaccess.LifetimeSession {
		return nil
	}
	r, value := models4datatug.NewAccessAgentSessionRecord(space, g.AgentSessionID)
	if err := tx.Get(ctx, r); err != nil {
		return keepTxAbort(ApprovalEnded, err)
	}
	if timedOut, _ := sessionTimedOut(value, at); timedOut || value.State != models4datatug.AccessAgentSessionActive {
		return ApprovalEnded
	}
	return nil
}
