//go:build integration

package api4datatug

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	firebase "firebase.google.com/go/v4"
	firebaseauth "firebase.google.com/go/v4/auth"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2firestore"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	detectivecore "github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/strongo/strongoapp/with"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// This opt-in executed journey uses actual Firebase tokens and native current
// account/project ownership. Its identity port reads the same native authority
// through public core verifiers; production host composition/identity adapters
// have separate ordinary tests (importing host4datatug here creates a cycle).
// No test provider, evaluator or query-result substitution is used.
type watchNativeFixture struct {
	reconciliationConfig watchNativeConfiguration
	t                    *testing.T
	ctx                  context.Context
	db                   dal.DB
	client               *firestore.Client
	auth                 *firebaseauth.Client
	detective            *facade4datatug.DetectiveService
	cloud                *facade4datatug.CloudWatchService
	server               *httptest.Server
	tokens               map[string]string
	dir                  string
	smtp                 *watchNativeSMTP
	deliveries           *watchNativeDeliveries
	processes            []*exec.Cmd
	logs                 []*os.File
	exits                map[string]int
	users                []string
	mu                   sync.Mutex
	gate                 *watchNativeBundleGate
	newCloud             func() (*facade4datatug.CloudWatchService, error)
	completions          *watchNativeCompletions
	publications         *watchNativePublications
	registrations        *watchNativeRegistrations
}

type watchNativeBundleGate struct {
	token   string
	hit     chan facade4datatug.WatchBundleRequest
	release chan struct{}
}

// Keep transient storage failures visible without logging provider messages,
// tokens, addresses or source payloads. No blanket HTTP retry hides a failure.
type watchNativeObservedDB struct {
	dal.DB
	t       *testing.T
	metrics *watchNativeTxMetrics
}

type watchNativeSubscriptionFaultKey struct{}

func (db watchNativeObservedDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	trace := newWatchNativeTxTrace(ctx, db, "readonly")
	err := db.DB.RunReadonlyTransaction(trace.sdkContext(ctx), func(ctx context.Context, tx dal.ReadTransaction) error {
		trace.beginAttempt()
		err := worker(ctx, watchNativeTraceRead{ReadTransaction: tx, trace: trace})
		trace.endAttempt(err)
		return err
	}, options...)
	trace.finish(err)
	db.observe(ctx, err, trace.id)
	return err
}
func (db watchNativeObservedDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	if fault, ok := ctx.Value(watchNativeSubscriptionFaultKey{}).(*atomic.Bool); ok && fault.CompareAndSwap(false, true) {
		db.observe(ctx, context.DeadlineExceeded, 0)
		return context.DeadlineExceeded
	}
	trace := newWatchNativeTxTrace(ctx, db, "readwrite")
	trace.publication = watchNativePublicationAttemptFor(ctx, db.metrics.publications)
	completion, _ := ctx.Value(watchNativeCompletionContext{}).(*watchNativeCompletionAttempt)
	registration, _ := ctx.Value(watchNativeRegistrationContext{}).(*watchNativeRegistrationAttempt)
	finishCall := completion != nil && watchNativeFinishStack()
	err := db.DB.RunReadwriteTransaction(trace.sdkContext(ctx), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		trace.beginAttempt()
		err := worker(ctx, watchNativeTraceWrite{ReadwriteTransaction: tx, read: watchNativeTraceRead{ReadTransaction: tx, trace: trace}})
		if err == nil && finishCall && completion.fault == "abort_before_commit" && completion.abortUsed.CompareAndSwap(false, true) {
			// Fixture-only fault: the real worker ran, but SDK commit has not.
			err = status.Error(codes.DeadlineExceeded, "native fixture before-commit fault")
		}
		trace.endAttempt(err)
		return err
	}, options...)
	trace.finish(err)
	if completion != nil && finishCall && (trace.phase == "sdk_commit_or_retry" || completion.abortUsed.Load()) {
		completion.finishBoundary.Store(true)
	}
	// A registration deadline may acquire proof only when the actual RegisterRunner
	// transaction reached its SDK commit/retry boundary, never from inside its callback.
	if registration != nil && trace.phase == "sdk_commit_or_retry" {
		registration.commitBoundary.Store(true)
	}
	publication := trace.publication.finish(err, trace.phase)
	db.observe(ctx, err, trace.id, publication)
	return err
}
func (db watchNativeObservedDB) observe(ctx context.Context, err error, txID int64, publication ...string) {
	if err == nil {
		return
	}
	kind := "storage_or_admission"
	for _, item := range []struct {
		err  error
		name string
	}{{watch.ErrForbidden, "forbidden"}, {watch.ErrNotFound, "not_found"}, {watch.ErrConflict, "conflict"}, {watch.ErrCapacity, "capacity"}, {context.Canceled, "cancelled"}, {context.DeadlineExceeded, "deadline"}} {
		if errors.Is(err, item.err) {
			kind = item.name
			break
		}
	}
	var pcs [24]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var functions []string
	for {
		frame, more := frames.Next()
		if strings.Contains(frame.Function, "github.com/datatug/") {
			functions = append(functions, frame.Function)
		}
		if !more {
			break
		}
	}
	correlation, finish := watchNativeCompletionError(ctx, err, functions)
	registrationCorrelation, registerRun := watchNativeRegistrationError(ctx, err, functions)
	registrationOutcome := "none"
	if a, _ := ctx.Value(watchNativeRegistrationContext{}).(*watchNativeRegistrationAttempt); a != nil && watchNativeAdmissionCode(err) == codes.DeadlineExceeded {
		if nativeRegistrationTerminalObservation(a) {
			registrationOutcome = a.correlation
		}
	}
	published := "none"
	if len(publication) == 1 && publication[0] != "" {
		published = publication[0]
	}
	db.t.Logf("WATCH_NATIVE_TRANSACTION_ERROR tx=%d grpc=%s class=%s type=%T completion=%s finishRun=%t registration=%s registerRun=%t registrationOutcome=%s publication=%s bestEffortPublisher=%t functions=%v", txID, status.Code(err), kind, err, correlation, finish, registrationCorrelation, registerRun, registrationOutcome, published, published != "none", functions)
}

