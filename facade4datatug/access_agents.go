package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

// Perimeter AI-agent access, part 1 (D23, D25, D27, D28). An agent is a
// separate subject: an agent on its own account is registered by a person
// (its user), and an agent acting for a person has that person as its user.
// The agent files self-requests only; its user sees them first and may decline,
// decide within their access or authority, or forward them to approvers.
// Core caps the agent at its user's access at every authorization.

// OwnAgentSelfApprovalOff refuses an own-agent decision on a production
// connection whose self-approval is off (D28, FQ-3).
var OwnAgentSelfApprovalOff = &dataaccess.Denial{Capability: dataaccess.DataRead, Code: "OWN_AGENT_SELF_APPROVAL_OFF"}

const accessAgentLimit = 100

// accessAgentPendingLimit bounds a person's agents' open requests on one
// connection, so agents cannot crowd the bounded approval listings.
const accessAgentPendingLimit = 20

type AccessAgentCommand struct {
	AccessProjectScope
	Name string `json:"name"`
}

type AccessAgentStateCommand struct {
	AccessProjectScope
	AgentID          string `json:"-"`
	ExpectedRevision int64  `json:"expectedRevision"`
}

type AccessAgentView struct {
	ID        string             `json:"id"`
	Subject   dataaccess.Subject `json:"subject"`
	Name      string             `json:"name"`
	State     string             `json:"state"`
	CreatedAt time.Time          `json:"createdAt"`
	Revision  int64              `json:"revision"`
}

type AccessAgentList struct {
	Agents     []AccessAgentView `json:"agents"`
	ServerTime time.Time         `json:"serverTime"`
}

type AccessForwardCommand struct {
	AccessProjectScope
	GrantID          string `json:"-"`
	ExpectedRevision int64  `json:"expectedRevision"`
	Note             string `json:"note"`
}

func (s *AccessControlService) agentSubject(id string) dataaccess.Subject {
	return dataaccess.Subject{Realm: s.options.Realm, Kind: dataaccess.Agent, ID: id}
}

func agentView(id string, value *models4datatug.AccessAgent, subject dataaccess.Subject) AccessAgentView {
	return AccessAgentView{ID: id, Subject: subject, Name: value.Name, State: value.State, CreatedAt: value.CreatedAt, Revision: value.Revision}
}

// RegisterAccessAgent registers an agent on its own account for the caller,
// who becomes its user. Registration grants nothing: the agent starts with no
// approvals and never exceeds the caller.
func (s *AccessControlService) RegisterAccessAgent(ctx context.Context, actor AccessActor, command AccessAgentCommand) (AccessAgentView, error) {
	actor = snapshotAccessActor(actor)
	var result AccessAgentView
	if err := s.admit(ctx, actor, command.AccessProjectScope, false); err != nil {
		return result, err
	}
	if actor.AgentID != "" || !accessText(command.Name, 64) {
		return result, ErrAccessControlInvalid
	}
	// Product-delegation credentials (CLI and agents) only read and file
	// self-requests (API contract §1): an agent never registers agents.
	if actor.CredentialFamily != AccessCredentialFirebase {
		return result, ErrAccessControlDenied
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	generated, err := s.newID(ctx)
	if err != nil {
		return result, err
	}
	// The prefix keeps registered agents apart from agents acting for a person.
	id := "ag-" + generated
	eventID, err := s.newID(ctx)
	if err != nil {
		return result, err
	}
	err = s.options.Project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if _, _, e := s.projectRoles(ctx, tx, actor, command.AccessProjectScope); e != nil {
			return e
		}
		at := s.options.Project.now().UTC()
		r, value := models4datatug.NewAccessAgentRecord(command.SpaceID, id)
		*value = models4datatug.AccessAgent{ProjectID: command.ProjectID, Name: command.Name, RegisteredBy: actor.Subject,
			RegisteredByRealm: actor.Subject.Realm, RegisteredByID: actor.Subject.ID, State: models4datatug.AccessAgentActive, CreatedAt: at, UpdatedAt: at, Revision: 1}
		if e := tx.Insert(ctx, r); e != nil {
			return e
		}
		agent := s.agentSubject(id)
		if e := s.event(ctx, tx, command.SpaceID, eventID, command.ProjectID, "", "", "agent.registered", actor, 1, at, withAgent(agent, actor.Subject)); e != nil {
			return e
		}
		result = agentView(id, value, agent)
		return s.currentActor(actor, false)
	})
	if err == nil {
		err = s.currentActor(actor, false)
	}
	if err != nil {
		return AccessAgentView{}, err
	}
	return result, nil
}

