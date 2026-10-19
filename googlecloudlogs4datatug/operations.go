package googlecloudlogs4datatug

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"sync"
	"time"

	"github.com/dal-go/dalgo/dal"
	logs "github.com/datatug/backend/personalcloudlogs4datatug"
)

const operationsCollection = "datatugPersonalLogOperations"
const pollInterval = 100 * time.Millisecond
const revocationDeadline = 20 * time.Second

type operationRow struct {
	Generation          string               `firestore:"generation"`
	Closed              bool                 `firestore:"closed"`
	Leases              map[string]time.Time `firestore:"leases"`
	RevocationConfirmed *bool                `firestore:"revocationConfirmed"`
	RevokingOwner       string               `firestore:"revokingOwner"`
	RevokingUntil       time.Time            `firestore:"revokingUntil"`
}

// Revoker receives an already sealed grant. It must use the delegated token
// after opening it through the host vault; this adapter never logs its value.
// A false, nil result means Google did not confirm revocation.
type Revoker interface {
	Revoke(context.Context, logs.Grant) (bool, error)
}
type RevokeFunc func(context.Context, logs.Grant) (bool, error)

func (f RevokeFunc) Revoke(ctx context.Context, g logs.Grant) (bool, error) { return f(ctx, g) }

// Operations stores generation leases in Firestore. Polling propagates a
// revocation fence across processes, while the service checks context after
// every provider call before exposing a result.
type Operations struct {
	db      dal.DB
	revoker Revoker
	now     func() time.Time
	entropy io.Reader
}

var _ logs.Operations = (*Operations)(nil)

