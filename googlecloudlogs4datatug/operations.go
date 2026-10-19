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
	Version             int64                `firestore:"version"`
	Generation          string               `firestore:"generation"`
	Closed              bool                 `firestore:"closed"`
	Leases              map[string]time.Time `firestore:"leases"`
	RevocationConfirmed *bool                `firestore:"revocationConfirmed"`
	RevokingOwner       string               `firestore:"revokingOwner"`
	RevokingUntil       time.Time            `firestore:"revokingUntil"`
}

func putOperation(ctx context.Context, tx dal.ReadwriteTransaction, id string, row operationRow) error {
	row.Version++
	return put(ctx, tx, operationsCollection, id, row)
}

// QuiescenceVerifier is configured only on an administrative Operations
// instance. It authenticates operator evidence and authoritatively establishes
// that every process able to run provider work for this generation has stopped,
// including a stalled revocation attempt, and cannot resume. Clock deadlines
// and heartbeats are insufficient. The closed Firestore fence rejects new work.
type QuiescenceVerifier interface {
	VerifyQuiesced(context.Context, logs.Grant, []byte) error
}

type QuiescenceVerifierFunc func(context.Context, logs.Grant, []byte) error

func (f QuiescenceVerifierFunc) VerifyQuiesced(ctx context.Context, g logs.Grant, evidence []byte) error {
	return f(ctx, g, evidence)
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
	db       dal.DB
	revoker  Revoker
	now      func() time.Time
	entropy  io.Reader
	recovery QuiescenceVerifier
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

// NewRecoveryOperations must be used only in a host operator worker whose
// verifier checks the operator identity and a deployment-wide stop receipt.
// Ordinary serving instances use NewOperations and cannot clear orphan leases.
func NewRecoveryOperations(db dal.DB, revoker Revoker, now func() time.Time, verifier QuiescenceVerifier) (*Operations, error) {
	if verifier == nil {
		return nil, logs.ErrInvalid
	}
	o, err := NewOperations(db, revoker, now)
	if err != nil {
		return nil, err
	}
	o.recovery = verifier
	return o, nil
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
		return putOperation(ctx, tx, opID, row)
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
				return putOperation(ctx, tx, opID, row)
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
		return putOperation(ctx, tx, id, row)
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
		if row.RevokingOwner != "" {
			return nil
		}
		row.RevokingOwner = claim
		row.RevokingUntil = o.now().Add(revocationDeadline + 5*time.Second)
		return putOperation(ctx, tx, id, row)
	})
	if err != nil {
		return false, err
	}
	// Once the owner is committed, caller cancellation must not strand it
	// before the synchronous provider call can record an outcome.
	claimCtx, claimCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	claimed, ok, err := get[operationRow](claimCtx, o.db, operationsCollection, id)
	claimCancel()
	if err != nil {
		return false, err
	}
	if !ok || claimed.Generation != g.Generation || claimed.RevokingOwner != claim || claimed.RevocationConfirmed != nil {
		return false, logs.ErrUnavailable
	}
	bounded, cancel := context.WithTimeout(ctx, revocationDeadline)
	defer cancel()
	confirmed, e := o.revoker.Revoke(bounded, g)
	if e != nil { // Finite provider failure is a durable unconfirmed terminal outcome.
		confirmed = false
	}
	// The provider has returned, so its outcome can be finalized even when the
	// caller was canceled. Never release the owner while Revoke is in flight.
	// A failed durable write retains the fence for verified quiescence recovery.
	finalizeCtx, finalizeCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer finalizeCancel()
	err = o.db.RunReadwriteTransaction(finalizeCtx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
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
		return putOperation(ctx, tx, id, row)
	})
	if err != nil {
		return false, err
	}
	return confirmed, nil
}

// ReconcileQuiesced is an explicit last-resort recovery for a process that
// died before releasing a lease or recording revocation. A separately
// configured recovery worker must verify authenticated, auditable evidence of
// quiescence; time expiry never unlocks it.
// The proof must cover the entire worker deployment capable of this grant
// generation, not merely the instance calling this method. No browser path
// should expose this operation.
func (o *Operations) ReconcileQuiesced(ctx context.Context, g logs.Grant, evidence []byte) error {
	if o.recovery == nil || len(evidence) == 0 || g.ID == "" || g.UID == "" || g.Generation == "" || g.State != logs.Revoking {
		return logs.ErrInvalid
	}
	id := operationID(g.ID, g.Generation)
	snapshot, ok, err := get[operationRow](ctx, o.db, operationsCollection, id)
	if err != nil {
		return err
	}
	if !ok || !snapshot.Closed || snapshot.Generation != g.Generation || snapshot.RevocationConfirmed != nil {
		return logs.ErrConflict
	}
	if err := o.recovery.VerifyQuiesced(ctx, g, evidence); err != nil {
		return err
	}
	return o.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		current, ok, err := get[grantRow](ctx, tx, grantCollection, grantID(g.ID))
		if err != nil {
			return err
		}
		if !ok || current.ID != g.ID || current.UID != g.UID || current.Generation != g.Generation || current.State != logs.Revoking {
			return logs.ErrConflict
		}
		row, ok, err := get[operationRow](ctx, tx, operationsCollection, id)
		if err != nil {
			return err
		}
		if !ok || !row.Closed || row.Generation != g.Generation || row.RevocationConfirmed != nil || row.Version != snapshot.Version {
			return logs.ErrConflict
		}
		row.Leases = nil
		row.RevokingOwner = ""
		row.RevokingUntil = time.Time{}
		return putOperation(ctx, tx, id, row)
	})
}