// ListAccessAgents lists the agents the caller registered in the project.
func (s *AccessControlService) ListAccessAgents(ctx context.Context, actor AccessActor, scope AccessProjectScope) (AccessAgentList, error) {
	actor = snapshotAccessActor(actor)
	result := AccessAgentList{Agents: []AccessAgentView{}}
	if err := s.admit(ctx, actor, scope, false); err != nil {
		return result, err
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	err := s.options.Project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		result.Agents = []AccessAgentView{}
		if _, _, e := s.projectRoles(ctx, tx, actor, scope); e != nil {
			return e
		}
		query := dal.From(models4datatug.AccessAgentsCollection(scope.SpaceID)).NewQuery().WhereField("projectId", dal.Equal, scope.ProjectID).
			WhereField("registeredByRealm", dal.Equal, actor.Subject.Realm).WhereField("registeredById", dal.Equal, actor.Subject.ID)
		reader, e := tx.ExecuteQueryToRecordsReader(ctx, query.OrderBy(dal.Ascending(dal.DocumentID())).Limit(accessAgentLimit+1).SelectIntoRecord(func() record.Record {
			return record.NewRecordWithIncompleteKey("accessAgents", reflect.String, new(models4datatug.AccessAgent))
		}))
		if e != nil {
			return e
		}
		defer func() { _ = reader.Close() }()
		rows, e := dal.ReadAllToRecords(ctx, reader)
		if e != nil {
			return e
		}
		if len(rows) > accessAgentLimit {
			return ErrAccessControlUnavailable
		}
		for _, row := range rows {
			id, _ := row.Key().ID.(string)
			value, e := s.loadAgent(ctx, tx, actor, scope, id)
			if e != nil {
				return e
			}
			result.Agents = append(result.Agents, agentView(id, value, s.agentSubject(id)))
		}
		result.ServerTime = s.options.Project.now().UTC()
		return s.currentActor(actor, false)
	})
	if err == nil {
		err = s.currentActor(actor, false)
	}
	if err != nil {
		return AccessAgentList{Agents: []AccessAgentView{}}, err
	}
	return result, nil
}

// DisableAccessAgent stops the agent at once: a disabled agent cannot be bound,
// so it can neither read nor file requests.
func (s *AccessControlService) DisableAccessAgent(ctx context.Context, actor AccessActor, command AccessAgentStateCommand) (AccessAgentView, error) {
	actor = snapshotAccessActor(actor)
	var result AccessAgentView
	if err := s.admit(ctx, actor, command.AccessProjectScope, false); err != nil {
		return result, err
	}
	if command.ExpectedRevision < 1 {
		return result, ErrAccessControlInvalid
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	eventID, err := s.newID(ctx)
	if err != nil {
		return result, err
	}
	err = s.options.Project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		value, e := s.loadAgent(ctx, tx, actor, command.AccessProjectScope, command.AgentID)
		if e != nil {
			return e
		}
		if value.Revision != command.ExpectedRevision || value.State != models4datatug.AccessAgentActive {
			return ErrAccessControlConflict
		}
		at := s.options.Project.now().UTC()
		value.State, value.UpdatedAt, value.Revision = models4datatug.AccessAgentDisabled, at, value.Revision+1
		r, saved := models4datatug.NewAccessAgentRecord(command.SpaceID, command.AgentID)
		*saved = *value
		if e = tx.Set(ctx, r); e != nil {
			return e
		}
		agent := s.agentSubject(command.AgentID)
		if e = s.event(ctx, tx, command.SpaceID, eventID, command.ProjectID, "", "", "agent.disabled", actor, value.Revision, at, withAgent(agent, actor.Subject)); e != nil {
			return e
		}
		result = agentView(command.AgentID, value, agent)
		return s.currentActor(actor, false)
	})
	if err == nil {
		err = s.currentActor(actor, false)
	}
	if err != nil {
		return AccessAgentView{}, err
	}
	return result, nil
}

