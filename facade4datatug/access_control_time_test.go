package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

func TestAccessControlSourceBindingFailsEveryBoundaryClosed(t *testing.T) {
	for _, operation := range []string{"configure", "request", "decide", "read", "list", "resolve"} {
		f := newAccessUnitFixture(t)
		f.protect(t, 0)
		g := f.request(t, "")
		f.connections.err = errors.New("identity unavailable")
		ctx := context.Background()
		var err error
		switch operation {
		case "configure":
			c := f.protectionCommand()
			c.ExpectedRevision = 1
			_, err = f.service.SetAccessProtection(ctx, f.owner, c)
		case "request":
			_, err = f.service.RequestAccess(ctx, f.sam, f.requestCommand())
		case "decide":
			_, err = f.service.DecideAccess(ctx, f.owner, AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: g.Grant.ID, ExpectedRevision: 1}, dataaccess.Approved)
		case "read":
			_, err = f.service.ReadAccessProtection(ctx, f.sam, f.scope)
		case "list":
			_, err = f.service.ListAccessRequests(ctx, f.sam, f.scope)
		case "resolve":
			_, err = f.service.ResolveAccess(ctx, f.sam, f.scope)
		}
		if !errors.Is(err, ErrAccessControlDenied) {
			t.Fatalf("%s binding failure: %v", operation, err)
		}
	}
}

type accessIDFunc func(context.Context) (string, error)

func (f accessIDFunc) NewID(ctx context.Context) (string, error) { return f(ctx) }

func TestAccessControlRechecksProofWhenTransactionStartsAfterIDLatency(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.service.options.IDs = accessIDFunc(func(context.Context) (string, error) { f.at = f.owner.Decision.ValidUntil; return "event", nil })
	if _, err := f.service.SetAccessProtection(context.Background(), f.owner, f.protectionCommand()); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatalf("expired pre-tx proof: %v", err)
	}
}

func TestAccessControlReadAndRequestRecheckAfterBindingLatency(t *testing.T) {
	for _, operation := range []string{"read", "list", "request-credential", "request-expiry"} {
		f := newAccessUnitFixture(t)
		f.protect(t, 0)
		command := f.requestCommand()
		f.service.options.Connections = accessAfterIOConnections{f.connections, func() {
			f.at = f.sam.ValidUntil
			if operation == "request-expiry" {
				f.at = command.Request.ExpiresAt
			}
		}}
		var err error
		switch operation {
		case "read":
			_, err = f.service.ReadAccessProtection(context.Background(), f.sam, f.scope)
		case "list":
			_, err = f.service.ListAccessRequests(context.Background(), f.sam, f.scope)
		default:
			_, err = f.service.RequestAccess(context.Background(), f.sam, command)
		}
		if err == nil {
			t.Fatalf("%s returned stale authority", operation)
		}
	}
}

func TestAccessControlDecisionCannotOutliveProofRequestOrCurrentSubject(t *testing.T) {
	for _, operation := range []string{"proof-expiry", "request-expiry", "current-subject"} {
		f := newAccessUnitFixture(t)
		f.protect(t, 0)
		g := f.request(t, "")
		if operation == "current-subject" {
			// Change only the contact's current UID; the reciprocal project edge
			// remains, and must not authorize a decision for its old subject.
			keyRecord, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef(f.scope.SpaceID, "sam-contact"))
			v := new(projectContactFixture)
			r := record.NewRecordWithData(keyRecord.Key(), v)
			if err := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				if err := tx.Get(ctx, r); err != nil {
					return err
				}
				v.UserID = "now-different-user"
				return tx.Set(ctx, r)
			}); err != nil {
				t.Fatal(err)
			}
		} else {
			f.service.options.Connections = accessAfterIOConnections{f.connections, func() {
				f.at = g.Grant.ExpiresAt
				if operation == "proof-expiry" {
					f.at = f.owner.Decision.ValidUntil
				}
			}}
		}
		if _, err := f.service.DecideAccess(context.Background(), f.owner, AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: g.Grant.ID, ExpectedRevision: 1}, dataaccess.Approved); err == nil {
			t.Fatalf("%s approval succeeded", operation)
		}
	}
}

func TestAccessControlFrozenRequestCaseAndPolicyMetadata(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	command := f.requestCommand()
	command.Request.CaseRef = &dataaccess.CaseRef{Kind: "case", ID: "case-id"}
	f.service.options.Connections = accessAfterIOConnections{f.connections, func() { command.Request.Permissions[0] = dataaccess.DataWrite; command.Request.CaseRef.ID = "changed" }}
	result, err := f.service.RequestAccess(context.Background(), f.sam, command)
	if err != nil || result.Grant.Permissions[0] != dataaccess.DataRead || result.Grant.CaseRef.ID != "case-id" {
		t.Fatalf("request alias changed grant: %+v %v", result, err)
	}
	f.service.options.Connections = f.connections
	f.changeGrant(t, result.Grant.ID, func(g *models4datatug.AccessGrant) { g.Fingerprint.EngineIdentity = "changed" })
	if _, err = f.service.ListAccessRequests(context.Background(), f.sam, f.scope); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatalf("stale list binding: %v", err)
	}
}

func TestAccessControlTerminalStateAndMalformedProjectGraph(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	g := f.request(t, "")
	g = f.decide(t, f.owner, g, dataaccess.Refused)
	c := AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: g.Grant.ID, ExpectedRevision: g.Grant.Revision}
	if _, err := f.service.DecideAccess(context.Background(), f.owner, c, dataaccess.Approved); !errors.Is(err, ErrAccessControlConflict) {
		t.Fatal(err)
	}
	expiry := f.at.Add(time.Second)
	c.ExpiresAt = &expiry
	if _, err := f.service.DecideAccess(context.Background(), f.owner, c, dataaccess.Refused); !errors.Is(err, ErrAccessControlInvalid) {
		t.Fatal(err)
	}
	if _, err := f.service.DecideAccess(context.Background(), f.owner, c, "future"); !errors.Is(err, ErrAccessControlInvalid) {
		t.Fatal(err)
	}
	delete(f.service.options.Project.ownerLinks.catalog.roles, "viewer")
	if _, err := f.service.ResolveAccess(context.Background(), f.owner, f.scope); !errors.Is(err, ErrAccessControlDenied) {
		t.Fatal(err)
	}
}

type accessCommitDeadlineDB struct{ dal.DB }

func (d accessCommitDeadlineDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := worker(ctx, tx); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}, options...)
}

func TestAccessControlDirectFacadeBoundsCommitByVerifiedProofDeadline(t *testing.T) {
	f := newAccessUnitFixture(t)
	now := time.Now().UTC()
	f.service.options.Project.now = time.Now
	f.owner.ValidUntil = now.Add(time.Hour)
	f.owner.Decision = &AccessDecisionProof{AuthTime: now, ValidUntil: now.Add(30 * time.Millisecond), BindingID: "independent-pin", BindingRevision: 1}
	f.service.options.Project.db = accessCommitDeadlineDB{f.db}
	if _, err := f.service.SetAccessProtection(context.Background(), f.owner, f.protectionCommand()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unbounded direct commit: %v", err)
	}
	r, _ := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, models4datatug.AccessProtectionID(f.scope.ProjectID, f.scope.ConnectionID))
	if err := f.db.Get(context.Background(), r); !record.IsNotFound(err) {
		t.Fatalf("expired proof commit survived: %v", err)
	}
}
