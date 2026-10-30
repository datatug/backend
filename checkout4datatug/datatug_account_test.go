// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/datatug/backend/host4datatug"
	"github.com/sneat-co/contactus/backend/contactusext"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

var contactusTestOnce sync.Once

func checkoutRequestContext() context.Context {
	var ctx context.Context
	r := httptest.NewRequest(http.MethodPost, "https://datatug.app/v0/checkout/session", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	host4datatug.WithRemoteClient(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		ctx = request.Context()
	})).ServeHTTP(httptest.NewRecorder(), r)
	return ctx
}

func registerContactusForPersonalAccountTests() {
	contactusTestOnce.Do(func() { _ = contactusext.Extension() })
}

type fakeLiveSubscription struct {
	mode subscriptions.Mode
	live bool
	err  error
}

func (f *fakeLiveSubscription) ReadAccountLiveSubscription(_ context.Context, mode subscriptions.Mode, family, account string) (bool, error) {
	f.mode = mode
	if family != "datatug" || account == "" {
		return false, errors.New("wrong account lookup")
	}
	if f.err != nil {
		return false, f.err
	}
	return f.live, nil
}

func TestCheckoutPersonalAccountUsesVerifiedIdentityAndRequestClient(t *testing.T) {
	registerContactusForPersonalAccountTests()
	previous := sneatauth.GetUserInfo
	t.Cleanup(func() { sneatauth.GetUserInfo = previous })
	sneatauth.GetUserInfo = func(_ context.Context, id string) (*sneatauth.AuthUserInfo, error) {
		if id != "buyer" {
			return nil, errors.New("unexpected principal")
		}
		return &sneatauth.AuthUserInfo{
			AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "buyer", Email: "buyer@example.test"},
			ProviderUserInfo:     []*sneatauth.AuthProviderUserInfo{{UID: "google-buyer", ProviderID: "google.com", Email: "buyer@example.test"}},
			EmailVerified:        true,
		}, nil
	}
	db := sneatcoretesting.NewMemoryDB()
	live := &fakeLiveSubscription{}
	resolver := checkoutAccountResolver{db: db, activity: live}
	product := subscriptions.ProductSpec{Family: "datatug", AccountKind: subscriptions.AccountKindPersonal}
	if _, err := resolver.ResolveCheckoutAccount(context.Background(), "buyer", product); !errors.Is(err, subscriptions.ErrAccountNotAdmin) {
		t.Fatalf("mode-less resolver admitted checkout: %v", err)
	}
	if _, err := resolver.ResolveCheckoutAccountForMode(context.Background(), subscriptions.ModeTest, "buyer", product); err == nil {
		t.Fatal("missing genuine request client admitted new account")
	}
	var result subscriptions.AccountIntent
	request := httptest.NewRequest(http.MethodPost, "https://datatug.app/v0/checkout/session", nil)
	request.RemoteAddr = "127.0.0.1:1234"
	host4datatug.WithRemoteClient(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		var err error
		result, err = resolver.ResolveCheckoutAccountForMode(request.Context(), subscriptions.ModeTest, "buyer", product)
		if err != nil {
			t.Errorf("verified missing-user checkout: %v", err)
		}
	})).ServeHTTP(httptest.NewRecorder(), request)
	if result.ID == "" || result.Kind != subscriptions.AccountKindPersonal || result.LiveSubscription || live.mode != subscriptions.ModeTest {
		t.Fatalf("personal account result: %+v mode=%q", result, live.mode)
	}
	// An existing account needs no Admin provider response or profile mutation.
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return nil, errors.New("Admin unavailable")
	}
	live.live = true
	again, err := resolver.ResolveCheckoutAccountForMode(context.Background(), subscriptions.ModeLive, "buyer", product)
	if err != nil || again.ID != result.ID || !again.LiveSubscription || live.mode != subscriptions.ModeLive {
		t.Fatalf("existing owner lookup: %+v %v mode=%q", again, err, live.mode)
	}
}

