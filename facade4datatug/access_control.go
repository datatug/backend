package facade4datatug

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

// AccessControlService is an additive, dormant read-grant control plane.
// Its independent decision gate is off unless explicitly configured by a host.
type AccessControlService struct {
	options           AccessControlOptions
	exactBindings     map[AccessConnectionScope]AccessExactReadBinding
	decisionOperators map[string][]dataaccess.Subject
}

func NewAccessControlService(options AccessControlOptions) (*AccessControlService, error) {
	project := options.Project
	if project == nil || sharedProjectPortAbsent(project.db) || project.now == nil || sharedProjectPortAbsent(project.ids) ||
		project.ownerLinks == nil || sharedProjectPortAbsent(project.ownerLinks.contacts) || sharedProjectPortAbsent(options.Connections) ||
		!accessText(options.Realm, 256) || options.MaxReadSeconds < 1 || options.MaxReadSeconds > 3600 {
		return nil, ErrAccessControlUnavailable
	}
	if sharedProjectPortAbsent(options.IDs) {
		options.IDs = project.ids
	}
	bindings, err := snapshotExactReadBindings(options.ExactReadBindings)
	if err != nil {
		return nil, err
	}
	operators, err := snapshotDecisionOperators(options.DecisionOperators, options.Realm)
	if err != nil {
		return nil, err
	}
	options.DecisionOperators = nil
	options.ExactReadBindings = nil
	return &AccessControlService{options: options, exactBindings: bindings, decisionOperators: operators}, nil
}

