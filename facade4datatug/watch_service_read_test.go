package facade4datatug

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/stretchr/testify/require"
)

type watchServiceFixture struct {
	*watchStageAFixture
	grant      WatchEnrollmentResult
	source     WatchSource
	connection dataaccess.ConnectionRef
	queryID    string
}

func newWatchServiceFixture(t *testing.T) *watchServiceFixture {
	t.Helper()
	f := &watchServiceFixture{watchStageAFixture: newWatchStageAFixture(t), queryID: "stage-b/read"}
	f.at = time.Now().UTC()
	options := f.options.ServiceReadAccess.options
	bindingScope := AccessConnectionScope{AccessProjectScope{f.scope.SpaceID, f.scope.ProjectID}, models4datatug.ShippingSourceID}
	options.ExactReadBindings = []AccessExactReadBinding{f.options.ServiceReadAccess.exactBindings[bindingScope]}
	options.ExactReadBindings[0].Objects = []dataaccess.ObjectRef{{Namespace: "main", Name: "A"}, {Namespace: "main", Name: "B"}, {Namespace: "main", Name: "C"}}
	f.connection = options.ExactReadBindings[0].Connection
	options.Connections = &accessUnitConnections{fingerprint: f.connection.Fingerprint}
	var err error
	f.options.ServiceReadAccess, err = NewAccessControlService(options)
	require.NoError(t, err)
	f.s, err = NewCloudWatchService(f.options)
	require.NoError(t, err)
	f.source, err = watchConnectionSource(models4datatug.ShippingSourceID)
	require.NoError(t, err)
	f.sourceIDs = []string{f.source.ID}
	f.policy(t, "")
	query := shippingSQLDefinition("from main.A")
	query.FolderPath, query.ID, query.Type, query.StructuredBody, query.ConnectionID = "stage-b", "read", datatug.QueryTypeTugQL, true, models4datatug.ShippingSourceID
	query.Parameters, query.Recordsets = nil, nil
	shippingSaveTestQuery(t, f.s.detective, models4datatug.ShippingAction{SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID}, query)
	f.saveCheck(t, detective.Check{ID: "service-check", Title: "Service check", Steps: []detective.Step{{ID: "read", Kind: "query", QueryID: f.queryID}}})
	f.grant = f.enroll(t)
	f.policy(t, f.grant.Enrollment.ID)
	return f
}