func newWatchNativeFixture(t *testing.T, ctx context.Context, dir string) *watchNativeFixture {
	t.Helper()
	workRequireEmulator(t, "FIRESTORE_EMULATOR_HOST")
	workRequireEmulator(t, "FIREBASE_AUTH_EMULATOR_HOST")
	projectID := os.Getenv("GCLOUD_PROJECT")
	if !strings.HasPrefix(projectID, "demo-") {
		t.Fatal("owned demo project required")
	}
	metrics := &watchNativeTxMetrics{publications: newWatchNativePublications()}
	installWatchNativeSDKObserver(t, metrics, dir)
	databaseID := "cloud-native-" + fmt.Sprint(time.Now().UnixNano())
	client, err := firestore.NewClientWithDatabase(ctx, projectID, databaseID, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	t.Cleanup(func() { metrics.report(t) })
	var db dal.DB = watchNativeObservedDB{DB: dalgo2firestore.NewDatabase("sneat", client), t: t, metrics: metrics}
	now := time.Now().UTC()
	seedWorkAdmission(t, ctx, client, now)
	shared := workPaidAdmissionService(t, db, now)
	seedWatchNativeAccounts(t, ctx, db, now)
	environmentScope := dto.EnvironmentScope{StoreID: "firestore", SpaceID: new(string), ProjectID: "project"}
	*environmentScope.SpaceID = "space"
	environmentState, err := shared.ReadEnvironmentState(ctx, "alice", environmentScope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = shared.CreateEnvironment(ctx, "alice", dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: environmentState.Scope, IfRevision: environmentState.Revision, OperationID: environmentState.ScopeBinding + ".4cc08689-cce2-4386-8192-a2085a534d21"}, Name: "uat"}); err != nil {
		t.Fatal(err)
	}
	service, err := facade4datatug.NewDetectiveService(shared, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = service.ConfigurePaidEnvironments(workBrowserEnvironments{}); err != nil {
		t.Fatal(err)
	}
	if err = service.ConfigureShippingSQL(); err != nil {
		t.Fatal(err)
	}
	action := m.ShippingAction{SpaceID: "space", ProjectID: "project", SourceID: m.ShippingSourceID, OperationID: "native-initialize", Action: "initialize"}
	if _, err = service.ShippingAction(ctx, "alice", action); err != nil {
		t.Fatal(err)
	}
	if _, err = service.PublishShippingSource(ctx, "alice", m.ShippingPublicationRequest{SpaceID: "space", ProjectID: "project", SourceID: action.SourceID, Environment: "uat", OperationID: "native-publish", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	query := datatug.QueryDefWithFolderPath{FolderPath: "shipping"}
	query.ID, query.Title, query.Type, query.CreatedAt, query.ConnectionID, query.Text = "assignment", "Carrier assignment", datatug.QueryTypeSQL, now.Format(time.RFC3339Nano), m.ShippingSourceID, "SELECT a.assignment_id AS n FROM requests r JOIN attempts t ON t.request_id=r.request_id JOIN assignments a ON a.attempt_id=t.attempt_id WHERE r.order_id=@order_id"
	query.Parameters = datatug.Parameters{{ID: "order_id", Type: "integer", IsRequired: true}}
	query.Recordsets = []datatug.RecordsetDefinition{{Type: "recordset", Columns: datatug.RecordsetColumnDefs{{Name: "n", Type: "string"}}}}
	if _, err = shared.SaveSharedProjectQuery(ctx, "alice", "space", dto.SaveQueryRequest{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: "project"}, OperationID: "native-query", Query: query, IfNoneMatch: true}); err != nil {
		t.Fatal(err)
	}
	one := apicontract.NewIntegerValue("1")
	check := detectivecore.Check{ID: "shipping-carrier-assignment", Title: "Carrier assignment", Inputs: []detectivecore.Input{{Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true}}, Steps: []detectivecore.Step{{ID: "assignment", Kind: "query", QueryID: "shipping/assignment", Bindings: []detectivecore.Binding{{Input: "order_id", FromInput: "order_id"}}, Validators: []detectivecore.Validator{{ID: "assigned", Kind: "row-count", Scope: "set", Severity: "error", Expected: &one}}}}}
	if _, err = service.Action(ctx, "alice", facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: "space", OperationID: "native-check", ActionRequest: detectivecore.ActionRequest{Type: "save-check", Project: "project", Check: &check}}); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("DATATUG_WATCH_NATIVE_EXTENDED") == "1" {
		// Test-authored operational predicate over the existing governed fixture:
		// blocked requests are not actionable; route correction creates an
		// actionable unassigned backlog, and replay clears it.
		query.ID, query.Title = "actionable-backlog", "Actionable unassigned requests"
		query.Text = "SELECT cr.request_id AS n FROM current_routes cr JOIN partners p ON p.partner_id=cr.partner_id WHERE cr.order_id=@order_id AND p.enabled=1 AND NOT EXISTS(SELECT 1 FROM attempts t JOIN assignments a ON a.attempt_id=t.attempt_id WHERE t.request_id=cr.request_id)"
		if _, err = shared.SaveSharedProjectQuery(ctx, "alice", "space", dto.SaveQueryRequest{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: "project"}, OperationID: "native-backlog-query", Query: query, IfNoneMatch: true}); err != nil {
			t.Fatal(err)
		}
		zero := apicontract.NewIntegerValue("0")
		check.ID, check.Title = "shipping-actionable-backlog", "No actionable unassigned requests"
		check.Steps[0].QueryID, check.Steps[0].Validators[0].Expected = "shipping/actionable-backlog", &zero
		if _, err = service.Action(ctx, "alice", facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: "space", OperationID: "native-backlog-check", ActionRequest: detectivecore.ActionRequest{Type: "save-check", Project: "project", Check: &check}}); err != nil {
			t.Fatal(err)
		}
	}
	app, err := firebase.NewApp(ctx, &firebase.Config{ProjectID: projectID}, option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	auth, err := app.Auth(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f := &watchNativeFixture{t: t, ctx: ctx, db: db, client: client, auth: auth, detective: service, tokens: map[string]string{}, dir: dir, publications: metrics.publications}
	f.deliveries = newWatchNativeDeliveries(ctx, watchNativeDeliveryPolicy{capacity: 512, concurrency: 2, maxFailures: 5, retryDelay: 100 * time.Millisecond, failureRetryDelay: watchNativeRedeliveryDelay}, f.publications.processed, func(err error) { t.Errorf("WATCH_NATIVE_DELIVERY_FAILURE %v", err) })
	t.Cleanup(func() {
		f.deliveries.close()
		t.Logf("WATCH_NATIVE_DELIVERY_SUMMARY %+v", f.deliveries.snapshot())
	})
	for _, id := range []string{"alice", "bob", "carol"} {
		if _, err = auth.GetUser(ctx, id); firebaseauth.IsUserNotFound(err) {
			_, err = auth.CreateUser(ctx, (&firebaseauth.UserToCreate{}).UID(id).Email(id+"@watch.example.test").Password("watch-emulator-only-2026").EmailVerified(true))
		}
		if err != nil {
			t.Fatal(err)
		}
		f.tokens[id] = watchNativeLogin(t, ctx, id)
	}
	originalVerifier := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = originalVerifier })
	verifyAuthenticatedRequest = func(w http.ResponseWriter, r *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		token, err := auth.VerifyIDToken(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if err != nil {
			http.Error(w, "invalid authentication", http.StatusUnauthorized)
			return nil, err
		}
		return facade.NewContextWithUser(r.Context(), facade.NewUserContext(token.UID)), nil
	}
	identity := func(ctx context.Context, tx dal.ReadTransaction, id string) (watch.RecipientAuthority, error) {
		user := dbo4userus.NewUserEntry(id)
		if err := tx.Get(ctx, user.Record); err != nil {
			return watch.RecipientAuthority{}, err
		}
		account := user.Data.GetPersonalSpaceID()
		if account == "" || user.Data.Status != dbmodels.StatusActive || user.Data.IsAnonymous || user.Data.MergedIntoUserID != "" {
			return watch.RecipientAuthority{}, watch.ErrForbidden
		}
		if err := facade4spaceus.VerifyPersonalSpaceOwner(ctx, tx, id, account); err != nil {
			return watch.RecipientAuthority{}, err
		}
		provider, err := auth.GetUser(ctx, id)
		if err != nil {
			return watch.RecipientAuthority{}, err
		}
		if provider.Disabled || !provider.EmailVerified || !user.Data.EmailVerified || provider.Email != user.Data.Email {
			return watch.RecipientAuthority{}, watch.ErrForbidden
		}
		return watch.RecipientAuthority{AccountID: string(account), Email: provider.Email}, nil
	}
	f.smtp = newWatchNativeSMTP(t)
	f.newCloud = func() (*facade4datatug.CloudWatchService, error) {
		// All adapter/identity/source/callback options are pinned in this factory.
		// Both initial construction and the known recreation path advance generation.
		f.reconciliationConfig.bump(time.Now())
		return facade4datatug.NewCloudWatchService(facade4datatug.CloudWatchOptions{CoordinatorEndpoint: func(scope facade4datatug.WatchCloudScope) string {
			return f.server.URL + "/v0/datatug/watch/" + scope.SpaceID + "/" + scope.ProjectID + "/" + scope.Environment
		}, DB: db, Detective: service, Identity: identity, AllowedOrigins: []string{"http://127.0.0.1:18848", "http://localhost:18848"}, Email: watchdaemon.SMTPSender{Config: watchdaemon.SMTPConfig{Address: f.smtp.listener.Addr().String(), From: "DataTug <noreply@example.test>", AllowLoopbackPlaintext: true}}, ProjectUIBase: func(facade4datatug.WatchCloudScope) string {
			return "https://datatug.app/space/space/store/firestore/project/project"
		}, Enqueue: func(_ context.Context, id string, delay time.Duration) error {
			if err := f.deliveries.enqueue(id, delay); err != nil {
				return err
			}
			f.publications.enqueued(id)
			return nil
		}})
	}
	cloud, err := f.newCloud()
	if err != nil {
		t.Fatal(err)
	}
	f.cloud = cloud
	mux := http.NewServeMux()
	RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) {
		if !strings.HasPrefix(path, "/v0/datatug/watch/") && !strings.HasPrefix(path, "/v0/datatug/shipping/") && !strings.HasPrefix(path, "/v0/datatug/detective/") && !strings.HasPrefix(path, "/v0/datatug/queries/") && !strings.HasPrefix(path, "/v0/datatug/environments/") && !strings.HasPrefix(path, "/v0/datatug/environment/") {
			return
		}
		parts := strings.Split(path, "/")
		for i, p := range parts {
			if strings.HasPrefix(p, ":") {
				parts[i] = "{" + strings.TrimPrefix(p, ":") + "}"
			}
		}
		mux.HandleFunc(method+" "+strings.Join(parts, "/"), func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/v0/datatug/watch/") {
				f.mu.Lock()
				current := f.cloud
				f.mu.Unlock()
				httpCloudWatch(CloudWatchRouteOptions{Service: current})(w, r)
				return
			}
			h(w, r)
		})
	}, fakeIDs{}, RouteOptions{Watch: CloudWatchRouteOptions{Service: cloud}, Shipping: ShippingRouteOptions{Service: service}, Detective: DetectiveRouteOptions{Service: service}, SharedProjectQueries: SharedProjectQueryRouteOptions{Service: shared}, Environments: EnvironmentRouteOptions{Service: shared}})
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		post := &watchNativePostCommit{post: r.Method == http.MethodPost}
		r = r.WithContext(context.WithValue(r.Context(), watchNativePostCommitKey{}, post))
		w = &watchNativePostCommitWriter{ResponseWriter: w, state: post}
		// Private one-use fixture control, never a product API or production seam.
		// It aborts the real subscription DALGO transaction before any write.
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/v1/watch/subscription") {
			marker := filepath.Join(dir, "timeout-next-subscription")
			if err := os.Remove(marker); err == nil {
				r = r.WithContext(context.WithValue(r.Context(), watchNativeSubscriptionFaultKey{}, new(atomic.Bool)))
			}
		}
		origin := r.Header.Get("Origin")
		if origin == "http://127.0.0.1:18848" || origin == "http://localhost:18848" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if f.observeCompletion(w, r, mux) {
			return
		}
		if f.observeRegistration(w, r, mux) {
			return
		}
		if strings.HasSuffix(r.URL.Path, "/runner/bundle") {
			body, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
			if err != nil {
				http.Error(w, "request unavailable", 400)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			captured := httptest.NewRecorder()
			mux.ServeHTTP(captured, r)
			f.mu.Lock()
			gate := f.gate
			if gate != nil && r.Header.Get("Authorization") == "Bearer "+gate.token && captured.Code == 200 {
				f.gate = nil
			} else {
				gate = nil
			}
			f.mu.Unlock()
			if gate != nil {
				var input facade4datatug.WatchBundleRequest
				if err = json.Unmarshal(body, &input); err != nil {
					t.Error("invalid gated claim request")
					return
				}
				gate.hit <- input
				select {
				case <-gate.release:
				case <-r.Context().Done():
					return
				}
			}
			_ = os.WriteFile(filepath.Join(dir, "bundle-response.json"), captured.Body.Bytes(), 0600)
			for key, values := range captured.Header() {
				for _, value := range values {
					w.Header().Add(key, value)
				}
			}
			w.WriteHeader(captured.Code)
			_, _ = w.Write(captured.Body.Bytes())
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(f.server.Close)
	// Runs after the journey's deferred stopRunners and after t.Fatal, so the
	// sanitized process trail is retained even when the scenario fails.
	t.Cleanup(f.writeProcessEvents)
	t.Logf("WATCH_NATIVE_HOST_READY endpoint=%s project=%s database=%s", f.server.URL, projectID, databaseID)
	return f
}

func seedWatchNativeAccounts(t *testing.T, ctx context.Context, db dal.DB, now time.Time) {
	t.Helper()
	err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		projectRecord, project := m.NewSharedLinkedProjectRecord("space", "project")
		if err := tx.Get(ctx, projectRecord); err != nil {
			return err
		}
		bob := dbo4userus.NewUserEntry("bob")
		if err := tx.Get(ctx, bob.Record); err != nil {
			return err
		}
		team := dbo4spaceus.NewSpaceEntry("space")
		team.Data.Type, team.Data.Status, team.Data.Title = coretypes.SpaceTypeGroup, dbmodels.StatusActive, "Watch integration fixture"
		team.Data.UserIDs = []string{"alice", "bob", "carol"}
		team.Data.CreatedAt, team.Data.UpdatedAt, team.Data.CreatedBy, team.Data.UpdatedBy, team.Data.Version = now, now, "alice", "alice", 1
		writes := []record.Record{team.Record}
		for _, id := range []string{"alice", "bob", "carol"} {
			user := dbo4userus.NewUserEntry(id)
			if err := tx.Get(ctx, user.Record); err != nil {
				if !record.IsNotFound(err) {
					return err
				}
				raw, _ := json.Marshal(bob.Data)
				if err = json.Unmarshal(raw, user.Data); err != nil {
					return err
				}

			}
			account := coretypes.SpaceID("personal" + id)
			if id == "alice" {
				account = "personal"
			}
			personal := dbo4spaceus.NewSpaceEntry(account)
			personal.Data.Type, personal.Data.Status, personal.Data.UserIDs = coretypes.SpaceTypePersonal, dbmodels.StatusActive, []string{id}
			personal.Data.CreatedAt, personal.Data.UpdatedAt, personal.Data.CreatedBy, personal.Data.UpdatedBy, personal.Data.Version = now, now, id, id, 1
			user.Data.SetSpaceBrief(account, &dbo4userus.UserSpaceBrief{SpaceBrief: personal.Data.SpaceBrief, UserContactID: id + "-contact", Roles: []string{"owner"}})
			if team := user.Data.Spaces["space"]; team != nil {
				team.UserContactID = id + "-contact"
				team.Roles = []string{"owner"}
			}
			user.Data.Email, user.Data.EmailVerified = id+"@watch.example.test", true
			props := &with.CommunicationChannelProps{IsPrimary: true, IsVerified: true}
			props.CreatedAt, props.CreatedBy = now, id
			user.Data.Emails = map[string]*with.CommunicationChannelProps{user.Data.Email: props}
			ref := sessionContextContactRef(id + "-contact")
			contact := sessionContextContact{UserID: id, Active: true, WithRelatedAndIDs: contract4linkage.WithRelatedAndIDs{WithRelatedIDs: contract4linkage.WithRelatedIDs{RelatedIDs: []string{contract4linkage.NoRelatedID}}}}
			if _, err := contact.ApplyDirectedRelationshipAndID(now, "alice", "space", contract4linkage.RelationshipItemRolesCommand{ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: "project"}, Add: &contract4linkage.RolesCommand{RolesToItem: watchNativeProjectRoles(id)}}); err != nil {
				return err
			}
			if _, err := project.ApplyDirectedRelationshipAndID(now, "alice", "space", contract4linkage.RelationshipItemRolesCommand{ItemRef: ref.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{"owner"}}}); err != nil {
				return err
			}
			contactRecord, _ := m.NewProjectContactLinkageRecord(ref)
			writes = append(writes, user.Record, personal.Record, record.NewRecordWithData(contactRecord.Key(), &contact))
		}
		writes = append(writes, projectRecord)
		for _, row := range writes {
			if err := tx.Set(ctx, row); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
func watchNativeProjectRoles(id string) []string {
	if id == "bob" {
		return []string{"contributor", "owner"}
	}
	return []string{"owner"}
}

func watchNativeLogin(t *testing.T, ctx context.Context, id string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"email": id + "@watch.example.test", "password": "watch-emulator-only-2026", "returnSecureToken": true})
	req, err := http.NewRequestWithContext(ctx, "POST", "http://"+os.Getenv("FIREBASE_AUTH_EMULATOR_HOST")+"/identitytoolkit.googleapis.com/v1/accounts:signInWithPassword?key=watch-test", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var result struct {
		IDToken string `json:"idToken"`
	}
	if json.NewDecoder(response.Body).Decode(&result) != nil || response.StatusCode != 200 || result.IDToken == "" {
		t.Fatal("Firebase emulator login failed")
	}
	return result.IDToken
}

