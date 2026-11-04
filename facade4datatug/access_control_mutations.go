package facade4datatug

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

func (s *AccessControlService) SetAccessProtection(ctx context.Context, actor AccessActor, command AccessProtectionCommand) (AccessProtectionView, error) {
	return s.setAccessProtection(ctx, actor, command, nil)
}

func (s *AccessControlService) setAccessProtection(ctx context.Context, actor AccessActor, command AccessProtectionCommand, exact *accessExactTransition) (AccessProtectionView, error) {
	actor = snapshotAccessActor(actor)
	command.Delegations = cloneAccessDelegations(command.Delegations)
	var result AccessProtectionView
	if err := s.admit(ctx, actor, command.AccessProjectScope, true); err != nil {
		return result, err
	}
	ctx, cancel := s.actorContext(ctx, actor, true)
	defer cancel()
	if !accessScopeValid(command.AccessConnectionScope) || command.ExpectedRevision < 0 || command.ExpectedRevision == int64(^uint64(0)>>1) ||
		(command.ReadPosture != dataaccess.ReadAll && command.ReadPosture != dataaccess.ReadNone && (exact == nil || command.ReadPosture != dataaccess.ReadExact)) ||
		command.MaxReadSeconds < 1 || command.MaxReadSeconds > s.options.MaxReadSeconds ||
		(command.AllowSelfApproval && !s.options.AllowSelfApproval) || s.validateDelegations(command.Delegations, command.MaxReadSeconds) != nil {
		return result, ErrAccessControlInvalid
	}
	eventID, err := s.newID(ctx)
	if err != nil {
		return result, err
	}
	err = s.options.Project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		at := s.options.Project.now().UTC()
		enabled, gateErr := s.spaceDecisionsEnabled(ctx, tx, command.SpaceID)
		if gateErr != nil || !enabled || !s.validProof(actor, at) {
			return keepTxAbort(ErrAccessControlDenied, gateErr)
		}
		roles, owner, e := s.projectRoles(ctx, tx, actor, command.AccessProjectScope)
		if e != nil || !owner {
			return ErrAccessControlDenied
		}
		connection, e := s.connection(ctx, tx, command.AccessConnectionScope)
		if e != nil {
			return e
		}
		r, stored := models4datatug.NewAccessProtectionRecord(command.SpaceID, connection.ID)
		e = tx.Get(ctx, r)
		missing := accessMissing(e, r)
		if e != nil && !missing {
			return e
		}

		// Generic legacy writes must never erase a selected or partially stored
		// exact policy, including when a caller supplies the current coarse CAS.
		if exact == nil && !missing && ((stored.Protection.ReadPosture != dataaccess.ReadAll && stored.Protection.ReadPosture != dataaccess.ReadNone) || stored.ExactRead != nil) {
			return ErrAccessControlDenied
		}
		if missing && (!s.options.OwnerBootstrapEnabled || command.ExpectedRevision != 0) {
			return ErrAccessControlDenied
		}
		if !missing && (stored.ProjectID != command.ProjectID || stored.CatalogConnectionID != command.ConnectionID ||
			stored.Protection.Revision != command.ExpectedRevision || !accessSameFingerprint(stored.Protection.Fingerprint, connection.Fingerprint)) {
			return ErrAccessControlConflict
		}
		if e = s.currentActor(actor, true); e != nil {
			return e
		}
		at = s.options.Project.now().UTC()
		prior := *stored
		*stored = models4datatug.AccessProtection{ProjectID: command.ProjectID, CatalogConnectionID: command.ConnectionID,
			Protection: models4datatug.AccessProtectionData{ID: connection.ID, Fingerprint: connection.Fingerprint, Name: command.ConnectionID,
				ReadOnly: true, ReadPosture: command.ReadPosture, AgentRead: dataaccess.AgentInherit,
				MaxDuration: map[string]int{string(dataaccess.DataRead): command.MaxReadSeconds}, Revision: command.ExpectedRevision + 1},
			Delegations: command.Delegations, AllowSelfApproval: command.AllowSelfApproval, UpdatedBy: actor.Subject, UpdatedAt: at}
		if exact != nil {
			var previous *models4datatug.AccessProtection
			if !missing {
				previous = &prior
			}
			if e = s.transitionExactRead(command, connection, previous, stored, exact); e != nil {
				return e
			}
		}
		if e = tx.Set(ctx, r); e != nil {
			return e
		}
		if e = s.event(ctx, tx, command.SpaceID, eventID, command.ProjectID, connection.ID, "", "access.protection.changed", actor, stored.Protection.Revision, at); e != nil {
			return e
		}
		result = s.protectionView(actor, command.AccessConnectionScope, connection, stored, roles, owner, at, true)
		return s.currentActor(actor, true)
	})
	if err == nil {
		err = s.currentActor(actor, true)
	}
	return result, err
}

