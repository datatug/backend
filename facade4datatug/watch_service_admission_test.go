package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/stretchr/testify/require"
)

type watchStageAFixture struct {
	watchAuthorityFixture
	options CloudWatchOptions
	at      time.Time
}

func newWatchStageAFixture(t *testing.T) *watchStageAFixture {
	t.Helper()
	f := &watchStageAFixture{watchAuthorityFixture: newWatchAuthorityFixture(t)}
	old := f.s
	f.at = old.now()
	db := old.db.(watchAdmissionDB).DB
	project := old.detective.project
	project.db = db // The same owned contract DB, before trusted composition.
	project.now = func() time.Time { return f.at }
	old.detective.now = project.now
	// A is the selected legacy demo query. B is the independently selected
	// native shipping descriptor, whose existing contract names its catalog ID.
	action := models4datatug.ShippingAction{SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID}
	query := shippingSQLDefinition("from chinook.Customer")
	query.FolderPath, query.ID, query.Type, query.ConnectionID, query.Recordsets = "stage-a", "legacy", datatug.QueryTypeTugQL, "catalog", nil
	query.Federation = &datatug.QueryFederation{OVDBBaseURL: HostedEmbeddedDemoOrigin, Tables: []datatug.QueryFederationTable{{Database: "chinook", Name: "Customer"}}}
	shippingSaveTestQuery(t, old.detective, action, query)
	check := shippingSaveTestCheck(t, old.detective, action, "stage-a-legacy", "stage-a/legacy")
	f.definition.CheckID = check.ID
	scope := AccessConnectionScope{AccessProjectScope: AccessProjectScope{f.scope.SpaceID, f.scope.ProjectID}, ConnectionID: models4datatug.ShippingSourceID}
	connection := dataaccess.ConnectionRef{Space: scope.SpaceID, ID: models4datatug.AccessProtectionID(scope.ProjectID, scope.ConnectionID), Fingerprint: dataaccess.Fingerprint{Engine: "sqlite", Database: "fixture", EngineIdentity: "owned-fixture"}}
	access, err := NewAccessControlService(AccessControlOptions{Project: project, Connections: &accessUnitConnections{}, Realm: "fixture", MaxReadSeconds: 60, ExactReadBindings: []AccessExactReadBinding{{Scope: scope, Connection: connection, NativeNamespace: "main", Objects: []dataaccess.ObjectRef{{Namespace: "main", Name: "A"}}, WriterRevision: 1}}})
	require.NoError(t, err)
	f.options = CloudWatchOptions{DB: db, Detective: old.detective, Identity: old.identity, Now: project.now, Limits: old.limits, ProjectUIBase: old.projectUIBase, Enqueue: old.enqueue, ServiceReadAccess: access, ServiceReadMappings: []WatchServiceReadMapping{{Scope: f.scope, CatalogConnectionID: scope.ConnectionID}}}
	require.NoError(t, db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, p := models4datatug.NewSharedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		if p.Connections == nil {
			p.Connections = map[string]string{}
		}
		p.Connections["catalog"] = `{"engine":"sqlite"}`
		p.Connections[models4datatug.ShippingSourceID] = `{"engine":"sqlite"}`
		return tx.Update(ctx, r.Key(), []update.Update{update.ByFieldName("connections", p.Connections)})
	}))
	f.s, err = NewCloudWatchService(f.options)
	require.NoError(t, err)
	return f
}

func (f *watchStageAFixture) enroll(t *testing.T) WatchEnrollmentResult {
	t.Helper()
	g, err := f.s.EnrollRunner(context.Background(), "actor", f.scope, WatchEnrollmentRequest{OperationID: "stage-a", SourceIDs: f.sourceIDs})
	require.NoError(t, err)
	require.NotEmpty(t, g.Token)
	return g
}

func (f *watchStageAFixture) setGrant(t *testing.T, grant WatchRunnerEnrollment) {
	t.Helper()
	require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, recordForWatchEnrollment(f.scope, grant.ID, &grant))
	}))
}

