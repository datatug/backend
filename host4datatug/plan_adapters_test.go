// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-core-modules/userus/dal4userus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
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

// faultTx fails every read of one collection inside a real transaction.
type faultTx struct {
	dal.ReadTransaction
	collection string
}

func (tx faultTx) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == tx.collection {
		return errors.New("storage unavailable")
	}
	return tx.ReadTransaction.Get(ctx, r)
}

// userTx answers the user read with a stored user record and records the
// IDs of the spaces read after it, so a case proves which check refused it.
type userTx struct {
	dal.ReadTransaction
	user       *dbo4userus.UserDbo
	spaceReads *[]string
}

func (tx userTx) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() != "users" {
		if r.Key().Collection() == "spaces" && tx.spaceReads != nil {
			*tx.spaceReads = append(*tx.spaceReads, r.Key().ID.(string))
		}
		return tx.ReadTransaction.Get(ctx, r)
	}
	*r.Data().(*dbo4userus.UserDbo) = *tx.user
	r.SetError(nil)
	return nil
}

// The directory's in-transaction read finds the personal space the resolver
// created and never creates one; storage failures are not folded into "none".
func TestReadPersonalAccountInTransactionReadsOnlyAnExistingPersonalSpace(t *testing.T) {
	registerContactusForPlanTests()
	ctx := verifiedRequestContext(t, "buyer")
	db := sneatcoretesting.NewMemoryDB()
	read := func(userID string, wrap func(dal.ReadTransaction) dal.ReadTransaction) (account facade4datatug.PersonalAccount, err error) {
		err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) (err error) {
			account, err = PersonalDirectory(db).ReadPersonalAccount(ctx, wrap(tx), userID)
			return err
		})
		return account, err
	}
	same := func(tx dal.ReadTransaction) dal.ReadTransaction { return tx }
	if _, err := ReadPersonalAccountInTransaction(ctx, nil, "buyer"); !errors.Is(err, facade4datatug.ErrPersonalAccountUnavailable) {
		t.Fatalf("no transaction: %v", err)
	}
	for _, user := range []string{"", "buyer"} {
		if _, err := read(user, same); !errors.Is(err, facade4datatug.ErrPersonalAccountUnavailable) {
			t.Fatalf("user %q without a record: %v", user, err)
		}
	}
	if _, err := read("buyer", func(tx dal.ReadTransaction) dal.ReadTransaction { return faultTx{tx, "users"} }); err == nil || errors.Is(err, facade4datatug.ErrPersonalAccountUnavailable) {
		t.Fatalf("user read fault: %v", err)
	}
	bootstrap, err := VerifiedPersonalBootstrap(ctx, "buyer")
	if err != nil {
		t.Fatal(err)
	}
	created, err := PersonalAccountForCheckout(ctx, db, "buyer", &bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := read("buyer", same); err != nil || got.ID != created.ID || got.Title == "" {
		t.Fatalf("existing personal account = %+v, %v", got, err)
	}
	if _, err := read("buyer", func(tx dal.ReadTransaction) dal.ReadTransaction { return faultTx{tx, "spaces"} }); err == nil || errors.Is(err, facade4datatug.ErrPersonalAccountUnavailable) {
		t.Fatalf("space read fault: %v", err)
	}
	// Variants of the buyer's real, valid user record: only Spaces changes.
	stored, err := dal4userus.GetUserByID(ctx, db, "buyer")
	if err != nil {
		t.Fatal(err)
	}
	own := stored.Data.Spaces[created.ID]
	if own == nil {
		t.Fatalf("buyer has no brief for %s", created.ID)
	}
	// Another user's real personal space, to spoof as the buyer's.
	otherCtx := verifiedRequestContext(t, "other")
	otherBootstrap, err := VerifiedPersonalBootstrap(otherCtx, "other")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := PersonalAccountForCheckout(otherCtx, db, "other", &otherBootstrap)
	if err != nil || foreign.ID == created.ID {
		t.Fatalf("other account: %+v %v", foreign, err)
	}
	second := *own
	for _, c := range []struct {
		name   string
		spaces map[string]*dbo4userus.UserSpaceBrief
		// reads are the spaces the owner check must reach; nil means it
		// is refused before any space read.
		reads []string
		ok    bool
	}{
		{name: "own personal space", spaces: map[string]*dbo4userus.UserSpaceBrief{created.ID: own}, reads: []string{created.ID}, ok: true},
		{name: "no spaces", spaces: nil},
		{name: "nil brief", spaces: map[string]*dbo4userus.UserSpaceBrief{created.ID: nil}},
		{name: "missing space", spaces: map[string]*dbo4userus.UserSpaceBrief{"p_gone": own}, reads: []string{"p_gone"}},
		{name: "foreign space", spaces: map[string]*dbo4userus.UserSpaceBrief{foreign.ID: own}, reads: []string{foreign.ID}},
		{name: "two personal spaces", spaces: map[string]*dbo4userus.UserSpaceBrief{created.ID: own, "p_two": &second}},
	} {
		user := *stored.Data
		user.Spaces, user.SpaceIDs, user.DefaultSpaceID = c.spaces, nil, ""
		for id := range c.spaces {
			user.SpaceIDs = append(user.SpaceIDs, id)
		}
		var reads []string
		got, err := read("buyer", func(tx dal.ReadTransaction) dal.ReadTransaction {
			return userTx{tx, &user, &reads}
		})
		if c.ok {
			if err != nil || got.ID != created.ID {
				t.Fatalf("%s: %+v, %v", c.name, got, err)
			}
		} else if !errors.Is(err, facade4datatug.ErrPersonalAccountUnavailable) {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !slices.Equal(reads, c.reads) {
			t.Fatalf("%s: space reads = %v, want %v", c.name, reads, c.reads)
		}
	}
}
