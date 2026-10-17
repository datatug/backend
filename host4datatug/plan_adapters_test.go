// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

// spaceFaultDB fails every read once armed, after the personal space exists.
type spaceFaultDB struct {
	dal.DB
	fail bool
}

func (d *spaceFaultDB) Get(ctx context.Context, r record.Record) error {
	if d.fail {
		return errors.New("storage unavailable")
	}
	return d.DB.Get(ctx, r)
}

func verifiedRequestContext(t *testing.T, uid string) context.Context {
	t.Helper()
	previous := sneatauth.GetUserInfo
	t.Cleanup(func() { sneatauth.GetUserInfo = previous })
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{
			AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: uid, Email: "buyer@example.test"},
			ProviderUserInfo:     []*sneatauth.AuthProviderUserInfo{{UID: "google-" + uid, ProviderID: "google.com", Email: "buyer@example.test"}},
			EmailVerified:        true,
		}, nil
	}
	var ctx context.Context
	request := httptest.NewRequest(http.MethodPost, "https://datatug.app/v0/checkout/session", nil)
	request.RemoteAddr = "127.0.0.1:1234"
	WithRemoteClient(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() })).ServeHTTP(httptest.NewRecorder(), request)
	return ctx
}

func TestPersonalAccountForCheckoutResolvesOnlyAVerifiedBuyersPersonalSpace(t *testing.T) {
	registerContactusForPlanTests()
	ctx := verifiedRequestContext(t, "buyer")
	db := sneatcoretesting.NewMemoryDB()
	for _, bad := range []struct {
		db   dal.DB
		user string
	}{{nil, "buyer"}, {db, ""}} {
		if _, err := PersonalAccountForCheckout(ctx, bad.db, bad.user, nil); !errors.Is(err, facade4datatug.ErrPersonalAccountUnavailable) {
			t.Fatalf("unproved request %+v: %v", bad, err)
		}
	}
	// Without a verified bootstrap a missing user is never created.
	if _, err := PersonalAccountForCheckout(ctx, db, "buyer", nil); err == nil {
		t.Fatal("missing user was resolved without a verified bootstrap")
	}
	bootstrap, err := VerifiedPersonalBootstrap(ctx, "buyer")
	if err != nil {
		t.Fatal(err)
	}
	created, err := PersonalAccountForCheckout(ctx, db, "buyer", &bootstrap)
	if err != nil || created.ID == "" || created.Title == "" {
		t.Fatalf("bootstrap account: %+v %v", created, err)
	}
	again, err := PersonalAccountForCheckout(ctx, db, "buyer", nil)
	if err != nil || again.ID != created.ID {
		t.Fatalf("existing account: %+v %v", again, err)
	}
	if err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if err := PersonalOwner().VerifyPersonalOwner(ctx, tx, "buyer", created.ID); err != nil {
			return err
		}
		if err := PersonalOwner().VerifyPersonalOwner(ctx, tx, "someone-else", created.ID); err == nil {
			return errors.New("another user was accepted as the personal owner")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPersonalAccountForCheckoutRefusesUnreadableSpaces(t *testing.T) {
	registerContactusForPlanTests()
	ctx := verifiedRequestContext(t, "buyer")
	db := &spaceFaultDB{DB: sneatcoretesting.NewMemoryDB()}
	bootstrap, err := VerifiedPersonalBootstrap(ctx, "buyer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PersonalAccountForCheckout(ctx, db, "buyer", &bootstrap); err != nil {
		t.Fatal(err)
	}
	// The owner still resolves, then the space read faults: refuse, never guess.
	db.fail = true
	if _, err := PersonalAccountForCheckout(ctx, db, "buyer", nil); !errors.Is(err, facade4datatug.ErrPersonalAccountUnavailable) {
		t.Fatalf("space read fault: %v", err)
	}
}