func (f *watchStageAFixture) claim(t *testing.T, token string) (*watch.Store, watch.RunnerIdentity, *watch.Claim) {
	t.Helper()
	ctx := context.Background()
	h, err := f.s.ForUser(ctx, "actor", f.scope)
	require.NoError(t, err)
	users := h.(*watchdaemon.Server).Store.(*watch.Store)
	_, err = users.PutDefinition(ctx, watch.Actor{ID: "actor", Scope: f.scope.Scope()}, f.definition, "save", 0)
	require.NoError(t, err)
	server, id, err := f.s.ForRunner(ctx, token, f.scope)
	require.NoError(t, err)
	credential, err := server.ResolveCredential(httptest.NewRequest("POST", "/v1/watch/runner/register", nil), "runner")
	require.NoError(t, err)
	require.Equal(t, id.ID, credential.ID)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest("POST", "/v1/watch/runner/register", strings.NewReader(`{}`)))
	require.Equal(t, 200, response.Code, "register stage")
	require.NoError(t, users.Reconcile(ctx))
	response = httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest("POST", "/v1/watch/runner/claim", strings.NewReader(`{}`)))
	require.Equal(t, 200, response.Code, "claim stage")
	var reply struct {
		Claim *watch.Claim `json:"claim"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &reply))
	require.NotNil(t, reply.Claim)
	return server.Store.(*watch.Store), id, reply.Claim
}

func TestWatchServiceAdmissionWholeTransportIncarnation(t *testing.T) {
	f := newWatchStageAFixture(t)
	g := f.enroll(t)
	store, id, claim := f.claim(t, g.Token)
	expected := watchStoreRunnerID(f.scope, g.Enrollment)
	require.Equal(t, expected, id.ID)
	require.NotEqual(t, g.Enrollment.ID, id.ID)
	_, err := store.GetClaim(context.Background(), id, claim.RunID, claim.Fence)
	require.NoError(t, err)
	bundle, err := f.s.RunnerBundle(context.Background(), f.scope, g.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence})
	require.NoError(t, err)
	require.Equal(t, claim.Definition.SourceRevision, bundle.SourceRevision)
	server, current, err := f.s.ForRunner(context.Background(), g.Token, f.scope)
	require.NoError(t, err)
	require.Equal(t, id, current)
	body, err := json.Marshal(WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence})
	require.NoError(t, err)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest("POST", "/v1/watch/runner/heartbeat", strings.NewReader(string(body))))
	require.Equal(t, 200, response.Code, "heartbeat stage")
	completion := watch.Completion{ClaimID: claim.RunID, RunID: claim.RunID, Fence: claim.Fence, ExecutionStatus: "completed", Outcome: "unknown", SourceRevision: claim.Definition.SourceRevision}
	body, err = json.Marshal(completion)
	require.NoError(t, err)
	for range 2 { // The same opaque ID also governs completion replay.
		response = httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest("POST", "/v1/watch/runner/complete", strings.NewReader(string(body))))
		require.Equal(t, 200, response.Code, "complete stage")
		var reply struct {
			Run watch.Run `json:"run"`
		}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &reply))
		require.Equal(t, id.ID, reply.Run.RunnerID)
	}
}

func TestWatchServiceAdmissionRotationCannotRenewHeldFence(t *testing.T) {
	f := newWatchStageAFixture(t)
	g := f.enroll(t)
	g.Enrollment.ExpiresAt = f.at.Add(2 * time.Second)
	f.setGrant(t, g.Enrollment)
	store, id, claim := f.claim(t, g.Token)
	f.at = f.at.Add(time.Second)
	rotated, err := f.s.ChangeEnrollment(context.Background(), "actor", f.scope, WatchEnrollmentMutation{ID: g.Enrollment.ID, ExpectedRevision: g.Enrollment.Revision}, false)
	require.NoError(t, err)
	server, next, err := f.s.ForRunner(context.Background(), rotated.Token, f.scope)
	require.NoError(t, err)
	require.NotEqual(t, id.ID, next.ID)
	require.Greater(t, rotated.Enrollment.ExpiresAt.UnixNano(), g.Enrollment.ExpiresAt.UnixNano())
	require.Error(t, store.Heartbeat(context.Background(), id, claim.RunID, claim.Fence))
	_, _, err = f.s.ForRunner(context.Background(), g.Token, f.scope)
	require.Error(t, err)
	nextStore := server.Store.(*watch.Store)
	require.Error(t, nextStore.Heartbeat(context.Background(), next, claim.RunID, claim.Fence))
	_, err = nextStore.GetClaim(context.Background(), next, claim.RunID, claim.Fence)
	require.Error(t, err)
	_, err = nextStore.FinishRun(context.Background(), next, watch.Completion{ClaimID: claim.RunID, RunID: claim.RunID, Fence: claim.Fence, ExecutionStatus: "completed", Outcome: "unknown", SourceRevision: claim.Definition.SourceRevision})
	require.Error(t, err)
	bundle, err := f.s.RunnerBundle(context.Background(), f.scope, rotated.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence})
	require.Error(t, err)
	require.Equal(t, WatchExecutionBundle{}, bundle)
	// Even an expiry edit with an unchanged revision changes the incarnation.
	id1 := watchStoreRunnerID(f.scope, rotated.Enrollment)
	rotated.Enrollment.ExpiresAt = rotated.Enrollment.ExpiresAt.Add(dal.TimePrecision)
	id2 := watchStoreRunnerID(f.scope, rotated.Enrollment)
	require.NotEqual(t, id1, id2)
	f.setGrant(t, rotated.Enrollment)
	require.Error(t, nextStore.RegisterRunner(context.Background(), next))
}

func TestWatchServiceAdmissionCompositionAndDetachedMapping(t *testing.T) {
	f := newWatchStageAFixture(t)
	for _, mutate := range []func(*CloudWatchOptions){
		func(o *CloudWatchOptions) { o.ServiceReadAccess = nil },
		func(o *CloudWatchOptions) { o.ServiceReadMappings = nil },
		func(o *CloudWatchOptions) { o.ServiceReadMappings = make([]WatchServiceReadMapping, 51) },
		func(o *CloudWatchOptions) { o.DB = watchAuthorityDB{o.DB} },
		func(o *CloudWatchOptions) { o.ServiceReadAccess = &AccessControlService{} },
		func(o *CloudWatchOptions) { o.ServiceReadMappings[0].Scope.SpaceID = "../bad" },
		func(o *CloudWatchOptions) { o.ServiceReadMappings[0].CatalogConnectionID = "../bad" },
		func(o *CloudWatchOptions) { o.ServiceReadMappings[0].CatalogConnectionID = "foreign" },
		func(o *CloudWatchOptions) {
			o.ServiceReadMappings = append(o.ServiceReadMappings, o.ServiceReadMappings[0])
		},
	} {
		o := f.options
		o.ServiceReadMappings = append([]WatchServiceReadMapping(nil), o.ServiceReadMappings...)
		mutate(&o)
		s, err := NewCloudWatchService(o)
		require.Error(t, err)
		require.Nil(t, s)
	}
	f.options.ServiceReadMappings[0].CatalogConnectionID = "changed"
	require.True(t, f.s.watchMappedConnection(f.scope, models4datatug.ShippingSourceID))
	require.False(t, f.s.watchMappedConnection(f.scope, "changed"))
}

type watchStageARead struct {
	dal.ReadTransaction
	get func(context.Context, record.Record) error
}

func (tx *watchStageARead) Get(ctx context.Context, r record.Record) error {
	return tx.get(ctx, r)
}

func TestWatchServiceAdmissionProtectionAbsenceIsExplicit(t *testing.T) {
	f := newWatchStageAFixture(t)
	ctx := context.Background()
	require.NoError(t, f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		present, err := watchProtectionPresent(ctx, tx, f.scope, "catalog")
		require.NoError(t, err)
		require.False(t, present)
		require.ErrorIs(t, f.s.refuseProtectedWatchQuery(ctx, tx, f.scope, models4datatug.ShippingSourceID), watch.ErrForbidden)
		require.NoError(t, f.s.refuseProtectedWatchQuery(ctx, tx, f.scope, "unprotected"))
		require.NoError(t, f.s.refuseProtectedWatchQuery(ctx, tx, f.scope, ""))
		return nil
	}))
	ctx, cancel := context.WithCancel(ctx)
	bad := &watchStageARead{get: func(context.Context, record.Record) error { return errors.New("fixed fixture storage failure") }}
	for _, tc := range []struct {
		ctx   context.Context
		tx    dal.ReadTransaction
		scope WatchCloudScope
		id    string
	}{
		{nil, bad, f.scope, "catalog"}, {ctx, nil, f.scope, "catalog"}, {ctx, bad, WatchCloudScope{}, "catalog"}, {ctx, bad, f.scope, "../bad"}, {ctx, bad, f.scope, "catalog"},
	} {
		p, err := watchProtectionPresent(tc.ctx, tc.tx, tc.scope, tc.id)
		require.Error(t, err)
		require.False(t, p)
	}
	bad.get = func(_ context.Context, r record.Record) error { r.SetError(record.ErrRecordNotFound); return nil }
	p, err := watchProtectionPresent(ctx, bad, f.scope, "catalog")
	require.Error(t, err) // A contradictory Get result does not prove absence.
	require.False(t, p)
	bad.get = func(context.Context, record.Record) error { cancel(); return nil }
	p, err = watchProtectionPresent(ctx, bad, f.scope, "catalog")
	require.Error(t, err)
	require.False(t, p)
	p, err = watchProtectionPresent(ctx, bad, f.scope, "catalog")
	require.Error(t, err)
	require.False(t, p)
	var missingContext context.Context
	require.Error(t, f.s.refuseProtectedWatchQuery(missingContext, bad, f.scope, ""))
	require.Error(t, f.s.refuseProtectedWatchQuery(ctx, bad, f.scope, "catalog"))
}

func (f *watchStageAFixture) protection(t *testing.T) {
	t.Helper()
	r, p := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, models4datatug.AccessProtectionID(f.scope.ProjectID, models4datatug.ShippingSourceID))
	p.ProjectID = f.scope.ProjectID // Deliberately unsupported policy still counts as present.
	require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }))
}

func TestWatchServiceAdmissionMappingLossAndLegacyControl(t *testing.T) {
	f := newWatchStageAFixture(t)
	g := f.enroll(t)
	server, id, err := f.s.ForRunner(context.Background(), g.Token, f.scope)
	require.NoError(t, err)
	f.protection(t)
	require.NoError(t, f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		protected, e := f.s.watchRunnerProtected(ctx, tx, f.scope, g.Enrollment)
		require.NoError(t, e)
		require.True(t, protected)
		return nil
	}))
	f.s.serviceReads = nil
	require.Error(t, server.Store.(*watch.Store).RegisterRunner(context.Background(), id))
	h, raw, err := f.s.ForRunner(context.Background(), g.Token, f.scope)
	require.Error(t, err)
	require.Nil(t, h)
	require.Equal(t, watch.RunnerIdentity{}, raw)
	require.NoError(t, f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		require.ErrorIs(t, f.s.refuseProtectedWatchQuery(ctx, tx, f.scope, models4datatug.ShippingSourceID), watch.ErrForbidden)
		return nil
	}))
	// A real no-protection/no-mapping/no-retained-connection control keeps raw IDs.
	legacy := newWatchStageAFixture(t)
	legacy.s.serviceReads = nil
	lg := legacy.enroll(t)
	_, lid, err := legacy.s.ForRunner(context.Background(), lg.Token, legacy.scope)
	require.NoError(t, err)
	require.Equal(t, lg.Enrollment.ID, lid.ID)
	// An already-created protected server cannot switch to that raw path later.
	changed := newWatchStageAFixture(t)
	cg := changed.enroll(t)
	cs, cid, err := changed.s.ForRunner(context.Background(), cg.Token, changed.scope)
	require.NoError(t, err)
	changed.s.serviceReads = nil
	require.Error(t, cs.Store.(*watch.Store).RegisterRunner(context.Background(), cid))
}

func TestWatchServiceAdmissionClassificationFailures(t *testing.T) {
	for _, failedCollection := range []string{watchEnrollmentSourceManifests, "projects", "accessProtections"} {
		t.Run(failedCollection, func(t *testing.T) {
			f := newWatchStageAFixture(t)
			g := f.enroll(t)
			require.NoError(t, f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				fault := &watchStageARead{ReadTransaction: tx, get: func(ctx context.Context, r record.Record) error {
					if r.Key().Collection() == failedCollection {
						return errWatchAuthority
					}
					return tx.Get(ctx, r)
				}}
				p, e := f.s.watchRunnerProtected(ctx, fault, f.scope, g.Enrollment)
				require.Error(t, e)
				require.False(t, p)
				return nil
			}))
		})
	}
	for _, kind := range []string{"absent", "malformed", "unsupported-connection", "native-alias"} {
		f := newWatchStageAFixture(t)
		g := f.enroll(t)
		require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, doc, e := readDetectiveDocument(ctx, tx, f.scope.SpaceID, f.scope.ProjectID, watchEnrollmentSourceManifests, g.Enrollment.ID)
			if e != nil {
				return e
			}
			if kind == "absent" {
				return tx.Delete(ctx, r.Key())
			}
			if kind == "malformed" {
				doc.Payload = json.RawMessage(`{}`)
			} else {
				var manifest watchEnrollmentSourceManifest
				if e = json.Unmarshal(doc.Payload, &manifest); e != nil {
					return e
				}
				manifest.Sources[0].Kind = "connection"
				if kind == "native-alias" {
					manifest.Sources[0].Kind, manifest.Sources[0].SourceID = "native", "catalog"
				}
				doc.Payload, e = json.Marshal(manifest)
				if e != nil {
					return e
				}
			}
			return tx.Set(ctx, r)
		}))
		h, id, err := f.s.ForRunner(context.Background(), g.Token, f.scope)
		require.Error(t, err)
		require.Nil(t, h)
		require.Equal(t, watch.RunnerIdentity{}, id)
	}
	f := newWatchStageAFixture(t)
	g := f.enroll(t)
	require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewSharedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
		return tx.Update(ctx, r.Key(), []update.Update{update.ByFieldName("connections", map[string]string{})})
	}))
	_, _, err := f.s.ForRunner(context.Background(), g.Token, f.scope)
	require.ErrorIs(t, err, watch.ErrForbidden)
}

func TestWatchServiceAdmissionOpaqueIdentityExactBounds(t *testing.T) {
	f := newWatchStageAFixture(t)
	enrolled := f.enroll(t)
	g := enrolled.Enrollment
	id := watchStoreRunnerID(f.scope, g)
	require.Len(t, id, 64)
	shifted := g
	shifted.ExpiresAt = g.ExpiresAt.In(time.FixedZone("same-instant", 2*60*60))
	same := watchStoreRunnerID(f.scope, shifted)
	require.Equal(t, id, same)
	for _, mutate := range []func(*WatchRunnerEnrollment){
		func(v *WatchRunnerEnrollment) { v.ID = "other" },
		func(v *WatchRunnerEnrollment) { v.Revision++ },
		func(v *WatchRunnerEnrollment) { v.ExpiresAt = v.ExpiresAt.Add(time.Nanosecond) },
	} {
		v := g
		mutate(&v)
		next := watchStoreRunnerID(f.scope, v)
		require.NotEqual(t, id, next)
	}
	for _, mutate := range []func(*WatchRunnerEnrollment){
		func(v *WatchRunnerEnrollment) { v.Revision = 0 },
		func(v *WatchRunnerEnrollment) { v.ExpiresAt = time.Time{} },
		func(v *WatchRunnerEnrollment) { v.Scope.Namespace = "foreign" },
	} {
		v := g
		mutate(&v)
		f.setGrant(t, v)
		server, runner, e := f.s.ForRunner(context.Background(), enrolled.Token, f.scope)
		require.Error(t, e)
		require.Nil(t, server)
		require.Equal(t, watch.RunnerIdentity{}, runner)
	}
	ctx := context.Background()
	require.NoError(t, f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		fn := f.s.watchProtectedRunnerAdmission(f.scope, "invalid", g, id)
		for _, runner := range []watch.RunnerIdentity{{ID: g.ID, Scope: f.scope.Scope()}, {ID: id}, {ID: id, Scope: f.scope.Scope()}} {
			allowed, e := fn(ctx, tx, f.definition, runner)
			require.Error(t, e)
			require.False(t, allowed)
		}
		return nil
	}))
}

type watchStageAOutcomeDB struct {
	dal.DB
	attempts      int
	secondFailure bool
	outerError    bool
	after         func()
}

func (db watchStageAOutcomeDB) RunReadonlyTransaction(ctx context.Context, fn dal.ROTxWorker, options ...dal.TransactionOption) error {
	for attempt := 0; attempt < db.attempts; attempt++ {
		err := db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			if attempt > 0 && db.secondFailure {
				tx = &watchStageARead{ReadTransaction: tx, get: func(context.Context, record.Record) error { return errWatchAuthority }}
			}
			return fn(ctx, tx)
		}, options...)
		if err != nil {
			return err
		}
	}
	if db.after != nil {
		db.after()
	}
	if db.outerError {
		return errWatchAuthority
	}
	return nil
}

func TestWatchServiceAdmissionOuterFailureAndRetryContract(t *testing.T) {
	for _, kind := range []string{"outer-error", "cancel-after-callback", "expiry-after-callback", "retry-second-fails", "retry-success"} {
		t.Run(kind, func(t *testing.T) {
			f := newWatchStageAFixture(t)
			g := f.enroll(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			db := watchStageAOutcomeDB{DB: f.options.DB, attempts: 1}
			switch kind {
			case "outer-error":
				db.outerError = true
			case "cancel-after-callback":
				db.after = cancel
			case "expiry-after-callback":
				db.after = func() { f.at = g.Enrollment.ExpiresAt }
			case "retry-second-fails":
				db.attempts, db.secondFailure = 2, true
			case "retry-success":
				db.attempts = 2
			}
			f.s.db = watchAdmissionDB{db}
			server, runner, err := f.s.ForRunner(ctx, g.Token, f.scope)
			if kind == "retry-success" {
				require.NoError(t, err)
				require.NotNil(t, server)
				require.Equal(t, watchStoreRunnerID(f.scope, g.Enrollment), runner.ID)
			} else {
				require.Error(t, err)
				require.Nil(t, server)
				require.Equal(t, watch.RunnerIdentity{}, runner)
			}
		})
	}
}

func TestWatchServiceAdmissionProtectedBundleCannotDispatch(t *testing.T) {
	f := newWatchStageAFixture(t)
	_, err := f.s.ForUser(context.Background(), "actor", f.scope)
	require.NoError(t, err)
	require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, q := models4datatug.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.ProjectID, "stage-a", "legacy")
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		q.Query.ConnectionID = models4datatug.ShippingSourceID
		q.Revision = models4datatug.SharedProjectQueryRevision(q.Query)
		return tx.Set(ctx, r)
	}))
	codec := f.s.watchBundleCodec()
	calls := 0
	original := codec.sources
	codec.sources = func(a sharedProjectQueryAccess, environment string, query datatug.QueryDefWithFolderPath, pin *models4datatug.ShippingSourcePin) ([]WatchSource, error) {
		calls++
		return original(a, environment, query, pin)
	}
	f.s.bundleCodec = &codec
	require.NoError(t, f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		bundle, e := f.s.bundleInTx(ctx, tx, f.definition)
		require.ErrorIs(t, e, watch.ErrForbidden)
		require.Equal(t, WatchExecutionBundle{}, bundle)
		return nil
	}))
	require.Zero(t, calls, "protected source reached legacy source selection")
}

func TestWatchServiceAdmissionPreservesDefinitionGateRollback(t *testing.T) {
	f := newWatchStageAFixture(t)
	ctx := context.Background()
	called := false
	store, err := f.s.storeBeforeDefinition(f.scope, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, _, e := f.s.currentUser(ctx, tx, "actor", f.scope, true)
		return e
	}, func(context.Context, dal.ReadTransaction) error {
		called = true
		return errWatchAuthority
	})
	require.NoError(t, err)
	actor := watch.Actor{ID: "actor", Scope: f.scope.Scope()}
	_, err = store.PutDefinition(ctx, actor, f.definition, "save", 0)
	require.ErrorIs(t, err, errWatchAuthority)
	require.True(t, called)
	_, err = store.GetDefinition(ctx, actor, f.definition.ID)
	require.ErrorIs(t, err, watch.ErrNotFound)
}

type watchStageAProtectionFaultDB struct {
	dal.DB
	key   string
	calls *int
}

func (db watchStageAProtectionFaultDB) RunReadonlyTransaction(ctx context.Context, fn dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return fn(ctx, &watchStageARead{ReadTransaction: tx, get: func(ctx context.Context, r record.Record) error {
			if r.Key().String() == db.key {
				*db.calls = *db.calls + 1
				return errWatchAuthority
			}
			return tx.Get(ctx, r)
		}})
	}, options...)
}

func TestWatchServiceAdmissionSelectedViewExcludesUnrelatedProtection(t *testing.T) {
	f := newWatchStageAFixture(t)
	ctx := context.Background()
	// These are ACTUAL currently offered source descriptors, not catalog IDs
	// or a new descriptor/hash invented by the test or transport.
	sources, err := f.s.Sources(ctx, "actor", f.scope)
	require.NoError(t, err)
	var a WatchSource
	for _, source := range sources {
		if source.Kind == "demo" {
			a = source
		}
	}
	require.Equal(t, "demo", a.Kind)
	b := watchNativeSource(models4datatug.ShippingSourceID)
	require.Contains(t, f.sourceIDs, a.ID)
	require.Contains(t, f.sourceIDs, b.ID)
	enroll := func(operation string, ids []string) WatchEnrollmentResult {
		g, err := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: operation, SourceIDs: ids})
		require.NoError(t, err)
		return g
	}
	ga := enroll("only-a", []string{a.ID})
	_, aid, claim := f.claim(t, ga.Token)
	require.Equal(t, ga.Enrollment.ID, aid.ID)
	before, err := f.s.RunnerBundle(ctx, f.scope, ga.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence})
	require.NoError(t, err)
	beforeBytes, err := json.Marshal(before)
	require.NoError(t, err)
	f.protection(t) // Current protected B is NOT selected by the A-only runner.
	gb := enroll("only-b", []string{b.ID})
	gm := enroll("mixed-a-b", []string{a.ID, b.ID})
	for _, g := range []WatchEnrollmentResult{gb, gm} {
		server, id, e := f.s.ForRunner(ctx, g.Token, f.scope)
		require.NoError(t, e)
		require.Equal(t, watchStoreRunnerID(f.scope, g.Enrollment), id.ID)
		require.NotEqual(t, g.Enrollment.ID, id.ID)
		require.NoError(t, server.Store.(*watch.Store).RegisterRunner(ctx, id))
	}
	key, _ := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, models4datatug.AccessProtectionID(f.scope.ProjectID, models4datatug.ShippingSourceID))
	reads := 0
	f.s.db = watchAdmissionDB{watchStageAProtectionFaultDB{DB: f.options.DB, key: key.Key().String(), calls: &reads}}
	for range 2 {
		server, id, e := f.s.ForRunner(ctx, ga.Token, f.scope)
		require.NoError(t, e)
		require.NotNil(t, server)
		require.Equal(t, aid, id)
		after, e := f.s.RunnerBundle(ctx, f.scope, ga.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence})
		require.NoError(t, e)
		afterBytes, e := json.Marshal(after)
		require.NoError(t, e)
		require.Equal(t, beforeBytes, afterBytes, "unrelated B changed legacy A bundle bytes")
		f.s.serviceReads = nil // An unrelated removed host mapping changes nothing for A.
	}
	require.Zero(t, reads, "unselected B protection was probed")
	f.s.db = watchAdmissionDB{f.options.DB}
	for _, g := range []WatchEnrollmentResult{gb, gm} {
		server, id, e := f.s.ForRunner(ctx, g.Token, f.scope)
		require.Error(t, e)
		require.Nil(t, server)
		require.Equal(t, watch.RunnerIdentity{}, id)
	}
	// An unknown SELECTED query's protection is a refusal, never absence.
	key, _ = models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, models4datatug.AccessProtectionID(f.scope.ProjectID, "catalog"))
	reads = 0
	f.s.db = watchAdmissionDB{watchStageAProtectionFaultDB{DB: f.options.DB, key: key.Key().String(), calls: &reads}}
	failed, err := f.s.RunnerBundle(ctx, f.scope, ga.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence})
	require.Error(t, err)
	require.Equal(t, WatchExecutionBundle{}, failed)
	require.Positive(t, reads)
}

// A pre-manifest grant selecting only legacy (demo, OVDB) hashes has no
// protected source to classify: it stays legacy.
func TestWatchServiceAdmissionPreManifestLegacyOnlySources(t *testing.T) {
	f := newWatchStageAFixture(t)
	g := f.enroll(t)
	grant := g.Enrollment
	grant.SourceIDs = []string{"legacy-demo-source-hash"}
	require.NoError(t, f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		sources, err := watchPreManifestSources(ctx, tx, f.scope, grant)
		require.NoError(t, err)
		require.Empty(t, sources)
		return nil
	}))
}

// Enrollments made before source manifests existed have no manifest document.
func (f *watchStageAFixture) dropManifest(t *testing.T, id string) {
	t.Helper()
	require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, watchEnrollmentSourceManifests, id)
		return tx.Delete(ctx, r.Key())
	}))
}

func TestWatchServiceAdmissionPreManifestEnrollmentWithoutControlPlane(t *testing.T) {
	f := newWatchStageAFixture(t)
	f.options.ServiceReadAccess, f.options.ServiceReadMappings = nil, nil
	var err error
	f.s, err = NewCloudWatchService(f.options)
	require.NoError(t, err)
	ctx := context.Background()
	native := watchNativeSource(models4datatug.ShippingSourceID)
	require.Contains(t, f.sourceIDs, native.ID, "the pre-manifest grant selects the native source")
	g := f.enroll(t)
	f.dropManifest(t, g.Enrollment.ID)
	store, id, claim := f.claim(t, g.Token)
	require.Equal(t, g.Enrollment.ID, id.ID, "legacy runner keeps its raw identity")
	require.NoError(t, store.Heartbeat(ctx, id, claim.RunID, claim.Fence))
	bundle, err := f.s.RunnerBundle(ctx, f.scope, g.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence})
	require.NoError(t, err)
	require.Equal(t, claim.Definition.SourceRevision, bundle.SourceRevision)
	envelope, err := f.s.RunnerBundleEnvelope(ctx, f.scope, g.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence})
	require.NoError(t, err)
	require.NotNil(t, envelope.Bundle)
	require.Nil(t, envelope.ServiceRead)
	// A protected source stays fail-closed without the grant-time manifest.
	f.protection(t)
	server, raw, err := f.s.ForRunner(ctx, g.Token, f.scope)
	require.ErrorIs(t, err, watch.ErrForbidden)
	require.Nil(t, server)
	require.Equal(t, watch.RunnerIdentity{}, raw)
	require.Error(t, store.Heartbeat(ctx, id, claim.RunID, claim.Fence))
}

func TestWatchServiceAdmissionPreManifestProtectedSourcesRefused(t *testing.T) {
	ctx := context.Background()
	// Native source mapped to a protected connection.
	mapped := newWatchStageAFixture(t)
	mg := mapped.enroll(t)
	mapped.dropManifest(t, mg.Enrollment.ID)
	_, _, err := mapped.s.ForRunner(ctx, mg.Token, mapped.scope)
	require.ErrorIs(t, err, watch.ErrForbidden)
	// A selected mapped connection source.
	service := newWatchServiceFixture(t)
	service.dropManifest(t, service.grant.Enrollment.ID)
	_, _, err = service.s.ForRunner(ctx, service.grant.Token, service.scope)
	require.ErrorIs(t, err, watch.ErrForbidden)
	// A selected connection whose host mapping is gone is still refused.
	service.s.serviceReads = nil
	_, _, err = service.s.ForRunner(ctx, service.grant.Token, service.scope)
	require.ErrorIs(t, err, watch.ErrForbidden)
	// The project read that classifies a pre-manifest grant fails closed.
	require.NoError(t, mapped.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		fault := &watchStageARead{ReadTransaction: tx, get: func(ctx context.Context, r record.Record) error {
			if r.Key().Collection() == "projects" {
				return errWatchAuthority
			}
			return tx.Get(ctx, r)
		}}
		p, e := mapped.s.watchRunnerProtected(ctx, fault, mapped.scope, mg.Enrollment)
		require.ErrorIs(t, e, errWatchAuthority)
		require.False(t, p)
		return nil
	}))
}

// Storage keeps times at dal.TimePrecision while a JSON payload keeps every
// nanosecond. Linux clocks produce sub-precision digits; macOS clocks do not,
// which hid the mismatch from local journeys. Manifests written before
// enrollment normalised its clock still carry those digits in the payload.
func (f *watchStageAFixture) storeLegacyManifestInstant(t *testing.T, id string, at time.Time) {
	t.Helper()
	require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, watchEnrollmentSourceManifests, id)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		var manifest watchEnrollmentSourceManifest
		if err := json.Unmarshal(doc.Payload, &manifest); err != nil {
			return err
		}
		manifest.CreatedAt = at
		payload, err := json.Marshal(manifest)
		if err != nil {
			return err
		}
		doc.Payload = payload
		return tx.Set(ctx, r)
	}))
}

func TestWatchServiceAdmissionDormantManifestAtStoragePrecision(t *testing.T) {
	f := newWatchStageAFixture(t)
	f.options.ServiceReadAccess, f.options.ServiceReadMappings = nil, nil
	var err error
	f.s, err = NewCloudWatchService(f.options)
	require.NoError(t, err)
	f.at = time.Date(2026, 11, 4, 10, 22, 38, 779613668, time.UTC)
	ctx := context.Background()
	g := f.enroll(t)
	require.Equal(t, dal.NormalizeTime(f.at), g.Enrollment.CreatedAt, "enrollment keeps only the instant storage round-trips")
	f.storeLegacyManifestInstant(t, g.Enrollment.ID, f.at)
	store, id, claim := f.claim(t, g.Token)
	require.Equal(t, g.Enrollment.ID, id.ID, "a dormant legacy runner keeps its raw identity")
	require.NoError(t, store.Heartbeat(ctx, id, claim.RunID, claim.Fence))
	bundle, err := f.s.RunnerBundle(ctx, f.scope, g.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence})
	require.NoError(t, err)
	require.Equal(t, claim.Definition.SourceRevision, bundle.SourceRevision)
	require.NoError(t, f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		retained, e := readRetainedWatchEnrollments(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20}, f.at)
		require.NoError(t, e)
		require.Contains(t, retained, g.Enrollment.ID)
		return nil
	}))
	// A protected source still refuses this legacy incarnation.
	f.protection(t)
	_, _, err = f.s.ForRunner(ctx, g.Token, f.scope)
	require.ErrorIs(t, err, watch.ErrForbidden)
}