// loadAgent reads an agent the actor registered in the scope's project.
func (s *AccessControlService) loadAgent(ctx context.Context, tx dal.ReadTransaction, actor AccessActor, scope AccessProjectScope, id string) (*models4datatug.AccessAgent, error) {
	if models4datatug.ValidateSharedProjectIdentifier(id) != nil {
		return nil, ErrAccessControlDenied
	}
	r, value := models4datatug.NewAccessAgentRecord(scope.SpaceID, id)
	if err := tx.Get(ctx, r); err != nil || value.ProjectID != scope.ProjectID || value.RegisteredBy != actor.Subject ||
		value.RegisteredByRealm != actor.Subject.Realm || value.RegisteredByID != actor.Subject.ID || !strings.HasPrefix(id, "ag-") ||
		(value.State != models4datatug.AccessAgentActive && value.State != models4datatug.AccessAgentDisabled) || value.Revision < 1 {
		return nil, keepTxAbort(ErrAccessControlDenied, err)
	}
	return value, nil
}

// bindAgent derives the agent subject for an agent route. Without an agent ID
// the agent acts for the caller (same ID, kind agent); with one, it must be an
// active agent the caller registered in this project.
func (s *AccessControlService) bindAgent(ctx context.Context, tx dal.ReadTransaction, actor AccessActor, scope AccessProjectScope) (dataaccess.Subject, error) {
	if actor.AgentID == "" {
		return actor.AgentSubject(), nil
	}
	value, err := s.loadAgent(ctx, tx, actor, scope, actor.AgentID)
	if err != nil {
		return dataaccess.Subject{}, err
	}
	if value.State != models4datatug.AccessAgentActive {
		return dataaccess.Subject{}, ErrAccessControlDenied
	}
	return s.agentSubject(actor.AgentID), nil
}

func withAgent(agent, user dataaccess.Subject) func(*models4datatug.AccessEvent) {
	return func(e *models4datatug.AccessEvent) {
		e.Agent, e.AgentUser = &agent, &user
	}
}

// storedAgentUserMatches binds the stored agent-user index to the grant.
func storedAgentUserMatches(value models4datatug.AccessGrant) bool {
	if value.Grant.AgentUser == nil {
		return value.Grant.Subject.Kind == dataaccess.User && value.AgentUserRealm == "" && value.AgentUserID == ""
	}
	return value.AgentUserRealm == value.Grant.AgentUser.Realm && value.AgentUserID == value.Grant.AgentUser.ID
}

// agentGrantVisibleToReviewer hides an agent's request from approvers until its
// user forwards it (D25); the agent's user always sees it.
func agentGrantVisibleToReviewer(actor AccessActor, grant dataaccess.Grant) bool {
	return grant.AgentUser == nil || grant.Forwarded != nil || *grant.AgentUser == actor.Subject
}

// ownAgentSelfApprovalOff is the production floor for own-agent decisions.
func (s *AccessControlService) ownAgentSelfApprovalOff(policy *models4datatug.AccessProtection) bool {
	return policy.Protection.Environment == "production" && (!s.options.AllowSelfApproval || !policy.AllowSelfApproval)
}

func (s *AccessControlService) agentGrantView(actor AccessActor, grant dataaccess.Grant, state dataaccess.GrantState, policy *models4datatug.AccessProtection, roles []string, at time.Time, enabled bool) AccessGrantView {
	proof := enabled && s.validProof(actor, at)
	open := state == dataaccess.Requested || state == dataaccess.Approved
	view := AccessGrantView{Grant: grant, EffectiveState: state}
	if *grant.AgentUser == actor.Subject {
		view.ForOwnAgent = true
		view.CanRevoke = open
		view.CanForward = state == dataaccess.Requested && grant.Forwarded == nil
		view.CanRefuse = state == dataaccess.Requested && proof
		return view
	}
	delegated := proof && s.delegationSeconds(policy, roles, false) > 0
	view.CanApprove = state == dataaccess.Requested && delegated && grant.Forwarded != nil
	view.CanRefuse = view.CanApprove
	view.CanRevoke = delegated && (state == dataaccess.Approved || open && grant.Forwarded != nil)
	return view
}

// RequestAgentAccess files the agent's self-request (D23 path 1): subject and
// requester are the agent, and its user is server-set. It reaches only that
// user until forwarded.
func (s *AccessControlService) RequestAgentAccess(ctx context.Context, actor AccessActor, command AccessRequestCommand) (AccessGrantView, error) {
	return s.requestAccess(ctx, actor, command, true)
}

