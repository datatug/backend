package facade4datatug

import (
	"context"
	"sync"
	"time"

	"github.com/dal-go/dalgo/dal"
)

type watchProjectWriteGate struct {
	token chan struct{}
	users int
}

// The project generation already serializes retained writes in Firestore.
// Admit local writers before opening transactions instead of letting them hold
// read locks and exhaust their budget retrying one another. This is scheduling,
// never authorization: other instances still use the same SDK/fence contract.
type watchProjectWriteAdmission struct {
	mu       sync.Mutex
	projects map[[2]string]*watchProjectWriteGate
}

func (a *watchProjectWriteAdmission) acquire(ctx context.Context, key [2]string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	if a.projects == nil {
		a.projects = make(map[[2]string]*watchProjectWriteGate)
	}
	gate := a.projects[key]
	if gate == nil {
		gate = &watchProjectWriteGate{token: make(chan struct{}, 1)}
		gate.token <- struct{}{}
		a.projects[key] = gate
	}
	gate.users++
	a.mu.Unlock()
	forget := func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		gate.users--
		if gate.users == 0 {
			delete(a.projects, key)
		}
	}
	select {
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	case <-gate.token:
	}
	var once sync.Once
	release := func() { once.Do(func() { gate.token <- struct{}{}; forget() }) }
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

type watchProjectWriteDB struct {
	dal.DB
	admission *watchProjectWriteAdmission
	key       [2]string
}

func (db watchProjectWriteDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	// Waiting shares the existing ten-second Watch transaction budget. The
	// inner admission/SDK cannot reset or extend this earlier deadline.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	release, err := db.admission.acquire(ctx, db.key)
	if err != nil {
		return err
	}
	defer release()
	return db.DB.RunReadwriteTransaction(ctx, worker, options...)
}