func TestCheckoutPersonalAccountRejectsUnprovedContextAndReaderFault(t *testing.T) {
	registerContactusForPersonalAccountTests()
	db := sneatcoretesting.NewMemoryDB()
	product := subscriptions.ProductSpec{Family: "datatug", AccountKind: subscriptions.AccountKindPersonal}
	for _, resolver := range []checkoutAccountResolver{{}, {db: db}} {
		if _, err := resolver.ResolveCheckoutAccountForMode(context.Background(), subscriptions.ModeTest, "buyer", product); !errors.Is(err, subscriptions.ErrAccountNotAdmin) {
			t.Fatalf("missing authority: %v", err)
		}
	}
	live := &fakeLiveSubscription{}
	resolver := checkoutAccountResolver{db: db, activity: live}
	for _, bad := range []struct {
		buyer   string
		product subscriptions.ProductSpec
	}{
		{"", product}, {"buyer", subscriptions.ProductSpec{Family: "other", AccountKind: subscriptions.AccountKindPersonal}}, {"buyer", subscriptions.ProductSpec{Family: "datatug", AccountKind: subscriptions.AccountKindOrganisation}},
	} {
		if _, err := resolver.ResolveCheckoutAccountForMode(context.Background(), subscriptions.ModeTest, bad.buyer, bad.product); !errors.Is(err, subscriptions.ErrAccountNotAdmin) {
			t.Fatalf("unproved request %+v: %v", bad, err)
		}
	}
	previous := sneatauth.GetUserInfo
	t.Cleanup(func() { sneatauth.GetUserInfo = previous })
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return nil, errors.New("auth unavailable")
	}
	ctx := checkoutRequestContext()
	if _, err := resolver.ResolveCheckoutAccountForMode(ctx, subscriptions.ModeTest, "buyer", product); !errors.Is(err, subscriptions.ErrAccountNotAdmin) {
		t.Fatalf("missing verified Firebase user: %v", err)
	}
	// A verified principal without a canonical linked account cannot bootstrap
	// a personal space. A provider UID is sufficient; this fixture has none.
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "buyer"}, ProviderUserInfo: []*sneatauth.AuthProviderUserInfo{{ProviderID: "google.com"}}}, nil
	}
	if _, err := resolver.ResolveCheckoutAccountForMode(ctx, subscriptions.ModeTest, "buyer", product); !errors.Is(err, subscriptions.ErrAccountNotAdmin) {
		t.Fatalf("incomplete bootstrap was accepted: %v", err)
	}
	// Give the reader an existing, valid owner, then inject an activity read
	// fault. It must not issue a payable form from a guessed live state.
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "buyer", Email: "buyer@example.test"}, ProviderUserInfo: []*sneatauth.AuthProviderUserInfo{{UID: "google-buyer", ProviderID: "google.com", Email: "buyer@example.test"}}, EmailVerified: true}, nil
	}
	if _, err := resolver.ResolveCheckoutAccountForMode(ctx, subscriptions.ModeTest, "buyer", product); err != nil {
		t.Fatal(err)
	}
	want := errors.New("fake activity read failed")
	live.err = want
	if _, err := resolver.ResolveCheckoutAccountForMode(context.Background(), subscriptions.ModeTest, "buyer", product); !errors.Is(err, want) {
		t.Fatalf("activity fault swallowed: %v", err)
	}
}

func TestVerifiedBootstrapRejectsAmbiguousAndIncompleteFirebaseIdentities(t *testing.T) {
	previous := sneatauth.GetUserInfo
	t.Cleanup(func() { sneatauth.GetUserInfo = previous })
	ctx := checkoutRequestContext()
	for _, user := range []*sneatauth.AuthUserInfo{
		nil,
		{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "other"}},
		{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "buyer"}, Disabled: true},
		{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "buyer"}, ProviderUserInfo: []*sneatauth.AuthProviderUserInfo{nil}},
		{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "buyer"}, ProviderUserInfo: []*sneatauth.AuthProviderUserInfo{{UID: "a", ProviderID: "google.com"}, {UID: "b", ProviderID: "password", Email: "buyer@example.test"}}},
	} {
		sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) { return user, nil }
		if _, err := verifiedBootstrap(ctx, "buyer"); err == nil {
			t.Fatalf("invalid auth identity accepted: %+v", user)
		}
	}
	// Password identities may use a verified email where the provider UID is
	// absent; a phone-only provider follows the same bounded selection rule.
	for _, provider := range []*sneatauth.AuthProviderUserInfo{{ProviderID: "password", Email: "buyer@example.test"}, {ProviderID: "phone", PhoneNumber: "+10000000000"}} {
		sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
			return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "buyer"}, ProviderUserInfo: []*sneatauth.AuthProviderUserInfo{provider}}, nil
		}
		if got, err := verifiedBootstrap(ctx, "buyer"); err != nil || got.AuthAccount.ID == "" {
			t.Fatalf("single provider identity %+v: %+v %v", provider, got, err)
		}
	}
}

