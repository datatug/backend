package facade4datatug

import (
	"context"
	"reflect"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

func (s *AccessControlService) ReadAccessProtection(ctx context.Context, actor AccessActor, scope AccessConnectionScope) (AccessProtectionView, error) {
	actor = snapshotAccessActor(actor)
	var result AccessProtectionView
	if err := s.admit(ctx, actor, scope.AccessProjectScope, false); err != nil {
		return result, err
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	err := s.options.Project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		roles, owner, err := s.projectRoles(ctx, tx, actor, scope.AccessProjectScope)
		if err != nil {
			return err
		}
		connection, err := s.connection(ctx, tx, scope)
		if err != nil {
			return err
		}
		r, _ := models4datatug.NewAccessProtectionRecord(scope.SpaceID, connection.ID)
		readErr := tx.Get(ctx, r)
		var policy *models4datatug.AccessProtection
		var snapshot *dataaccess.ExactReadSnapshot
		if !accessMissing(readErr, r) {
			if readErr != nil {
				return readErr
			}
			policy, snapshot, err = s.protectionWithExactSnapshot(ctx, tx, scope, connection)
			if err != nil {
				return err
			}
		}
		var objectScopes []dataaccess.GrantScope
		if snapshot != nil {
			for _, object := range snapshot.RequestableObjects() {
				objectScopes = append(objectScopes, dataaccess.GrantScope{Connection: connection.ID, Objects: []dataaccess.ObjectRef{object}, Requires: []string{dataaccess.ObjectsExact}})
			}
		} else {
			objectScopes, err = s.accessObjectScopes(ctx, scope, connection)
		}
		if err != nil {
			return err
		}
		if err = s.currentActor(actor, false); err != nil {
			return err
		}
		enabled, gateErr := s.spaceDecisionsEnabled(ctx, tx, scope.SpaceID)
		if gateErr != nil {
			return gateErr
		}
		result = s.protectionView(actor, scope, connection, policy, roles, owner, s.options.Project.now().UTC(), enabled)
		result.ObjectScopes = objectScopes
		return nil
	})
	if err == nil {
		err = s.currentActor(actor, false)
	}
	return result, err
}

func (s *AccessControlService) loadGrant(ctx context.Context, tx dal.ReadTransaction, actor AccessActor, scope AccessProjectScope, id string) (*models4datatug.AccessGrant, error) {
	if models4datatug.ValidateSharedProjectIdentifier(id) != nil {
		return nil, ErrAccessControlDenied
	}
	r, value := models4datatug.NewAccessGrantRecord(scope.SpaceID, id)
	if err := tx.Get(ctx, r); err != nil || value.DecodeGrant() != nil || value.ProjectID != scope.ProjectID || value.Grant.ID != id ||
		value.SubjectRealm != value.Grant.Subject.Realm || value.SubjectID != grantStorageSubjectID(value.Grant.Subject) ||
		value.Grant.Subject.Realm != actor.Subject.Realm || value.Grant.RequestedBy != value.Grant.Subject || !storedAgentUserMatches(*value) ||
		value.Grant.ValidateMVP() != nil || value.CreatedAt.IsZero() || value.CreatedAt.After(s.options.Project.now().UTC()) ||
		value.Grant.Scope.Connection != models4datatug.AccessProtectionID(scope.ProjectID, value.CatalogConnectionID) ||
		((value.Grant.State == dataaccess.Approved || value.Grant.State == dataaccess.Refused) && value.Grant.Decision == nil) {
		return nil, keepTxAbort(ErrAccessControlDenied, err)
	}
	return value, nil
}

// listAccessGrants uses server-rebuilt filters and refuses an oversized result;
// it never presents a truncated approval list as complete. Pagination is a later
// additive API surface. This bounded checkpoint permits at most 100 records.
func (s *AccessControlService) listAccessGrants(ctx context.Context, tx dal.ReadTransaction, actor AccessActor, scope AccessConnectionScope, ownOnly bool) ([]models4datatug.AccessGrant, error) {
	var selector *grantSelector
	if ownOnly {
		subject := actor.Subject
		selector = &grantSelector{realmField: "subjectRealm", idField: "subjectId", subject: subject, keep: func(g dataaccess.Grant) bool { return g.Subject == subject }}
	}
	return s.selectAccessGrants(ctx, tx, actor, scope, selector)
}