type watchNativeSMTP struct {
	listener net.Listener
	mu       sync.Mutex
	messages map[string]string
	accepted int
	attempts map[string]int
}

func newWatchNativeSMTP(t *testing.T) *watchNativeSMTP {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sink := &watchNativeSMTP{listener: listener, messages: map[string]string{}, attempts: map[string]int{}}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go sink.serve(conn)
		}
	}()
	return sink
}
func (s *watchNativeSMTP) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	send := func(text string) { _, _ = writer.WriteString(text + "\r\n"); _ = writer.Flush() }
	send("220 localhost Watch test sink")
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		upper := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
			send("250 localhost")
		case strings.HasPrefix(upper, "MAIL FROM"), strings.HasPrefix(upper, "RCPT TO"), upper == "RSET":
			send("250 OK")
		case upper == "DATA":
			send("354 end with dot")
			var body strings.Builder
			for {
				part, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if strings.TrimSpace(part) == "." {
					break
				}
				body.WriteString(part)
			}
			raw := body.String()
			id := ""
			for _, header := range strings.Split(raw, "\r\n") {
				if strings.HasPrefix(strings.ToLower(header), "message-id:") {
					id = strings.TrimSpace(strings.TrimPrefix(header, "Message-ID:"))
				}
			}
			s.mu.Lock()
			s.accepted++
			if id != "" {
				s.attempts[id]++
				s.messages[id] = raw
			}
			s.mu.Unlock()
			send("250 accepted")
		case upper == "QUIT":
			send("221 bye")
			return
		default:
			send("500 unsupported")
		}
	}
}
func (f *watchNativeFixture) request(user, method, path string, body any, want int, out any) {
	f.t.Helper()
	f.tokenRequest(f.tokens[user], "uat", method, path, body, want, out)
}