// ListAgentRequests is the agent user's inbox: their agents' requests on one
// connection, with what they may do about each (D25, D27).
func (s *AccessControlService) ListAgentRequests(ctx context.Context, actor AccessActor, scope AccessConnectionScope) (AccessGrantList, error) {
	actor = snapshotAccessActor(actor)
	result := AccessGrantList{Grants: []AccessGrantView{}}
	if err := s.admit(ctx, actor, scope.AccessProjectScope, false); err != nil {
		return result, err
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	err := s.options.Project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		result.Grants = []AccessGrantView{}
		user, err := s.resolveUserInTx(ctx, tx, actor, scope)
		if err != nil {
			return err
		}
		subject := actor.Subject
		values, err := s.selectAccessGrants(ctx, tx, actor, scope, &grantSelector{realmField: "agentUserRealm", idField: "agentUserId", subject: subject,
			keep: func(g dataaccess.Grant) bool { return g.AgentUser != nil && *g.AgentUser == subject }})
		if err != nil {
			return err
		}
		enabled, err := s.spaceDecisionsEnabled(ctx, tx, scope.SpaceID)
		if err != nil {
			return err
		}
		at := s.options.Project.now().UTC()
		result.ServerTime = at
		for _, value := range values {
			if !accessSameFingerprint(value.Fingerprint, user.connection.Fingerprint) {
				return ErrAccessControlDenied
			}
			view := s.grantView(actor, value, user.policy, user.roles, at, enabled)
			if view.EffectiveState == dataaccess.Requested {
				path := s.ownAgentPath(user, value.Grant.Scope)
				view.CanApprove = view.CanRefuse && path.allowed && !s.ownAgentSelfApprovalOff(user.policy)
				view.AgentUserLacksAccess = !path.covered
			}
			result.Grants = append(result.Grants, view)
		}
		return s.currentActor(actor, false)
	})
	if err == nil {
		err = s.currentActor(actor, false)
	}
	if err != nil {
		return AccessGrantList{Grants: []AccessGrantView{}}, err
	}
	return result, nil
}

// ownAgentDecisionPath is how the agent's user may approve: by approval
// authority over the scope, or by their own access to it (D27). covered
// reports whether the user can read every covered object now; an approval
// made without it is dormant until the user can (D28, FQ-1).
type ownAgentDecisionPath struct {
	authority, covered, allowed bool
	maximum                     time.Duration
}

func (s *AccessControlService) ownAgentPath(user *userResolution, scope dataaccess.GrantScope) ownAgentDecisionPath {
	var path ownAgentDecisionPath
	path.covered, _ = dataaccess.Covers(user.projected, scope)
	seconds := s.delegationSeconds(user.policy, user.roles, false)
	path.authority = seconds > 0
	path.allowed = path.authority || path.covered
	if !path.authority {
		// An approval made on access alone runs at most the connection's
		// default maximum per decision (D28, FQ-5; orchestrator default).
		seconds = min(s.options.MaxReadSeconds, user.policy.Protection.MaxDuration[string(dataaccess.DataRead)])
	}
	path.maximum = time.Duration(seconds) * time.Second
	return path
}

