package facade4datatug

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/datatug/datatug-core/pkg/detective"
)

// WatchCloudScope comes from the trusted API route, never a project manifest.
type WatchCloudScope struct{ SpaceID, ProjectID, Environment string }

func (s WatchCloudScope) Validate() error {
	for _, id := range []string{s.SpaceID, s.ProjectID, s.Environment} {
		if models4datatug.ValidateSharedProjectIdentifier(id) != nil {
			return watch.ErrInvalid
		}
	}
	return nil
}
func (s WatchCloudScope) Scope() watch.Scope {
	return watch.Scope{Namespace: s.SpaceID, Project: s.ProjectID, Environment: s.Environment}
}

// WatchIdentityReader reads current native account status and verified delivery
// addresses. It is a read-only port: callbacks can be retried by Firestore.
// Provider account verification is additional evidence, not atomic Firestore proof.
type WatchIdentityReader func(context.Context, dal.ReadTransaction, string) (watch.RecipientAuthority, error)
type CloudWatchOptions struct {
	DB                  dal.DB
	Detective           *DetectiveService
	Identity            WatchIdentityReader
	Now                 func() time.Time
	Limits              watchdaemon.Limits
	AllowedOrigins      []string
	ProjectUIBase       func(WatchCloudScope) string
	CoordinatorEndpoint func(WatchCloudScope) string
	Email               watchdaemon.EmailSender
	SMS                 watchdaemon.SMSSender
	Enqueue             func(context.Context, string, time.Duration) error
	// ServiceReadAccess and ServiceReadMappings are trusted, dormant host
	// composition. Stage A fences transport identity and refuses protected
	// bundles; it installs no Service resolution or native execution.
	ServiceReadAccess   *AccessControlService
	ServiceReadMappings []WatchServiceReadMapping
}
type CloudWatchService struct {
	db                  dal.DB
	detective           *DetectiveService
	identity            WatchIdentityReader
	now                 func() time.Time
	limits              watchdaemon.Limits
	origins             []string
	projectUIBase       func(WatchCloudScope) string
	coordinatorEndpoint func(WatchCloudScope) string
	email               watchdaemon.EmailSender
	sms                 watchdaemon.SMSSender
	enqueue             func(context.Context, string, time.Duration) error
	bundleCodec         *watchBundleCodec
	writeAdmission      *watchProjectWriteAdmission
	serviceReads        *watchServiceReadConfiguration
}

