// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/contactusext"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/contactus/backend/dbo4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatauth"
)

var contactusPlanOnce sync.Once

func registerContactusForPlanTests() {
	contactusPlanOnce.Do(func() { _ = contactusext.Extension() })
}

func TestPlanSettingsRequireReviewedVersionAndProjectGuestProof(t *testing.T) {
	for _, value := range []string{"", "{", `{}`, `{"version":"v1"}`} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(PlanSettingsEnv, value)
			if _, err := ReadPlanSettings(); err == nil {
				t.Fatal("unproved plan settings accepted")
			}
		})
	}
	testPlanSettings(t)
	settings, err := ReadPlanSettings()
	if err != nil || settings.Version != "test-v1" || !settings.ProjectGuestsKnown {
		t.Fatalf("reviewed settings: %+v %v", settings, err)
	}
	if _, err := PlanConfiguration().ReadPlanConfig(context.Background(), "personal", time.Now()); err != nil {
		t.Fatal(err)
	}
}

func testPlanSettings(t *testing.T) {
	t.Helper()
	five := int64(5)
	zero := int64(0)
	free := models4datatug.PlanLimits{Contributors: 1, ProjectGuests: 2, ProtectedProjects: &zero, ProtectedProjectUsers: &zero, AIQuestions: 7, AIModelClasses: []string{"fast"}, AIPaysFor: "owner"}
	pro := models4datatug.PlanLimits{Contributors: 1, ProjectGuests: 3, ProjectContributors: &five, ProtectedProjects: &five, ProtectedProjectUsers: &five, AIQuestions: 11, AIModelClasses: []string{"fast", "standard"}, AIPaysFor: "owner"}
	settings := PlanSettings{Version: "test-v1", ProjectGuestsKnown: true}
	settings.Config.FreeFirstMonthLimits = free
	settings.Config.FreeLaterMonthLimits = free
	settings.Config.ProLimits = pro
	settings.Config.FreeModels = []facade4datatug.PlanModel{{ID: "fast", Class: "fast", Weight: 1, Default: true}}
	settings.Config.ProModels = []facade4datatug.PlanModel{{ID: "fast", Class: "fast", Weight: 1, Default: true}, {ID: "standard", Class: "standard", Weight: 3}}
	settings.Config.DailyLimit = 17
	settings.Config.ActiveGrace = time.Hour
	settings.Config.PastDueGrace = 72 * time.Hour
	settings.Config.Enforced = true
	settings.Config.UpgradeURL = "https://datatug.app/pricing"
	settings.Config.ManageURL = "https://datatug.app/account"
	durationMarshaler := json.WithMarshalers(json.MarshalFunc(func(d time.Duration) ([]byte, error) {
		return strconv.AppendInt(nil, int64(d), 10), nil
	}))
	value, err := json.Marshal(settings, durationMarshaler)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(PlanSettingsEnv, string(value))
}

func TestProjectContactPorts_Branches(t *testing.T) {
	pc := projectContacts{}
	ctx := context.Background()

	// 1. currentProjectActorID nil or no user
	var nilCtx context.Context
	if id := currentProjectActorID(nilCtx); id != "" {
		t.Fatalf("expected empty actor for nil ctx, got %q", id)
	}
	if id := currentProjectActorID(ctx); id != "" {
		t.Fatalf("expected empty actor for ctx without user, got %q", id)
	}

	// 2. ResolveProjectOwnerContact nil tx or unauthorized
	binding := facade4datatug.SharedProjectCreateBinding{ActorID: "actor1", SpaceID: "sp1"}
	if _, err := pc.ResolveProjectOwnerContact(ctx, nil, binding); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized for nil tx, got %v", err)
	}

	// Use existing test fixture
	db, userCtx := projectContactFixture(t)
	_ = db.RunReadonlyTransaction(userCtx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		// User not found in DB
		unknownBinding := facade4datatug.SharedProjectCreateBinding{ActorID: "unknown_user", SpaceID: projectSpaceTestID}
		unknownCtx := facade.NewContextWithUserID(txCtx, "unknown_user")
		if _, err := pc.ResolveProjectOwnerContact(unknownCtx, tx, unknownBinding); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized for missing user record, got %v", err)
		}

		// 3. ReadCurrentProjectContact:
		ref := contract4linkage.RelationshipEntityRef{
			SpaceID: projectSpaceTestID,
			ItemRef: coretypes.ItemRef{ExtID: const4contactus.ExtensionID, Collection: dbo4contactus.SpaceContactsCollection, ItemID: "c1"},
		}
		// nil tx
		if _, err := pc.ReadCurrentProjectContact(ctx, nil, ref); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized, got %v", err)
		}
		// contact record not found -> state.Exists == false, err == nil
		state, err := pc.ReadCurrentProjectContact(ctx, tx, ref)
		if err != nil || state.Exists {
			t.Fatalf("expected exists=false, err=nil for not found, got %+v, %v", state, err)
		}
		return nil
	})
}

type customReadTx struct {
	dal.ReadTransaction
	getErr  error
	nilData bool
}

func (c customReadTx) Get(ctx context.Context, r record.Record) error {
	if c.getErr != nil {
		return c.getErr
	}
	if c.nilData {
		return nil
	}
	return c.ReadTransaction.Get(ctx, r)
}