// ForwardAccess hands the agent's request on to approvers (D25). It is not a
// decision; only the agent's user may forward, once.
func (s *AccessControlService) ForwardAccess(ctx context.Context, actor AccessActor, command AccessForwardCommand) (AccessGrantView, error) {
	actor = snapshotAccessActor(actor)
	var result AccessGrantView
	if err := s.admit(ctx, actor, command.AccessProjectScope, false); err != nil {
		return result, err
	}
	if command.ExpectedRevision < 1 || (command.Note != "" && !accessText(command.Note, 256)) {
		return result, ErrAccessControlInvalid
	}
	// Only the person, signed in on the web, forwards: an agent holding its
	// user's CLI token must not pass its own request to approvers (D25).
	if actor.CredentialFamily != AccessCredentialFirebase {
		return result, ErrAccessControlDenied
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	eventID, err := s.newID(ctx)
	if err != nil {
		return result, err
	}
	err = s.options.Project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if _, _, e := s.projectRoles(ctx, tx, actor, command.AccessProjectScope); e != nil {
			return e
		}
		stored, e := s.loadGrant(ctx, tx, actor, command.AccessProjectScope, command.GrantID)
		if e != nil {
			return e
		}
		g := &stored.Grant
		if g.AgentUser == nil || *g.AgentUser != actor.Subject {
			return ErrAccessControlDenied
		}
		scope := AccessConnectionScope{AccessProjectScope: command.AccessProjectScope, ConnectionID: stored.CatalogConnectionID}
		connection, e := s.connection(ctx, tx, scope)
		if e != nil {
			return e
		}
		policy, e := s.protection(ctx, tx, scope, connection)
		if e != nil || !accessSameFingerprint(stored.Fingerprint, connection.Fingerprint) {
			return ErrAccessControlDenied
		}
		at := s.options.Project.now().UTC()
		if g.Revision != command.ExpectedRevision || g.State != dataaccess.Requested || g.Forwarded != nil || !at.Before(s.grantExpiry(*stored, policy)) {
			return ErrAccessControlConflict
		}
		g.Forwarded = &dataaccess.Forwarding{By: actor.Subject, At: at, Note: command.Note}
		g.Revision++
		r, saved := models4datatug.NewAccessGrantRecord(command.SpaceID, command.GrantID)
		*saved = *stored
		if e = persistAccessGrant(ctx, tx, r, saved, false); e != nil {
			return e
		}
		if e = s.event(ctx, tx, command.SpaceID, eventID, command.ProjectID, connection.ID, command.GrantID, "access.forwarded", actor, g.Revision, at, withAgent(g.Subject, actor.Subject)); e != nil {
			return e
		}
		result = s.grantView(actor, *stored, policy, nil, at, false)
		return s.currentActor(actor, false)
	})
	if err == nil {
		err = s.currentActor(actor, false)
	}
	if err != nil {
		return AccessGrantView{}, err
	}
	return result, nil
}

// applyOwnAgentDecision is the agent user's decision on their own agent's
// request (D25, D27, D28): decline always; approve by authority or access,
// never on production with self-approval off. The decision is flagged, and
// dormant when the user cannot read the scope now.
func (s *AccessControlService) applyOwnAgentDecision(ctx context.Context, tx dal.ReadTransaction, actor AccessActor, command AccessDecisionCommand, stored *models4datatug.AccessGrant, state dataaccess.GrantState, at time.Time) error {
	g := &stored.Grant
	scope := AccessConnectionScope{AccessProjectScope: command.AccessProjectScope, ConnectionID: stored.CatalogConnectionID}
	user, err := s.resolveUserInTx(ctx, tx, actor, scope)
	if err != nil {
		return err
	}
	if !at.Before(s.grantExpiry(*stored, user.policy)) {
		return ErrAccessControlConflict
	}
	switch state {
	case dataaccess.Revoked:
		if g.State != dataaccess.Requested && g.State != dataaccess.Approved {
			return ErrAccessControlConflict
		}
		if g.State == dataaccess.Requested {
			state = dataaccess.Withdrawn
		}
		g.State, g.Revision = state, g.Revision+1
		return s.currentActor(actor, false)
	case dataaccess.Refused, dataaccess.Approved:
		if g.State != dataaccess.Requested {
			return ErrAccessControlConflict
		}
	}
	enabled, gateErr := s.spaceDecisionsEnabled(ctx, tx, command.SpaceID)
	if gateErr != nil || !enabled || !s.validProof(actor, at) {
		return keepTxAbort(ErrAccessControlDenied, gateErr)
	}
	if state == dataaccess.Refused {
		g.Decision = &dataaccess.Decision{By: actor.Subject, At: at, Note: command.Note, ByAgentUser: true}
		g.State, g.Revision = state, g.Revision+1
		return s.currentActor(actor, true)
	}
	if s.ownAgentSelfApprovalOff(user.policy) {
		return OwnAgentSelfApprovalOff
	}
	path := s.ownAgentPath(user, g.Scope)
	if !path.allowed {
		return ErrAccessControlDenied
	}
	originalExpiry := g.ExpiresAt
	expiry := originalExpiry
	if command.ExpiresAt != nil {
		if !command.ExpiresAt.After(at) || command.ExpiresAt.After(expiry) {
			return ErrAccessControlInvalid
		}
		expiry = command.ExpiresAt.UTC()
	}
	g.ExpiresAt = minAccessTime(expiry, at.Add(path.maximum), s.grantExpiry(*stored, user.policy))
	g.Decision = &dataaccess.Decision{By: actor.Subject, At: at, Note: command.Note, Narrowed: !g.ExpiresAt.Equal(originalExpiry), ForOwnAgent: true, Dormant: !path.covered}
	g.State, g.Revision = state, g.Revision+1
	return nil
}

