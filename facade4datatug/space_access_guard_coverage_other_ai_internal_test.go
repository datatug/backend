// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

type guardAIAdmissionFaultDB struct {
	dal.DB
	key  *record.Key
	fail error
}

type guardAIAdmissionFaultTx struct {
	dal.ReadTransaction
	db *guardAIAdmissionFaultDB
}

func (tx guardAIAdmissionFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.db.key != nil && r.Key().String() == tx.db.key.String() {
		return tx.db.fail
	}
	return tx.ReadTransaction.Get(ctx, r)
}

func (db *guardAIAdmissionFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, guardAIAdmissionFaultTx{ReadTransaction: tx, db: db})
	}, options...)
}

func TestGuardCoverageOtherAIEligibilityAdmissionReadPortFault(t *testing.T) {
	f := otherGuardNewManagedGrantFixture(t)
	service := f.service()
	projectRecord, _ := m.NewSharedLinkedProjectRecord(otherGuardOwnerSpace, otherGuardProject)
	projectRef := projectFixtureRef(otherGuardOwnerSpace, otherGuardProject)
	admissionRecord, _ := m.NewProjectAdmissionRecord(string(projectRef.SpaceID), projectRef.ItemRef.ItemID)
	_ = projectRecord
	sentinel := errors.New("ai admission read sentinel")
	service.db = &guardAIAdmissionFaultDB{DB: f.db, key: admissionRecord.Key(), fail: sentinel}
	_, err := service.ReadSharedProjectAIEligibility(context.Background(), otherGuardMember, otherGuardOwnerSpace, otherGuardProject)
	if !errors.Is(err, sentinel) {
		t.Fatalf("AI admission read port fault = %T %v, want sentinel", err, err)
	}
}
