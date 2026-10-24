package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"strconv"
)

type postmortemWatchOperationReader interface {
	ReadPutDefinitionOperationInTransaction(context.Context, dal.ReadTransaction, watch.Actor, watch.Definition, string, int64) (watch.Definition, bool, error)
}

func (p *NativePostmortemPromoter) lookupWatch(ctx context.Context, actor string, item m.WorkItem, proposal m.PostmortemRecommendation, operation string) (m.WorkTarget, string, bool, error) {
	target := m.WorkTarget{Kind: "watch", StoreID: "firestore", ProjectID: item.ProjectID}
	if p.Watch == nil {
		return target, "", false, ErrDetectiveUnavailable
	}
	var definition watch.Definition
	if json.Unmarshal(proposal.DTO, &definition) != nil {
		return target, "", false, ErrDetectiveInvalid
	}
	scope := WatchCloudScope{SpaceID: item.SpaceID, ProjectID: item.ProjectID, Environment: definition.Environment}
	definition.Scope = scope.Scope()
	definition.Owner = actor
	definition.Enabled = false
	definition.Lifecycle = "paused"
	definition.Version = 0
	version := ""
	found := false
	err := p.Watch.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		identity, access, err := p.Watch.currentUser(ctx, tx, actor, scope, true)
		if err != nil {
			return err
		}
		store, err := p.Watch.store(scope, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, _, err := p.Watch.currentUser(ctx, tx, actor, scope, true)
			return err
		})
		if err != nil {
			return err
		}
		reader, ok := any(store).(postmortemWatchOperationReader)
		if !ok {
			return ErrDetectiveUnavailable
		}
		tier := "free"
		if identity.Paid {
			tier = "paid"
		}
		a := watch.Actor{ID: actor, Email: identity.Email, Phone: identity.Phone, AccountID: identity.AccountID, Tier: tier, Scope: scope.Scope(), SharedEditor: access.CanSave}
		saved, exists, err := reader.ReadPutDefinitionOperationInTransaction(ctx, tx, a, definition, operation, 0)
		if err != nil || !exists {
			return err
		}
		if _, err = p.Watch.admitWatchDefinition(ctx, tx, scope, saved, "reference"); err != nil {
			return err
		}
		target.ID = saved.ID
		target.Environment = saved.Environment
		version = strconv.FormatInt(saved.Version, 10)
		found = true
		return nil
	})
	return target, version, found, err
}
