package googlecloudlogs4datatug

import (
	"context"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	logs "github.com/datatug/backend/personalcloudlogs4datatug"
)

const (
	maxActivationReconcileBatch = 10
	maxActivationEpoch          = uint64(1<<63 - 1)
)

// ActivationLifecycle coordinates the durable activation fence with the
// existing personal Cloud Logs service cleanup path.
type ActivationLifecycle struct {
	service  *logs.Service
	registry *Registry
}

var _ logs.ActivationLifecycle = (*ActivationLifecycle)(nil)

// NewActivationLifecycle binds lifecycle controls to the same registry used by
// the service. The host supplies its fixed pilot UID at each invocation.
func NewActivationLifecycle(service *logs.Service, registry *Registry) (*ActivationLifecycle, error) {
	if service == nil || registry == nil {
		return nil, logs.ErrInvalid
	}
	return &ActivationLifecycle{service: service, registry: registry}, nil
}

func activationStatus(row userRow) logs.ActivationStatus {
	return logs.ActivationStatus{
		Initialized: row.ActivationEpoch > 0,
		Paused:      row.ActivationEpoch <= 0 || row.ActivationPaused,
		Epoch:       uint64(max(row.ActivationEpoch, 0)),
	}
}

func (r *Registry) activationStatus(ctx context.Context, uid string) (logs.ActivationStatus, error) {
	if uid == "" {
		return logs.ActivationStatus{}, logs.ErrInvalid
	}
	row, _, err := get[userRow](ctx, r.db, userCollection, userID(uid))
	if err != nil {
		return logs.ActivationStatus{}, err
	}
	return activationStatus(row), nil
}

func (r *Registry) changeActivation(ctx context.Context, uid string, expected uint64, pause bool) (logs.ActivationStatus, error) {
	if uid == "" || (expected == 0 && !pause) {
		return logs.ActivationStatus{}, logs.ErrInvalid
	}
	if expected > maxActivationEpoch {
		return logs.ActivationStatus{}, logs.ErrInvalid
	}
	var out logs.ActivationStatus
	err := r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		row, _, err := get[userRow](ctx, tx, userCollection, userID(uid))
		if err != nil {
			return err
		}
		current := activationStatus(row)
		out = current
		if current.Epoch != expected {
			return logs.ErrConflict
		}
		if expected == 0 {
			row.ActivationPaused = true
			row.ActivationEpoch = 1
		} else if current.Paused != pause {
			if uint64(row.ActivationEpoch) == maxActivationEpoch {
				return logs.ErrUnavailable
			}
			row.ActivationEpoch++
			row.ActivationPaused = pause
		} else {
			return nil
		}
		if err := put(ctx, tx, userCollection, userID(uid), row); err != nil {
			return err
		}
		out = activationStatus(row)
		return nil
	})
	return out, err
}

func (l *ActivationLifecycle) Status(ctx context.Context, uid string) (logs.ActivationStatus, error) {
	return l.registry.activationStatus(ctx, uid)
}

func (l *ActivationLifecycle) Pause(ctx context.Context, uid string, expected uint64) (logs.ActivationStatus, error) {
	return l.registry.changeActivation(ctx, uid, expected, true)
}

func (l *ActivationLifecycle) Resume(ctx context.Context, uid string, expected uint64) (logs.ActivationStatus, error) {
	return l.registry.changeActivation(ctx, uid, expected, false)
}

func (r *Registry) purgeUnclaimed(ctx context.Context, uid string, expected uint64, limit int) (int, error) {
	if uid == "" || expected == 0 || limit < 1 || limit > maxActivationReconcileBatch {
		return 0, logs.ErrInvalid
	}
	used := 0
	for _, item := range []struct {
		collection string
		field      string
		newValue   func() any
		belongs    func(record.Record) bool
	}{
		{pendingCollection, "uid", func() any { return new(pendingRow) }, func(row record.Record) bool { return row.Data().(*pendingRow).UID == uid }},
		{completionCollection, "grant.uid", func() any { return new(completionRow) }, func(row record.Record) bool { return row.Data().(*completionRow).Grant.UID == uid }},
	} {
		remaining := limit - used
		if remaining <= 0 {
			break
		}
		rows, err := r.query(ctx, item.collection, item.field, dal.Equal, uid, remaining, item.newValue)
		if err != nil {
			return used, err
		}
		for _, result := range rows {
			if err := ctx.Err(); err != nil {
				return used, err
			}
			if !item.belongs(result) {
				return used, logs.ErrUnavailable
			}
			id := result.Key().ID.(string)
			err = r.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				user, _, e := get[userRow](ctx, tx, userCollection, userID(uid))
				if e != nil {
					return e
				}
				if user.ActivationEpoch <= 0 || uint64(user.ActivationEpoch) != expected || !user.ActivationPaused {
					return logs.ErrConflict
				}
				if item.collection == pendingCollection {
					pending, ok, e := get[pendingRow](ctx, tx, pendingCollection, id)
					if e != nil {
						return e
					}
					if !ok || pending.UID != uid {
						return nil
					}
				} else {
					completion, ok, e := get[completionRow](ctx, tx, completionCollection, id)
					if e != nil {
						return e
					}
					if !ok || completion.Grant.UID != uid {
						return nil
					}
				}
				return tx.Delete(ctx, key(item.collection, id))
			})
			if err != nil {
				return used, err
			}
			used++
		}
	}
	return used, nil
}

