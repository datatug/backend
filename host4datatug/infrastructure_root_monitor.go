package host4datatug

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bots-go-framework/bots-api-telegram/tgbotapi"
	"github.com/bots-go-framework/bots-fw-store/botsfwmodels"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/infrastructureroots"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

// InfrastructureRootMonitorConfig is supplied by operator deployment only.
// CatalogArtifact is standard-base64 JSON bytes in the outer JSON object.
type InfrastructureRootMonitorConfig struct {
	RegistryDigest  string `json:"registryDigest"`
	CatalogArtifact []byte `json:"catalogArtifact"`
	CatalogDigest   string `json:"catalogDigest"`
	CatalogRevision string `json:"catalogRevision"`
	OperatorUserID  string `json:"operatorUserID"`
	TelegramChatID  int64  `json:"telegramChatID"`
	TelegramBotID   int64  `json:"telegramBotID"`
}

// InfrastructureRootMonitorConfigEnv names the environment variable holding the
// standard-base64 InfrastructureRootMonitorConfig JSON. It is not a credential.
const InfrastructureRootMonitorConfigEnv = "DB_SCHEMA_MONITOR_CONFIG_B64"

var errInfrastructureConfig = errors.New("invalid infrastructure monitor configuration")
var errInfrastructureRecipient = errors.New("infrastructure monitor recipient unavailable")
var errInfrastructureDelivery = errors.New("infrastructure monitor delivery unavailable")

// NewInfrastructureRootMonitor is shared by the scanner host and independent
// freshness host. Missing config disables it. No account or bot state is created.
func NewInfrastructureRootMonitor(db dal.DB, observer bool, listRoots func(context.Context, string, string) ([]string, error)) (*infrastructureroots.Monitor, bool, error) {
	return newInfrastructureRootMonitor(db, observer, listRoots, os.Getenv, http.DefaultTransport)
}
func newInfrastructureRootMonitor(db dal.DB, observer bool, listRoots func(context.Context, string, string) ([]string, error), getenv func(string) string, transport http.RoundTripper) (*infrastructureroots.Monitor, bool, error) {
	encoded := getenv(InfrastructureRootMonitorConfigEnv)
	if encoded == "" {
		return nil, false, nil
	}
	if len(encoded) > 131072 {
		return nil, false, errInfrastructureConfig
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, false, errInfrastructureConfig
	}
	var config InfrastructureRootMonitorConfig
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&config) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, false, errInfrastructureConfig
	}
	if db == nil || config.TelegramChatID <= 0 || config.TelegramBotID <= 0 || len(config.OperatorUserID) == 0 || len(config.OperatorUserID) > 128 || strings.ContainsAny(config.OperatorUserID, "/ \t\n\r") {
		return nil, false, errInfrastructureConfig
	}
	token := getenv("TELEGRAM_BOT_TOKEN_DATATUGBOT")
	prefix, secret, found := strings.Cut(token, ":")
	botID, e := strconv.ParseInt(prefix, 10, 64)
	if !found || secret == "" || e != nil || prefix != strconv.FormatInt(config.TelegramBotID, 10) || botID != config.TelegramBotID || strings.ContainsAny(token, " \t\r\n") {
		return nil, false, errInfrastructureConfig
	}
	options := infrastructureroots.Options{DB: db, RegistryDigest: config.RegistryDigest, CatalogArtifact: config.CatalogArtifact, CatalogDigest: config.CatalogDigest, CatalogRevision: config.CatalogRevision, ListRoots: listRoots,
		AuthorizeDelivery: func(ctx context.Context) error { return authorizeInfrastructureRecipient(ctx, db, config) },
		SendAlert: func(ctx context.Context, a infrastructureroots.Alert) error {
			return sendInfrastructureAlert(ctx, config, token, a, transport)
		}}
	var monitor *infrastructureroots.Monitor
	if observer {
		monitor, err = infrastructureroots.NewObserver(options)
	} else {
		monitor, err = infrastructureroots.New(options)
	}
	if err != nil {
		return nil, false, errInfrastructureConfig
	}
	return monitor, true, nil
}
func infrastructureChatKey(chat int64) *record.Key {
	platform := record.NewKeyWithParentAndID(record.NewKeyWithID("ext", "bots"), "platforms", "telegram")
	bot := record.NewKeyWithParentAndID(platform, "bots", "DataTugBot")
	return record.NewKeyWithParentAndID(bot, "botChats", strconv.FormatInt(chat, 10))
}
func infrastructureBotUserKey(chat int64) *record.Key {
	return record.NewKeyWithParentAndID(record.NewKeyWithParentAndID(record.NewKeyWithID("ext", "bots"), "platforms", "telegram"), "botUsers", strconv.FormatInt(chat, 10))
}
func authorizeInfrastructureRecipient(ctx context.Context, db dal.DB, c InfrastructureRootMonitorConfig) error {
	err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		user := dbo4userus.NewUserEntry(c.OperatorUserID)
		if err := tx.Get(ctx, user.Record); err != nil {
			return errInfrastructureRecipient
		}
		if user.Data.Status != dbmodels.StatusActive || user.Data.IsAnonymous || user.Data.MergedIntoUserID != "" {
			return errInfrastructureRecipient
		}
		var chat botsfwmodels.ChatBaseData
		if err := tx.Get(ctx, record.NewRecordWithData(infrastructureChatKey(c.TelegramChatID), &chat)); err != nil {
			return errInfrastructureRecipient
		}
		id := strconv.FormatInt(c.TelegramChatID, 10)
		if chat.AppUserID != c.OperatorUserID || chat.IsGroup || chat.Type != "" && chat.Type != "private" || !chat.DtForbidden.IsZero() || len(chat.BotUserIDs) != 1 || chat.BotUserIDs[0] != id {
			return errInfrastructureRecipient
		}
		var botUser botsfwmodels.PlatformUserBaseDbo
		if err := tx.Get(ctx, record.NewRecordWithData(infrastructureBotUserKey(c.TelegramChatID), &botUser)); err != nil {
			return errInfrastructureRecipient
		}
		if botUser.AppUserID != c.OperatorUserID {
			return errInfrastructureRecipient
		}
		return nil
	})
	if err != nil {
		return errInfrastructureRecipient
	}
	return nil
}