func (f *watchServiceFixture) saveCheck(t *testing.T, check detective.Check) {
	t.Helper()
	saved, err := f.s.detective.Action(context.Background(), "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: f.scope.SpaceID, OperationID: "service-save-" + check.ID, ActionRequest: detective.ActionRequest{Type: "save-check", Project: f.scope.ProjectID, Check: &check}})
	require.NoError(t, err)
	require.NotNil(t, saved.Check)
	f.definition.CheckID, f.definition.CheckVersion = check.ID, "1"
}
func (f *watchServiceFixture) policy(t *testing.T, service string) {
	t.Helper()
	standing := []any{map[string]any{"subject": dataaccess.Subject{Realm: "fixture", Kind: dataaccess.User, ID: "actor"}, "objects": []dataaccess.ObjectRef{{Namespace: "main", Name: "B"}}}}
	if service != "" {
		standing = append(standing, map[string]any{"subject": dataaccess.Subject{Realm: "fixture", Kind: dataaccess.Service, ID: service}, "objects": []dataaccess.ObjectRef{{Namespace: "main", Name: "A"}}})
	}
	body, err := json.Marshal(map[string]any{"version": 1, "connection": f.connection, "generation": 1, "nativeNamespace": "main", "objects": f.options.ServiceReadAccess.exactBindings[AccessConnectionScope{AccessProjectScope{f.scope.SpaceID, f.scope.ProjectID}, models4datatug.ShippingSourceID}].Objects, "standing": standing, "requestable": []dataaccess.ObjectRef{{Namespace: "main", Name: "B"}}, "denials": []any{map[string]any{"object": dataaccess.ObjectRef{Namespace: "main", Name: "C"}}}})
	require.NoError(t, err)
	value := string(body)
	r, p := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, f.connection.ID)
	p.ProjectID, p.CatalogConnectionID = f.scope.ProjectID, models4datatug.ShippingSourceID
	p.Protection = models4datatug.AccessProtectionData{ID: f.connection.ID, ReadPosture: dataaccess.ReadExact, ReadOnly: true, AgentRead: dataaccess.AgentNone, Revision: 1, Fingerprint: f.connection.Fingerprint, MaxDuration: map[string]int{string(dataaccess.DataRead): 60}}
	p.ExactRead = &models4datatug.AccessExactReadPolicy{Version: 1, Generation: 1, CoarseRevision: 1, WriterRevision: 1, SnapshotJSON: &value}
	require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }))
}
func (f *watchServiceFixture) bootstrap(t *testing.T, claim *watch.Claim) WatchRunnerBundleEnvelope {
	t.Helper()
	out, err := f.s.RunnerBundleEnvelope(context.Background(), f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &watchdaemon.ServiceReadRequest{Contract: watchdaemon.ServiceReadContract, Phase: watchdaemon.ServiceReadCatalog}})
	require.NoError(t, err)
	require.NotNil(t, out.Bundle)
	require.NotNil(t, out.ServiceRead)
	return out
}
func (f *watchServiceFixture) request(t *testing.T, claim *watch.Claim, bundle WatchExecutionBundle, query string, params map[string]apicontract.TypedValueOrSet) watchdaemon.ServiceReadRequest {
	t.Helper()
	raw, err := json.Marshal(bundle)
	require.NoError(t, err)
	var accepted watchdaemon.CloudExecutionBundle
	require.NoError(t, json.Unmarshal(raw, &accepted))
	intent, err := watchdaemon.BuildServiceReadIntent(context.Background(), watchdaemon.ServiceReadBinding{Claim: *claim, Bundle: accepted, QueryID: query, SourceID: f.source.ID, Connection: f.connection}, params, strings.Repeat("a", 32))
	require.NoError(t, err)
	return watchdaemon.ServiceReadRequest{Contract: watchdaemon.ServiceReadContract, Phase: watchdaemon.ServiceReadResolve, QueryID: query, Parameters: params, Request: &intent.Request}
}
func TestWatchServiceReadBootstrapAndStandingServiceProjection(t *testing.T) {
	f := newWatchServiceFixture(t)
	_, runner, claim := f.claim(t, f.grant.Token)
	require.Equal(t, watchStoreRunnerID(f.scope, f.grant.Enrollment), runner.ID)
	old, err := f.s.RunnerBundle(context.Background(), f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence})
	require.ErrorIs(t, err, watch.ErrForbidden)
	require.Equal(t, WatchExecutionBundle{}, old)
	bootstrap := f.bootstrap(t, claim)
	require.Equal(t, []string{f.source.ID}, bootstrap.ServiceRead.ProtectedSources)
	b, err := json.Marshal(bootstrap)
	require.NoError(t, err)
	for _, private := range []string{"\"resolution\"", "\"generation\"", "tokenHash", "denials"} {
		require.NotContains(t, string(b), private)
	}
	request := f.request(t, claim, *bootstrap.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{})
	rawBundle, e := json.Marshal(bootstrap.Bundle)
	require.NoError(t, e)
	var acceptedBundle watchdaemon.CloudExecutionBundle
	require.NoError(t, json.Unmarshal(rawBundle, &acceptedBundle))
	_, e = watchServiceIntent(context.Background(), watchdaemon.ServiceReadBinding{Claim: *claim, Bundle: acceptedBundle, QueryID: f.queryID, SourceID: f.source.ID, Connection: f.connection}, request)
	require.NoError(t, e, "actual reached engine intent")
	result, err := f.s.RunnerBundleEnvelope(context.Background(), f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &request})
	require.NoError(t, err)
	require.Nil(t, result.Bundle)
	require.NotNil(t, result.ServiceRead)
	response := result.ServiceRead
	require.NoError(t, response.Validate())
	require.Equal(t, dataaccess.Subject{Realm: "fixture", Kind: dataaccess.Service, ID: f.grant.Enrollment.ID}, response.Resolution.Subject)
	require.NotNil(t, response.Resolution.Grants)
	require.Empty(t, response.Resolution.Grants)
	require.Equal(t, []dataaccess.ObjectRef{{Namespace: "main", Name: "A"}}, response.Resolution.ExactRead.Baseline)
	require.Equal(t, claim.Deadline, response.RunCeiling)
	require.False(t, response.Resolution.ValidUntil.After(f.at.Add(10*time.Second)))
	require.False(t, response.Resolution.ValidUntil.After(claim.LeaseUntil))
	f.policy(t, "") // Enrollment alone creates no standing read authority.
	result, err = f.s.RunnerBundleEnvelope(context.Background(), f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &request})
	require.NoError(t, err)
	require.Empty(t, result.ServiceRead.Resolution.ExactRead.Baseline)
}

