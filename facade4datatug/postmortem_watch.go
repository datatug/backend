package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"strconv"
)

func (p *NativePostmortemPromoter) saveWatch(ctx context.Context, actor string, item m.WorkItem, proposal m.PostmortemRecommendation, operation string) (m.WorkTarget, string, error) {
	target := m.WorkTarget{Kind: "watch", StoreID: "firestore", ProjectID: item.ProjectID}
	if p.Watch == nil {
		return target, "", ErrDetectiveUnavailable
	}
	var d watch.Definition
	if json.Unmarshal(proposal.DTO, &d) != nil {
		return target, "", ErrDetectiveInvalid
	}
	scope := WatchCloudScope{SpaceID: item.SpaceID, ProjectID: item.ProjectID, Environment: d.Environment}
	d.Scope = scope.Scope()
	d.Owner = actor
	d.Enabled = false
	d.Lifecycle = "paused"
	d.Version = 0
	var identity watch.RecipientAuthority
	var access sharedProjectQueryAccess
	e := p.Watch.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		identity, access, e = p.Watch.currentUser(ctx, tx, actor, scope, true)
		return e
	})
	if e != nil {
		return target, "", e
	}
	store, e := p.Watch.storeBeforeDefinition(scope, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, _, e := p.Watch.currentUser(ctx, tx, actor, scope, true)
		return e
	}, func(ctx context.Context, tx dal.ReadTransaction) error {
		return guardNativePostmortemWrite(ctx, tx, actor, item.SpaceID, item.ProjectID, "watch", operation)
	})
	if e != nil {
		return target, "", e
	}
	tier := "free"
	if identity.Paid {
		tier = "paid"
	}
	a := watch.Actor{ID: actor, Email: identity.Email, Phone: identity.Phone, AccountID: identity.AccountID, Tier: tier, Scope: scope.Scope(), SharedEditor: access.CanSave}
	saved, e := store.PutDefinition(ctx, a, d, operation, 0)
	if e != nil {
		return target, "", e
	}
	target.ID = saved.ID
	target.Environment = saved.Environment
	return target, strconv.FormatInt(saved.Version, 10), nil
}
