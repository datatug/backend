package host4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestWatchIdentityRequiresCurrentAccountAndVerifiedRecipient(t *testing.T) {
	registerContactusForPlanTests()
	ctx := verifiedRequestContext(t, "watchbuyer")
	db := sneatcoretesting.NewMemoryDB()
	bootstrap, err := VerifiedPersonalBootstrap(ctx, "watchbuyer")
	if err != nil {
		t.Fatal(err)
	}
	account, err := PersonalAccountForCheckout(ctx, db, "watchbuyer", &bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	provider := &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "watchbuyer", Email: "buyer@example.test", PhoneNumber: "+15555550101"}, EmailVerified: true}
	var providerErr error
	read, err := NewWatchIdentityReader(func(context.Context, string) (*sneatauth.AuthUserInfo, error) { return provider, providerErr })
	if err != nil {
		t.Fatal(err)
	}
	native := dbo4userus.NewUserEntry("watchbuyer")
	if err = db.Get(ctx, native.Record); err != nil {
		t.Fatal(err)
	}
	native.Data.Email, native.Data.EmailVerified = "buyer@example.test", true
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, native.Record) }); err != nil {
		t.Fatal(err)
	}
	lookup := func() (watch.RecipientAuthority, error) {
		var result watch.RecipientAuthority
		e := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			var e error
			result, e = read(ctx, tx, "watchbuyer")
			return e
		})
		return result, e
	}
	got, err := lookup()
	if err != nil || got.AccountID != account.ID || got.Email != "buyer@example.test" || got.Phone != "+15555550101" || got.Paid {
		t.Fatalf("unverified authority %+v: %v", got, err)
	}
	for _, tc := range []struct {
		name     string
		provider *sneatauth.AuthUserInfo
		err      error
		want     error
	}{
		{"provider-unavailable", nil, errors.New("provider down"), facade4datatug.ErrDetectiveUnavailable},
		{"provider-missing", nil, nil, watch.ErrForbidden},
		{"provider-incomplete", &sneatauth.AuthUserInfo{}, nil, watch.ErrForbidden},
		{"provider-foreign", &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "foreign"}}, nil, watch.ErrForbidden},
		{"provider-disabled", &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "watchbuyer"}, Disabled: true}, nil, watch.ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := provider
			provider, providerErr = tc.provider, tc.err
			defer func() { provider, providerErr = old, nil }()
			if _, e := lookup(); !errors.Is(e, tc.want) {
				t.Fatal(e)
			}
		})
	}
	for _, tc := range []struct {
		name string
		edit func(*dbo4userus.UserDbo)
	}{
		{"inactive", func(u *dbo4userus.UserDbo) { u.Status = dbmodels.StatusArchived }},
		{"merged", func(u *dbo4userus.UserDbo) { u.MergedIntoUserID = "survivor" }},
		{"anonymous", func(u *dbo4userus.UserDbo) { u.IsAnonymous = true }},
		{"no-personal-account", func(u *dbo4userus.UserDbo) { u.Spaces = nil; u.SpaceIDs = nil; u.DefaultSpaceID = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := dbo4userus.NewUserEntry("watchbuyer")
			if e := db.Get(ctx, row.Record); e != nil {
				t.Fatal(e)
			}
			tc.edit(row.Data)
			if e := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, row.Record) }); e != nil {
				t.Fatal(e)
			}
			if _, e := lookup(); !errors.Is(e, watch.ErrForbidden) {
				t.Fatal(e)
			}
			if e := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, native.Record) }); e != nil {
				t.Fatal(e)
			}
		})
	}
	provider.Email = "foreign@example.test"
	if got, e := lookup(); e != nil || got.Email != "" {
		t.Fatalf("recipient substitution: %+v %v", got, e)
	}
	provider.Email = "buyer@example.test"
	provider.EmailVerified = false
	if got, e := lookup(); e != nil || got.Email != "" {
		t.Fatalf("unverified recipient: %+v %v", got, e)
	}
	if _, e := NewWatchIdentityReader(nil); !errors.Is(e, watch.ErrInvalid) {
		t.Fatal(e)
	}
	if _, e := read(ctx, nil, "watchbuyer"); !errors.Is(e, watch.ErrForbidden) {
		t.Fatal(e)
	}
	if e := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, e := read(ctx, tx, ""); !errors.Is(e, watch.ErrForbidden) {
			t.Fatal(e)
		}
		if _, e := read(ctx, tx, "missing"); !errors.Is(e, watch.ErrForbidden) {
			t.Fatal(e)
		}
		sentinel := errors.New("storage failure")
		if _, e := read(ctx, activeAccountReadFailureTx{tx, sentinel}, "watchbuyer"); !errors.Is(e, sentinel) {
			t.Fatal(e)
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
}