func (f *watchServiceFixture) query(t *testing.T, id string, parameters []datatug.ParameterDef) {
	t.Helper()
	q := shippingSQLDefinition("from main.A")
	q.FolderPath, q.ID, q.Type, q.StructuredBody, q.ConnectionID = "stage-b", id, datatug.QueryTypeTugQL, true, models4datatug.ShippingSourceID
	q.Parameters, q.Recordsets = parameters, nil
	shippingSaveTestQuery(t, f.s.detective, models4datatug.ShippingAction{SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID}, q)
}
func (f *watchServiceFixture) resolve(t *testing.T, claim *watch.Claim, bundle WatchExecutionBundle, query string, parameters map[string]apicontract.TypedValueOrSet, want bool) {
	t.Helper()
	request := f.request(t, claim, bundle, query, parameters)
	out, err := f.s.RunnerBundleEnvelope(context.Background(), f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &request})
	if want {
		require.NoError(t, err)
		require.NotNil(t, out.ServiceRead)
		require.NoError(t, out.ServiceRead.Validate())
	} else {
		require.Error(t, err)
		require.Equal(t, WatchRunnerBundleEnvelope{}, out)
	}
}
func watchServiceNumber(v string) apicontract.TypedValueOrSet {
	return apicontract.ScalarValue(apicontract.NewIntegerValue(v))
}

func TestWatchServiceReadCaptureOnlyReachedDefaultBlockedQueries(t *testing.T) {
	f := newWatchServiceFixture(t)
	f.query(t, "second", nil)
	f.saveCheck(t, detective.Check{ID: "two-queries", Title: "Two queries", Steps: []detective.Step{{ID: "one", Kind: "query", QueryID: f.queryID}, {ID: "two", Kind: "query", QueryID: "stage-b/second"}}})
	_, _, claim := f.claim(t, f.grant.Token)
	b := f.bootstrap(t, claim)
	f.resolve(t, claim, *b.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{}, true)
	f.resolve(t, claim, *b.Bundle, "stage-b/second", map[string]apicontract.TypedValueOrSet{}, false)
	state, err := f.s.detective.State(context.Background(), "actor", f.scope.SpaceID, f.scope.ProjectID, "")
	require.NoError(t, err)
	require.Empty(t, state.Runs)
}

func TestWatchServiceReadCaptureRepeatedVariantsUsesActualEnginePolicy(t *testing.T) {
	for _, policy := range []string{"", "warn"} {
		t.Run("policy-"+policy, func(t *testing.T) {
			f := newWatchServiceFixture(t)
			f.query(t, "read", []datatug.ParameterDef{{ID: "n", Type: "integer", IsRequired: true}})
			f.definition.Inputs = map[string]detective.InputValue{"one": {Scalar: watchServiceNumber("1").Scalar}, "two": {Scalar: watchServiceNumber("2").Scalar}}
			f.saveCheck(t, detective.Check{ID: "repeated", Title: "Repeated", Inputs: []detective.Input{{Name: "one", Type: apicontract.ValueTypeInteger, Cardinality: "scalar", Required: true}, {Name: "two", Type: apicontract.ValueTypeInteger, Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "first", Kind: "query", QueryID: f.queryID, Bindings: []detective.Binding{{Input: "n", FromInput: "one"}}, OnUnavailable: policy}, {ID: "second", Kind: "query", QueryID: f.queryID, Bindings: []detective.Binding{{Input: "n", FromInput: "two"}}}}})
			_, _, claim := f.claim(t, f.grant.Token)
			b := f.bootstrap(t, claim)
			f.resolve(t, claim, *b.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{"n": watchServiceNumber("1")}, true)
			f.resolve(t, claim, *b.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{"n": watchServiceNumber("2")}, policy == "warn")
			f.resolve(t, claim, *b.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{"n": watchServiceNumber("3")}, false)
		})
	}
}

func TestWatchServiceReadCaptureNestedBeforeAfterAndRowDerivedRefusal(t *testing.T) {
	for _, where := range []string{"before", "after", "row"} {
		t.Run(where, func(t *testing.T) {
			f := newWatchServiceFixture(t)
			f.query(t, "child", []datatug.ParameterDef{{ID: "n", Type: "integer", IsRequired: true}})
			f.saveCheck(t, detective.Check{ID: "capture-child", Title: "Child", Inputs: []detective.Input{{Name: "n", Type: apicontract.ValueTypeInteger, Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "read", Kind: "query", QueryID: "stage-b/child", Bindings: []detective.Binding{{Input: "n", FromInput: "n"}}}}})
			input := detective.Input{Name: "one", Type: apicontract.ValueTypeInteger, Cardinality: "scalar", Required: true}
			nested := detective.Step{ID: "nested", Kind: "check", CheckID: "capture-child", Bindings: []detective.Binding{{Input: "n", FromInput: "one"}}}
			first := detective.Step{ID: "first", Kind: "query", QueryID: f.queryID}
			steps := []detective.Step{nested, first}
			if where == "after" {
				steps = []detective.Step{first, nested}
			}
			if where == "row" {
				first.Validators = []detective.Validator{{ID: "row-child", Scope: "row", Kind: "check", Severity: "error", CheckID: "capture-child", Bindings: []detective.Binding{{Input: "n", FromColumn: "id"}}}}
				steps = []detective.Step{first}
			}
			f.definition.Inputs = map[string]detective.InputValue{"one": {Scalar: watchServiceNumber("1").Scalar}}
			f.saveCheck(t, detective.Check{ID: "capture-parent", Title: "Parent", Inputs: []detective.Input{input}, Steps: steps})
			_, _, claim := f.claim(t, f.grant.Token)
			b := f.bootstrap(t, claim)
			f.resolve(t, claim, *b.Bundle, "stage-b/child", map[string]apicontract.TypedValueOrSet{"n": watchServiceNumber("1")}, where == "before")
			f.resolve(t, claim, *b.Bundle, "stage-b/child", map[string]apicontract.TypedValueOrSet{"n": watchServiceNumber("2")}, false)
		})
	}
}