func (s *AccessControlService) RequestAccess(ctx context.Context, actor AccessActor, command AccessRequestCommand) (AccessGrantView, error) {
	return s.requestAccess(ctx, actor, command, false)
}

// requestAccess files a self-request: for a person, or for the agent bound
// to this verified person (subject = requester = agent, agentUser = person).
func (s *AccessControlService) requestAccess(ctx context.Context, actor AccessActor, command AccessRequestCommand, forAgent bool) (AccessGrantView, error) {
	actor = snapshotAccessActor(actor)
	var result AccessGrantView
	if err := s.admit(ctx, actor, command.AccessProjectScope, false); err != nil {
		return result, err
	}
	if !forAgent && actor.AgentID != "" {
		return result, ErrAccessControlInvalid
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	request := command.Request
	// Freeze every scope slice before validation and any ID/store I/O. A caller
	// retaining its request must never widen a pending exact-object approval.
	request.Permissions = slices.Clone(request.Permissions)
	request.Scope.Requires = slices.Clone(request.Scope.Requires)
	request.Scope.Objects = slices.Clone(request.Scope.Objects)
	session, err := s.requestLifetime(ctx, actor, command.AccessProjectScope, &request, forAgent)
	if err != nil {
		return result, err
	}
	if err := request.ValidateMVP(); err != nil {
		var denial *dataaccess.Denial
		if errors.As(err, &denial) {
			return result, err
		}
		return result, ErrAccessControlInvalid
	}
	if models4datatug.ValidateSharedProjectIdentifier(request.Scope.Connection) != nil || request.PriorGrant != "" && models4datatug.ValidateSharedProjectIdentifier(request.PriorGrant) != nil {
		return result, ErrAccessControlInvalid
	}
	if request.CaseRef != nil {
		caseRef := *request.CaseRef
		request.CaseRef = &caseRef
	}
	id, err := s.newID(ctx)
	if err != nil {
		return result, err
	}
	eventID, err := s.newID(ctx)
	if err != nil {
		return result, err
	}
	err = s.options.Project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		at := s.options.Project.now().UTC()
		roles, _, e := s.projectRoles(ctx, tx, actor, command.AccessProjectScope)
		if e != nil {
			return e
		}
		if e = sessionStillActive(ctx, tx, command.SpaceID, session); e != nil {
			return e
		}
		rp, initial := models4datatug.NewAccessProtectionRecord(command.SpaceID, request.Scope.Connection)
		if e = tx.Get(ctx, rp); e != nil || initial.ProjectID != command.ProjectID {
			return ErrAccessControlDenied
		}
		scope := AccessConnectionScope{AccessProjectScope: command.AccessProjectScope, ConnectionID: initial.CatalogConnectionID}
		connection, e := s.connection(ctx, tx, scope)
		if e != nil {
			return e
		}
		policy, snapshot, e := s.protectionWithExactSnapshot(ctx, tx, scope, connection)
		if e != nil || request.Scope.Connection != connection.ID {
			return ErrAccessControlDenied
		}
		if e = exactRequestEligible(snapshot, request.Scope, request.Permissions); e != nil {
			return e
		}
		maximum := min(s.options.MaxReadSeconds, policy.Protection.MaxDuration[string(dataaccess.DataRead)])
		if !request.ExpiresAt.After(at) || request.ExpiresAt.After(at.Add(time.Duration(maximum)*time.Second)) {
			return ErrAccessControlInvalid
		}
		subject := actor.Subject
		var agentUser *dataaccess.Subject
		if forAgent {
			if subject, e = s.bindAgent(ctx, tx, actor, command.AccessProjectScope); e != nil {
				return e
			}
			user := actor.Subject
			agentUser = &user
			if e = s.agentPendingWithinLimit(ctx, tx, actor, scope, policy, at); e != nil {
				return e
			}
		}
		if request.PriorGrant != "" {
			prior, e := s.loadGrant(ctx, tx, actor, command.AccessProjectScope, request.PriorGrant)
			if e != nil || prior.Grant.Subject != subject || !sameAgentUser(prior.Grant.AgentUser, agentUser) || prior.Grant.Scope.Connection != connection.ID || !accessSameFingerprint(prior.Fingerprint, connection.Fingerprint) ||
				(prior.Grant.State != dataaccess.Refused && prior.Grant.State != dataaccess.Revoked && prior.Grant.State != dataaccess.Withdrawn && at.Before(s.grantExpiry(*prior, policy))) {
				return ErrAccessControlDenied
			}
		}
		if e = s.currentActor(actor, false); e != nil {
			return e
		}
		at = s.options.Project.now().UTC()
		if !request.ExpiresAt.After(at) {
			return ErrAccessControlInvalid
		}
		enabled, gateErr := s.spaceDecisionsEnabled(ctx, tx, command.SpaceID)
		if gateErr != nil {
			return gateErr
		}
		r, stored := models4datatug.NewAccessGrantRecord(command.SpaceID, id)
		*stored = models4datatug.AccessGrant{ProjectID: command.ProjectID, CatalogConnectionID: scope.ConnectionID,
			SubjectRealm: subject.Realm, SubjectID: grantStorageSubjectID(subject), Fingerprint: connection.Fingerprint, CreatedAt: at,
			Grant: dataaccess.Grant{ID: id, Subject: subject, RequestedBy: subject, Permissions: request.Permissions,
				Scope: request.Scope, Reason: request.Reason, CaseRef: request.CaseRef, ExpiresAt: request.ExpiresAt.UTC(),
				State: dataaccess.Requested, PriorGrant: request.PriorGrant, Revision: 1, AgentUser: agentUser, Lifetime: request.Lifetime}}
		var options []func(*models4datatug.AccessEvent)
		if agentUser != nil {
			stored.AgentUserRealm, stored.AgentUserID = agentUser.Realm, agentUser.ID
			if session != nil {
				stored.Grant.AgentSessionID, stored.AgentSessionID = session.ID, session.ID
			}
			options = append(options, withAgent(subject, *agentUser), func(e *models4datatug.AccessEvent) { e.Actor = subject }, withLifetime(stored.Grant))
		}
		if e = persistAccessGrant(ctx, tx, r, stored, true); e != nil {
			return e
		}
		if e = s.event(ctx, tx, command.SpaceID, eventID, command.ProjectID, connection.ID, id, "access.requested", actor, 1, at, options...); e != nil {
			return e
		}
		result = s.grantView(actor, *stored, policy, roles, at, enabled)
		return s.currentActor(actor, false)
	})
	if err == nil {
		err = s.currentActor(actor, false)
	}
	return result, err
}

