package host4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bots-go-framework/bots-fw-store/botsfwmodels"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/infrastructureroots"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/briefs4contactus"
	firebase "github.com/sneat-co/sneat-go-core/firestorepolicy"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"github.com/strongo/strongoapp/person"
	"github.com/strongo/strongoapp/with"
)

type infrastructureRoundTrip func(*http.Request) (*http.Response, error)

func (f infrastructureRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func infrastructureTestConfig(t *testing.T) InfrastructureRootMonitorConfig {
	t.Helper()
	_, digest, e := firebase.DefaultRootRegistry()
	if e != nil {
		t.Fatal(e)
	}
	artifact := infrastructureroots.DefaultCatalogArtifact()
	sum := sha256.Sum256(artifact)
	return InfrastructureRootMonitorConfig{RegistryDigest: digest, CatalogArtifact: artifact, CatalogDigest: hex.EncodeToString(sum[:]), CatalogRevision: strings.Repeat("a", 40), OperatorUserID: "native-operator", TelegramChatID: 42, TelegramBotID: 123}
}
func infrastructureEnv(c InfrastructureRootMonitorConfig) func(string) string {
	b, _ := json.Marshal(c)
	return func(key string) string {
		switch key {
		case "DATATUG_INFRASTRUCTURE_CONFIG_B64":
			return base64.StdEncoding.EncodeToString(b)
		case "TELEGRAM_BOT_TOKEN_DATATUGBOT":
			return "123:fake-test-token"
		}
		return ""
	}
}
func seedInfrastructureRecipient(t *testing.T, db dal.DB, c InfrastructureRootMonitorConfig) {
	t.Helper()
	user := dbo4userus.NewUserEntry(c.OperatorUserID)
	validInfrastructureTestUser(user.Data)
	chat := botsfwmodels.ChatBaseData{BotBaseData: botsfwmodels.BotBaseData{AppUserID: c.OperatorUserID}, BotUserIDs: []string{"42"}}
	platform := botsfwmodels.PlatformUserBaseDbo{BotBaseData: botsfwmodels.BotBaseData{AppUserID: c.OperatorUserID}}
	chat.EnsureTimestamps(time.Now())
	platform.EnsureTimestamps(time.Now())
	platform.EnsureBotID("DataTugBot")
	if e := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for _, r := range []record.Record{user.Record, record.NewRecordWithData(infrastructureChatKey(c.TelegramChatID), &chat), record.NewRecordWithData(infrastructureBotUserKey(c.TelegramChatID), &platform)} {
			if e := tx.Set(ctx, r); e != nil {
				return e
			}
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
}
func TestInfrastructureConfig(t *testing.T) {
	c := infrastructureTestConfig(t)
	db := sneatcoretesting.NewMemoryDB()
	if m, on, e := newInfrastructureRootMonitor(nil, false, nil, func(string) string { return "" }, nil); m != nil || on || e != nil {
		t.Fatal(m, on, e)
	}
	t.Setenv("DATATUG_INFRASTRUCTURE_CONFIG_B64", "")
	if _, on, e := NewInfrastructureRootMonitor(nil, false, nil); on || e != nil {
		t.Fatal(on, e)
	}
	for _, encoded := range []string{"bad=", strings.Repeat("a", 131073), base64.StdEncoding.EncodeToString([]byte(`{"extra":true}`)), base64.StdEncoding.EncodeToString([]byte(`{} {}`))} {
		env := func(string) string { return encoded }
		if _, on, e := newInfrastructureRootMonitor(db, true, nil, env, nil); e == nil || on {
			t.Fatal("bad config accepted")
		}
	}
	for _, mutate := range []func(*InfrastructureRootMonitorConfig){func(c *InfrastructureRootMonitorConfig) { c.OperatorUserID = "bad/user" }, func(c *InfrastructureRootMonitorConfig) { c.TelegramChatID = -1 }, func(c *InfrastructureRootMonitorConfig) { c.TelegramBotID = 0 }, func(c *InfrastructureRootMonitorConfig) { c.RegistryDigest = "other" }} {
		bad := c
		mutate(&bad)
		if _, _, e := newInfrastructureRootMonitor(db, true, nil, infrastructureEnv(bad), nil); e == nil {
			t.Fatal("bad config accepted")
		}
	}
	for _, token := range []string{"", "wrong", "other:token", "124:token", "123:token ", "123:", "+123:token"} {
		env := infrastructureEnv(c)
		if _, _, e := newInfrastructureRootMonitor(db, true, nil, func(k string) string {
			if k == "TELEGRAM_BOT_TOKEN_DATATUGBOT" {
				return token
			}
			return env(k)
		}, nil); e == nil {
			t.Fatal("bad token accepted")
		}
	}
	if _, on, e := newInfrastructureRootMonitor(db, true, nil, infrastructureEnv(c), nil); e != nil || !on {
		t.Fatal(on, e)
	}
	if _, on, e := newInfrastructureRootMonitor(db, false, func(context.Context, string, string) ([]string, error) { return nil, nil }, infrastructureEnv(c), nil); e != nil || !on {
		t.Fatal(on, e)
	}
	if _, _, e := newInfrastructureRootMonitor(db, false, nil, infrastructureEnv(c), nil); e == nil {
		t.Fatal("missing lister")
	}
}
func TestInfrastructureRecipientProof(t *testing.T) {
	c := infrastructureTestConfig(t)
	ctx := context.Background()
	for _, part := range []string{"user", "chat", "platform", "blocked", "anonymous", "merged", "wrong-owner", "group", "type", "forbidden", "members", "wrong-member", "platform-owner"} {
		t.Run(part, func(t *testing.T) {
			db := sneatcoretesting.NewMemoryDB()
			seedInfrastructureRecipient(t, db, c)
			if part == "user" {
				c2 := c
				c2.OperatorUserID = "missing"
				if e := authorizeInfrastructureRecipient(ctx, db, c2); e == nil {
					t.Fatal("missing user")
				}
				return
			}
			if part == "chat" || part == "platform" {
				db = sneatcoretesting.NewMemoryDB()
				user := dbo4userus.NewUserEntry(c.OperatorUserID)
				validInfrastructureTestUser(user.Data)
				if e := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					if e := tx.Set(ctx, user.Record); e != nil {
						return e
					}
					if part == "platform" {
						chat := botsfwmodels.ChatBaseData{BotBaseData: botsfwmodels.BotBaseData{AppUserID: c.OperatorUserID}, BotUserIDs: []string{"42"}}
						chat.EnsureTimestamps(time.Now())
						return tx.Set(ctx, record.NewRecordWithData(infrastructureChatKey(42), &chat))
					}
					return nil
				}); e != nil {
					t.Fatal(e)
				}
			} else if e := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				user := dbo4userus.NewUserEntry(c.OperatorUserID)
				var chat botsfwmodels.ChatBaseData
				var platform botsfwmodels.PlatformUserBaseDbo
				u := user.Record
				ch := record.NewRecordWithData(infrastructureChatKey(42), &chat)
				p := record.NewRecordWithData(infrastructureBotUserKey(42), &platform)
				for _, r := range []record.Record{u, ch, p} {
					if e := tx.Get(ctx, r); e != nil {
						return e
					}
				}
				switch part {
				case "blocked":
					user.Data.Status = dbmodels.StatusArchived
				case "anonymous":
					user.Data.IsAnonymous = true
				case "merged":
					user.Data.MergedIntoUserID = "other"
				case "wrong-owner":
					chat.AppUserID = "other"
				case "group":
					chat.IsGroup = true
				case "type":
					chat.Type = "channel"
				case "forbidden":
					chat.DtForbidden = time.Now()
					chat.DtForbiddenLast = chat.DtForbidden
				case "members":
					chat.BotUserIDs = []string{"42", "43"}
				case "wrong-member":
					chat.BotUserIDs = []string{"43"}
				case "platform-owner":
					platform.AppUserID = "other"
				}
				for _, r := range []record.Record{u, ch, p} {
					if e := tx.Set(ctx, r); e != nil {
						return e
					}
				}
				return nil
			}); e != nil {
				t.Fatal(e)
			}
			if e := authorizeInfrastructureRecipient(ctx, db, c); e == nil {
				t.Fatal("unproven recipient accepted")
			}
		})
	}
	db := sneatcoretesting.NewMemoryDB()
	seedInfrastructureRecipient(t, db, c)
	if e := authorizeInfrastructureRecipient(ctx, db, c); e != nil {
		t.Fatal(e)
	}
}
func TestInfrastructureSendOnlyIdentityAndReceipts(t *testing.T) {
	c := infrastructureTestConfig(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name, get, send string
		network         bool
		want            bool
	}{
		{"success", `{"ok":true,"result":{"id":123,"is_bot":true}}`, `{"ok":true,"result":{"message_id":1,"chat":{"id":42,"type":"private"}}}`, false, true},
		{"network", "", "", true, false}, {"provider", `{"ok":false,"description":"private provider body"}`, "", false, false},
		{"wrongbot", `{"ok":true,"result":{"id":124,"is_bot":true}}`, "", false, false},
		{"notbot", `{"ok":true,"result":{"id":123,"is_bot":false}}`, "", false, false},
		{"sendfail", `{"ok":true,"result":{"id":123,"is_bot":true}}`, `{"ok":false}`, false, false},
		{"emptyreceipt", `{"ok":true,"result":{"id":123,"is_bot":true}}`, `{"ok":true,"result":{"message_id":0}}`, false, false},
		{"missingchat", `{"ok":true,"result":{"id":123,"is_bot":true}}`, `{"ok":true,"result":{"message_id":1}}`, false, false},
		{"wrongchat", `{"ok":true,"result":{"id":123,"is_bot":true}}`, `{"ok":true,"result":{"message_id":1,"chat":{"id":43,"type":"private"}}}`, false, false},
		{"group", `{"ok":true,"result":{"id":123,"is_bot":true}}`, `{"ok":true,"result":{"message_id":1,"chat":{"id":42,"type":"group"}}}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			transport := infrastructureRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				if tc.network {
					return nil, errors.New("sensitive URL token")
				}
				body := tc.get
				if strings.HasSuffix(r.URL.Path, "sendMessage") {
					body = tc.send
					if e := r.ParseForm(); e != nil {
						t.Fatal(e)
					}
					if r.Form.Get("chat_id") != "42" || !strings.Contains(r.Form.Get("text"), "roots-event") {
						t.Fatal("wrong send")
					}
				} else if !strings.HasSuffix(r.URL.Path, "getMe") {
					t.Fatal("unexpected polling or webhook")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})
			err := sendInfrastructureAlert(ctx, c, "123:fake-test-token", infrastructureroots.Alert{ID: "roots-event", Kind: "stale", Project: "project", Database: "default"}, transport)
			if (err == nil) != tc.want {
				t.Fatal(err)
			}
			if err != nil && err.Error() != errInfrastructureDelivery.Error() {
				t.Fatal("sensitive error escaped")
			}
			if calls == 0 {
				t.Fatal("no provider calls")
			}
		})
	}
	a := infrastructureroots.Alert{Unexpected: []string{strings.Repeat("\n", 5000)}}
	if text := renderInfrastructureAlert(a); len(text) > 4096 || !strings.Contains(text, "retained") {
		t.Fatal("unbounded message")
	}
	if text := renderInfrastructureAlert(infrastructureroots.Alert{Unexpected: []string{"root\nname"}}); !strings.Contains(text, `"root\nname"`) {
		t.Fatal("metadata not quoted")
	}
}

func validInfrastructureTestUser(user *dbo4userus.UserDbo) {
	user.Type = briefs4contactus.ContactTypePerson
	user.Status = dbmodels.StatusActive
	user.Names = &person.NameFields{FirstName: "Operator"}
	user.Gender = "unknown"
	user.AgeGroup = "unknown"
	user.CountryID = with.UnknownCountryID
	user.CreatedBy = "operator"
	user.CreatedAt = time.Now()
	user.Created = dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "test", RemoteAddr: "127.0.0.1"}}
}
func TestInfrastructureAdapterDeliveryRereadsNativeProof(t *testing.T) {
	c := infrastructureTestConfig(t)
	db := sneatcoretesting.NewMemoryDB()
	seedInfrastructureRecipient(t, db, c)
	ctx := context.Background()
	sent := 0
	transport := infrastructureRoundTrip(func(r *http.Request) (*http.Response, error) {
		body := `{"ok":true,"result":{"id":123,"is_bot":true}}`
		if strings.HasSuffix(r.URL.Path, "sendMessage") {
			sent++
			body = `{"ok":true,"result":{"message_id":1,"chat":{"id":42,"type":"private"}}}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	m, on, e := newInfrastructureRootMonitor(db, true, nil, infrastructureEnv(c), transport)
	if e != nil || !on {
		t.Fatal(e)
	}
	if e = m.CheckFreshness(ctx); e != nil {
		t.Fatal(e)
	}
	setStatus := func(status dbmodels.Status) {
		t.Helper()
		if e := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			u := dbo4userus.NewUserEntry(c.OperatorUserID)
			if e := tx.Get(ctx, u.Record); e != nil {
				return e
			}
			u.Data.Status = status
			return tx.Set(ctx, u.Record)
		}); e != nil {
			t.Fatal(e)
		}
	}
	setStatus(dbmodels.StatusArchived)
	if _, e = m.DeliverPending(ctx); e == nil || sent != 0 {
		t.Fatal("revoked recipient sent")
	}
	setStatus(dbmodels.StatusActive)
	if _, e = m.DeliverPending(ctx); e != nil || sent != 1 {
		t.Fatal(sent, e)
	}
}