func TestWatchServiceReadCurrentProofAndRequestFailuresReturnZero(t *testing.T) {
	for _, scenario := range []string{"contract", "phase", "parameters", "operation", "nonce", "query", "claim", "fence", "token", "scope", "mapping", "connection", "fingerprint", "capsule", "revocation", "rotation", "expiry"} {
		t.Run(scenario, func(t *testing.T) {
			f := newWatchServiceFixture(t)
			_, _, claim := f.claim(t, f.grant.Token)
			b := f.bootstrap(t, claim)
			request := f.request(t, claim, *b.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{})
			input := WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &request}
			token, scope := f.grant.Token, f.scope
			switch scenario {
			case "contract":
				request.Contract = "watch-service-read/999"
			case "phase":
				request.Phase = "future"
			case "parameters":
				request.Parameters = map[string]apicontract.TypedValueOrSet{"undeclared": watchServiceNumber("1")}
			case "operation":
				request.Request.RequestSHA256 = strings.Repeat("b", 64)
			case "nonce":
				request.Request.Nonce = "not-a-nonce"
			case "query":
				request.QueryID = "stage-b/missing"
			case "claim":
				input.ClaimID = "missing-claim"
			case "fence":
				input.Fence++
			case "token":
				token = "invalid"
			case "scope":
				scope.ProjectID = "another-project"
			case "mapping":
				delete(f.s.serviceReads.mappings[f.scope], models4datatug.ShippingSourceID)
			case "connection":
				require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					r, p := models4datatug.NewSharedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
					if err := tx.Get(ctx, r); err != nil {
						return err
					}
					delete(p.Connections, models4datatug.ShippingSourceID)
					return tx.Set(ctx, r)
				}))
			case "fingerprint":
				f.s.serviceReads.access.options.Connections.(*accessUnitConnections).fingerprint.EngineIdentity = "different-native-source"
			case "capsule":
				require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					r, p := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, f.connection.ID)
					if err := tx.Get(ctx, r); err != nil {
						return err
					}
					p.ExactRead = nil
					return tx.Set(ctx, r)
				}))
			case "revocation":
				g := f.grant.Enrollment
				g.Revoked = true
				f.setGrant(t, g)
			case "rotation":
				next, err := f.s.ChangeEnrollment(context.Background(), "actor", f.scope, WatchEnrollmentMutation{ID: f.grant.Enrollment.ID, ExpectedRevision: f.grant.Enrollment.Revision}, false)
				require.NoError(t, err)
				token = next.Token
			case "expiry":
				f.at = f.grant.Enrollment.ExpiresAt
			}
			out, err := f.s.RunnerBundleEnvelope(context.Background(), scope, token, input)
			require.Error(t, err)
			require.Equal(t, WatchRunnerBundleEnvelope{}, out)
		})
	}
}

type watchServiceOuterDB struct {
	dal.DB
	calls *int
	after func() error
}

func (db watchServiceOuterDB) RunReadonlyTransaction(ctx context.Context, fn dal.ROTxWorker, options ...dal.TransactionOption) error {
	if err := db.DB.RunReadonlyTransaction(ctx, fn, options...); err != nil {
		return err
	}
	*db.calls++
	if *db.calls == 2 {
		return db.after()
	} // After ForRunner, then actual WithClaim snapshot.
	return nil
}