func (s *AccessControlService) DecideAccess(ctx context.Context, actor AccessActor, command AccessDecisionCommand, state dataaccess.GrantState) (AccessGrantView, error) {
	actor = snapshotAccessActor(actor)
	if command.ExpiresAt != nil {
		expiry := *command.ExpiresAt
		command.ExpiresAt = &expiry
	}
	var result AccessGrantView
	if err := s.admit(ctx, actor, command.AccessProjectScope, state != dataaccess.Revoked); err != nil {
		return result, err
	}
	ctx, cancel := s.actorContext(ctx, actor, state != dataaccess.Revoked || s.validProof(actor, s.options.Project.now().UTC()))
	defer cancel()
	if models4datatug.ValidateSharedProjectIdentifier(command.GrantID) != nil || command.ExpectedRevision < 1 ||
		(command.Note != "" && !accessText(command.Note, 256)) ||
		(state != dataaccess.Approved && state != dataaccess.Refused && state != dataaccess.Revoked) ||
		(state != dataaccess.Approved && command.ExpiresAt != nil) {
		return result, ErrAccessControlInvalid
	}
	eventID, err := s.newID(ctx)
	if err != nil {
		return result, err
	}
	needsProof := state != dataaccess.Revoked
	err = s.options.Project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		at := s.options.Project.now().UTC()
		roles, _, e := s.projectRoles(ctx, tx, actor, command.AccessProjectScope)
		if e != nil {
			return e
		}
		stored, e := s.loadGrant(ctx, tx, actor, command.AccessProjectScope, command.GrantID)
		if e != nil {
			return e
		}
		scope := AccessConnectionScope{AccessProjectScope: command.AccessProjectScope, ConnectionID: stored.CatalogConnectionID}
		connection, e := s.connection(ctx, tx, scope)
		if e != nil {
			return e
		}
		policy, snapshot, e := s.protectionWithExactSnapshot(ctx, tx, scope, connection)
		if e != nil || !accessSameFingerprint(stored.Fingerprint, connection.Fingerprint) {
			return ErrAccessControlDenied
		}
		if stored.Grant.Revision != command.ExpectedRevision {
			return ErrAccessControlConflict
		}
		if state == dataaccess.Approved {
			if e = exactRequestEligible(snapshot, stored.Grant.Scope, stored.Grant.Permissions); e != nil {
				return e
			}
			// A "This session" request is decided only while its session lives.
			if e = sessionGrantDecidable(ctx, tx, command.SpaceID, stored.Grant, at); e != nil {
				return e
			}
		}
		own := stored.Grant.AgentUser != nil && *stored.Grant.AgentUser == actor.Subject
		if own {
			e = s.applyOwnAgentDecision(ctx, tx, actor, command, stored, state, at)
		} else if stored.Grant.AgentUser != nil && stored.Grant.Forwarded == nil && (state != dataaccess.Revoked || stored.Grant.State != dataaccess.Approved) {
			// Approvers decide nothing of an agent's request until its user
			// forwards it; revoking an approved one is always open to them.
			e = ErrAccessControlDenied
		} else {
			e = s.applyDecision(ctx, tx, actor, command, stored, policy, roles, state, at)
		}
		if e != nil {
			return e
		}
		needsProof = state != dataaccess.Revoked || actor.Subject != stored.Grant.Subject && !own
		at = s.options.Project.now().UTC()
		r, saved := models4datatug.NewAccessGrantRecord(command.SpaceID, command.GrantID)
		*saved = *stored
		if e = persistAccessGrant(ctx, tx, r, saved, false); e != nil {
			return e
		}
		var options []func(*models4datatug.AccessEvent)
		if stored.Grant.AgentUser != nil {
			options = append(options, ownAgentDecisionEvent(stored.Grant), withLifetime(stored.Grant))
		}
		if e = s.event(ctx, tx, command.SpaceID, eventID, command.ProjectID, connection.ID, command.GrantID, "access."+string(stored.Grant.State), actor, stored.Grant.Revision, at, options...); e != nil {
			return e
		}
		result = s.grantView(actor, *stored, policy, roles, at, needsProof)
		return s.currentActor(actor, needsProof)
	})
	if err == nil {
		err = s.currentActor(actor, needsProof)
	}
	return result, err
}

