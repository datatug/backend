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
		if !accessMissing(readErr, r) {
			if readErr != nil {
				return readErr
			}
			policy, err = s.protection(ctx, tx, scope, connection)
			if err != nil {
				return err
			}
		}
		objectScopes, err := s.accessObjectScopes(ctx, scope, connection)
		if err != nil {
			return err
		}
		if err = s.currentActor(actor, false); err != nil {
			return err
		}
		result = s.protectionView(actor, scope, connection, policy, roles, owner, s.options.Project.now().UTC())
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
		value.SubjectRealm != value.Grant.Subject.Realm || value.SubjectID != value.Grant.Subject.ID ||
		value.Grant.Subject.Realm != actor.Subject.Realm || value.Grant.Subject.Kind != dataaccess.User || value.Grant.RequestedBy != value.Grant.Subject ||
		value.Grant.ValidateMVP() != nil || value.CreatedAt.IsZero() || value.CreatedAt.After(s.options.Project.now().UTC()) ||
		value.Grant.Scope.Connection != models4datatug.AccessProtectionID(scope.ProjectID, value.CatalogConnectionID) ||
		((value.Grant.State == dataaccess.Approved || value.Grant.State == dataaccess.Refused) && value.Grant.Decision == nil) {
		return nil, ErrAccessControlDenied
	}
	return value, nil
}

// listAccessGrants uses server-rebuilt filters and refuses an oversized result;
// it never presents a truncated approval list as complete. Pagination is a later
// additive API surface. This bounded checkpoint permits at most 100 records.
func (s *AccessControlService) listAccessGrants(ctx context.Context, tx dal.ReadTransaction, actor AccessActor, scope AccessConnectionScope, ownOnly bool) ([]models4datatug.AccessGrant, error) {
	collection := models4datatug.AccessGrantsCollection(scope.SpaceID)
	query := dal.From(collection).NewQuery().WhereField("projectId", dal.Equal, scope.ProjectID).
		WhereField("catalogConnectionId", dal.Equal, scope.ConnectionID)
	if ownOnly {
		query.WhereField("subjectRealm", dal.Equal, actor.Subject.Realm).WhereField("subjectId", dal.Equal, actor.Subject.ID)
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
		if err != nil || value.CatalogConnectionID != scope.ConnectionID || ownOnly && value.Grant.Subject != actor.Subject {
			return nil, ErrAccessControlDenied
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
		canReview := s.options.DecisionsEnabled && s.validProof(actor, s.options.Project.now().UTC()) && s.delegationSeconds(policy, roles, false) > 0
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
			result.Grants = append(result.Grants, s.grantView(actor, value, policy, roles, result.ServerTime))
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
	actor = snapshotAccessActor(actor)
	var result dataaccess.Resolution
	if err := s.admit(ctx, actor, scope.AccessProjectScope, false); err != nil {
		return result, err
	}
	ctx, cancel := s.actorContext(ctx, actor, false)
	defer cancel()
	err := s.options.Project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, _, err := s.projectRoles(ctx, tx, actor, scope.AccessProjectScope); err != nil {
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
		values, err := s.listAccessGrants(ctx, tx, actor, scope, true)
		if err != nil {
			return err
		}
		at := s.options.Project.now().UTC()
		result = dataaccess.Resolution{Subject: actor.Subject, Connection: connection, Protection: policy.Protection.CoreProtection(),
			Grants: []dataaccess.Grant{}, ServerTime: at, ValidUntil: minAccessTime(at.Add(time.Minute), actor.ValidUntil)}
		var latestExpiry time.Time
		for _, value := range values {
			grant := value.Grant
			if !accessSameFingerprint(value.Fingerprint, connection.Fingerprint) {
				return ErrAccessControlDenied
			}
			grant.ExpiresAt = s.grantExpiry(value, policy)
			if grant.State == dataaccess.Approved && grant.ExpiresAt.After(at) {
				result.Grants = append(result.Grants, grant)
				if grant.ExpiresAt.After(latestExpiry) {
					latestExpiry = grant.ExpiresAt
				}
			}
		}
		if policy.Protection.ReadPosture == dataaccess.ReadNone && !latestExpiry.IsZero() {
			result.ValidUntil = minAccessTime(result.ValidUntil, latestExpiry)
		}
		return s.currentActor(actor, false)
	})
	if err == nil {
		err = s.currentActor(actor, false)
	}
	return result, err
}