func accessText(value string, limit int) bool {
	return value != "" && len(value) <= limit && utf8.ValidString(value) && strings.TrimSpace(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
}

func (s *AccessControlService) admit(ctx context.Context, actor AccessActor, scope AccessProjectScope, decision bool) error {
	if s == nil || sharedProjectPortAbsent(ctx) {
		return ErrAccessControlUnavailable
	}
	if models4datatug.ValidateSharedProjectIdentifier(scope.SpaceID) != nil || models4datatug.ValidateSharedProjectIdentifier(scope.ProjectID) != nil {
		return ErrAccessControlInvalid
	}
	if actor.Subject.Validate() != nil || actor.Subject.Kind != dataaccess.User || actor.Subject.Realm != s.options.Realm || !actor.ValidUntil.After(s.options.Project.now().UTC()) {
		return ErrAccessControlDenied
	}
	if (actor.CredentialFamily != AccessCredentialFirebase && actor.CredentialFamily != AccessCredentialProductDelegation) || actor.CredentialFamily == AccessCredentialProductDelegation && (actor.Decision != nil || !accessText(actor.ClientID, 256)) {
		return ErrAccessControlDenied
	}
	if decision && (!s.options.DecisionsEnabled || !s.validProof(actor, s.options.Project.now().UTC())) {
		return ErrAccessControlDenied
	}
	return ctx.Err()
}

func (s *AccessControlService) validProof(actor AccessActor, now time.Time) bool {
	p := actor.Decision
	return actor.CredentialFamily == AccessCredentialFirebase && p != nil && accessText(p.BindingID, 256) && p.BindingRevision > 0 && !p.AuthTime.IsZero() &&
		!p.AuthTime.After(now) && now.Before(p.AuthTime.Add(5*time.Minute)) && now.Before(p.ValidUntil) &&
		!p.ValidUntil.After(p.AuthTime.Add(5*time.Minute)) && !p.ValidUntil.After(actor.ValidUntil)
}

func (s *AccessControlService) currentActor(actor AccessActor, decision bool) error {
	at := s.options.Project.now().UTC()
	if !actor.ValidUntil.After(at) || decision && !s.validProof(actor, at) {
		return ErrAccessControlDenied
	}
	return nil
}

// Bound the transaction's commit as well as its callback. Relative duration
// uses the same trusted clock as admission; tests may inject that clock.
func (s *AccessControlService) actorContext(ctx context.Context, actor AccessActor, decision bool) (context.Context, context.CancelFunc) {
	expiry := actor.ValidUntil
	if decision && actor.Decision.ValidUntil.Before(expiry) {
		expiry = actor.Decision.ValidUntil
	}
	return context.WithTimeout(ctx, expiry.Sub(s.options.Project.now().UTC()))
}

func snapshotAccessActor(actor AccessActor) AccessActor {
	if actor.Decision != nil {
		proof := *actor.Decision
		actor.Decision = &proof
	}
	return actor
}

func cloneAccessDelegations(values []models4datatug.AccessDelegation) []models4datatug.AccessDelegation {
	result := slices.Clone(values)
	for i := range result {
		result[i].Permissions = slices.Clone(result[i].Permissions)
	}
	return result
}

func (s *AccessControlService) grantExpiry(value models4datatug.AccessGrant, policy *models4datatug.AccessProtection) time.Time {
	return minAccessTime(value.Grant.ExpiresAt, value.CreatedAt.Add(time.Duration(min(s.options.MaxReadSeconds, policy.Protection.MaxDuration[string(dataaccess.DataRead)]))*time.Second))
}

// projectRoles deliberately reuses reciprocal project/contact evidence. It
// neither requires Space membership nor infers access grants from CanSave.
func (s *AccessControlService) projectRoles(ctx context.Context, tx dal.ReadTransaction, actor AccessActor, scope AccessProjectScope) ([]string, bool, error) {
	r, project := models4datatug.NewSharedLinkedProjectRecord(scope.SpaceID, scope.ProjectID)
	if err := tx.Get(ctx, r); err != nil || len(project.UserIDs) != 0 || project.GitHub != nil || project.Storage != models4datatug.FirestoreStoreID {
		return nil, false, keepTxAbort(ErrAccessControlDenied, err)
	}
	ref := cloudProjectRef(scope.SpaceID, scope.ProjectID)
	assigned, err := readProjectContactRoles(ref.SpaceID, project.WithRelatedAndIDs, s.options.Project.ownerLinks.catalog)
	if err != nil {
		return nil, false, ErrAccessControlDenied
	}
	access, roles, err := s.options.Project.resolveActorProjectAccess(ctx, sharedProjectReadTransaction{tx}, actor.Subject.ID, ref, project, nil)
	if err != nil || access == nil {
		return nil, false, keepTxAbort(ErrAccessControlDenied, err)
	}
	if managedSpaceProject(project) {
		return roles, access.CanManageAssignments, nil
	}
	owners := 0
	for _, values := range assigned {
		if slices.Contains(values, s.options.Project.ownerLinks.catalog.owner) {
			owners++
		}
	}
	return roles, owners == 1 && slices.Contains(roles, s.options.Project.ownerLinks.catalog.owner), nil
}

func (s *AccessControlService) connection(ctx context.Context, tx dal.ReadTransaction, scope AccessConnectionScope) (dataaccess.ConnectionRef, error) {
	if models4datatug.ValidateSharedProjectIdentifier(scope.ConnectionID) != nil {
		return dataaccess.ConnectionRef{}, ErrAccessControlInvalid
	}
	ref := models4datatug.SharedProjectRef{StoreID: models4datatug.FirestoreStoreID, SpaceID: scope.SpaceID, ProjectID: scope.ProjectID}
	connection, err := s.options.Connections.ResolveAccessConnection(ctx, sharedProjectReadTransaction{tx}, ref, scope.ConnectionID)
	f := connection.Fingerprint
	if err != nil || connection.Space != scope.SpaceID || connection.ID != models4datatug.AccessProtectionID(scope.ProjectID, scope.ConnectionID) ||
		!accessText(f.Engine, 256) || !accessText(f.Database, 256) || (f.EngineIdentity == "" && !accessText(f.Address, 256)) ||
		(f.EngineIdentity != "" && !accessText(f.EngineIdentity, 256)) {
		return dataaccess.ConnectionRef{}, ErrAccessControlDenied
	}
	return connection, nil
}

func accessSameFingerprint(a, b dataaccess.Fingerprint) bool {
	return a.Engine == b.Engine && a.Database == b.Database && a.EngineIdentity == b.EngineIdentity &&
		(a.EngineIdentity != "" || (a.Address != "" && a.Address == b.Address))
}

func (s *AccessControlService) protection(ctx context.Context, tx dal.ReadTransaction, scope AccessConnectionScope, connection dataaccess.ConnectionRef) (*models4datatug.AccessProtection, error) {
	policy, _, err := s.protectionWithExactSnapshot(ctx, tx, scope, connection)
	return policy, err
}

func (s *AccessControlService) protectionWithExactSnapshot(ctx context.Context, tx dal.ReadTransaction, scope AccessConnectionScope, connection dataaccess.ConnectionRef) (*models4datatug.AccessProtection, *dataaccess.ExactReadSnapshot, error) {
	r, value := models4datatug.NewAccessProtectionRecord(scope.SpaceID, connection.ID)
	if err := tx.Get(ctx, r); err != nil {
		return nil, nil, keepTxAbort(ErrAccessControlDenied, err)
	}
	p := value.Protection
	if value.ProjectID != scope.ProjectID || value.CatalogConnectionID != scope.ConnectionID || p.ID != connection.ID || p.Revision < 1 ||
		!p.ReadOnly || p.MandatoryFineGrained || !accessSameFingerprint(p.Fingerprint, connection.Fingerprint) ||
		(p.ReadPosture != dataaccess.ReadAll && p.ReadPosture != dataaccess.ReadNone && p.ReadPosture != dataaccess.ReadExact) ||
		(p.AgentRead != dataaccess.AgentInherit && p.AgentRead != dataaccess.AgentNone) || p.MaxDuration[string(dataaccess.DataRead)] < 1 ||
		s.validateDelegations(value.Delegations, p.MaxDuration[string(dataaccess.DataRead)]) != nil {
		return nil, nil, ErrAccessControlDenied
	}
	snapshot, err := s.exactReadSnapshot(scope, connection, value)
	if err != nil {
		return nil, nil, err
	}
	return value, snapshot, nil
}

func (s *AccessControlService) validateDelegations(values []models4datatug.AccessDelegation, maximum int) error {
	seen := make(map[string]bool)
	for _, value := range values {
		if !s.options.Project.ownerLinks.catalog.allows(value.RoleID) || seen[value.RoleID] ||
			len(value.Permissions) != 1 || value.Permissions[0] != dataaccess.DataRead || value.MaxReadSeconds < 1 || value.MaxReadSeconds > maximum {
			return ErrAccessControlInvalid
		}
		seen[value.RoleID] = true
	}
	return nil
}

func (s *AccessControlService) delegationSeconds(policy *models4datatug.AccessProtection, roles []string, self bool) int {
	if self && (!s.options.AllowSelfApproval || !policy.AllowSelfApproval) {
		return 0
	}
	seconds := 0
	for _, value := range policy.Delegations {
		if slices.Contains(roles, value.RoleID) && (!self || value.AllowSelfApproval) {
			seconds = max(seconds, value.MaxReadSeconds)
		}
	}
	return min(seconds, policy.Protection.MaxDuration[string(dataaccess.DataRead)], s.options.MaxReadSeconds)
}

// selfApprovalHonoured re-checks the self-approval switches on every read
// (founder decision 2026-11-04, Perimeter option A). A grant its own
// beneficiary decided confers nothing unless both the host option and the
// connection's stored policy allow self-approval now, so switching either off
// makes such grants inert at once and switching both back on restores them.
// Either self marker counts, so a disagreeing record fails closed.
func (s *AccessControlService) selfApprovalHonoured(grant dataaccess.Grant, policy *models4datatug.AccessProtection) bool {
	if grant.Decision == nil || !grant.Decision.Self && grant.Decision.By != grant.Subject {
		return true
	}
	return s.options.AllowSelfApproval && policy.AllowSelfApproval
}

func (s *AccessControlService) protectionView(actor AccessActor, scope AccessConnectionScope, connection dataaccess.ConnectionRef, policy *models4datatug.AccessProtection, roles []string, owner bool, at time.Time, enabled bool) AccessProtectionView {
	maximum := s.options.MaxReadSeconds
	view := AccessProtectionView{Connection: connection, CatalogConnectionID: scope.ConnectionID, CanRequest: policy != nil,
		CanConfigure: owner && enabled && s.validProof(actor, at), AllowedPermissions: []dataaccess.Permission{dataaccess.DataRead},
		Delegations: []models4datatug.AccessDelegation{}, ServerTime: at}
	if policy != nil {
		view.Protection, view.Delegations, view.AllowSelfApproval = policy.Protection.CoreProtection(), cloneAccessDelegations(policy.Delegations), policy.AllowSelfApproval
		maximum = min(maximum, policy.Protection.MaxDuration[string(dataaccess.DataRead)])
		view.CanApprove = enabled && s.validProof(actor, at) && s.delegationSeconds(policy, roles, false) > 0
	} else {
		view.Protection = dataaccess.ConnectionProtection{ID: connection.ID, Fingerprint: connection.Fingerprint, ReadOnly: true,
			ReadPosture: dataaccess.ReadAll, AgentRead: dataaccess.AgentInherit, MaxDuration: map[dataaccess.Permission]int{dataaccess.DataRead: maximum}}
		view.CanConfigure = view.CanConfigure && s.options.OwnerBootstrapEnabled
	}
	view.MaxReadSeconds = maximum
	for _, seconds := range []int{5, 15, 30, 60, 300, 900, 3600} {
		if seconds <= maximum {
			view.DurationChoicesSeconds = append(view.DurationChoicesSeconds, seconds)
		}
	}
	if !slices.Contains(view.DurationChoicesSeconds, maximum) {
		view.DurationChoicesSeconds = append(view.DurationChoicesSeconds, maximum)
	}
	for role := range s.options.Project.ownerLinks.catalog.roles {
		view.RoleChoices = append(view.RoleChoices, role)
	}
	sort.Strings(view.RoleChoices)
	return view
}

func (s *AccessControlService) grantView(actor AccessActor, value models4datatug.AccessGrant, policy *models4datatug.AccessProtection, roles []string, at time.Time, enabled bool) AccessGrantView {
	grant := value.Grant
	grant.ExpiresAt = s.grantExpiry(value, policy)
	state := grant.State
	if !at.Before(grant.ExpiresAt) && (state == dataaccess.Requested || state == dataaccess.Approved) {
		state = dataaccess.Expired
	}
	canDecide := s.delegationSeconds(policy, roles, actor.Subject == grant.Subject) > 0
	if grant.AgentUser != nil {
		return s.agentGrantView(actor, grant, state, policy, roles, at, enabled)
	}
	return AccessGrantView{Grant: grant, EffectiveState: state,
		CanApprove:      state == dataaccess.Requested && canDecide && enabled && s.validProof(actor, at),
		CanRevoke:       (state == dataaccess.Requested || state == dataaccess.Approved) && (actor.Subject == grant.Subject || enabled && s.validProof(actor, at) && s.delegationSeconds(policy, roles, false) > 0),
		CanRequestAgain: actor.Subject == grant.Subject && (state == dataaccess.Refused || state == dataaccess.Revoked || state == dataaccess.Withdrawn || state == dataaccess.Expired)}
}

func (s *AccessControlService) event(ctx context.Context, tx dal.ReadwriteTransaction, space, eventID, project, connection, grant, action string, actor AccessActor, revision int64, at time.Time, options ...func(*models4datatug.AccessEvent)) error {
	r, value := models4datatug.NewAccessEventRecord(space, eventID)
	*value = models4datatug.AccessEvent{ProjectID: project, ConnectionID: connection, GrantID: grant, Action: action, Actor: actor.Subject, At: at, Revision: revision, CredentialFamily: string(actor.CredentialFamily), ClientID: actor.ClientID}
	if actor.Decision != nil {
		value.DecisionBinding, value.DecisionRevision = actor.Decision.BindingID, actor.Decision.BindingRevision
	}
	for _, option := range options {
		option(value)
	}
	return tx.Insert(ctx, r)
}

func (s *AccessControlService) newID(ctx context.Context) (string, error) {
	id, err := s.options.IDs.NewID(ctx)
	if err != nil || models4datatug.ValidateSharedProjectIdentifier(id) != nil {
		return "", ErrAccessControlUnavailable
	}
	return id, nil
}

func accessScopeValid(scope AccessConnectionScope) bool {
	return models4datatug.ValidateSharedProjectIdentifier(scope.ConnectionID) == nil
}

func accessMissing(err error, r record.Record) bool {
	return record.IsNotFound(err) || err == nil && !r.Exists()
}
