package facade4datatug

import (
	"context"
	"errors"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
)

// errShippingFinalizationDetected aborts a dry probe transaction as soon as it
// observes the operation-qualified, already persisted acceptance that only the
// finalization transaction reads. The probe's writes (there are none before
// that read) roll back, and the caller then runs the real finalization with the
// intended fault or fixture mutation armed.
var errShippingFinalizationDetected = errors.New("shipping finalization phase detected")

// shippingFinalizationFaultDB selects the finalization read/write phase by the
// EXACT operation acceptance key rather than by a global transaction ordinal.
// Initial acceptance is absent; Issue/Consume never read that acceptance.
type shippingFinalizationFaultDB struct {
	dal.DB
	acceptanceKey       *record.Key
	before              func()
	failCollection      string
	readFaultCollection string
	readFaultNth        int
	reads               *int

	armed                bool
	finalizationSelected bool
	finalizationEntered  bool
	injected             bool
	injectedKey          string
	injectedCollection   string
}

func (db *shippingFinalizationFaultDB) isAcceptance(r record.Record) bool {
	if db.acceptanceKey == nil || r.Key().Collection() != db.acceptanceKey.Collection() || r.Key().String() != db.acceptanceKey.String() {
		return false
	}
	switch acceptance := r.Data().(type) {
	case *models4datatug.DetectiveQueryAcceptance:
		return acceptance.Version == 1 && !acceptance.Completed
	case *models4datatug.DetectiveRunAcceptance:
		return acceptance.Version == 1 && !acceptance.Completed
	default:
		return false
	}
}

func (db *shippingFinalizationFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	if db.armed {
		return db.runFinalization(ctx, worker, options...)
	}
	// Probe this transaction for the finalization acceptance read. Every other
	// transaction completes normally through this same pass.
	selected := false
	err := db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &shippingFinalizationFaultTx{ReadwriteTransaction: tx, gate: db, probe: true, selected: &selected})
	}, options...)
	if !selected {
		return err
	}
	db.armed = true
	db.finalizationSelected = true
	if db.before != nil {
		db.before()
	}
	return db.runFinalization(ctx, worker, options...)
}

func (db *shippingFinalizationFaultDB) runFinalization(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &shippingFinalizationFaultTx{ReadwriteTransaction: tx, gate: db})
	}, options...)
}

type shippingFinalizationFaultTx struct {
	dal.ReadwriteTransaction
	gate     *shippingFinalizationFaultDB
	probe    bool
	selected *bool
}

func (tx *shippingFinalizationFaultTx) Get(ctx context.Context, r record.Record) error {
	err := tx.ReadwriteTransaction.Get(ctx, r)
	if err != nil {
		return err
	}
	if tx.gate.isAcceptance(r) && r.Exists() {
		if tx.probe {
			*tx.selected = true
			return errShippingFinalizationDetected
		}
		tx.gate.finalizationEntered = true
		if tx.gate.reads != nil {
			*tx.gate.reads = 0
		}
		return nil
	}
	return tx.readFault(r)
}

func (tx *shippingFinalizationFaultTx) GetMulti(ctx context.Context, records []record.Record) error {
	if err := tx.ReadwriteTransaction.GetMulti(ctx, records); err != nil {
		return err
	}
	for _, r := range records {
		if tx.gate.isAcceptance(r) && r.Exists() {
			if tx.probe {
				*tx.selected = true
				return errShippingFinalizationDetected
			}
			tx.gate.finalizationEntered = true
			if tx.gate.reads != nil {
				*tx.gate.reads = 0
			}
			return nil
		}
		if err := tx.readFault(r); err != nil {
			return err
		}
	}
	return nil
}

func (tx *shippingFinalizationFaultTx) readFault(r record.Record) error {
	if !tx.gate.finalizationEntered || tx.gate.readFaultCollection == "" || r.Key().Collection() != tx.gate.readFaultCollection {
		return nil
	}
	if tx.gate.reads == nil {
		return nil
	}
	*tx.gate.reads++
	if *tx.gate.reads != tx.gate.readFaultNth {
		return nil
	}
	tx.gate.injected = true
	tx.gate.injectedKey = r.Key().String()
	tx.gate.injectedCollection = r.Key().Collection()
	return errors.New("injected shipping finalization read failure")
}

func (tx *shippingFinalizationFaultTx) writeFault(r record.Record) error {
	if !tx.gate.finalizationEntered || tx.gate.failCollection == "" || r.Key().Collection() != tx.gate.failCollection {
		return nil
	}
	tx.gate.injected = true
	tx.gate.injectedKey = r.Key().String()
	tx.gate.injectedCollection = r.Key().Collection()
	return errors.New("injected shipping finalization write failure")
}

func (tx *shippingFinalizationFaultTx) Set(ctx context.Context, r record.Record) error {
	if err := tx.writeFault(r); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}

func (tx *shippingFinalizationFaultTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	if err := tx.writeFault(r); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, options...)
}

func (tx *shippingFinalizationFaultTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	if tx.gate.finalizationEntered && tx.gate.failCollection != "" && key.Collection() == tx.gate.failCollection {
		tx.gate.injected = true
		tx.gate.injectedKey = key.String()
		tx.gate.injectedCollection = key.Collection()
		return errors.New("injected shipping finalization update failure")
	}
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

func (tx *shippingFinalizationFaultTx) Delete(ctx context.Context, key *record.Key) error {
	if tx.gate.finalizationEntered && tx.gate.failCollection != "" && key.Collection() == tx.gate.failCollection {
		tx.gate.injected = true
		tx.gate.injectedKey = key.String()
		tx.gate.injectedCollection = key.Collection()
		return errors.New("injected shipping finalization delete failure")
	}
	return tx.ReadwriteTransaction.Delete(ctx, key)
}