func TestWatchServiceReadOuterFailureCancelAndPostCallbackExpiryReturnZero(t *testing.T) {
	for _, kind := range []string{"outer-error", "cancel", "lease", "ceiling"} {
		t.Run(kind, func(t *testing.T) {
			f := newWatchServiceFixture(t)
			_, _, claim := f.claim(t, f.grant.Token)
			b := f.bootstrap(t, claim)
			request := f.request(t, claim, *b.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			hit := false
			calls := 0
			f.s.db = watchServiceOuterDB{DB: f.s.db, calls: &calls, after: func() error {
				hit = true
				switch kind {
				case "outer-error":
					return errWatchAuthority
				case "cancel":
					cancel()
				case "lease":
					f.at = f.at.Add(11 * time.Second)
				case "ceiling":
					f.at = claim.Deadline
				}
				return nil
			}}
			out, err := f.s.RunnerBundleEnvelope(ctx, f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &request})
			require.True(t, hit)
			require.Error(t, err)
			require.Equal(t, WatchRunnerBundleEnvelope{}, out)
		})
	}
}
func TestWatchServiceReadOriginalEnrollmentCeilingAndHeartbeat(t *testing.T) {
	f := newWatchServiceFixture(t)
	f.grant.Enrollment.ExpiresAt = dal.NormalizeTime(f.at.Add(6 * time.Second))
	f.setGrant(t, f.grant.Enrollment)
	store, runner, claim := f.claim(t, f.grant.Token)
	b := f.bootstrap(t, claim)
	request := f.request(t, claim, *b.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{})
	result, err := f.s.RunnerBundleEnvelope(context.Background(), f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &request})
	require.NoError(t, err)
	ceiling := result.ServiceRead.RunCeiling
	require.Equal(t, f.grant.Enrollment.ExpiresAt, ceiling)
	f.at = f.at.Add(time.Second)
	require.NoError(t, store.Heartbeat(context.Background(), runner, claim.RunID, claim.Fence))
	current, err := store.GetClaim(context.Background(), runner, claim.RunID, claim.Fence)
	require.NoError(t, err)
	require.Equal(t, claim.Deadline, current.Deadline)
	result, err = f.s.RunnerBundleEnvelope(context.Background(), f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &request})
	require.NoError(t, err)
	require.Equal(t, ceiling, result.ServiceRead.RunCeiling)
	require.False(t, result.ServiceRead.Resolution.ValidUntil.After(ceiling))
	f.at = ceiling
	result, err = f.s.RunnerBundleEnvelope(context.Background(), f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &request})
	require.Error(t, err)
	require.Equal(t, WatchRunnerBundleEnvelope{}, result)
}

func TestWatchServiceReadLegacyEnvelopeAndNoIdentityUpgrade(t *testing.T) {
	f := newWatchStageAFixture(t)
	f.options.ServiceReadAccess, f.options.ServiceReadMappings = nil, nil
	var err error
	f.s, err = NewCloudWatchService(f.options)
	require.NoError(t, err)
	sources, err := f.s.Sources(context.Background(), "actor", f.scope)
	require.NoError(t, err)
	for _, source := range sources {
		if source.Kind == "demo" {
			f.sourceIDs = []string{source.ID}
			break
		}
	}
	grant := f.enroll(t)
	_, runner, claim := f.claim(t, grant.Token)
	require.Equal(t, grant.Enrollment.ID, runner.ID)
	legacy, err := f.s.RunnerBundle(context.Background(), f.scope, grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence})
	require.NoError(t, err)
	catalog := watchdaemon.ServiceReadRequest{Contract: watchdaemon.ServiceReadContract, Phase: watchdaemon.ServiceReadCatalog}
	out, err := f.s.RunnerBundleEnvelope(context.Background(), f.scope, grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &catalog})
	require.NoError(t, err)
	require.Nil(t, out.ServiceRead)
	expected, err := json.Marshal(map[string]any{"bundle": legacy})
	require.NoError(t, err)
	actual, err := json.Marshal(out)
	require.NoError(t, err)
	require.JSONEq(t, string(expected), string(actual))
	_, err = f.s.RunnerBundle(context.Background(), f.scope, grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &catalog})
	require.ErrorIs(t, err, watch.ErrInvalid)
	request := watchdaemon.ServiceReadRequest{Contract: watchdaemon.ServiceReadContract, Phase: watchdaemon.ServiceReadResolve, QueryID: "stage-a/legacy", Parameters: map[string]apicontract.TypedValueOrSet{}, Request: &dataaccess.ResultRequest{Nonce: strings.Repeat("a", 32), RequestSHA256: strings.Repeat("b", 64)}}
	out, err = f.s.RunnerBundleEnvelope(context.Background(), f.scope, grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &request})
	require.Error(t, err)
	require.Equal(t, WatchRunnerBundleEnvelope{}, out)
}

func TestWatchServiceReadDependencyFaultsDoNotReturnCapturedAuthority(t *testing.T) {
	for n := 1; n <= 7; n++ {
		t.Run("enrollment-read-"+string(rune('0'+n)), func(t *testing.T) {
			f := newWatchServiceFixture(t)
			_, _, claim := f.claim(t, f.grant.Token)
			b := f.bootstrap(t, claim)
			request := f.request(t, claim, *b.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{})
			fault := &watchAuthorityFault{kind: "get", table: "watchRunnerEnrollments", at: n}
			f.s.db = watchAuthorityFaultDB{DB: f.s.db, fault: fault}
			out, err := f.s.RunnerBundleEnvelope(context.Background(), f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &request})
			if fault.triggered {
				require.Error(t, err)
				require.Equal(t, WatchRunnerBundleEnvelope{}, out)
			} else {
				require.NoError(t, err)
			}
		})
	}
	f := newWatchServiceFixture(t)
	_, _, claim := f.claim(t, f.grant.Token)
	codec := f.s.watchBundleCodec()
	marshal := codec.marshal
	hit := false
	codec.marshal = func(v any) ([]byte, error) {
		if _, ok := v.(*WatchExecutionBundle); ok {
			hit = true
			return nil, errWatchAuthority
		}
		return marshal(v)
	}
	f.s.bundleCodec = &codec
	out, err := f.s.RunnerBundleEnvelope(context.Background(), f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &watchdaemon.ServiceReadRequest{Contract: watchdaemon.ServiceReadContract, Phase: watchdaemon.ServiceReadCatalog}})
	require.True(t, hit)
	require.Error(t, err)
	require.Equal(t, WatchRunnerBundleEnvelope{}, out)
}

