package facade4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
)

// A public bot ID is not a delegation from the issuer whose bot a recipient
// explicitly connected. Manager status must not confer that delivery authority.
func TestWatchAuthorityTelegramIssuerCannotBeTakenOverByManager(t *testing.T) {
	f := newWatchAuthorityMultiownerFixture(t)
	at := sharedTestTime
	f.s.now = func() time.Time { return at }
	ctx := context.Background()
	const botID, botName = "123456789", "AliceWatchBot"
	alice, err := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "alice-bot", SourceIDs: f.sourceIDs, TelegramBotID: botID})
	if err != nil {
		t.Fatal(err)
	}
	server, identity, err := f.s.ForRunner(ctx, alice.Token, f.scope)
	if err != nil {
		t.Fatal(err)
	}
	identity.TelegramBotUsername = botName
	provider := server.Store.(*watch.Store)
	if err = provider.RegisterRunner(ctx, identity); err != nil {
		t.Fatal(err)
	}
	poll, err := provider.ClaimTelegramPoll(ctx, identity)
	if err != nil || poll == nil {
		t.Fatal(poll, err)
	}
	handler, err := f.s.ForUser(ctx, "actor", f.scope)
	if err != nil {
		t.Fatal(err)
	}
	store := handler.(*watchdaemon.Server).Store.(*watch.Store)
	actor := watch.Actor{ID: "actor", Scope: f.scope.Scope(), AccountID: "personal-1", SharedEditor: true}
	nonceHash := strings.Repeat("a", 64)
	if err = store.BeginTelegramLink(ctx, actor, nonceHash, at.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err = provider.CompleteTelegramLinkByRunner(ctx, identity, poll.Fence, strings.Repeat("b", 64), "100001"); err == nil {
		t.Fatal("unknown nonce linked a recipient")
	}
	if err = provider.CompleteTelegramLinkByRunner(ctx, identity, poll.Fence, nonceHash, "100001"); err != nil {
		t.Fatal(err)
	}
	f.definition.InitialObservation = "notify"
	d, err := store.PutDefinition(ctx, actor, f.definition, "private-telegram", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Subscribe(ctx, actor, watch.Subscription{WatchID: d.ID, Channels: []string{"telegram"}}); err != nil {
		t.Fatal(err)
	}
	if err = store.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	claim, err := provider.ClaimDue(ctx, identity)
	if err != nil || claim == nil {
		t.Fatal(claim, err)
	}
	_, err = provider.FinishRun(ctx, identity, watch.Completion{ClaimID: claim.RunID, RunID: claim.RunID, Fence: claim.Fence, ExecutionStatus: "completed", Outcome: "pass", SourceFingerprint: "test-source", SourceRevision: claim.Definition.SourceRevision})
	if err != nil {
		t.Fatal(err)
	}
	deliveries, err := store.ListDeliveries(ctx, actor, d.ID)
	if err != nil || len(deliveries) != 1 || deliveries[0].State != "pending" {
		t.Fatal("private recipient delivery missing", deliveries, err)
	}
	bob, err := f.s.EnrollRunner(ctx, "bob", f.scope, WatchEnrollmentRequest{OperationID: "bob-copied-public-id", SourceIDs: f.sourceIDs, TelegramBotID: botID})
	if errors.Is(err, watch.ErrForbidden) {
		if bob.Token != "" {
			t.Fatal("denied issuer takeover returned a credential")
		}
		return
	}
	if err != nil {
		t.Fatal("unexpected takeover failure category", err)
	}
	// Before the issuer fence, a manager could copy only public bot metadata,
	// wait out the real poller's lease, and receive a private delivery over HTTP.
	bobServer, bobIdentity, err := f.s.ForRunner(ctx, bob.Token, f.scope)
	if err != nil {
		t.Fatal("cross-issuer enrollment was accepted", err)
	}
	bobIdentity.TelegramBotUsername = botName
	bobStore := bobServer.Store.(*watch.Store)
	if err = bobStore.RegisterRunner(ctx, bobIdentity); err != nil {
		t.Fatal("cross-issuer enrollment was accepted", err)
	}
	at = at.Add(31 * time.Second)
	bobPoll, err := bobStore.ClaimTelegramPoll(ctx, bobIdentity)
	if err != nil || bobPoll == nil {
		t.Fatal("cross-issuer enrollment was accepted", bobPoll, err)
	}
	private, err := bobStore.ClaimTelegramNotification(ctx, bobIdentity, bobPoll.Fence)
	if err != nil || private == nil {
		t.Fatal("cross-issuer enrollment was accepted", private, err)
	}
	t.Fatalf("manager without bot secret received private Watch delivery: watch=%s user=%s chat=%s", private.WatchID, private.UserID, private.TelegramChatID)
}

func TestWatchAuthorityTelegramIssuerNeverRecyclesWithRunnerLifecycle(t *testing.T) {
	for _, mode := range []string{"revoked", "expired", "offline", "owner-departed"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityMultiownerFixture(t)
			ctx := context.Background()
			request := WatchEnrollmentRequest{OperationID: "original-bot", SourceIDs: f.sourceIDs, TelegramBotID: "987654321"}
			alice, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "revoked":
				_, err = f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: alice.Enrollment.ID, ExpectedRevision: 1}, true)
			case "expired":
				grant := alice.Enrollment
				grant.ExpiresAt = f.s.now().Add(-time.Second)
				err = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, recordForWatchEnrollment(f.scope, grant.ID, &grant))
				})
			case "owner-departed":
				watchAuthoritySetActorRole(t, f, string(models4datatug.ProjectRoleViewer))
			}
			if err != nil {
				t.Fatal(err)
			}
			request.OperationID = "different-manager"
			_, err = f.s.EnrollRunner(ctx, "bob", f.scope, request)
			requireWatchAuthorityError(t, err, watch.ErrForbidden)
			if mode != "offline" {
				_, _, err = f.s.ForRunner(ctx, alice.Token, f.scope)
				requireWatchAuthorityError(t, err, watch.ErrForbidden)
			}
		})
	}
}