func (f *watchNativeFixture) tokenRequest(token, environment, method, path string, body any, want int, out any) {
	f.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(f.ctx, method, f.server.URL+"/v0/datatug/watch/space/project/"+environment+"/v1/watch/"+path, reader)
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	// Fixture-originated calls are not actual OS runner processes and must never
	// acquire a process-correlated registration recovery proof.
	req.Header.Set("Watch-Native-Fixture-Direct", "1")
	started := time.Now()
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	if method == http.MethodPost {
		f.t.Logf("WATCH_NATIVE_REQUEST method=%s path=%s status=%d durationMS=%d", method, path, response.StatusCode, time.Since(started).Milliseconds())
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		f.t.Fatal(err)
	}
	if response.StatusCode != want {
		f.t.Fatalf("%s %s: status%d body%s", method, path, response.StatusCode, raw)
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		f.t.Fatal("invalid Watch response")
	}
}
func (f *watchNativeFixture) startRunner(binary, user string, grant facade4datatug.WatchEnrollmentResult, sourceID string) {
	f.t.Helper()
	f.completionState().register(user, grant.Token, grant.Enrollment.ID, grant.Enrollment.Scope, grant.Enrollment.Capabilities, grant.Enrollment)
	dir := filepath.Join(f.dir, user)
	if err := os.MkdirAll(dir, 0700); err != nil {
		f.t.Fatal(err)
	}
	projectDir := filepath.Join(dir, "project")
	if err := os.MkdirAll(projectDir, 0700); err != nil {
		f.t.Fatal(err)
	}
	manifest := `{"id":"watch-local-` + user + `","title":"Private native Watch fixture","access":"private","created":{"at":"2026-10-24T00:00:00Z"}}`
	if err := os.WriteFile(filepath.Join(projectDir, storage.ProjectSummaryFileName), []byte(manifest), 0600); err != nil {
		f.t.Fatal(err)
	}
	_, initial, err := f.detective.ReadShippingRevision(f.ctx, user, "space", "project", m.ShippingSourceID, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	databasePath := filepath.Join(dir, "local-admission.sqlite")
	if err = os.WriteFile(databasePath, initial, 0600); err != nil {
		f.t.Fatal(err)
	}
	store := filestore.NewProjectStore("watch-local-"+user, projectDir)
	env := &datatug.Environment{DbServers: datatug.EnvDbServers{{ServerRef: datatug.ServerRef{Driver: "sqlite3"}}}}
	env.ID = "uat"
	if err = store.SaveEnvironment(f.ctx, env); err != nil {
		f.t.Fatal(err)
	}
	serverID := (&datatug.EnvDbServer{ServerRef: datatug.ServerRef{Driver: "sqlite3"}}).GetID()
	alias := "shipping-local-" + user
	catalog := &datatug.DbCatalog{DbCatalogBase: datatug.DbCatalogBase{Driver: "sqlite3", Path: databasePath, DbModel: alias}}
	catalog.ID = alias
	if err = store.SaveEnvDbCatalog(f.ctx, "uat", serverID, alias, catalog); err != nil {
		f.t.Fatal(err)
	}
	config := map[string]any{"namespace": "space", "runner": map[string]any{"coordinatorEndpoint": f.server.URL + "/v0/datatug/watch/space/project/uat", "tokenEnv": "WATCH_NATIVE_ENROLLMENT_TOKEN", "projectDir": projectDir, "environment": "uat", "principal": "local-owner-" + user, "evidenceDir": filepath.Join(dir, "evidence"), "allowOpaqueSQL": true, "cloud": map[string]any{"spaceID": "space", "projectID": "project", "sourceBindings": map[string]string{sourceID: alias}}}}
	body, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		f.t.Fatal(err)
	}
	configPath := filepath.Join(dir, "watch.json")
	if err = os.WriteFile(configPath, body, 0600); err != nil {
		f.t.Fatal(err)
	}
	log, err := os.CreateTemp(dir, "runner-*.log")
	if err != nil {
		f.t.Fatal(err)
	}
	command := exec.CommandContext(f.ctx, binary, "daemon", "--run", "--watch-config", configPath)
	command.Env = append(os.Environ(), "WATCH_NATIVE_ENROLLMENT_TOKEN="+grant.Token)
	command.Stdout, command.Stderr = log, log
	if err = command.Start(); err != nil {
		f.t.Fatal(err)
	}
	f.processes = append(f.processes, command)
	f.logs = append(f.logs, log)
	f.users = append(f.users, user)
}
func (f *watchNativeFixture) stopRunners() {
	for _, command := range f.processes {
		if command != nil && command.Process != nil {
			_ = command.Process.Signal(os.Interrupt)
		}
	}
	for i, command := range f.processes {
		if command != nil && command.Process != nil {
			_ = command.Wait()
		}
		f.recordExit(command, f.logs[i])
		_ = f.logs[i].Close()
	}
	f.processes = nil
	f.logs = nil
	f.users = nil
}

func (f *watchNativeFixture) stopRunner(user string, crash bool) {
	f.t.Helper()
	for i, command := range f.processes {
		if command == nil || f.users[i] != user {
			continue
		}
		if crash {
			_ = command.Process.Kill()
		} else {
			_ = command.Process.Signal(os.Interrupt)
		}
		err := command.Wait()
		if crash && err == nil {
			f.t.Fatal("crashed runner unexpectedly exited successfully")
		}
		f.recordExit(command, f.logs[i])
		_ = f.logs[i].Close()
		f.processes[i] = nil
	}
}