// grantSelector narrows a grant listing by one indexed subject and keeps only
// the grants keep accepts. A person and the agent acting for them share an ID,
// so keep compares the full subject (kind included) and the agent's user.
type grantSelector struct {
	realmField, idField string
	subject             dataaccess.Subject
	keep                func(dataaccess.Grant) bool
}

func (s *AccessControlService) selectAccessGrants(ctx context.Context, tx dal.ReadTransaction, actor AccessActor, scope AccessConnectionScope, selector *grantSelector) ([]models4datatug.AccessGrant, error) {
	collection := models4datatug.AccessGrantsCollection(scope.SpaceID)
	query := dal.From(collection).NewQuery().WhereField("projectId", dal.Equal, scope.ProjectID).
		WhereField("catalogConnectionId", dal.Equal, scope.ConnectionID)
	if selector != nil {
		id := selector.subject.ID
		if selector.idField == "subjectId" {
			id = grantStorageSubjectID(selector.subject)
		}
		query.WhereField(selector.realmField, dal.Equal, selector.subject.Realm).WhereField(selector.idField, dal.Equal, id)
	}
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query.OrderBy(dal.Ascending(dal.DocumentID())).Limit(101).SelectIntoRecord(func() record.Record {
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
	if len(rows) > 100 {
		return nil, ErrAccessControlUnavailable
	}
	result := make([]models4datatug.AccessGrant, 0, len(rows))
	for _, row := range rows {
		id, ok := row.Key().ID.(string)
		if !ok {
			return nil, ErrAccessControlDenied
		}
		value, err := s.loadGrant(ctx, tx, actor, scope.AccessProjectScope, id)
		if err != nil || value.CatalogConnectionID != scope.ConnectionID {
			return nil, keepTxAbort(ErrAccessControlDenied, err)
		}
		if selector != nil && !selector.keep(value.Grant) {
			continue
		}
		result = append(result, *value)
	}
	return result, nil
}

func (s *AccessControlService) ListAccessRequests(ctx context.Context, actor AccessActor, scope AccessConnectionScope) (AccessGrantList, error) {
	actor = snapshotAccessActor(actor)
	result := AccessGrantList{Grants: []AccessGrantView{}}
	if err := s.admit(ctx, actor, scope.AccessProjectScope, false); err != nil {
		return result, err
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	privilegedRead := false
	err := s.options.Project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		result.Grants = []AccessGrantView{}
		roles, _, err := s.projectRoles(ctx, tx, actor, scope.AccessProjectScope)
		if err != nil {
			return err
		}
		connection, err := s.connection(ctx, tx, scope)
		if err != nil {
			return err
		}
		policy, err := s.protection(ctx, tx, scope, connection)
		if err != nil {
			return err
		}
		enabled, gateErr := s.spaceDecisionsEnabled(ctx, tx, scope.SpaceID)
		if gateErr != nil {
			return gateErr
		}
		canReview := enabled && s.validProof(actor, s.options.Project.now().UTC()) && s.delegationSeconds(policy, roles, false) > 0
		privilegedRead = canReview
		queryContext := ctx
		if canReview {
			var cancelQuery context.CancelFunc
			queryContext, cancelQuery = s.actorContext(ctx, actor, true)
			defer cancelQuery()
		}
		values, err := s.listAccessGrants(queryContext, tx, actor, scope, !canReview)
		if err != nil {
			return err
		}
		if err = s.currentActor(actor, canReview); err != nil {
			return err
		}
		result.ServerTime = s.options.Project.now().UTC()
		for _, value := range values {
			if !accessSameFingerprint(value.Fingerprint, connection.Fingerprint) {
				return ErrAccessControlDenied
			}
			if !agentGrantVisibleToReviewer(actor, value.Grant) {
				continue
			}
			result.Grants = append(result.Grants, s.grantView(actor, value, policy, roles, result.ServerTime, enabled))
		}
		return s.currentActor(actor, canReview)
	})
	if err == nil {
		err = s.currentActor(actor, privilegedRead)
	}
	if err != nil {
		return AccessGrantList{Grants: []AccessGrantView{}}, err
	}
	return result, err
}

// ResolveAccess remains available when new decisions are disabled. It reads
// current role, connection, policy and own grants in one fresh transaction.
func (s *AccessControlService) ResolveAccess(ctx context.Context, actor AccessActor, scope AccessConnectionScope) (dataaccess.Resolution, error) {
	resolution, _, _, err := s.ResolveAccessWithExactSnapshot(ctx, actor, scope)
	return resolution, err
}

// ResolveAccessWithExactSnapshot pairs fresh public authority with its sealed,
// private same-transaction exact configuration. Hosts bind this snapshot to the
// SAME independently verified source for native execution. Nil means legacy,
// never a fallback for an invalid exact record. It is not an HTTP DTO.
func (s *AccessControlService) ResolveAccessWithExactSnapshot(ctx context.Context, actor AccessActor, scope AccessConnectionScope) (dataaccess.Resolution, *dataaccess.ExactReadSnapshot, int64, error) {
	actor = snapshotAccessActor(actor)
	var result dataaccess.Resolution
	var snapshot *dataaccess.ExactReadSnapshot
	var exactGeneration int64
	if err := s.admit(ctx, actor, scope.AccessProjectScope, false); err != nil {
		return result, nil, 0, err
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	err := s.options.Project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		user, err := s.resolveUserInTx(ctx, tx, actor, scope)
		if err != nil {
			return err
		}
		result, snapshot, exactGeneration = user.projected, user.snapshot, user.generation
		return s.currentActor(actor, false)
	})
	if err == nil {
		err = s.currentActor(actor, false)
	}
	if err != nil {
		return dataaccess.Resolution{}, nil, 0, err
	}
	var generation int64
	if snapshot != nil {
		generation = exactGeneration
	}
	return result, snapshot, generation, nil
}