func TestWatchAuthorityTelegramIssuerScopeIntegrityAndCurrentProof(t *testing.T) {
	f := newWatchAuthorityMultiownerFixture(t)
	ctx := context.Background()
	plain, err := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "without-telegram", SourceIDs: f.sourceIDs})
	if err != nil || plain.Token == "" || plain.Enrollment.TelegramBotID != "" {
		t.Fatal("ordinary enrollment unexpectedly requires a Telegram issuer", plain, err)
	}
	const botID = "1122334455"
	request := WatchEnrollmentRequest{OperationID: "issuer", SourceIDs: f.sourceIDs, TelegramBotID: botID}
	alice, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	if err != nil {
		t.Fatal(err)
	}
	server, identity, err := f.s.ForRunner(ctx, alice.Token, f.scope)
	if err != nil {
		t.Fatal(err)
	}
	identity.TelegramBotUsername = "AliceWatchBot"
	var original watchTelegramIssuer
	key := record.NewKeyWithParentAndID(record.NewKeyWithID("datatugWatchControl", "telegram"), "botIssuers", watchHash(botID))
	if err = f.s.db.Get(ctx, record.NewRecordWithData(key, &original)); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"bot", "owner", "space", "project", "environment", "created", "missing"} {
		t.Run(mode, func(t *testing.T) {
			changed := original
			switch mode {
			case "bot":
				changed.BotID = "different"
			case "owner":
				changed.OwnerID = "bob"
			case "space":
				changed.Scope.Namespace = "other"
			case "project":
				changed.Scope.Project = "other"
			case "environment":
				changed.Scope.Environment = "other"
			case "created":
				changed.CreatedAt = time.Time{}
			}
			if err = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				if mode == "missing" {
					return tx.Delete(ctx, key)
				}
				return tx.Set(ctx, record.NewRecordWithData(key, &changed))
			}); err != nil {
				t.Fatal(err)
			}
			_, _, err = f.s.ForRunner(ctx, alice.Token, f.scope)
			requireWatchAuthorityError(t, err, watch.ErrForbidden)
			requireWatchAuthorityError(t, server.Store.RegisterRunner(ctx, identity), watch.ErrForbidden)
			_, err = f.s.EnrollRunner(ctx, "actor", f.scope, request)
			requireWatchAuthorityError(t, err, watch.ErrForbidden)
			_, err = f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: alice.Enrollment.ID, ExpectedRevision: 1}, false)
			requireWatchAuthorityError(t, err, watch.ErrForbidden)
			if err = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return tx.Set(ctx, record.NewRecordWithData(key, &original))
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	// The same issuer may replace a lost credential without transferring bot
	// authority; replay still returns no persisted secret.
	replay, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	if err != nil || replay.Token != "" {
		t.Fatal(replay, err)
	}
	request.OperationID = "same-issuer-second-runner"
	if _, err = f.s.EnrollRunner(ctx, "actor", f.scope, request); err != nil {
		t.Fatal(err)
	}
}

func TestWatchAuthorityTelegramIssuerFailureRollsBackReservation(t *testing.T) {
	for _, mode := range []string{"get", "insert"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityMultiownerFixture(t)
			ctx := context.Background()
			raw := f.s.db
			fault := &watchAuthorityFault{kind: mode, table: "botIssuers", at: 1}
			f.s.db = watchAuthorityFaultDB{raw, fault}
			request := WatchEnrollmentRequest{OperationID: "issuer-fault", SourceIDs: f.sourceIDs, TelegramBotID: "9988776655"}
			result, err := f.s.EnrollRunner(ctx, "actor", f.scope, request)
			requireWatchAuthorityError(t, err, errWatchAuthority)
			if !fault.triggered || result.Token != "" {
				t.Fatal("failed reservation returned authority", result)
			}
			f.s.db = raw
			key := record.NewKeyWithParentAndID(record.NewKeyWithID("datatugWatchControl", "telegram"), "botIssuers", watchHash(request.TelegramBotID))
			var issuer watchTelegramIssuer
			if err = raw.Get(ctx, record.NewRecordWithData(key, &issuer)); !record.IsNotFound(err) {
				t.Fatal("failed enrollment retained issuer reservation", err)
			}
			if _, err = f.s.EnrollRunner(ctx, "actor", f.scope, request); err != nil {
				t.Fatal("retry after rollback failed", err)
			}
		})
	}
}