func (f *watchNativeFixture) blockNextBundle(token string) *watchNativeBundleGate {
	gate := &watchNativeBundleGate{token: token, hit: make(chan facade4datatug.WatchBundleRequest, 1), release: make(chan struct{})}
	f.mu.Lock()
	f.gate = gate
	f.mu.Unlock()
	return gate
}
func (f *watchNativeFixture) wait(label string, condition func() bool) {
	f.t.Helper()
	started, outcome := time.Now(), "interrupted"
	defer func() {
		if db, ok := f.db.(watchNativeObservedDB); ok {
			line := fmt.Sprintf("WATCH_NATIVE_GATE gate=%s fixturePhase=%s outcome=%s durationMS=%d", watchNativeGate(label), watchNativeFixturePhase(db.metrics.fixturePhase.Load()), outcome, time.Since(started).Milliseconds())
			if db.metrics.takeDiagnostic(2, line) {
				f.t.Logf("%s", line)
			}
		}
	}()
	timeout := time.NewTimer(50 * time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if condition() {
			outcome = "ready"
			return
		}
		select {
		case <-timeout.C:
			outcome = "timeout"
			for _, item := range []struct{ user, id string }{{"alice", "alice-assignment"}, {"bob", "shared-assignment"}, {"carol", "carol-assignment"}} {
				f.t.Logf("latest %s runs: %+v", item.user, f.runs(item.user, item.id))
			}
			f.t.Fatal("timed out: " + label)
		case <-f.ctx.Done():
			f.t.Fatal(f.ctx.Err())
		case <-ticker.C:
		}
	}
}
func (f *watchNativeFixture) runs(user, id string) []watch.Run {
	var result struct {
		Runs []watch.Run `json:"runs"`
	}
	f.request(user, "GET", "runs?watchId="+id, nil, 200, &result)
	return result.Runs
}

func (f *watchNativeFixture) completedAfter(user, id string, after time.Time, outcome string) bool {
	for _, run := range f.runs(user, id) {
		if run.ExecutionStatus == "completed" && run.Outcome == outcome && run.FinishedAt.After(after) {
			return true
		}
	}
	return false
}

func (f *watchNativeFixture) startWorker() func() {
	ctx, cancel := context.WithCancel(f.ctx)
	f.mu.Lock()
	cloud := f.cloud
	f.mu.Unlock()
	stopDeliveries := f.deliveries.start(ctx, func(ctx context.Context, _ uint64, id string) error {
		_, err := cloud.ProcessChange(ctx, id)
		if err != nil && ctx.Err() == nil {
			f.t.Logf("WATCH_NATIVE_QUEUE_ERROR grpc=%s type=%T", status.Code(err), err)
		}
		return err
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Match the deployed minute sweeper. Actual mutation and tick messages
		// still use the real queued wakeups; catchup is recovery, not a busy poll.
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := cloud.CatchUp(ctx); err != nil && ctx.Err() == nil {
					f.t.Logf("WATCH_NATIVE_CATCHUP_ERROR grpc=%s type=%T", status.Code(err), err)
				}
			}
		}
	}()
	return func() { cancel(); stopDeliveries(); <-done }
}

// Cloud Tasks retries a failed delivery with exponential backoff; the fixture
// queue keeps that contract instead of silently dropping the task until the
// two-minute catchup lease, which only repairs lost publications.
func watchNativeRedeliveryDelay(failures int) time.Duration {
	delay := 500 * time.Millisecond
	for i := 1; i < failures && delay < 8*time.Second; i++ {
		delay *= 2
	}
	return min(delay, 8*time.Second)
}
func (f *watchNativeFixture) lifecycle(user, id, lifecycle, operation string) {
	f.t.Helper()
	var current struct {
		Definition watch.Definition `json:"definition"`
	}
	f.request(user, "GET", "definition?id="+id, nil, 200, &current)
	f.request(user, "POST", "lifecycle", map[string]any{"id": id, "lifecycle": lifecycle, "operationId": operation, "expectedVersion": current.Definition.Version}, 200, nil)
}

func (f *watchNativeFixture) gatedClaim(gate *watchNativeBundleGate, user, watchID string) (facade4datatug.WatchBundleRequest, watch.Run) {
	f.t.Helper()
	var input facade4datatug.WatchBundleRequest
	f.wait("actual OS runner claimed before transport partition", func() bool {
		select {
		case input = <-gate.hit:
			return true
		default:
			return false
		}
	})
	for _, run := range f.runs(user, watchID) {
		if run.ID == input.ClaimID && run.Fence == input.Fence && run.State == "running" {
			return input, run
		}
	}
	f.t.Fatal("gated HTTP request lacked its durable running lease")
	return input, watch.Run{}
}

func (f *watchNativeFixture) rejectStale(grant facade4datatug.WatchEnrollmentResult, claim facade4datatug.WatchBundleRequest) {
	f.tokenRequest(grant.Token, "uat", "POST", "runner/complete", watch.Completion{ClaimID: claim.ClaimID, RunID: claim.ClaimID, Fence: claim.Fence, ExecutionStatus: "error", Outcome: "unknown", FailureCode: "EXECUTION_FAILED"}, 409, nil)
}

func (f *watchNativeFixture) exerciseFailures(binary, sourceID string, grants map[string]facade4datatug.WatchEnrollmentResult, backlogID string, stopWorker *func()) {
	f.t.Helper()
	quietAt := time.Now().UTC()
	f.wait("unchanged healthy evaluation after recovery", func() bool { return f.completedAfter("bob", backlogID, quietAt, "pass") })
	f.smtp.mu.Lock()
	count := f.smtp.accepted
	f.smtp.mu.Unlock()
	if count != 6 {
		f.t.Fatalf("unchanged condition sent duplicate SMTP transactions: %d", count)
	}
	f.lifecycle("bob", "shared-assignment", "paused", "pause-shared-for-personal-crash")
	f.lifecycle("bob", backlogID, "paused", "pause-backlog-for-crash")
	f.stopRunners()
	f.request("alice", "POST", "enrollments", map[string]any{"operationId": "native-wrong-source", "sourceIDs": []string{strings.Repeat("0", 64)}}, 403, nil)

	personalGate := f.blockNextBundle(grants["carol"].Token)
	f.startRunner(binary, "carol", grants["carol"], sourceID)
	personal, personalRun := f.gatedClaim(personalGate, "carol", "carol-assignment")
	f.stopRunner("carol", true)
	f.wait("personal crashed lease expires", func() bool { return time.Now().After(personalRun.LeaseUntil.Add(time.Second)) })
	for _, user := range []string{"alice", "bob"} {
		var claimed struct {
			Claim *watch.Claim `json:"claim"`
		}
		f.tokenRequest(grants[user].Token, "uat", "POST", "runner/register", map[string]any{}, 200, nil)
		f.tokenRequest(grants[user].Token, "uat", "POST", "runner/claim", map[string]any{}, 200, &claimed)
		if claimed.Claim != nil {
			f.t.Fatal("foreign issuer reclaimed a personal Watch")
		}
	}
	f.startRunner(binary, "carol", grants["carol"], sourceID)
	f.wait("owner-issued restarted process reclaims personal work", func() bool {
		for _, run := range f.runs("carol", "carol-assignment") {
			if run.ID == personal.ClaimID && run.ExecutionStatus == "completed" && run.Fence > personal.Fence && run.Attempts >= 2 && run.RunnerID == grants["carol"].Enrollment.ID {
				return true
			}
		}
		return false
	})
	f.rejectStale(grants["carol"], personal)
	f.lifecycle("carol", "carol-assignment", "paused", "pause-personal-for-shared-crash")
	f.stopRunners()
	sharedGate := f.blockNextBundle(grants["bob"].Token)
	f.startRunner(binary, "bob", grants["bob"], sourceID)
	f.lifecycle("bob", "shared-assignment", "enabled", "resume-shared-for-crash")
	shared, _ := f.gatedClaim(sharedGate, "bob", "shared-assignment")
	f.stopRunner("bob", true)
	f.startRunner(binary, "alice", grants["alice"], sourceID)
	f.startRunner(binary, "carol", grants["carol"], sourceID)
	f.wait("another eligible issuer reclaims shared crashed work", func() bool {
		for _, run := range f.runs("bob", "shared-assignment") {
			if run.ID == shared.ClaimID && run.ExecutionStatus == "completed" && run.Fence > shared.Fence && run.Attempts >= 2 && run.RunnerID != grants["bob"].Enrollment.ID {
				return true
			}
		}
		return false
	})
	f.rejectStale(grants["bob"], shared)
	f.tokenRequest(grants["alice"].Token, "wrong-environment", "POST", "runner/claim", map[string]any{}, 403, nil)
	// Recreate both the coordinator object and HTTP listener on the exact same
	// endpoint. No in-memory schedule or inbox is transferred to the new object.
	f.stopRunners()
	(*stopWorker)()
	old := f.server
	address := old.Listener.Addr().String()
	handler := old.Config.Handler
	old.Close()
	current, err := f.newCloud()
	if err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	f.cloud = current
	f.mu.Unlock()
	listener, err := net.Listen("tcp", address)
	if err != nil {
		f.t.Fatal(err)
	}
	f.server = httptest.NewUnstartedServer(handler)
	f.server.Listener = listener
	f.server.Start()
	f.t.Cleanup(f.server.Close)
	*stopWorker = f.startWorker()
	if _, err = f.cloud.CatchUp(f.ctx); err != nil {
		f.t.Fatal(err)
	}
	restartedAt := time.Now().UTC()
	for _, user := range []string{"alice", "bob", "carol"} {
		f.startRunner(binary, user, grants[user], sourceID)
	}
	f.wait("durable schedule continues after coordinator recreation", func() bool { return f.completedAfter("bob", "shared-assignment", restartedAt, "pass") })
	f.smtp.mu.Lock()
	count = f.smtp.accepted
	f.smtp.mu.Unlock()
	if count != 6 {
		f.t.Fatalf("restart or unchanged replay duplicated SMTP delivery: %d", count)
	}
	var revoked facade4datatug.WatchEnrollmentResult
	f.request("carol", "POST", "enrollments/revoke", facade4datatug.WatchEnrollmentMutation{ID: grants["carol"].Enrollment.ID, ExpectedRevision: grants["carol"].Enrollment.Revision}, 200, &revoked)
	f.tokenRequest(grants["carol"].Token, "uat", "POST", "runner/register", map[string]any{}, 403, nil)
}