func TestProjectContactPorts_CustomTxErrors(t *testing.T) {
	pc := projectContacts{}
	db, userCtx := projectContactFixture(t)
	seedProjectOwnerContact(t, db, dbmodels.StatusActive, projectActorTestID)

	ref := contract4linkage.RelationshipEntityRef{
		SpaceID: projectSpaceTestID,
		ItemRef: coretypes.ItemRef{ExtID: const4contactus.ExtensionID, Collection: dbo4contactus.SpaceContactsCollection, ItemID: projectContactTestID},
	}

	_ = db.RunReadonlyTransaction(userCtx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		// 1. tx.Get returns unexpected error (not record.IsNotFound)
		errTx := customReadTx{ReadTransaction: tx, getErr: errors.New("read failure")}
		if _, err := pc.ReadCurrentProjectContact(txCtx, errTx, ref); err == nil {
			t.Fatal("expected error from ReadCurrentProjectContact on read failure")
		}

		// 2. contact.Data == nil
		origNewContact := newContactEntry
		t.Cleanup(func() { newContactEntry = origNewContact })
		newContactEntry = func(spaceID coretypes.SpaceID, contactID string) dal4contactus.ContactEntry {
			entry := dal4contactus.NewContactEntry(spaceID, contactID)
			entry.Data = nil
			return entry
		}
		if _, err := pc.ReadCurrentProjectContact(txCtx, tx, ref); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized for nil contact data, got %v", err)
		}
		newContactEntry = origNewContact
		return nil
	})

	// 3. spaceBrief with invalid UserContactID on isolated fixture
	db2, userCtx2 := projectContactFixture(t)
	_ = db2.RunReadwriteTransaction(userCtx2, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		actor := dbo4userus.NewUserEntry(projectActorTestID)
		if err := tx.Get(txCtx, actor.Record); err != nil {
			return err
		}
		actor.Data.Spaces[projectSpaceTestID].UserContactID = "invalid/id"
		return tx.Set(txCtx, actor.Record)
	})
	_ = db2.RunReadonlyTransaction(userCtx2, func(txCtx context.Context, tx dal.ReadTransaction) error {
		binding := facade4datatug.SharedProjectCreateBinding{ActorID: projectActorTestID, SpaceID: projectSpaceTestID}
		if _, err := pc.ResolveProjectOwnerContact(userCtx2, tx, binding); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized for invalid contact ID, got %v", err)
		}
		return nil
	})
}

func TestVerifiedPersonalBootstrap(t *testing.T) {
	ctx := context.Background()

	// 1. Context without remoteClientKey
	if _, err := VerifiedPersonalBootstrap(ctx, "actor1"); err == nil {
		t.Fatal("expected error without remoteClientKey")
	}

	// Add remoteClientKey via WithRemoteClient
	var clientCtx context.Context
	req := httptest.NewRequest(http.MethodPost, "https://datatug.app", nil)
	WithRemoteClient(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		clientCtx = r.Context()
	})).ServeHTTP(httptest.NewRecorder(), req)

	prevGetUserInfo := sneatauth.GetUserInfo
	t.Cleanup(func() { sneatauth.GetUserInfo = prevGetUserInfo })

	// 2. GetUserInfo returns error
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return nil, errors.New("firebase down")
	}
	if _, err := VerifiedPersonalBootstrap(clientCtx, "actor1"); err == nil {
		t.Fatal("expected error when GetUserInfo returns error")
	}

	// 3. User is nil or UID mismatch or disabled
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "wrong-actor"}}, nil
	}
	if _, err := VerifiedPersonalBootstrap(clientCtx, "actor1"); err == nil {
		t.Fatal("expected error when UID mismatches")
	}

	// 4. ProviderUserInfo contains nil
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{
			AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "actor1", ProviderID: "google.com"},
			ProviderUserInfo:     []*sneatauth.AuthProviderUserInfo{nil},
		}, nil
	}
	if _, err := VerifiedPersonalBootstrap(clientCtx, "actor1"); err == nil {
		t.Fatal("expected error when ProviderUserInfo contains nil")
	}

	// 5. Ambiguous: len(candidates) != 1 (e.g. 2 candidates)
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{
			AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{UID: "actor1", ProviderID: "google.com"},
			ProviderUserInfo: []*sneatauth.AuthProviderUserInfo{
				{ProviderID: "github.com", UID: "github-uid"},
			},
		}, nil
	}
	if _, err := VerifiedPersonalBootstrap(clientCtx, "actor1"); err == nil {
		t.Fatal("expected error when candidates > 1")
	}

	// 6. Success with Email fallback
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{
			AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{
				UID:        "actor1",
				ProviderID: "unsupported-provider",
			},
			ProviderUserInfo: []*sneatauth.AuthProviderUserInfo{
				{ProviderID: "password", Email: "user@example.com"},
			},
		}, nil
	}
	bootEmail, err := VerifiedPersonalBootstrap(clientCtx, "actor1")
	if err != nil || bootEmail.AuthAccount.ID != "user@example.com" {
		t.Fatalf("VerifiedPersonalBootstrap with email: %+v, %v", bootEmail, err)
	}

	// 7. Success with Phone fallback
	sneatauth.GetUserInfo = func(context.Context, string) (*sneatauth.AuthUserInfo, error) {
		return &sneatauth.AuthUserInfo{
			AuthProviderUserInfo: &sneatauth.AuthProviderUserInfo{
				UID:        "actor1",
				ProviderID: "unsupported-provider",
			},
			ProviderUserInfo: []*sneatauth.AuthProviderUserInfo{
				{ProviderID: "phone", PhoneNumber: "+1234567890"},
			},
		}, nil
	}
	bootPhone, err := VerifiedPersonalBootstrap(clientCtx, "actor1")
	if err != nil || bootPhone.AuthAccount.ID != "+1234567890" {
		t.Fatalf("VerifiedPersonalBootstrap with phone: %+v, %v", bootPhone, err)
	}
}
