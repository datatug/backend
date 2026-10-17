// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/host4datatug"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func TestBusinessPurchaseBindingsBootstrapAndCreateNativeCompanyIdempotently(t *testing.T) {
	registerContactusForPersonalAccountTests()
	previous := sneatauth.GetUserInfo
	t.Cleanup(func() { sneatauth.GetUserInfo = previous })
	sneatauth.GetUserInfo = func(_ context.Context, id string) (*sneatauth.AuthUserInfo, error) {
		if id != "businessbuyer" {
			return nil, errors.New("unexpected principal")
		}
		return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: id, Email: "buyer@example.test"}, ProviderUserInfo: []*sneatauth.AuthProviderUserInfo{{UID: "google-businessbuyer", ProviderID: "google.com", Email: "buyer@example.test"}}, EmailVerified: true}, nil
	}
	db := sneatcoretesting.NewMemoryDB()
	platform := purchaseSpacePlatform{db: db}
	request := httptest.NewRequest(http.MethodPost, "https://datatug.app/checkout", nil)
	request.RemoteAddr = "127.0.0.1:1234"
	host4datatug.WithRemoteClient(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		home, err := (purchaseBillingHome{db: db}).ResolveBillingHome(ctx, "businessbuyer")
		if err != nil || home == "" {
			t.Fatalf("personal billing home: %q %v", home, err)
		}
		if existing, err := (purchaseBillingHome{db: db}).ReadBillingHome(ctx, "businessbuyer"); err != nil || existing != home {
			t.Fatalf("existing home read: %q %v", existing, err)
		}
		company, err := platform.CreateBusinessSpace(ctx, "businessbuyer", "purchase-key", "Fixture Business")
		if err != nil || company == "" || company == home {
			t.Fatalf("company: %q %v", company, err)
		}
		replay, err := platform.CreateBusinessSpace(ctx, "businessbuyer", "purchase-key", "Fixture Business")
		if err != nil || replay != company {
			t.Fatalf("duplicate native Space: %q %v", replay, err)
		}
		err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			kind, err := platform.ReadAuthorizedSpaceKind(ctx, tx, "businessbuyer", company)
			if err != nil || kind != string(coretypes.SpaceTypeCompany) {
				t.Fatalf("native company authority: %q %v", kind, err)
			}
			if _, err := platform.ReadAuthorizedSpaceKind(ctx, tx, "otherbuyer", company); err == nil {
				t.Fatal("foreign buyer authorized")
			}
			activation, err := platform.PlanBusinessSpaceActivation(ctx, tx, "businessbuyer", company, "purchase-key", time.Now().UTC())
			if err != nil {
				return err
			}
			return activation.Apply(ctx, tx)
		})
		if err != nil {
			t.Fatal(err)
		}
		entry := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(company))
		if err := db.Get(ctx, entry.Record); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(entry.Data.Modules, "datatug") {
			t.Fatal("new paid Space has no DataTug capability")
		}
	})).ServeHTTP(httptest.NewRecorder(), request)
}

func TestPurchaseRecoveryHomeReadDoesNotBootstrapNativeRecords(t *testing.T) {
	ctx := context.Background()
	db := sneatcoretesting.NewMemoryDB()
	home := purchaseBillingHome{db: db}
	if id, err := home.ReadBillingHome(ctx, "emptybuyer"); err != nil || id != "" {
		t.Fatalf("empty home: %q %v", id, err)
	}
	user := dbo4userus.NewUserEntry("emptybuyer")
	if err := db.Get(ctx, user.Record); !record.IsNotFound(err) {
		t.Fatal("recovery created a native user", err)
	}
	// Existing users without personal spaces also remain unprovisioned.
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(ctx, newMoneyTestBuyer("emptybuyer", []string{"google:emptybuyer"}).Record)
	}); err != nil {
		t.Fatal(err)
	}
	if id, err := home.ReadBillingHome(ctx, "emptybuyer"); err != nil || id != "" {
		t.Fatalf("unprovisioned home: %q %v", id, err)
	}
	again := dbo4userus.NewUserEntry("emptybuyer")
	if err := db.Get(ctx, again.Record); err != nil || len(again.Data.Spaces) != 0 {
		t.Fatal("recovery changed user space ownership", err)
	}
}