func NewCloudWatchService(o CloudWatchOptions) (*CloudWatchService, error) {
	if o.DB == nil || o.DB.Adapter().Name() != "firestore" || o.Detective == nil || o.Detective.project == nil || o.Identity == nil || o.ProjectUIBase == nil || o.Enqueue == nil {
		return nil, watch.ErrInvalid
	}
	limits, err := o.Limits.Resolve()
	if err != nil {
		return nil, err
	}
	if o.CoordinatorEndpoint == nil {
		o.CoordinatorEndpoint = defaultWatchCoordinatorEndpoint
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	serviceReads, err := snapshotWatchServiceReadConfiguration(o)
	if err != nil {
		return nil, err
	}
	return &CloudWatchService{db: watchAdmissionDB{o.DB}, detective: o.Detective, identity: o.Identity, now: o.Now, limits: limits, origins: append([]string(nil), o.AllowedOrigins...), projectUIBase: o.ProjectUIBase, coordinatorEndpoint: o.CoordinatorEndpoint, email: o.Email, sms: o.SMS, enqueue: o.Enqueue, writeAdmission: new(watchProjectWriteAdmission), serviceReads: serviceReads}, nil
}

func watchStorageRoot(scope WatchCloudScope) *record.Key {
	return models4datatug.NewDetectiveDocumentKey(scope.SpaceID, scope.ProjectID, "checks", "watch-root").Parent()
}
func watchAccountRoot(space string) *record.Key {
	return watchGlobalControlKey("accounts")
}
func (s *CloudWatchService) currentUser(ctx context.Context, tx dal.ReadTransaction, user string, scope WatchCloudScope, write bool) (watch.RecipientAuthority, sharedProjectQueryAccess, error) {
	var zero sharedProjectQueryAccess
	tx = watchBoundReads(ctx, tx, watchRecipientReads, false)
	authority, err := s.identity(ctx, tx, user)
	if err != nil {
		return authority, zero, err
	}
	if authority.AccountID == "" {
		return authority, zero, watch.ErrForbidden
	}
	access, err := s.detective.detectiveAccess(ctx, tx, user, scope.SpaceID, scope.ProjectID, write)
	if err != nil {
		return authority, zero, cloudWatchForbidden(err)
	}
	allowed := false
	for _, env := range access.Environments {
		allowed = allowed || env == scope.Environment
	}
	if !allowed {
		return authority, zero, watch.ErrForbidden
	}
	if _, err = s.coordinationForScope(scope, access.CoordinationByEnvironment); err != nil {
		return authority, zero, err
	}
	// Confirmed free/missing policy evidence closes SMS. Operational errors
	// remain retryable so a temporary proof outage cannot revoke consent.
	authority.Paid, err = s.watchPaidAccount(ctx, tx, authority.AccountID)
	if err != nil {
		return authority, zero, err
	}

	return authority, access, nil
}
func (s *CloudWatchService) store(scope WatchCloudScope, authorize func(context.Context, dal.ReadTransaction) error) (*watch.Store, error) {
	return s.storeBeforeDefinition(scope, authorize, nil)
}

func (s *CloudWatchService) storeBeforeDefinition(scope WatchCloudScope, authorize func(context.Context, dal.ReadTransaction) error, beforeDefinition func(context.Context, dal.ReadTransaction) error) (*watch.Store, error) {
	return s.storeWithRunnerAdmission(scope, authorize, beforeDefinition, s.admittedRunner)
}

func (s *CloudWatchService) storeWithRunnerAdmission(scope WatchCloudScope, authorize func(context.Context, dal.ReadTransaction) error, beforeDefinition func(context.Context, dal.ReadTransaction) error, admitRunner func(context.Context, dal.ReadTransaction, watch.Definition, watch.RunnerIdentity) (bool, error)) (*watch.Store, error) {
	if s == nil || scope.Validate() != nil || authorize == nil || admitRunner == nil {
		return nil, watch.ErrInvalid
	}
	project, _ := models4datatug.NewSharedProjectRecord(scope.SpaceID, scope.ProjectID)
	db := s.db
	if s.writeAdmission != nil {
		db = watchProjectWriteDB{DB: db, admission: s.writeAdmission, key: [2]string{scope.SpaceID, scope.ProjectID}}
	}
	return watch.NewFirestoreStore(db, watch.FirestoreOptions{ProjectKey: project.Key(), StorageRoot: watchStorageRoot(scope), AccountRoot: watchAccountRoot(scope.SpaceID), AccountNamespace: "datatug-cloud", ProjectID: scope.ProjectID,
		Config: watch.Config{Namespace: scope.SpaceID, Now: s.now, HistoryLimit: 100, EmailDailyLimit: s.limits.EmailPerDay, EmailMinuteLimit: s.limits.EmailPerMinute, SMSDailyLimit: s.limits.SMSPerDay, SMSMinuteLimit: s.limits.SMSPerMinute, TelegramDailyLimit: s.limits.TelegramPerDay, TelegramMinuteLimit: s.limits.TelegramPerMinute, MaxWatchesPerUser: s.limits.WatchesPerUser, MinIntervalSeconds: s.limits.MinIntervalSeconds}, Authorize: authorize,
		AdmitRetainedWrite: func(ctx context.Context, tx dal.ReadwriteTransaction, namespace, project string, changes []watch.CloudRetainedWrite) (watch.CloudRetainedWritePlan, error) {
			return s.prepareWatchRetainedWrite(ctx, tx, scope, namespace, project, changes)
		},
		AdmitDefinition: func(ctx context.Context, tx dal.ReadTransaction, d watch.Definition, operation string) (string, error) {
			source, err := s.admitWatchDefinition(ctx, tx, scope, d, operation)
			if err != nil {
				return "", err
			}
			if beforeDefinition != nil {
				if err = beforeDefinition(ctx, tx); err != nil {
					return "", err
				}
			}
			return source, nil
		}, AdmitRunner: admitRunner, DefinitionChanged: func(ctx context.Context, tx dal.ReadwriteTransaction, d watch.Definition) error {
			return writeWatchChange(ctx, tx, WatchCloudScope{SpaceID: d.Namespace, ProjectID: d.Project, Environment: d.Environment}, "watch", d.ID, strconv.FormatInt(d.Version, 10), s.now().UTC())
		}, WorkReady: func(ctx context.Context, tx dal.ReadwriteTransaction, event watch.WorkEvent) error {
			return writeWatchChange(ctx, tx, WatchCloudScope{SpaceID: event.Namespace, ProjectID: event.Project, Environment: event.Environment}, event.Kind, event.ID, "1", s.now().UTC())
		}, AdmitRecipient: func(ctx context.Context, tx dal.ReadTransaction, d watch.Definition, user string) (watch.RecipientAuthority, error) {
			return s.admitWatchRecipient(ctx, tx, scope, d, user)
		}})
}

// Admission hooks are independently callable within an already established
// storage transaction; they confer no transport authority by themselves.
func (s *CloudWatchService) admitWatchDefinition(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, d watch.Definition, operation string) (string, error) {
	if d.Namespace != scope.SpaceID || d.Project != scope.ProjectID {
		return "", watch.ErrForbidden
	}
	_, access, err := s.currentUser(ctx, tx, d.Owner, WatchCloudScope{SpaceID: d.Namespace, ProjectID: d.Project, Environment: d.Environment}, false)
	if err != nil {
		return "", err
	}
	if (operation == "save" || operation == "reset") && d.Visibility == "shared" && !access.CanSave {
		return "", watch.ErrForbidden
	}
	bundle, err := s.bundleInTx(ctx, tx, d)
	if errors.Is(err, errWatchSourceBudget) && operation != "save" && operation != "reset" {
		return "", watch.ErrForbidden
	}
	return bundle.SourceRevision, cloudWatchSourceError(err)
}
func (s *CloudWatchService) admitWatchRecipient(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, d watch.Definition, user string) (watch.RecipientAuthority, error) {
	if d.Namespace != scope.SpaceID || d.Project != scope.ProjectID || d.Visibility != "shared" && d.Owner != user {
		return watch.RecipientAuthority{}, watch.ErrForbidden
	}
	authority, _, err := s.currentUser(ctx, tx, user, WatchCloudScope{SpaceID: d.Namespace, ProjectID: d.Project, Environment: d.Environment}, false)
	return authority, err
}

// ForUser constructs a request-owned transport/store view. It does not mutate a
// shared server or close the host database. Every storage transaction repeats
// current project checks, including replay and no-op requests.
func (s *CloudWatchService) ForUser(ctx context.Context, user string, scope WatchCloudScope) (http.Handler, error) {
	if s == nil || scope.Validate() != nil || user == "" {
		return nil, watch.ErrInvalid
	}
	var authority watch.RecipientAuthority
	var access sharedProjectQueryAccess
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		authority, access, err = s.currentUser(ctx, tx, user, scope, false)
		return err
	})
	if err != nil {
		return nil, err
	}
	editor := access.CanSave
	store, err := s.store(scope, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, current, err := s.currentUser(ctx, tx, user, scope, false)
		if err != nil {
			return err
		}
		if editor && !current.CanSave {
			return watch.ErrForbidden
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	tier := "free"
	if authority.Paid {
		tier = "paid"
	}
	credential := watchdaemon.Credential{Kind: "user", ID: user, AccountID: authority.AccountID, Namespace: scope.SpaceID, Project: scope.ProjectID, Environment: scope.Environment, SharedEditor: editor, Email: authority.Email, Phone: authority.Phone, Tier: tier, Hosted: true, SpaceID: scope.SpaceID, CanManageRunners: access.CanManageAssignments}
	server := s.server(store, scope, credential)
	server.Coordination, err = s.coordinationForScope(scope, access.CoordinationByEnvironment)
	return server, err
}
func (s *CloudWatchService) server(store *watch.Store, scope WatchCloudScope, credential watchdaemon.Credential) *watchdaemon.Server {
	return &watchdaemon.Server{ActiveDefinitions: s.activeProjectWatchDefinitions, Store: store, AllowedOrigins: append([]string(nil), s.origins...), Email: s.email, SMS: s.sms, ProjectUIURLs: map[string]string{scope.ProjectID: s.projectUIBase(scope)}, Limits: s.limits, ResolveCredential: func(_ *http.Request, kind string) (watchdaemon.Credential, error) {
		if kind != credential.Kind {
			return watchdaemon.Credential{}, watch.ErrForbidden
		}
		return credential, nil
	}}
}

func cloudWatchForbidden(err error) error {
	if errors.Is(err, ErrDetectiveUnauthorized) || errors.Is(err, ErrSharedProjectUnauthorized) {
		return watch.ErrForbidden
	}
	return err
}

func (s *CloudWatchService) Preflight(w http.ResponseWriter, r *http.Request) {
	s.server(nil, WatchCloudScope{}, watchdaemon.Credential{}).ServeHTTP(w, r)
}

// Only definitive persisted-source denial blocks a Watch. Storage/provider
// unavailability remains retryable and cannot masquerade as a source change.
func cloudWatchSourceError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, detective.ErrNotFound) || record.IsNotFound(err) {
		return watch.ErrNotFound
	}
	if errors.Is(err, detective.ErrConflict) || errors.Is(err, detective.ErrInvalid) || errors.Is(err, ErrDetectiveConflict) || errors.Is(err, ErrDetectiveInvalid) || errors.Is(err, watch.ErrInvalid) {
		return watch.ErrConflict
	}
	return cloudWatchForbidden(err)
}

func (s *CloudWatchService) watchPaidAccount(ctx context.Context, tx dal.ReadTransaction, account string) (bool, error) {
	if s.detective.project.paid == nil {
		return false, nil
	}
	paid, err := readCurrentPaidSponsorAccess(ctx, tx, *s.detective.project.paid, account, s.now().UTC())
	if errors.Is(err, ErrPlanEffectUnproved) || errors.Is(err, ErrSharedProjectUnauthorized) || record.IsNotFound(err) {
		return false, nil
	}
	return paid, err
}
