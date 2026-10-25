//go:build integration

package api4datatug_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	firebase "firebase.google.com/go/v4"
	firebaseauth "firebase.google.com/go/v4/auth"
	"github.com/dal-go/dalgo2firestore"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"google.golang.org/api/option"
)

func TestCheckSummaryHTTPFirestoreActualCheckAndAuthenticatedReopen(t *testing.T) {
	host, project := os.Getenv("FIRESTORE_EMULATOR_HOST"), os.Getenv("GCLOUD_PROJECT")
	name, _, err := net.SplitHostPort(host)
	if err != nil || (name != "127.0.0.1" && name != "localhost") || !strings.HasPrefix(project, "demo-") {
		t.Fatal("test-owned loopback Firestore emulator and demo project required; no ADC fallback")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client, err := firestore.NewClient(ctx, fmt.Sprintf("%s-summary-http-%d", project, time.Now().UnixNano()), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	testCheckSummaryActualCheckHTTPReportAndReopenWithAuth(t, checkSummaryEmulatorAuth, dalgo2firestore.NewDatabase("(default)", client))
}

// Exercise Firebase token validation rather than accepting test bearer aliases.
func checkSummaryEmulatorAuth(t *testing.T) map[string]string {
	t.Helper()
	host, project := os.Getenv("FIREBASE_AUTH_EMULATOR_HOST"), os.Getenv("GCLOUD_PROJECT")
	name, _, err := net.SplitHostPort(host)
	if err != nil || name != "127.0.0.1" || !strings.HasPrefix(project, "demo-") {
		t.Fatal("owned demo Auth emulator required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	app, err := firebase.NewApp(ctx, &firebase.Config{ProjectID: project}, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	auth, err := app.Auth(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{}
	for alias, uid := range map[string]string{"verified": projectActorTestID, "foreign": "summary-outsider"} {
		email := uid + "@summary.example.test"
		if _, err = auth.GetUser(ctx, uid); firebaseauth.IsUserNotFound(err) {
			_, err = auth.CreateUser(ctx, (&firebaseauth.UserToCreate{}).UID(uid).Email(email).Password("summary-emulator-only-2026").EmailVerified(true))
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(map[string]any{"email": email, "password": "summary-emulator-only-2026", "returnSecureToken": true})
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+host+"/identitytoolkit.googleapis.com/v1/accounts:signInWithPassword?key=summary-test", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			IDToken string `json:"idToken"`
		}
		decodeErr := json.NewDecoder(response.Body).Decode(&result)
		closeErr := response.Body.Close()
		if decodeErr != nil || closeErr != nil || response.StatusCode != 200 || result.IDToken == "" {
			t.Fatal("emulator login failed")
		}
		tokens[alias] = result.IDToken
	}
	apicore.GetAuthTokenFromHttpRequest = func(r *http.Request, _ bool) (*sneatauth.Token, error) {
		bearer := r.Header.Get("Authorization")
		if !strings.HasPrefix(bearer, "Bearer ") {
			return nil, errors.New("missing authentication")
		}
		token, err := auth.VerifyIDToken(r.Context(), strings.TrimPrefix(bearer, "Bearer "))
		if err != nil {
			return nil, err
		}
		return &sneatauth.Token{UID: token.UID}, nil
	}
	return tokens
}