func (r *Registry) activationInventory(ctx context.Context, uid string, expected uint64) (logs.ActivationReconciliation, []logs.Grant, error) {
	result := logs.ActivationReconciliation{}
	user, _, err := get[userRow](ctx, r.db, userCollection, userID(uid))
	if err != nil {
		return result, nil, err
	}
	result.Status = activationStatus(user)
	if expected == 0 || result.Status.Epoch != expected || !result.Status.Paused {
		return result, nil, logs.ErrConflict
	}
	grants := make([]logs.Grant, 0, len(user.GrantIDs))
	for _, id := range user.GrantIDs {
		grant, ok, e := get[grantRow](ctx, r.db, grantCollection, grantID(id))
		if e != nil {
			return result, nil, e
		}
		if !ok || grant.ID != id || grant.UID != uid {
			return result, nil, logs.ErrUnavailable
		}
		switch grant.State {
		case logs.Active:
			result.ActiveGrants++
		case logs.Revoking:
			result.RevokingGrants++
			grants = append(grants, grant.value())
		default:
			return result, nil, logs.ErrUnavailable
		}
	}
	pending, err := r.query(ctx, pendingCollection, "uid", dal.Equal, uid, 1, func() any { return new(pendingRow) })
	if err != nil {
		return result, nil, err
	}
	result.PendingRemaining = len(pending) > 0
	completions, err := r.query(ctx, completionCollection, "grant.uid", dal.Equal, uid, 1, func() any { return new(completionRow) })
	if err != nil {
		return result, nil, err
	}
	result.CompletionsRemaining = len(completions) > 0
	currentStatus, err := r.activationStatus(ctx, uid)
	if err != nil {
		return result, nil, err
	}
	result.Status = currentStatus
	if currentStatus.Epoch != expected || !currentStatus.Paused {
		return result, nil, logs.ErrConflict
	}
	return result, grants, nil
}

func (l *ActivationLifecycle) Reconcile(ctx context.Context, uid string, expected uint64, limit int) (logs.ActivationReconciliation, error) {
	if uid == "" || expected == 0 || limit < 1 || limit > maxActivationReconcileBatch {
		return logs.ActivationReconciliation{}, logs.ErrInvalid
	}
	result, _, err := l.registry.activationInventory(ctx, uid, expected)
	if err != nil {
		return result, err
	}
	used, err := l.registry.purgeUnclaimed(ctx, uid, expected, limit)
	if err != nil {
		return l.currentResult(ctx, uid, expected), err
	}
	remaining := limit - used
	if remaining > 0 {
		_, revoking, err := l.registry.activationInventory(ctx, uid, expected)
		if err != nil {
			return l.currentResult(ctx, uid, expected), err
		}
		for _, grant := range revoking {
			if remaining == 0 {
				break
			}
			if err = ctx.Err(); err != nil {
				return l.currentResult(ctx, uid, expected), err
			}
			if _, err = l.service.Cleanup(ctx, uid, grant.ID); err != nil {
				return l.currentResult(ctx, uid, expected), err
			}
			remaining--
		}
	}
	result, _, err = l.registry.activationInventory(ctx, uid, expected)
	if err != nil {
		return result, err
	}
	result.DurableReconciled = result.Status.Paused && result.Status.Epoch == expected && result.ActiveGrants == 0 && result.RevokingGrants == 0 && !result.PendingRemaining && !result.CompletionsRemaining
	return result, nil
}

func (l *ActivationLifecycle) currentResult(ctx context.Context, uid string, expected uint64) logs.ActivationReconciliation {
	result, _, err := l.registry.activationInventory(ctx, uid, expected)
	if err != nil {
		status, statusErr := l.registry.activationStatus(ctx, uid)
		if statusErr == nil {
			result.Status = status
		}
	}
	return result
}