func ownAgentDecisionEvent(g dataaccess.Grant) func(*models4datatug.AccessEvent) {
	return func(e *models4datatug.AccessEvent) {
		agent, user := g.Subject, *g.AgentUser
		e.Agent, e.AgentUser = &agent, &user
		if g.Decision != nil && g.Decision.By == user && (g.State == dataaccess.Approved || g.State == dataaccess.Refused) {
			e.ForOwnAgent, e.Dormant, e.ByAgentUser = g.Decision.ForOwnAgent, g.Decision.Dormant, g.Decision.ByAgentUser
		}
	}
}

// ResolveAgentAccessWithExactSnapshot is the agent's authority on one
// connection: its own approvals and its user's fresh resolution, which Core
// intersects at every authorization (D27). A dormant own-agent approval that
// the user can now back takes effect here, once (D28, FQ-1).
func (s *AccessControlService) ResolveAgentAccessWithExactSnapshot(ctx context.Context, actor AccessActor, scope AccessConnectionScope) (dataaccess.Resolution, *dataaccess.ExactReadSnapshot, int64, error) {
	actor = snapshotAccessActor(actor)
	if err := s.admit(ctx, actor, scope.AccessProjectScope, false); err != nil {
		return dataaccess.Resolution{}, nil, 0, err
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	session, err := s.liveAgentSession(ctx, actor, scope.AccessProjectScope)
	if err != nil {
		return dataaccess.Resolution{}, nil, 0, err
	}
	result, snapshot, generation, waking, err := s.resolveAgentOnce(ctx, actor, scope, session)
	if len(waking) == 0 || err != nil {
		return result, snapshot, generation, err
	}
	for _, grant := range waking {
		if err = s.markAgentGrantEffective(ctx, actor, scope, grant); err != nil {
			return dataaccess.Resolution{}, nil, 0, err
		}
	}
	// Resolve again so this answer already carries the woken grants' new
	// revision; repeating it is harmless, as each grant wakes once.
	result, snapshot, generation, _, err = s.resolveAgentOnce(ctx, actor, scope, session)
	return result, snapshot, generation, err
}

func (s *AccessControlService) resolveAgentOnce(ctx context.Context, actor AccessActor, scope AccessConnectionScope, session *dataaccess.AgentSession) (dataaccess.Resolution, *dataaccess.ExactReadSnapshot, int64, []dataaccess.Grant, error) {
	var result dataaccess.Resolution
	var snapshot *dataaccess.ExactReadSnapshot
	var generation int64
	var waking []dataaccess.Grant
	err := s.options.Project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		waking = nil
		user, err := s.resolveUserInTx(ctx, tx, actor, scope)
		if err != nil {
			return err
		}
		agent, err := s.bindAgent(ctx, tx, actor, scope.AccessProjectScope)
		if err != nil {
			return err
		}
		if err = sessionStillActive(ctx, tx, scope.SpaceID, session); err != nil {
			return err
		}
		owner := actor.Subject
		values, err := s.selectAccessGrants(ctx, tx, actor, scope, &grantSelector{realmField: "subjectRealm", idField: "subjectId", subject: agent,
			keep: func(g dataaccess.Grant) bool {
				return g.Subject == agent && g.AgentUser != nil && *g.AgentUser == owner
			}})
		if err != nil {
			return err
		}
		grants := []dataaccess.Grant{}
		for _, value := range values {
			grant := value.Grant
			if !accessSameFingerprint(value.Fingerprint, user.connection.Fingerprint) {
				return ErrAccessControlDenied
			}
			grant.ExpiresAt = s.grantExpiry(value, user.policy)
			if grant.State != dataaccess.Approved || !grant.ExpiresAt.After(user.raw.ServerTime) {
				continue
			}
			// A "This session" approval travels only with its own live session.
			if grant.Lifetime == dataaccess.LifetimeSession && (session == nil || grant.AgentSessionID != session.ID) {
				continue
			}
			// Like a self-approved grant, an own-agent approval confers nothing
			// while the production floor would refuse it now (D28, FQ-3).
			if grant.Decision != nil && grant.Decision.ForOwnAgent && s.ownAgentSelfApprovalOff(user.policy) {
				continue
			}
			grants = append(grants, grant)
			if grant.Decision != nil && grant.Decision.Dormant && grant.EffectiveAt == nil {
				if covered, _ := dataaccess.Covers(user.projected, grant.Scope); covered {
					waking = append(waking, value.Grant)
				}
			}
		}
		raw := user.raw
		raw.Grants = AgentUserGrants(raw.Grants)
		result, err = dataaccess.ProjectAgentResolution(ctx, raw, agent, grants, user.snapshot)
		if err != nil {
			return ErrAccessControlDenied
		}
		result.AgentSession = session
		snapshot, generation = user.snapshot, user.generation
		return s.currentActor(actor, false)
	})
	if err == nil {
		err = s.currentActor(actor, false)
	}
	if err != nil {
		return dataaccess.Resolution{}, nil, 0, nil, err
	}
	return result, snapshot, generation, waking, nil
}