func TestWatchCloudNativeJourney(t *testing.T) {
	binary := os.Getenv("DATATUG_WATCH_NATIVE_BINARY")
	if binary == "" {
		t.Skip("opt-in actual CLI process journey; source-built binary required")
	}
	sourceSHA := os.Getenv("DATATUG_WATCH_NATIVE_SOURCE_SHA")
	decodedSHA, shaErr := hex.DecodeString(sourceSHA)
	if shaErr != nil || len(decodedSHA) != 20 {
		t.Fatal("DATATUG_WATCH_NATIVE_SOURCE_SHA must identify the clean 40-hex source commit")
	}
	binaryFile, err := os.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	binaryHash := sha256.New()
	_, hashErr := io.Copy(binaryHash, binaryFile)
	closeErr := binaryFile.Close()
	if hashErr != nil || closeErr != nil {
		t.Fatal("cannot fingerprint source-built binary", hashErr, closeErr)
	}
	base, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	timeout := 3 * time.Minute
	if os.Getenv("DATATUG_WATCH_NATIVE_EXTENDED") == "1" {
		timeout = 6 * time.Minute
	}
	if os.Getenv("DATATUG_WATCH_NATIVE_HOLD") == "1" {
		timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(base, timeout)
	defer cancel()
	dir := os.Getenv("DATATUG_WATCH_NATIVE_OUTPUT")
	if dir == "" {
		dir = t.TempDir()
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f := newWatchNativeFixture(t, ctx, dir)
	defer func() {
		f.smtp.mu.Lock()
		defer f.smtp.mu.Unlock()
		type acceptedMessage struct {
			ID       string `json:"messageId"`
			Attempts int    `json:"attempts"`
			WatchURL string `json:"watchURL"`
		}
		accepted := make([]acceptedMessage, 0, len(f.smtp.messages))
		for id, body := range f.smtp.messages {
			item := acceptedMessage{ID: id, Attempts: f.smtp.attempts[id]}
			for _, line := range strings.Fields(body) {
				if strings.HasPrefix(line, "https://datatug.app/") && strings.Contains(line, "/watch/") {
					item.WatchURL = line
				}
			}
			accepted = append(accepted, item)
		}
		encoded, encodeErr := json.MarshalIndent(map[string]any{"acceptedTransactions": f.smtp.accepted, "messages": accepted}, "", "  ")
		if encodeErr != nil {
			t.Error(encodeErr)
			return
		}
		if writeErr := os.WriteFile(filepath.Join(dir, "smtp-accepted.json"), encoded, 0600); writeErr != nil {
			t.Error(writeErr)
		}
	}()
	defer f.stopRunners()
	stopWorker := f.startWorker()
	defer func() { stopWorker() }()
	var sources struct {
		Sources []facade4datatug.WatchSource `json:"sources"`
	}
	f.request("alice", "GET", "sources", nil, 200, &sources)
	sourceID := ""
	for _, source := range sources.Sources {
		if source.Kind == "native" && source.SourceID == m.ShippingSourceID {
			sourceID = source.ID
		}
	}
	if sourceID == "" {
		t.Fatal("actual source absent from enrollment inventory")
	}
	grants := map[string]facade4datatug.WatchEnrollmentResult{}
	for _, user := range []string{"alice", "bob", "carol"} {
		var grant facade4datatug.WatchEnrollmentResult
		if _, err := f.cloud.ForUser(ctx, user, facade4datatug.WatchCloudScope{SpaceID: "space", ProjectID: "project", Environment: "uat"}); err != nil {
			t.Fatalf("native account setup %s: %T %v", user, err, err)
		}
		f.request(user, "POST", "enrollments", map[string]any{"operationId": "native-enroll-" + user, "sourceIDs": []string{sourceID}}, 200, &grant)
		if grant.Token == "" {
			t.Fatal("enrollment did not return one-time credential")
		}
		grants[user] = grant
	}
	value := apicontract.NewIntegerValue("11045")
	create := func(user, id, visibility, mode string) watch.Definition {
		definition := watch.Definition{Scope: watch.Scope{Namespace: "space", Project: "project", Environment: "uat"}, ID: id, Title: "Carrier assignment", Visibility: visibility, CheckID: "shipping-carrier-assignment", CheckVersion: "1", Inputs: map[string]detectivecore.InputValue{"order_id": {Scalar: &value}}, Schedule: watch.Schedule{IntervalSeconds: 5}, Trigger: "becomes_true", InitialObservation: "baseline", Mode: mode, Lifecycle: "paused", NotificationPolicy: watch.NotificationPolicy{Recovery: true}}
		var result struct {
			Definition watch.Definition `json:"definition"`
		}
		f.request(user, "POST", "definition", map[string]any{"definition": definition, "operationId": "create-" + id, "expectedVersion": 0}, 200, &result)
		return result.Definition
	}
	alice := create("alice", "alice-assignment", "personal", "one_shot")
	bob := create("bob", "shared-assignment", "shared", "continuous")
	carol := create("carol", "carol-assignment", "personal", "continuous")
	var backlog watch.Definition
	if os.Getenv("DATATUG_WATCH_NATIVE_EXTENDED") == "1" {
		backlog = bob
		backlog.ID, backlog.CheckID, backlog.Trigger, backlog.Visibility = "actionable-backlog", "shipping-actionable-backlog", "becomes_false", "personal"
		backlog.Version, backlog.Owner, backlog.SourceRevision = 0, "", ""
		var result struct {
			Definition watch.Definition `json:"definition"`
		}
		f.request("bob", "POST", "definition", map[string]any{"definition": backlog, "operationId": "create-backlog", "expectedVersion": 0}, 200, &result)
		backlog = result.Definition
		f.request("bob", "POST", "subscription", map[string]any{"watchId": backlog.ID, "channels": []string{"in_app", "email"}}, 200, nil)
	}
	f.request("carol", "GET", "definition?id="+alice.ID, nil, 404, nil)
	for _, subscription := range []struct{ user, id string }{{"alice", alice.ID}, {"bob", bob.ID}, {"carol", bob.ID}, {"carol", carol.ID}} {
		f.request(subscription.user, "POST", "subscription", map[string]any{"watchId": subscription.id, "channels": []string{"in_app", "email"}}, 200, nil)
	}
	for _, item := range []struct {
		user       string
		definition watch.Definition
	}{{"alice", alice}, {"bob", bob}, {"carol", carol}} {
		f.request(item.user, "POST", "lifecycle", map[string]any{"id": item.definition.ID, "lifecycle": "enabled", "operationId": "enable-" + item.definition.ID, "expectedVersion": item.definition.Version}, 200, nil)
	}
	// Keep the extra scenario out of the three-runner startup baseline phase.
	if backlog.ID != "" {
		var state struct {
			Definition watch.Definition `json:"definition"`
		}
		f.request("bob", "GET", "definition?id="+backlog.ID, nil, 200, &state)
		if state.Definition.Lifecycle != "paused" {
			t.Fatal("the extra backlog Check must stay paused until the three runner baselines are proved")
		}
	}
	f.diagnosticPhase(1) // startup; diagnostics never gate runner scheduling.
	for _, user := range []string{"alice", "bob", "carol"} {
		f.startRunner(binary, user, grants[user], sourceID)
	}
	f.waitForBaselines([]watchNativeBaselineItem{
		{"alice", alice.ID},
		{"bob", bob.ID},
		{"carol", carol.ID},
	})
	if backlog.ID != "" {
		f.request("bob", "POST", "lifecycle", map[string]any{"id": backlog.ID, "lifecycle": "enabled", "operationId": "enable-backlog", "expectedVersion": backlog.Version}, 200, nil)
		f.wait("initial healthy actionable backlog", func() bool { return f.completedAfter("bob", backlog.ID, time.Time{}, "pass") })
	}
	// Existing governed correction alone does not create a carrier assignment.
	meta, _, err := f.detective.ReadShippingRevision(ctx, "alice", "space", "project", m.ShippingSourceID, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.diagnosticPhase(2) // correction
	correctedAt := time.Now().UTC()
	correction := m.ShippingAction{SpaceID: "space", ProjectID: "project", SourceID: m.ShippingSourceID, OperationID: "native-correct", Action: "correct", Expected: &meta.ShippingPointer}
	corrected, err := f.detective.ShippingAction(ctx, "alice", correction)
	if err != nil {
		t.Fatal(err)
	}
	_, bytes, err := f.detective.ReadShippingRevision(ctx, "alice", "space", "project", m.ShippingSourceID, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = bytes
	if backlog.ID != "" {
		f.waitCorrection(backlog.ID, bob.ID, correctedAt)
	}
	f.diagnosticPhase(3) // replay
	replayedAt := time.Now().UTC()
	replay := correction
	replay.OperationID, replay.Action, replay.OrderID, replay.Expected = "native-replay", "replay", 11045, &corrected.Current
	if _, err = f.detective.ShippingAction(ctx, "alice", replay); err != nil {
		t.Fatal(err)
	}
	f.wait("real replay accepted by all owners", func() bool {
		for _, item := range []struct{ user, id string }{{"alice", alice.ID}, {"bob", bob.ID}, {"carol", carol.ID}} {
			known := false
			for _, run := range f.runs(item.user, item.id) {
				if run.ExecutionStatus == "completed" && run.Outcome == "pass" {
					known = true
				}
			}
			if !known {
				return false
			}
		}
		return true
	})
	expectedMessages := 4
	if backlog.ID != "" {
		f.wait("continuous backlog recovery", func() bool { return f.completedAfter("bob", backlog.ID, replayedAt, "pass") })
		expectedMessages = 6
	}
	f.wait("independent SMTP deliveries", func() bool {
		f.smtp.mu.Lock()
		defer f.smtp.mu.Unlock()
		return len(f.smtp.messages) == expectedMessages
	})
	f.smtp.mu.Lock()
	for _, message := range f.smtp.messages {
		if !strings.Contains(message, "/watch/") || !strings.Contains(message, "env=uat") {
			t.Error("notification lacks scoped cold link")
		}
	}
	messages := len(f.smtp.messages)
	acceptedSMTP := f.smtp.accepted
	if acceptedSMTP != expectedMessages {
		t.Errorf("duplicate acknowledged SMTP transactions: logical=%d actual=%d", messages, acceptedSMTP)
	}
	for id, attempts := range f.smtp.attempts {
		if attempts != 1 {
			t.Errorf("SMTP message %s submitted %d times", id, attempts)
		}
	}
	f.smtp.mu.Unlock()
	inboxIDs := map[string][]string{}
	for _, user := range []string{"alice", "bob", "carol"} {
		var inbox struct {
			Notifications []watch.Notification `json:"notifications"`
		}
		f.request(user, "GET", "inbox", nil, 200, &inbox)
		expected := 1
		if user == "carol" {
			expected = 2
		}
		if user == "bob" && backlog.ID != "" {
			expected = 3
		}
		if len(inbox.Notifications) != expected {
			t.Fatalf("private inbox %s count%d expected%d", user, len(inbox.Notifications), expected)
		}
		for _, notification := range inbox.Notifications {
			if notification.UserID != user {
				t.Fatal("foreign inbox delivery")
			}
			inboxIDs[user] = append(inboxIDs[user], notification.ID)
		}
	}
	f.request("alice", "POST", "read", map[string]string{"id": inboxIDs["alice"][0]}, 200, nil)
	var readInbox struct {
		Notifications []watch.Notification `json:"notifications"`
	}
	f.request("alice", "GET", "inbox", nil, 200, &readInbox)
	if len(readInbox.Notifications) != 1 || readInbox.Notifications[0].ReadAt.IsZero() {
		t.Fatal("read-state did not persist")
	}
	var lifecycle struct {
		Definition watch.Definition `json:"definition"`
	}
	f.request("alice", "GET", "definition?id="+alice.ID, nil, 200, &lifecycle)
	if lifecycle.Definition.Lifecycle != "completed" {
		t.Fatal("one-shot did not persist completed lifecycle")
	}
	for _, item := range []struct{ user, id string }{{"alice", alice.ID}, {"carol", carol.ID}} {
		for _, run := range f.runs(item.user, item.id) {
			if run.State == "completed" && run.RunnerID != grants[item.user].Enrollment.ID {
				t.Fatal("personal run assigned to another owner")
			}
		}
	}

	// The cloud facade exposes the same durable-event protocol as the daemon.
	// All three actors have current project access: privacy is the Watch ACL,
	// rather than a conveniently unauthorized outsider rejection.
	var personalEvents, sharedEvents struct {
		Events []watch.Event `json:"events"`
	}
	f.request("alice", "GET", "events?watchId="+alice.ID, nil, 200, &personalEvents)
	if len(personalEvents.Events) == 0 {
		t.Fatal("personal event history missing")
	}
	f.request("bob", "GET", "events?watchId="+alice.ID, nil, 404, nil)
	f.request("bob", "GET", "event?id="+personalEvents.Events[0].ID, nil, 404, nil)
	f.request("alice", "GET", "event?id="+personalEvents.Events[0].ID, nil, 200, nil)
	f.request("carol", "GET", "events?watchId="+bob.ID, nil, 200, &sharedEvents)
	if len(sharedEvents.Events) == 0 {
		t.Fatal("shared event history missing")
	}
	f.request("carol", "GET", "event?id="+sharedEvents.Events[0].ID, nil, 200, nil)
	f.tokenRequest(f.tokens["alice"], "wrong-environment", "GET", "event?id="+personalEvents.Events[0].ID, nil, 403, nil)

	if backlog.ID != "" {
		f.diagnosticPhase(4) // existing crash/reclaim/recreation recovery assertions.
		f.exerciseFailures(binary, sourceID, grants, backlog.ID, &stopWorker)
		f.request("alice", "GET", "inbox", nil, 200, &readInbox)
		if len(readInbox.Notifications) != 1 || readInbox.Notifications[0].ReadAt.IsZero() {
			t.Fatal("coordinator recreation lost private read state")
		}
	}

	receipt := map[string]any{"host": f.server.URL, "runnerCount": 3, "owners": []string{"alice", "bob", "carol"}, "sharedSubscribers": []string{"bob", "carol"}, "smtpLogicalMessages": messages, "smtpAcceptedTransactions": acceptedSMTP, "privateInboxReadState": true, "personalSharedEventPrivacy": true, "personalRunnerOwnership": true, "fixtureCheckCreated": true, "checkID": "shipping-carrier-assignment", "queryID": "shipping/assignment", "shippingFixtureCommit": m.ShippingFixtureCommit, "sourceBuiltBinary": binary, "sourceGitSHA": sourceSHA, "cliSourceGitSHA": sourceSHA, "backendSourceGitSHA": os.Getenv("DATATUG_WATCH_NATIVE_BACKEND_SHA"), "binarySHA256": hex.EncodeToString(binaryHash.Sum(nil)), "condition": "existing carrier assignment for 11045", "continuousFailureRecovery": backlog.ID != "", "crashedRunnerLeaseReclaim": backlog.ID != "", "coordinatorRecreated": backlog.ID != "", "identityBoundary": "actual Firebase token verifier and current native owner port; production host adapter separately tested", "at": time.Now().UTC()}

	// Establish all original controls/full journey before their owned runners stop.
	f.verifyAdmissionReconciliations(false)
	f.verifyCompletionRecoveries()
	f.exerciseAdmissionControls(binary, sourceID, grants["bob"])
	receipt["admissionReconciliations"] = f.verifyAdmissionReconciliations(true)
	f.completionState().mu.Lock()
	receipt["admissionRevocationControl"] = f.completionState().negativeProof
	f.completionState().mu.Unlock()
	receipt["completionRecoveries"] = f.verifyCompletionRecoveries()
	receipt["publicationRecoveries"] = f.verifyPublicationRecoveries()
	receipt["registrationRecoveries"] = f.verifyRegistrationRecoveries()
	receipt["registrationObservedRunners"] = f.registrationObservedRunners()
	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "receipt.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("DATATUG_WATCH_NATIVE_HOLD") == "1" {
		f.seedPublicDiscovery()
		ready := map[string]any{"apiBase": f.server.URL, "projectID": os.Getenv("GCLOUD_PROJECT"), "authEmulator": os.Getenv("FIREBASE_AUTH_EMULATOR_HOST"), "firestoreEmulator": os.Getenv("FIRESTORE_EMULATOR_HOST"), "spaceID": "space", "project": "project", "environment": "uat", "checkID": "shipping-carrier-assignment", "users": []string{"alice", "bob", "carol"}, "emailDomain": "watch.example.test", "stopFile": filepath.Join(dir, "stop"), "subscriptionTimeoutFile": filepath.Join(dir, "timeout-next-subscription"), "fixtureCheckCreated": true, "shippingFixtureCommit": m.ShippingFixtureCommit, "phase": "native-journey-passed", "sourceGitSHA": sourceSHA, "cliSourceGitSHA": sourceSHA, "backendSourceGitSHA": os.Getenv("DATATUG_WATCH_NATIVE_BACKEND_SHA")}
		readyJSON, e := json.MarshalIndent(ready, "", "  ")
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(dir, "ready.json"), readyJSON, 0600); e != nil {
			t.Fatal(e)
		}
		t.Log("WATCH_NATIVE_BROWSER_READY " + filepath.Join(dir, "ready.json"))
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, e = os.Stat(filepath.Join(dir, "stop")); e == nil {
					return
				}
			}
		}
	}

}