func NewOperations(db dal.DB, revoker Revoker, now func() time.Time) (*Operations, error) {
	if db == nil || revoker == nil {
		return nil, logs.ErrInvalid
	}
	if now == nil {
		now = time.Now
	}
	return &Operations{db: db, revoker: revoker, now: now, entropy: rand.Reader}, nil
}
func randomID(source io.Reader) (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(source, b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
func operationID(id, generation string) string { return digest(id, generation) }
func (o *Operations) Acquire(ctx context.Context, g logs.Grant, c *logs.Connection) (context.Context, func(), error) {
	if g.ID == "" || g.UID == "" || g.Generation == "" || g.State != logs.Active || len(g.Ciphertext) == 0 {
		return nil, nil, logs.ErrExpired
	}
	if c != nil && (c.ID == "" || c.UID != g.UID || c.GrantID != g.ID || c.Generation != g.Generation || !c.Active || logs.ValidateView(c.Project, c.View) != nil) {
		return nil, nil, logs.ErrNotFound
	}
	id, err := randomID(o.entropy)
	if err != nil {
		return nil, nil, logs.ErrUnavailable
	}
	opID := operationID(g.ID, g.Generation)
	err = o.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		current, ok, e := get[grantRow](ctx, tx, grantCollection, grantID(g.ID))
		if e != nil {
			return e
		}
		if !ok || current.UID != g.UID || current.ID != g.ID {
			return logs.ErrNotFound
		}
		if current.Generation != g.Generation || current.State != logs.Active {
			return logs.ErrExpired
		}
		if c != nil {
			u, _, e := get[userRow](ctx, tx, userCollection, userID(g.UID))
			if e != nil {
				return e
			}
			child, ok := u.Connections[c.ID]
			if !ok || child.UID != g.UID || child.GrantID != g.ID || child.Generation != g.Generation || !child.Active || child.Project != c.Project || child.View != c.View {
				return logs.ErrNotFound
			}
		}
		row, ok, e := get[operationRow](ctx, tx, operationsCollection, opID)
		if e != nil {
			return e
		}
		if ok && (row.Closed || row.Generation != g.Generation) {
			return logs.ErrExpired
		}
		if len(row.Leases) >= 100 {
			return logs.ErrThrottled
		}
		row.Generation = g.Generation
		if row.Leases == nil {
			row.Leases = make(map[string]time.Time)
		}
		row.Leases[id] = o.now().Add(logs.QueryTimeout)
		return put(ctx, tx, operationsCollection, opID, row)
	})
	if err != nil {
		return nil, nil, err
	}
	leased, cancel := context.WithTimeout(ctx, logs.QueryTimeout)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-leased.Done():
				return
			case <-ticker.C:
				row, ok, e := get[operationRow](leased, o.db, operationsCollection, opID)
				if e != nil || !ok || row.Closed || row.Generation != g.Generation {
					cancel()
					return
				}
			}
		}
	}()
	var once sync.Once
	release := func() {
		once.Do(func() {
			close(stop)
			<-done
			cancel() // A failed release leaves a durable lease; cleanup will retry rather than unlock early.
			releaseCtx, releaseCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer releaseCancel()
			_ = o.db.RunReadwriteTransaction(releaseCtx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				row, ok, e := get[operationRow](ctx, tx, operationsCollection, opID)
				if e != nil || !ok {
					return e
				}
				delete(row.Leases, id)
				return put(ctx, tx, operationsCollection, opID, row)
			})
		})
	}
	return leased, release, nil
}
func (o *Operations) Cleanup(ctx context.Context, g logs.Grant) (bool, error) {
	if g.ID == "" || g.UID == "" || g.Generation == "" || g.State != logs.Revoking {
		return false, logs.ErrConflict
	}
	id := operationID(g.ID, g.Generation)
	// Closing the operation record and checking the matching grant are one atomic fence.
	err := o.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		current, ok, e := get[grantRow](ctx, tx, grantCollection, grantID(g.ID))
		if e != nil {
			return e
		}
		if !ok || current.ID != g.ID || current.UID != g.UID || current.Generation != g.Generation || current.State != logs.Revoking {
			return logs.ErrConflict
		}
		row, _, e := get[operationRow](ctx, tx, operationsCollection, id)
		if e != nil {
			return e
		}
		if row.Generation != "" && row.Generation != g.Generation {
			return logs.ErrConflict
		}
		row.Generation = g.Generation
		row.Closed = true
		return put(ctx, tx, operationsCollection, id, row)
	})
	if err != nil {
		return false, err
	}
	// A cross-process lease must actually release. We never infer completion from
	// elapsed time because a provider could still be ignoring cancellation.
	for {
		row, ok, e := get[operationRow](ctx, o.db, operationsCollection, id)
		if e != nil {
			return false, e
		}
		if !ok {
			return false, logs.ErrUnavailable
		}
		if row.RevocationConfirmed != nil {
			return *row.RevocationConfirmed, nil
		}
		if len(row.Leases) == 0 {
			break
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		case <-timer.C:
		}
	}
	claim, e := randomID(o.entropy)
	if e != nil {
		return false, logs.ErrUnavailable
	}
	var owner bool
	err = o.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		row, ok, e := get[operationRow](ctx, tx, operationsCollection, id)
		if e != nil {
			return e
		}
		if !ok || !row.Closed || row.Generation != g.Generation {
			return logs.ErrConflict
		}
		if row.RevocationConfirmed != nil {
			return nil
		}
		if len(row.Leases) != 0 {
			return logs.ErrConflict
		}
		if row.RevokingOwner != "" && row.RevokingUntil.After(o.now()) {
			return nil
		}
		row.RevokingOwner = claim
		row.RevokingUntil = o.now().Add(revocationDeadline + 5*time.Second)
		owner = true
		return put(ctx, tx, operationsCollection, id, row)
	})
	if err != nil {
		return false, err
	}
	if !owner {
		return false, logs.ErrUnavailable
	}
	bounded, cancel := context.WithTimeout(ctx, revocationDeadline)
	defer cancel()
	confirmed, e := o.revoker.Revoke(bounded, g)
	if e != nil { // Finite provider failure is a durable unconfirmed terminal outcome.
		confirmed = false
	}
	// A cancelled worker leaves the reservation in place for another worker.
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	err = o.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		row, ok, e := get[operationRow](ctx, tx, operationsCollection, id)
		if e != nil {
			return e
		}
		if !ok || row.Generation != g.Generation || row.RevokingOwner != claim || len(row.Leases) != 0 {
			return logs.ErrConflict
		}
		if row.RevocationConfirmed != nil {
			return nil
		}
		row.RevocationConfirmed = &confirmed
		row.RevokingOwner = ""
		row.RevokingUntil = time.Time{}
		return put(ctx, tx, operationsCollection, id, row)
	})
	if err != nil {
		return false, err
	}
	return confirmed, nil
}