func TestWatchServiceReadClosedSourceAndProjectionBoundaries(t *testing.T) {
	for _, id := range []string{"", "../foreign"} {
		value, err := watchConnectionSource(id)
		require.Error(t, err)
		require.Equal(t, WatchSource{}, value)
	}
	f := newWatchServiceFixture(t)
	_, _, claim := f.claim(t, f.grant.Token)
	b := f.bootstrap(t, claim)
	request := f.request(t, claim, *b.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{})
	var missingContext context.Context
	_, _, err := f.s.watchServiceQuerySource(missingContext, nil, f.scope, datatug.QueryDefWithFolderPath{})
	require.Error(t, err)
	for _, kind := range []string{"get", "missing-catalog", "native-error", "query-binding-error"} {
		t.Run(kind, func(t *testing.T) {
			f := newWatchServiceFixture(t)
			if kind == "native-error" {
				f.s.serviceReads.access.options.Connections.(*accessUnitConnections).err = errWatchAuthority
			}
			if kind == "missing-catalog" {
				require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					r, p := models4datatug.NewSharedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
					if err := tx.Get(ctx, r); err != nil {
						return err
					}
					delete(p.Connections, models4datatug.ShippingSourceID)
					return tx.Set(ctx, r)
				}))
			}
			require.NoError(t, f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				if kind == "get" {
					tx = watchAuthorityFaultRead{ReadTransaction: tx, fault: &watchAuthorityFault{kind: "get", at: 1}}
				}
				if kind == "query-binding-error" {
					delete(f.s.serviceReads.access.exactBindings, AccessConnectionScope{AccessProjectScope{f.scope.SpaceID, f.scope.ProjectID}, models4datatug.ShippingSourceID})
					_, _, err := f.s.watchServiceQuerySource(ctx, tx, f.scope, datatug.QueryDefWithFolderPath{QueryDef: datatug.QueryDef{Type: datatug.QueryTypeTugQL, StructuredBody: true, ConnectionID: models4datatug.ShippingSourceID}})
					require.Error(t, err)
				} else {
					connection, policy, snapshot, err := f.s.watchServiceConnection(ctx, tx, f.scope, models4datatug.ShippingSourceID)
					require.Error(t, err)
					require.Zero(t, connection)
					require.Nil(t, policy)
					require.Nil(t, snapshot)
				}
				return nil
			}))
		})
	}
	// Private assembly failures must remain zero authority even after trusted
	// caller admission. These payloads are never accepted as public bundle input.
	for _, kind := range []string{"target-json", "source-id", "binding", "marshal", "strict-decode", "deadline", "credential-ceiling", "projection", "response"} {
		t.Run(kind, func(t *testing.T) {
			raw, err := json.Marshal(b.Bundle)
			require.NoError(t, err)
			var bundle WatchExecutionBundle
			require.NoError(t, json.Unmarshal(raw, &bundle))
			c, g := *claim, f.grant.Enrollment
			switch kind {
			case "target-json":
				q := bundle.Queries[f.queryID]
				q.JSON = json.RawMessage(`{"`)
				bundle.Queries[f.queryID] = q
			case "source-id":
				q := bundle.Queries[f.queryID]
				var saved datatug.QueryDefWithFolderPath
				require.NoError(t, json.Unmarshal(q.JSON, &saved))
				saved.ConnectionID = "../foreign"
				q.JSON, err = json.Marshal(saved)
				require.NoError(t, err)
				bundle.Queries[f.queryID] = q
			case "binding":
				delete(f.s.serviceReads.mappings[f.scope], models4datatug.ShippingSourceID)
			case "marshal":
				bundle.Queries["unrelated"] = WatchBundleQuery{JSON: json.RawMessage(`{"`)}
			case "strict-decode":
				bundle.Queries["unrelated"] = WatchBundleQuery{JSON: json.RawMessage(`{"x":1,"x":2}`)}
			case "deadline":
				c.Deadline = time.Time{}
			case "credential-ceiling":
				g.ExpiresAt = time.Time{}
			case "projection":
				g.ID = ""
			case "response":
				g.Revision = 0
			}
			require.NoError(t, f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				out, err := f.s.resolveWatchServiceRead(ctx, tx, f.scope, c, g, bundle, request)
				require.Error(t, err)
				require.Equal(t, watchdaemon.ServiceReadResponse{}, out)
				return nil
			}))
			if kind == "binding" {
				f.s.serviceReads.mappings[f.scope][models4datatug.ShippingSourceID] = true
			}
		})
	}
	raw, err := json.Marshal(b.Bundle)
	require.NoError(t, err)
	var accepted watchdaemon.CloudExecutionBundle
	require.NoError(t, json.Unmarshal(raw, &accepted))
	binding := watchdaemon.ServiceReadBinding{Claim: *claim, Bundle: accepted, QueryID: f.queryID, SourceID: f.source.ID, Connection: f.connection}
	binding.Bundle.BundleDigest = "incorrect"
	intent, err := watchServiceIntent(context.Background(), binding, request)
	require.Error(t, err)
	require.Equal(t, watchdaemon.ServiceReadIntent{}, intent)
}