// Only public discovery metadata is mirrored for Angular's default database.
// Every Watch, source, grant, job and notification remains in the isolated named
// backend database. Never replace an existing unrelated metadata document.
func (f *watchNativeFixture) seedPublicDiscovery() {
	f.t.Helper()
	client, err := firestore.NewClient(f.ctx, os.Getenv("GCLOUD_PROJECT"), option.WithoutAuthentication())
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = client.Close() })
	paths := []string{"users/alice", "users/bob", "users/carol", "spaces/space", "spaces/personal", "spaces/personalbob", "spaces/personalcarol", "spaces/space/ext/datatug/projects/project"}
	for _, path := range paths {
		snapshot, err := f.client.Doc(path).Get(f.ctx)
		if err != nil {
			f.t.Fatal(err)
		}
		target := client.Doc(path)
		if _, err = target.Get(f.ctx); status.Code(err) != codes.NotFound {
			f.t.Fatalf("public discovery target exists; preserving unrelated %s", path)
		}
		data := snapshot.Data()
		if path == "spaces/space" || path == "spaces/space/ext/datatug/projects/project" {
			data["userIDs"] = []string{"alice", "bob", "carol"}
		}
		if _, err = target.Create(f.ctx, data); err != nil {
			f.t.Fatal(err)
		}
		f.t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _ = target.Delete(cleanup)
		})
	}
}