func TestCheckoutPersonalAccountVerifiedProviderUIDAuthority(t *testing.T) {
	registerContactusForPersonalAccountTests()
	previous := sneatauth.GetUserInfo
	t.Cleanup(func() { sneatauth.GetUserInfo = previous })
	for _, tc := range []struct {
		name, actor, provider string
		admitted              bool
	}{
		{"verified UID without email", "buyer", "google.com", true},
		{"wrong principal", "other", "google.com", false},
		{"unknown provider", "buyer", "unknown-provider", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
				return &sneatauth.AuthUserInfo{
					AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: tc.actor},
					ProviderUserInfo:     []*sneatauth.AuthProviderUserInfo{{ProviderID: tc.provider, UID: "verified-provider-id"}},
				}, nil
			}
			resolver := checkoutAccountResolver{db: sneatcoretesting.NewMemoryDB(), activity: &fakeLiveSubscription{}}
			account, err := resolver.ResolveCheckoutAccountForMode(checkoutRequestContext(), subscriptions.ModeTest, "buyer", subscriptions.ProductSpec{Family: "datatug", AccountKind: subscriptions.AccountKindPersonal})
			if tc.admitted {
				if err != nil || account.ID == "" {
					t.Fatalf("verified provider UID rejected: %+v %v", account, err)
				}
			} else if !errors.Is(err, subscriptions.ErrAccountNotAdmin) {
				t.Fatalf("unproved account admitted: %+v %v", account, err)
			}
		})
	}
}

// The host proof is only a bootstrap candidate. Core must re-read the verified
// provider before creating records; a changed identity or read fault closes the
// payable checkout instead of trusting the earlier snapshot.
func TestCheckoutPersonalAccountRejectsBootstrapRevalidationFailure(t *testing.T) {
	registerContactusForPersonalAccountTests()
	previous := sneatauth.GetUserInfo
	t.Cleanup(func() { sneatauth.GetUserInfo = previous })
	for _, fault := range []string{"provider identity changed", "Admin read failed"} {
		t.Run(fault, func(t *testing.T) {
			reads := 0
			sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
				reads++
				providerUID := "original-provider"
				if reads == 2 {
					if fault == "Admin read failed" {
						return nil, errors.New("verified provider temporarily unavailable")
					}
					providerUID = "changed-provider"
				}
				return &sneatauth.AuthUserInfo{
					AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "buyer"},
					ProviderUserInfo:     []*sneatauth.AuthProviderUserInfo{{ProviderID: "google.com", UID: providerUID}},
				}, nil
			}
			live := &fakeLiveSubscription{}
			resolver := checkoutAccountResolver{db: sneatcoretesting.NewMemoryDB(), activity: live}
			product := subscriptions.ProductSpec{Family: "datatug", AccountKind: subscriptions.AccountKindPersonal}
			account, err := resolver.ResolveCheckoutAccountForMode(checkoutRequestContext(), subscriptions.ModeTest, "buyer", product)
			if !errors.Is(err, subscriptions.ErrAccountNotAdmin) || account.ID != "" || reads != 2 || live.mode != "" {
				t.Fatalf("stale bootstrap reached payable account: account=%+v err=%v providerReads=%d activityMode=%q", account, err, reads, live.mode)
			}
			// A fresh, matching verified provider can retry normally. The failed
			// attempt must not create a guessed account or poison owner state.
			account, err = resolver.ResolveCheckoutAccountForMode(checkoutRequestContext(), subscriptions.ModeTest, "buyer", product)
			if err != nil || account.ID == "" || reads != 4 || live.mode != subscriptions.ModeTest {
				t.Fatalf("legitimate bootstrap retry failed: account=%+v err=%v providerReads=%d activityMode=%q", account, err, reads, live.mode)
			}
		})
	}
}