// contextTransport bounds both existing send-only Bot API calls to this delivery.
type infrastructureContextTransport struct {
	ctx       context.Context
	transport http.RoundTripper
}

func (t infrastructureContextTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return t.transport.RoundTrip(r.WithContext(t.ctx))
}
func sendInfrastructureAlert(ctx context.Context, c InfrastructureRootMonitorConfig, token string, a infrastructureroots.Alert, transport http.RoundTripper) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 20 * time.Second, Transport: infrastructureContextTransport{ctx: ctx, transport: transport}}
	bot := tgbotapi.NewBotAPIWithClient(token, client)
	identity, err := bot.GetMe()
	if err != nil || int64(identity.ID) != c.TelegramBotID || !identity.IsBot {
		return errInfrastructureDelivery
	}
	message := tgbotapi.NewMessage(c.TelegramChatID, renderInfrastructureAlert(a))
	receipt, err := bot.Send(message)
	if err != nil || receipt.MessageID <= 0 || receipt.Chat == nil || receipt.Chat.ID != c.TelegramChatID || receipt.Chat.Type != "private" {
		return errInfrastructureDelivery
	}
	return nil
}
func renderInfrastructureAlert(a infrastructureroots.Alert) string {
	text := fmt.Sprintf("DataTug infrastructure: %s\n%s/%s\nEvent: %s\nUnexpected roots: %d", a.Kind, a.Project, a.Database, a.ID, len(a.Unexpected))
	for _, name := range a.Unexpected {
		quoted := strconv.QuoteToASCII(name)
		if len(text)+len(quoted)+1 > 3500 {
			text += "\nMore names are retained in infrastructure evidence."
			break
		}
		text += "\n" + quoted
	}
	return text
}
