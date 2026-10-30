package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

func TestAccessControlStorageFaultsNeverPublishSuccessfulPartialResults(t *testing.T) {
	for _, operation := range []string{"configure", "request", "approve", "read", "list", "resolve"} {
		t.Run(operation, func(t *testing.T) {
			for failAt := 1; failAt <= 30; failAt++ {
				f := newAccessUnitFixture(t)
				var grant AccessGrantView
				if operation != "configure" {
					f.protect(t, 0)
					if operation != "request" {
						grant = f.request(t, "")
					}
				}
				fault := &cloudFaultDB{DB: f.db, failAt: failAt, err: errors.New("storage fault")}
				f.service.options.Project.db = fault
				ctx := context.Background()
				var err error
				switch operation {
				case "configure":
					_, err = f.service.SetAccessProtection(ctx, f.owner, f.protectionCommand())
				case "request":
					_, err = f.service.RequestAccess(ctx, f.sam, f.requestCommand())
				case "approve":
					_, err = f.service.DecideAccess(ctx, f.owner, AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: grant.Grant.ID, ExpectedRevision: 1}, dataaccess.Approved)
				case "read":
					_, err = f.service.ReadAccessProtection(ctx, f.sam, f.scope)
				case "list":
					_, err = f.service.ListAccessRequests(ctx, f.sam, f.scope)
				case "resolve":
					_, err = f.service.ResolveAccess(ctx, f.sam, f.scope)
				}
				if fault.seen < failAt {
					if err != nil {
						t.Fatalf("unfaulted %s: %v", operation, err)
					}
					return
				}
				if err == nil {
					t.Fatalf("%s ignored fault %d", operation, failAt)
				}
				if operation == "approve" {
					r, value := models4datatug.NewAccessGrantRecord(f.scope.SpaceID, grant.Grant.ID)
					if e := f.db.Get(ctx, r); e != nil || value.DecodeGrant() != nil || value.Grant.State != dataaccess.Requested || value.Grant.Revision != 1 {
						t.Fatalf("partial approval escaped rollback: %+v %v", value, e)
					}
				}
			}
			t.Fatal("fault sweep did not terminate")
		})
	}
}

type accessFaultIDs struct {
	n  int
	at int
	id string
}

func (p *accessFaultIDs) NewID(context.Context) (string, error) {
	p.n++
	if p.n == p.at {
		return p.id, errors.New("ID unavailable")
	}
	return "safe-id", nil
}

func TestAccessControlIDAndConnectionFailuresDenyWithoutMutation(t *testing.T) {
	for _, operation := range []string{"configure", "request", "decide"} {
		f := newAccessUnitFixture(t)
		var g AccessGrantView
		if operation != "configure" {
			f.protect(t, 0)
			g = f.request(t, "")
		}
		f.service.options.IDs = &accessFaultIDs{at: 1}
		var err error
		switch operation {
		case "configure":
			_, err = f.service.SetAccessProtection(context.Background(), f.owner, f.protectionCommand())
		case "request":
			_, err = f.service.RequestAccess(context.Background(), f.sam, f.requestCommand())
		case "decide":
			_, err = f.service.DecideAccess(context.Background(), f.owner, AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: g.Grant.ID, ExpectedRevision: 1}, dataaccess.Approved)
		}
		if !errors.Is(err, ErrAccessControlUnavailable) {
			t.Fatalf("%s ID: %v", operation, err)
		}
	}
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	f.service.options.IDs = &accessFaultIDs{at: 2}
	if _, err := f.service.RequestAccess(context.Background(), f.sam, f.requestCommand()); !errors.Is(err, ErrAccessControlUnavailable) {
		t.Fatal(err)
	}
	f.service.options.IDs = fakeIDGenerator{next: "../invalid"}
	if _, err := f.service.RequestAccess(context.Background(), f.sam, f.requestCommand()); !errors.Is(err, ErrAccessControlUnavailable) {
		t.Fatal(err)
	}
	f.connections.err = errors.New("source offline")
	if _, err := f.service.ReadAccessProtection(context.Background(), f.sam, f.scope); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatal(err)
	}
	f.connections.err = nil
	f.connections.fingerprint = dataaccess.Fingerprint{}
	if _, err := f.service.ReadAccessProtection(context.Background(), f.sam, f.scope); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatal(err)
	}
	bad := f.scope
	bad.ConnectionID = "../invalid"
	if _, err := f.service.ReadAccessProtection(context.Background(), f.sam, bad); !errors.Is(err, ErrAccessControlInvalid) {
		t.Fatal(err)
	}
}

type accessQueryTx struct {
	dal.ReadTransaction
	reader dal.RecordsReader
	err    error
}

func (t accessQueryTx) ExecuteQueryToRecordsReader(context.Context, dal.Query) (dal.RecordsReader, error) {
	return t.reader, t.err
}

type accessRows struct {
	rows   []record.Record
	err    error
	closed bool
}