// A non-honoring adapter that returns success without invoking WithClaim's
// worker must never turn an empty capture into a successful authority response.
type watchServiceSkipReadDB struct {
	dal.DB
	calls *int
}

func (db watchServiceSkipReadDB) RunReadonlyTransaction(ctx context.Context, fn dal.ROTxWorker, options ...dal.TransactionOption) error {
	*db.calls++
	if *db.calls == 2 {
		return nil
	}
	return db.DB.RunReadonlyTransaction(ctx, fn, options...)
}
func TestWatchServiceReadMissingCallbackFailsClosed(t *testing.T) {
	f := newWatchServiceFixture(t)
	_, _, claim := f.claim(t, f.grant.Token)
	calls := 0
	f.s.db = watchServiceSkipReadDB{DB: f.s.db, calls: &calls}
	out, err := f.s.RunnerBundleEnvelope(context.Background(), f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &watchdaemon.ServiceReadRequest{Contract: watchdaemon.ServiceReadContract, Phase: watchdaemon.ServiceReadCatalog}})
	require.Equal(t, 2, calls)
	require.ErrorIs(t, err, watch.ErrForbidden)
	require.Equal(t, WatchRunnerBundleEnvelope{}, out)
}
func TestWatchServiceReadActualMappedTypeCannotBeReplacedByRequest(t *testing.T) {
	f := newWatchServiceFixture(t)
	f.query(t, "read", []datatug.ParameterDef{{ID: "n", Type: "integer", IsRequired: true}})
	value := apicontract.NewStringValue("1")
	f.definition.Inputs = map[string]detective.InputValue{"actual": {Scalar: &value}}
	f.saveCheck(t, detective.Check{ID: "typed-capture", Title: "Typed mapping", Inputs: []detective.Input{{Name: "actual", Type: apicontract.ValueTypeString, Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "read", Kind: "query", QueryID: f.queryID, Bindings: []detective.Binding{{Input: "n", FromInput: "actual"}}}}})
	_, _, claim := f.claim(t, f.grant.Token)
	b := f.bootstrap(t, claim)
	// The requested integer passes query declaration validation, while the real
	// engine reaches a string from the retained Check input. No coercion or client
	// parameter substitution can admit it.
	f.resolve(t, claim, *b.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{"n": watchServiceNumber("1")}, false)
}

// Model a provider read retry using two real isolated snapshots. The first
// callback result is abandoned; the second snapshot must reproject current facts.
type watchServiceRetryReadDB struct {
	dal.DB
	calls *int
	retry func()
}

