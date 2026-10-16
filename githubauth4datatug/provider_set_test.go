package githubauth4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type providerSetReadFaultDB struct {
	dal.DB
	err error
}

func (db providerSetReadFaultDB) Get(context.Context, record.Record) error { return db.err }

func TestProviderSetUsesOAuthWhenPresentAndFailsClosedWhenDamaged(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	now := time.Now().UTC()
	store, err := NewCredentialStore(db, bytesOf(0x41, 32), func() time.Time { return now }, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	app := newProvider(store, &fakeOAuthApp{}, &fakeInstallation{}, ProviderOptions{})
	app.mode, app.clientID = providerModeGitHubApp, "app-client"
	oauth := newProvider(store, &fakeOAuthApp{}, nil, ProviderOptions{})
	oauth.mode, oauth.clientID = providerModeOAuthApp, "oauth-client"
	set := ProviderSet{GitHubApp: app, OAuthApp: oauth}
	selected, err := set.ForUser(context.Background(), "firebase-user")
	if err != nil || selected != app {
		t.Fatalf("missing OAuth record should preserve legacy App: %p %v", selected, err)
	}
	if err := store.saveOAuthTokensMode(context.Background(), "firebase-user", GitHubActor{ID: 42, Login: "actor"}, OAuthTokens{accessToken: "oauth-access"}, providerModeOAuthApp, "oauth-client"); err != nil {
		t.Fatal(err)
	}
	selected, err = set.ForUser(context.Background(), "firebase-user")
	if err != nil || selected != oauth {
		t.Fatalf("OAuth credential should select OAuth mode: %p %v", selected, err)
	}
	selected, err = (ProviderSet{GitHubApp: app}).ForUser(context.Background(), "firebase-user")
	if selected != nil || !errors.Is(err, ErrGitHubOAuthAppNotConfigured) {
		t.Fatalf("OAuth credential with temporarily absent OAuth config must fail closed, selected=%p error=%v", selected, err)
	}
	key := credentialKeyFor("firebase-user", providerModeOAuthApp)
	value := new(credentialRecord)
	if err := db.Get(context.Background(), record.NewRecordWithData(key, value)); err != nil {
		t.Fatal(err)
	}
	value.ClientID = "different-client"
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(key, value))
	}); err != nil {
		t.Fatal(err)
	}
	selected, err = set.ForUser(context.Background(), "firebase-user")
	if selected != nil || !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("damaged OAuth identity must fail closed, selected=%p error=%v", selected, err)
	}
}

func TestProviderSetDoesNotFallbackWhenOAuthCredentialLookupFails(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	store, err := NewCredentialStore(db, bytesOf(0x41, 32), time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	app := newProvider(store, &fakeOAuthApp{}, &fakeInstallation{}, ProviderOptions{})
	app.mode, app.clientID = providerModeGitHubApp, "app-client"
	store.db = providerSetReadFaultDB{DB: db, err: errors.New("credential store unavailable")}
	if selected, err := (ProviderSet{GitHubApp: app}).ForUser(context.Background(), "actor"); selected != nil || !errors.Is(err, ErrReauthorizationRequired) {
		t.Fatalf("OAuth lookup failure fell back to GitHub App: selected=%p error=%v", selected, err)
	}
}