func (s *AccessControlService) applyDecision(ctx context.Context, tx dal.ReadTransaction, actor AccessActor, command AccessDecisionCommand, stored *models4datatug.AccessGrant, policy *models4datatug.AccessProtection, roles []string, state dataaccess.GrantState, at time.Time) error {
	g := &stored.Grant
	self := actor.Subject == g.Subject
	if !at.Before(s.grantExpiry(*stored, policy)) || (g.State != dataaccess.Requested && (state != dataaccess.Revoked || g.State != dataaccess.Approved)) {
		return ErrAccessControlConflict
	}
	if state == dataaccess.Revoked && self {
		if g.State == dataaccess.Requested {
			state = dataaccess.Withdrawn
		}
	} else {
		enabled, gateErr := s.spaceDecisionsEnabled(ctx, tx, command.SpaceID)
		if gateErr != nil || !enabled || !s.validProof(actor, at) || s.delegationSeconds(policy, roles, self && state != dataaccess.Revoked) == 0 {
			return keepTxAbort(ErrAccessControlDenied, gateErr)
		}
		member := g.Subject
		if g.AgentUser != nil {
			// An agent is never a project member: its user must still be one.
			member = *g.AgentUser
		}
		if _, _, err := s.projectRoles(ctx, tx, AccessActor{Subject: member}, command.AccessProjectScope); err != nil {
			return err
		}
	}
	if err := s.currentActor(actor, state != dataaccess.Revoked && state != dataaccess.Withdrawn || !self); err != nil {
		return err
	}
	at = s.options.Project.now().UTC()
	if !at.Before(s.grantExpiry(*stored, policy)) {
		return ErrAccessControlConflict
	}
	switch state {
	case dataaccess.Approved:
		originalExpiry := g.ExpiresAt
		expiry := originalExpiry
		if command.ExpiresAt != nil {
			if !command.ExpiresAt.After(at) || command.ExpiresAt.After(expiry) {
				return ErrAccessControlInvalid
			}
			expiry = command.ExpiresAt.UTC()
		}
		maximum := time.Duration(s.delegationSeconds(policy, roles, self)) * time.Second
		g.ExpiresAt = minAccessTime(expiry, at.Add(maximum), stored.CreatedAt.Add(time.Duration(min(s.options.MaxReadSeconds, policy.Protection.MaxDuration[string(dataaccess.DataRead)]))*time.Second))
		g.Decision = &dataaccess.Decision{By: actor.Subject, At: at, Note: command.Note, Self: self, Narrowed: !g.ExpiresAt.Equal(originalExpiry)}
	case dataaccess.Refused:
		g.Decision = &dataaccess.Decision{By: actor.Subject, At: at, Note: command.Note, Self: self}
	}
	g.State, g.Revision = state, g.Revision+1
	return nil
}

func minAccessTime(first time.Time, others ...time.Time) time.Time {
	for _, value := range others {
		if value.Before(first) {
			first = value
		}
	}
	return first
}

func persistAccessGrant(ctx context.Context, tx dal.ReadwriteTransaction, r record.Record, value *models4datatug.AccessGrant, insert bool) error {
	if err := value.EncodeGrant(); err != nil {
		return err
	}
	if insert {
		return tx.Insert(ctx, r)
	}
	return tx.Set(ctx, r)
}

func sameAgentUser(a, b *dataaccess.Subject) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