// markAgentGrantEffective sets the one-time effectiveAt inside the grant's
// revision compare-and-set and writes access.agent_grant.effective once: the
// event ID derives from the grant ID, so concurrent first reads write one.
func (s *AccessControlService) markAgentGrantEffective(ctx context.Context, actor AccessActor, scope AccessConnectionScope, seen dataaccess.Grant) error {
	return s.options.Project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		stored, err := s.loadGrant(ctx, tx, actor, scope.AccessProjectScope, seen.ID)
		if err != nil {
			return err
		}
		g := &stored.Grant
		if g.EffectiveAt != nil {
			return nil
		}
		if g.Revision != seen.Revision || g.State != dataaccess.Approved || g.Decision == nil || !g.Decision.Dormant {
			// It moved on (revoked, decided again): nothing wakes; the next
			// resolution reads it as it is now.
			return nil
		}
		at := s.options.Project.now().UTC()
		g.EffectiveAt = &at
		g.Revision++
		r, saved := models4datatug.NewAccessGrantRecord(scope.SpaceID, g.ID)
		*saved = *stored
		if err = persistAccessGrant(ctx, tx, r, saved, false); err != nil {
			return err
		}
		digest := sha256.Sum256([]byte("access.agent_grant.effective\x00" + g.ID))
		key := g.ID + "@" + at.Format(time.RFC3339Nano)
		return s.event(ctx, tx, scope.SpaceID, "eff-"+hex.EncodeToString(digest[:16]), scope.ProjectID, g.Scope.Connection, g.ID, "access.agent_grant.effective", actor, g.Revision, at,
			withAgent(g.Subject, *g.AgentUser), func(e *models4datatug.AccessEvent) { e.Actor, e.IdempotencyKey = g.Subject, key })
	})
}

// AgentUserGrants is the user's side of an agent's resolution: each grant's
// scope, permissions and time only. The reason, case, decision and prior grant
// are the person's, never the agent's, so they never travel with its answer
// (as Core's exact projection already redacts them).
func AgentUserGrants(in []dataaccess.Grant) []dataaccess.Grant {
	out := make([]dataaccess.Grant, len(in))
	for i, g := range in {
		g.Permissions = slices.Clone(g.Permissions)
		g.Scope.Objects = slices.Clone(g.Scope.Objects)
		g.Scope.Requires = slices.Clone(g.Scope.Requires)
		g.Reason, g.CaseRef, g.Decision, g.PriorGrant = "read authority", nil, nil, ""
		out[i] = g
	}
	return out
}

func (s *AccessControlService) agentPendingWithinLimit(ctx context.Context, tx dal.ReadTransaction, actor AccessActor, scope AccessConnectionScope, policy *models4datatug.AccessProtection, at time.Time) error {
	user := actor.Subject
	values, err := s.selectAccessGrants(ctx, tx, actor, scope, &grantSelector{realmField: "agentUserRealm", idField: "agentUserId", subject: user,
		keep: func(g dataaccess.Grant) bool {
			return g.AgentUser != nil && *g.AgentUser == user && g.State == dataaccess.Requested
		}})
	if err != nil {
		return err
	}
	pending := 0
	for _, value := range values {
		if at.Before(s.grantExpiry(value, policy)) {
			pending++
		}
	}
	if pending >= accessAgentPendingLimit {
		return ErrAccessControlConflict
	}
	return nil
}