func (db watchServiceRetryReadDB) RunReadonlyTransaction(ctx context.Context, fn dal.ROTxWorker, options ...dal.TransactionOption) error {
	*db.calls++
	if *db.calls == 2 {
		if err := db.DB.RunReadonlyTransaction(ctx, fn, options...); err != nil {
			return err
		}
		db.retry()
	}
	return db.DB.RunReadonlyTransaction(ctx, fn, options...)
}
func TestWatchServiceReadRetryDiscardsPriorCallbackAuthority(t *testing.T) {
	f := newWatchServiceFixture(t)
	_, _, claim := f.claim(t, f.grant.Token)
	b := f.bootstrap(t, claim)
	request := f.request(t, claim, *b.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{})
	base, calls := f.s.db, 0
	retried := false
	f.s.db = watchServiceRetryReadDB{DB: base, calls: &calls, retry: func() { retried = true; current := f.s.db; f.s.db = base; f.policy(t, ""); f.s.db = current }}
	out, err := f.s.RunnerBundleEnvelope(context.Background(), f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: &request})
	require.True(t, retried)
	require.NoError(t, err)
	require.Empty(t, out.ServiceRead.Resolution.ExactRead.Baseline)
}
func TestWatchServiceReadUnavailableSelectedDescriptorCannotEnrollOrDowngrade(t *testing.T) {
	f := newWatchServiceFixture(t)
	require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, p := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, f.connection.ID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		p.ExactRead = nil
		return tx.Set(ctx, r)
	}))
	out, err := f.s.EnrollRunner(context.Background(), "actor", f.scope, WatchEnrollmentRequest{OperationID: "unavailable-source", SourceIDs: []string{f.source.ID}})
	require.Error(t, err)
	require.Empty(t, out.Token)
	f.policy(t, f.grant.Enrollment.ID)
	require.NoError(t, f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc, err := readDetectiveDocument(ctx, tx, f.scope.SpaceID, f.scope.ProjectID, watchEnrollmentSourceManifests, f.grant.Enrollment.ID)
		if err != nil {
			return err
		}
		var manifest watchEnrollmentSourceManifest
		if err = json.Unmarshal(doc.Payload, &manifest); err != nil {
			return err
		}
		manifest.Sources[0].SourceID = "../foreign"
		require.Error(t, manifest.validate(f.grant.Enrollment.ID))
		doc.Payload, err = json.Marshal(manifest)
		if err != nil {
			return err
		}
		return tx.Set(ctx, r)
	}))
	server, id, err := f.s.ForRunner(context.Background(), f.grant.Token, f.scope)
	require.Error(t, err)
	require.Nil(t, server)
	require.Zero(t, id)
	// Defensive refusal if trusted private routing itself is corrupted: it never
	// becomes an unavailable-as-empty source inventory.
	f.s.serviceReads.mappings[f.scope]["../foreign"] = true
	_, err = f.s.Sources(context.Background(), "actor", f.scope)
	require.Error(t, err)
}

// The protected branch skips only legacy source selection; the owner's current
// run admission (detectiveExecutionAccess) still gates every bundle.
func TestWatchServiceReadOwnerRunRightsGateProtectedBundle(t *testing.T) {
	f := newWatchServiceFixture(t)
	ctx := context.Background()
	_, _, claim := f.claim(t, f.grant.Token)
	bootstrap := f.bootstrap(t, claim)
	request := f.request(t, claim, *bootstrap.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{})
	f.resolve(t, claim, *bootstrap.Bundle, f.queryID, map[string]apicontract.TypedValueOrSet{}, true)
	watchAuthoritySetActorRole(t, f.watchAuthorityFixture, "")
	require.NoError(t, f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		bundle, e := f.s.bundleInTx(ctx, tx, claim.Definition)
		require.ErrorIs(t, e, watch.ErrForbidden)
		require.Equal(t, WatchExecutionBundle{}, bundle)
		return nil
	}))
	catalog := watchdaemon.ServiceReadRequest{Contract: watchdaemon.ServiceReadContract, Phase: watchdaemon.ServiceReadCatalog}
	for _, serviceRead := range []*watchdaemon.ServiceReadRequest{&catalog, &request} {
		out, err := f.s.RunnerBundleEnvelope(ctx, f.scope, f.grant.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence, ServiceRead: serviceRead})
		require.Error(t, err)
		require.Equal(t, WatchRunnerBundleEnvelope{}, out)
	}
}

// RunnerBundle dereferences Bundle whenever no ServiceRead was requested: a
// successful legacy-shaped envelope must always carry it.
func TestWatchServiceReadEnvelopeWithoutServiceReadAlwaysCarriesBundle(t *testing.T) {
	legacy := newWatchStageAFixture(t)
	legacy.s.serviceReads = nil
	sources, err := legacy.s.Sources(context.Background(), "actor", legacy.scope)
	require.NoError(t, err)
	for _, source := range sources {
		if source.Kind == "demo" {
			legacy.sourceIDs = []string{source.ID}
		}
	}
	lg := legacy.enroll(t)
	_, _, lc := legacy.claim(t, lg.Token)
	protected := newWatchServiceFixture(t)
	_, _, pc := protected.claim(t, protected.grant.Token)
	for _, tc := range []struct {
		s     *CloudWatchService
		scope WatchCloudScope
		token string
		claim *watch.Claim
		ok    bool
	}{{legacy.s, legacy.scope, lg.Token, lc, true}, {protected.s, protected.scope, protected.grant.Token, pc, false}} {
		out, err := tc.s.RunnerBundleEnvelope(context.Background(), tc.scope, tc.token, WatchBundleRequest{ClaimID: tc.claim.RunID, Fence: tc.claim.Fence})
		if tc.ok {
			require.NoError(t, err)
			require.NotNil(t, out.Bundle)
			require.Nil(t, out.ServiceRead)
		} else {
			require.Error(t, err)
			require.Equal(t, WatchRunnerBundleEnvelope{}, out)
		}
	}
}