func (r *accessRows) Next() (record.Record, error) {
	if r.err != nil {
		return nil, r.err
	}
	if len(r.rows) == 0 {
		return nil, dal.ErrNoMoreRecords
	}
	next := r.rows[0]
	r.rows = r.rows[1:]
	return next, nil
}
func (*accessRows) Cursor() (string, error) { return "", nil }
func (r *accessRows) Close() error          { r.closed = true; return nil }

func TestAccessControlBoundedQueriesRejectOversizeMalformedAndReadFailure(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	g := f.request(t, "")
	for _, tc := range []struct {
		name string
		rows []record.Record
		err  error
	}{
		{name: "oversized", rows: make([]record.Record, 101)},
		{name: "nonstring-id", rows: []record.Record{record.NewRecordWithData(record.NewKeyWithID("accessGrants", 12), new(models4datatug.AccessGrant))}},
		{name: "unknown-id", rows: []record.Record{record.NewRecordWithData(record.NewKeyWithID("accessGrants", "unknown"), new(models4datatug.AccessGrant))}},
		{name: "reader-failure", err: errors.New("reader failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := tc.rows
			if tc.name == "oversized" {
				for i := range rows {
					rows[i] = record.NewRecordWithData(record.NewKeyWithID("accessGrants", g.Grant.ID), new(models4datatug.AccessGrant))
				}
			}
			reader := &accessRows{rows: rows, err: tc.err}
			err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				_, e := f.service.listAccessGrants(ctx, accessQueryTx{ReadTransaction: tx, reader: reader}, f.sam, f.scope, true)
				return e
			})
			if err == nil || !reader.closed {
				t.Fatalf("query error=%v closed=%v", err, reader.closed)
			}
		})
	}
	if err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := f.service.loadGrant(ctx, tx, f.sam, f.scope.AccessProjectScope, "../invalid")
		return e
	}); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatal(err)
	}
}

func TestAccessControlGrantUnionBaselineAndCredentialDeadline(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	short := f.request(t, "")
	f.decide(t, f.owner, short, dataaccess.Approved)
	f.at = f.at.Add(5 * time.Second)
	long := f.request(t, "")
	f.decide(t, f.owner, long, dataaccess.Approved)
	resolved, err := f.service.ResolveAccess(context.Background(), f.sam, f.scope)
	if err != nil || len(resolved.Grants) != 2 || !resolved.ValidUntil.Equal(long.Grant.ExpiresAt) {
		t.Fatalf("union %+v %v", resolved, err)
	}
	f.changePolicy(t, func(p *models4datatug.AccessProtection) { p.Protection.ReadPosture = dataaccess.ReadAll })
	resolved, err = f.service.ResolveAccess(context.Background(), f.sam, f.scope)
	if err != nil || !resolved.ValidUntil.Equal(f.at.Add(time.Minute)) {
		t.Fatalf("grant narrowed all baseline: %+v %v", resolved, err)
	}
	actor := f.sam
	actor.ValidUntil = f.at.Add(2 * time.Second)
	resolved, err = f.service.ResolveAccess(context.Background(), actor, f.scope)
	if err != nil || !resolved.ValidUntil.Equal(actor.ValidUntil) {
		t.Fatalf("credential deadline: %+v %v", resolved, err)
	}
	if !accessSameFingerprint(dataaccess.Fingerprint{Address: "same"}, dataaccess.Fingerprint{Address: "same"}) || accessSameFingerprint(dataaccess.Fingerprint{Address: "same"}, dataaccess.Fingerprint{Address: "other"}) {
		t.Fatal("address fallback changed")
	}
}

func TestAccessControlExplicitSelfApprovalNeedsEveryOptInAndNativeProof(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.service.options.AllowSelfApproval = true
	command := f.protectionCommand()
	command.AllowSelfApproval = true
	command.Delegations[0].AllowSelfApproval = true
	if _, err := f.service.SetAccessProtection(context.Background(), f.owner, command); err != nil {
		t.Fatal(err)
	}
	grant, err := f.service.RequestAccess(context.Background(), f.owner, f.requestCommand())
	if err != nil {
		t.Fatal(err)
	}
	approved := f.decide(t, f.owner, grant, dataaccess.Approved)
	if !approved.Grant.Decision.Self {
		t.Fatal("explicit self approval not recorded")
	}
	// A valid raw subject still has no authority with a product bearer.
	actor := f.sam
	actor.Subject = f.owner.Subject
	list, err := f.service.ListAccessRequests(context.Background(), actor, f.scope)
	if err != nil || len(list.Grants) != 1 || list.Grants[0].CanApprove {
		t.Fatalf("delegated decision capability: %+v %v", list, err)
	}
	values := cloneAccessDelegations(command.Delegations)
	values[0].Permissions[0] = "mutated"
	if reflect.DeepEqual(values, command.Delegations) {
		t.Fatal("delegations aliased")
	}
}

func TestAccessControlPersistenceRejectsUnencodableGrantBeforeStorage(t *testing.T) {
	r, value := models4datatug.NewAccessGrantRecord("space", "grant")
	value.Grant.ExpiresAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := persistAccessGrant(context.Background(), nil, r, value, true); err == nil {
		t.Fatal("unencodable grant reached storage")
	}
}