// Read both bounded diagnostic snapshots once at this gate's exit, including
// fatal timeout (Goexit runs defers). Normal polls retain the original predicate
// and short-circuit behavior; diagnostics add no per-poll Firestore reads.
func (f *watchNativeFixture) waitCorrection(backlogID, assignmentID string, correctedAt time.Time) {
	f.t.Helper()
	defer func() {
		for _, entry := range []struct{ name, id string }{{"backlog", backlogID}, {"assignment", assignmentID}} {
			runs := f.runs("bob", entry.id)
			var newest watch.Run
			matched := false
			for _, run := range runs {
				if run.DueAt.After(newest.DueAt) || newest.ID == "" {
					newest = run
				}
				if run.ExecutionStatus == "completed" && run.Outcome == "fail" && run.FinishedAt.After(correctedAt) {
					matched = true
				}
			}
			watchHash := sha256.Sum256([]byte(entry.id))
			runHash := sha256.Sum256([]byte(newest.ID))
			runnerHash := sha256.Sum256([]byte(newest.RunnerID))
			f.t.Logf("WATCH_NATIVE_CORRECTION correctedAt=%s operand=%s matched=%t watchHash=%x newestRunHash=%x runnerHash=%x state=%s status=%s outcome=%s dueAt=%s finishedAt=%s", correctedAt.Format(time.RFC3339Nano), entry.name, matched, watchHash, runHash, runnerHash, newest.State, newest.ExecutionStatus, newest.Outcome, newest.DueAt.Format(time.RFC3339Nano), newest.FinishedAt.Format(time.RFC3339Nano))
		}
	}()
	f.wait("correction creates actionable backlog but no assignment", func() bool {
		return f.completedAfter("bob", backlogID, correctedAt, "fail") && f.completedAfter("bob", assignmentID, correctedAt, "fail")
	})
}

func TestWatchNativeRedeliveryDelayBacksOffAndCaps(t *testing.T) {
	for failures, want := range map[int]time.Duration{1: 500 * time.Millisecond, 2: time.Second, 3: 2 * time.Second, 5: 8 * time.Second, 50: 8 * time.Second} {
		if got := watchNativeRedeliveryDelay(failures); got != want {
			t.Fatalf("failures=%d delay=%s want %s", failures, got, want)
		}
	}
}