// userResolution is a person's fresh authority on one connection, read in one
// transaction: raw is what Core's projection starts from, projected is what
// Core executes (identical unless the connection is exact).
type userResolution struct {
	raw, projected dataaccess.Resolution
	snapshot       *dataaccess.ExactReadSnapshot
	generation     int64
	policy         *models4datatug.AccessProtection
	connection     dataaccess.ConnectionRef
	roles          []string
}

// resolveUserInTx reads current role, connection, policy and own grants.
func (s *AccessControlService) resolveUserInTx(ctx context.Context, tx dal.ReadTransaction, actor AccessActor, scope AccessConnectionScope) (*userResolution, error) {
	roles, _, err := s.projectRoles(ctx, tx, actor, scope.AccessProjectScope)
	if err != nil {
		return nil, err
	}
	connection, err := s.connection(ctx, tx, scope)
	if err != nil {
		return nil, err
	}
	policy, snapshot, err := s.protectionWithExactSnapshot(ctx, tx, scope, connection)
	if err != nil {
		return nil, err
	}
	user := &userResolution{snapshot: snapshot, policy: policy, connection: connection, roles: roles}
	if snapshot != nil {
		user.generation = policy.ExactRead.Generation
	}
	values, err := s.listAccessGrants(ctx, tx, actor, scope, true)
	if err != nil {
		return nil, err
	}
	at := s.options.Project.now().UTC()
	result := dataaccess.Resolution{Subject: actor.Subject, Connection: connection, Protection: policy.Protection.CoreProtection(),
		Grants: []dataaccess.Grant{}, ServerTime: at, ValidUntil: minAccessTime(at.Add(time.Minute), actor.ValidUntil)}
	var latestExpiry time.Time
	for _, value := range values {
		grant := value.Grant
		if !accessSameFingerprint(value.Fingerprint, connection.Fingerprint) {
			return nil, ErrAccessControlDenied
		}
		grant.ExpiresAt = s.grantExpiry(value, policy)
		if grant.State == dataaccess.Approved && grant.ExpiresAt.After(at) && s.selfApprovalHonoured(grant, policy) {
			result.Grants = append(result.Grants, grant)
			if grant.ExpiresAt.After(latestExpiry) {
				latestExpiry = grant.ExpiresAt
			}
		}
	}
	if policy.Protection.ReadPosture == dataaccess.ReadNone && !latestExpiry.IsZero() {
		result.ValidUntil = minAccessTime(result.ValidUntil, latestExpiry)
	}
	user.raw, user.projected = result, result
	if snapshot != nil {
		user.projected, err = dataaccess.ProjectExactRead(ctx, result, snapshot)
		if err != nil {
			return nil, ErrAccessControlDenied
		}
	}
	return user, nil
}

// grantStorageSubjectID keys an agent's grants apart from its person's: the
// agent acting for a person shares that person's ID, so its stored subject is
// "agent:<id>". A person's own grant listing then never reads agent grants.
func grantStorageSubjectID(subject dataaccess.Subject) string {
	if subject.Kind == dataaccess.Agent {
		return "agent:" + subject.ID
	}
	return subject.ID
}
