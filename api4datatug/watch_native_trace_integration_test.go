//go:build integration

package api4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"go.opentelemetry.io/otel"
	oteltrace "go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Test-only timing observes the actual DALGO/SDK calls without changing their
// contexts, options, ordering, results or transaction attempts. Raw keys, values,
// predicates, provider messages and record counts never enter the trace.
const (
	watchNativeTraceStageLimit      = 16
	watchNativeTraceAttemptLimit    = 8
	watchNativeTraceDetailLimit     = 256
	watchNativeTraceFrameLimit      = 32
	watchNativeKeyTraceLimit        = 16
	watchNativeKeyLimit             = 24
	watchNativeDiagnosticByteLimit  = 65536
	watchNativeDiagnosticEventLimit = 128
)

type watchNativeTxMetrics struct {
	publications                                 *watchNativePublications
	transactions                                 atomic.Int64 // Also the fixture-local transaction sequence.
	attempts                                     atomic.Int64
	stages                                       atomic.Int64
	errors                                       atomic.Int64
	maxStageMS                                   atomic.Int64
	classifications                              atomic.Int64
	details                                      atomic.Int64
	suppressed                                   atomic.Int64
	stagesTruncated                              atomic.Int64
	attemptsTruncated                            atomic.Int64
	diagnosticMu                                 sync.Mutex
	keyTraces, diagnosticBytes, diagnosticEvents int
	diagnosticClassBytes, diagnosticClassEvents  [3]int
	diagnosticTruncated                          atomic.Int64
	diagnosticOverheadNS                         atomic.Int64
	fixturePhase                                 atomic.Uint32
	sdkOwner                                     bool
	sdkOwnerEpoch                                uint64
	sdkBegins                                    int64
	sdkCommits                                   int64
	sdkErrors                                    int64
	sdkDropped                                   int64
	sdkBudgetDropped                             int64
	sdkActive                                    int64
	sdkIncomplete                                int64
	sdkLate                                      int64
	sdkOverheadNS                                int64
}

func (m *watchNativeTxMetrics) report(t *testing.T) {
	t.Logf("WATCH_NATIVE_TX_SUMMARY transactions=%d attempts=%d stages=%d errors=%d maxStageMS=%d classifications=%d details=%d suppressed=%d stagesTruncated=%d attemptsTruncated=%d", m.transactions.Load(), m.attempts.Load(), m.stages.Load(), m.errors.Load(), m.maxStageMS.Load(), m.classifications.Load(), m.details.Load(), m.suppressed.Load(), m.stagesTruncated.Load(), m.attemptsTruncated.Load())
	m.diagnosticMu.Lock()
	defer m.diagnosticMu.Unlock()
	t.Logf("WATCH_NATIVE_SDK_SUMMARY begins=%d commits=%d errors=%d dropped=%d budgetDropped=%d active=%d incomplete=%d late=%d startCaptureOverheadNS=%d coverage=SDK_Begin_Commit_including_GAPIC_retries unsupported=Rollback_wire_attempts_lock_owner_causal_writer", m.sdkBegins, m.sdkCommits, m.sdkErrors, m.sdkDropped, m.sdkBudgetDropped, m.sdkActive, m.sdkIncomplete, m.sdkLate, m.sdkOverheadNS)
	t.Logf("WATCH_NATIVE_DIAGNOSTIC_SUMMARY bytes=%d events=%d activeKeyTraces=%d truncated=%d overheadNS=%d", m.diagnosticBytes, m.diagnosticEvents, m.keyTraces, m.diagnosticTruncated.Load(), m.diagnosticOverheadNS.Load())
}

// Globally bounded diagnostic additions only; the final fixed-size summary is
// outside this budget. Go's fixed per-event log prefix is bounded by event count.
func (m *watchNativeTxMetrics) takeDiagnostic(class uint8, line string) bool {
	m.diagnosticMu.Lock()
	defer m.diagnosticMu.Unlock()
	// Reserve half for failures/gates and a quarter for trusted registration/
	// completion successes; fast unrelated writes cannot consume those slots.
	class = min(class, 2)
	byteLimit, eventLimit := [3]int{16384, 16384, 32768}[class], [3]int{32, 32, 64}[class]
	if m.diagnosticEvents >= watchNativeDiagnosticEventLimit || len(line) > watchNativeDiagnosticByteLimit-m.diagnosticBytes || m.diagnosticClassEvents[class] >= eventLimit || len(line) > byteLimit-m.diagnosticClassBytes[class] {
		m.diagnosticTruncated.Add(1)
		return false
	}
	m.diagnosticEvents++
	m.diagnosticBytes += len(line)
	m.diagnosticClassEvents[class]++
	m.diagnosticClassBytes[class] += len(line)
	return true
}

func watchNativeFixturePhase(id uint32) string {
	if id > 4 {
		return "other"
	}
	return [...]string{"setup", "startup", "correction", "replay", "recovery"}[id]
}

func (f *watchNativeFixture) diagnosticPhase(id uint32) {
	if db, ok := f.db.(watchNativeObservedDB); ok {
		db.metrics.fixturePhase.Store(id)
	}
}

func watchNativeGate(label string) string {
	switch label {
	case "real replay accepted by all owners":
		return "replay_acceptance"
	case "correction creates actionable backlog but no assignment":
		return "correction"
	case "exact same-process registration recovery within the existing fixture wait":
		return "registration_recovery"
	default:
		return "other"
	}
}

type watchNativeKeyTouch struct {
	Table, KeyHash string
	Access         uint8
}
type watchNativeKeyTrace struct {
	keys         [watchNativeKeyLimit]watchNativeKeyTouch
	used         int
	truncated    bool
	fixturePhase uint32
	sdk          watchNativeSDKTrace
}

func (trace *watchNativeTxTrace) footprintRecord(row record.Record, access uint8) {
	if row != nil {
		trace.footprint(row.Key(), access)
	}
}

func (trace *watchNativeTxTrace) footprint(key *record.Key, access uint8) {
	if trace.keyTrace == nil {
		return
	}
	started := time.Now()
	defer func() { trace.db.metrics.diagnosticOverheadNS.Add(time.Since(started).Nanoseconds()) }()
	if key == nil || key.Validate() != nil {
		return
	}
	// Hash the serialized key before retaining anything. No values, updates,
	// predicates, tokens, SQL, provider messages or raw key paths are retained.
	digest := sha256.Sum256([]byte(key.String()))
	table, hash := watchNativeTraceTable(key.Collection()), fmt.Sprintf("%x", digest)
	m := trace.db.metrics
	m.diagnosticMu.Lock()
	defer m.diagnosticMu.Unlock()
	k := trace.keyTrace
	for i := 0; i < k.used; i++ {
		if k.keys[i].Table == table && k.keys[i].KeyHash == hash {
			k.keys[i].Access |= access
			return
		}
	}
	if k.used == len(k.keys) {
		k.truncated = true
		m.diagnosticTruncated.Add(1)
		return
	}
	k.keys[k.used] = watchNativeKeyTouch{table, hash, access}
	k.used++
}

func (trace *watchNativeTxTrace) keyDiagnostic(ended time.Time) string {
	role := "other"
	if trace.registration != "none" {
		role = "registration"
	} else if trace.completion != "none" {
		role = "completion"
	}
	k := trace.keyTrace
	return fmt.Sprintf("WATCH_NATIVE_TX_KEYS tx=%d role=%s fixturePhase=%s registration=%s completion=%s startUnixNS=%d endUnixNS=%d truncated=%t accessBits=1:read_attempt/2:write_attempt keys=%v", trace.id, role, watchNativeFixturePhase(k.fixturePhase), trace.registration, trace.completion, trace.started.UnixNano(), ended.UnixNano(), k.truncated, k.keys[:k.used]) + trace.admissionDiagnostic()
}

func (trace *watchNativeTxTrace) finishKeys(err error, ended time.Time) {
	if trace.keyTrace == nil {
		if err != nil && trace.admissionRequest != nil {
			line := fmt.Sprintf("WATCH_NATIVE_ADMISSION_UNAVAILABLE tx=%d", trace.id) + trace.admissionDiagnostic()
			if trace.db.metrics.takeDiagnostic(2, line) {
				trace.db.t.Logf("%s", line)
			} else {
				trace.admissionRequest.admission.taint(admissionDropped)
			}
		}
		return
	}
	m := trace.db.metrics
	trace.finishSDK()
	defer func() { m.diagnosticMu.Lock(); trace.keyTrace = nil; m.keyTraces--; m.diagnosticMu.Unlock() }()
	// These are attempted reads/buffered writes in a transaction interval, not
	// committed effects or proved SDK conflicts. Query ranges/phantoms can overlap
	// without matching document hashes; truncation prevents absence conclusions.
	write := false
	for _, key := range trace.keyTrace.keys[:trace.keyTrace.used] {
		write = write || key.Access&2 != 0
	}
	if trace.keyTrace.fixturePhase != 0 && (write || trace.registration != "none" || trace.completion != "none") {
		line := trace.keyDiagnostic(ended)
		class := uint8(0)
		if trace.registration != "none" || trace.completion != "none" {
			class = 1
		}
		if err != nil {
			class = 2
		}
		if m.takeDiagnostic(class, line) {
			trace.db.t.Logf("%s", line)
		} else if trace.admissionRequest != nil {
			trace.admissionRequest.admission.taint(admissionDropped)
		}
	}
}

func (m *watchNativeTxMetrics) detail() bool {
	for {
		n := m.details.Load()
		if n >= watchNativeTraceDetailLimit {
			m.suppressed.Add(1)
			return false
		}
		if m.details.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

type watchNativeAttemptTiming struct {
	Attempt, SDKGapBeforeMS, CallbackMS int64
	Code                                codes.Code
}

type watchNativeTxTrace struct {
	publication                                                                                        *watchNativePublicationAttempt
	db                                                                                                 watchNativeObservedDB
	id                                                                                                 int64
	completion, registration                                                                           string
	mode                                                                                               string
	clock                                                                                              func() time.Time
	started, callbackStarted, callbackEnd                                                              time.Time
	attempt                                                                                            int
	phase                                                                                              string // Existing proof-boundary input; diagnostics never change it.
	stages                                                                                             []string
	stagesTruncated, attemptsTruncated                                                                 int
	timings                                                                                            [watchNativeTraceAttemptLimit]watchNativeAttemptTiming
	sdkBeforeFirstMS, sdkBetweenMS, sdkAfterLastMS                                                     int64
	keyTrace                                                                                           *watchNativeKeyTrace
	admission                                                                                          watchNativeAdmissionTxObservation
	admissionRequest                                                                                   *watchNativeCompletionAttempt
	registrationAttempt                                                                                *watchNativeRegistrationAttempt
	registrationStore, registrationAuth, registrationCanonical, registrationAbsent, registrationReader bool
	admissionEpoch                                                                                     uint64
	reconciliationInitial                                                                              bool
}

func newWatchNativeTxTrace(ctx context.Context, db watchNativeObservedDB, mode string) *watchNativeTxTrace {
	started := time.Now()
	trace := &watchNativeTxTrace{db: db, id: db.metrics.transactions.Add(1), mode: mode, clock: time.Now, started: started, callbackEnd: started, phase: "sdk_begin", completion: "none", registration: "none"}
	// Only trusted fixture contexts contribute hashes; no new transport input or
	// proof classifier is consulted, and no proof state is written here.
	if a, ok := ctx.Value(watchNativeCompletionContext{}).(*watchNativeCompletionAttempt); ok && a != nil {
		trace.completion = watchNativeTraceHash(a.correlation)
		trace.admissionRequest = a
	}
	if a, ok := ctx.Value(watchNativeRegistrationContext{}).(*watchNativeRegistrationAttempt); ok && a != nil {
		trace.registration = watchNativeTraceHash(a.correlation)
		trace.registrationAttempt = a
		trace.registrationStore = mode == "readwrite" && nativeRegistrationStack(nativeRegisterMethod)
	}
	trace.admission = watchNativeAdmissionTxObservation{RequestHash: watchNativeAdmissionHash(trace.completion), TxID: trace.id, Readonly: mode != "readwrite"}
	if trace.admission.Readonly {
		trace.admission.Flags |= admissionReadonlyUnknown
	}
	if trace.registrationAttempt != nil && trace.admissionRequest == nil {
		trace.admission.RequestHash = watchNativeAdmissionHash(trace.registration)
	}
	if trace.admissionRequest == nil && trace.registrationAttempt == nil {
		trace.admission.Flags |= admissionUnknown
	}
	db.metrics.diagnosticMu.Lock()
	trace.admission.OwnedAtStart = db.metrics.sdkOwner
	trace.admissionEpoch = db.metrics.sdkOwnerEpoch
	if !db.metrics.sdkOwner {
		trace.admission.Flags |= admissionOwnership
	}
	// Trusted selected proof capture shares the existing slots, independently of emission.
	selected := trace.admissionRequest != nil && trace.admissionRequest.reconciliation.baseline != nil || trace.registrationAttempt != nil && trace.registrationAttempt.outcome.narrow
	emissionAvailable := db.metrics.diagnosticBytes < watchNativeDiagnosticByteLimit && db.metrics.diagnosticEvents < watchNativeDiagnosticEventLimit
	if (selected || db.metrics.fixturePhase.Load() != 0) && db.metrics.keyTraces < watchNativeKeyTraceLimit && (selected || emissionAvailable) {
		trace.keyTrace = &watchNativeKeyTrace{fixturePhase: db.metrics.fixturePhase.Load()}
		db.metrics.keyTraces++
	} else if db.metrics.fixturePhase.Load() != 0 {
		db.metrics.diagnosticTruncated.Add(1)
	}
	db.metrics.diagnosticMu.Unlock()
	if request := trace.requestObservation(); request != nil {
		request.start(trace.admission.RequestHash, db.metrics)
	}
	return trace
}

func watchNativeTraceHash(value string) string {
	if len(value) != 64 {
		return "none"
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "none"
		}
	}
	return value
}

// This observer owns only the isolated exact-native-test process. It never
// restores the default global proxy: its first delegation is not reversible.
var watchNativeSDKInstalled atomic.Bool

type watchNativeSDKContext struct{}

func (trace *watchNativeTxTrace) sdkContext(ctx context.Context) context.Context {
	m := trace.db.metrics
	m.diagnosticMu.Lock()
	enabled := m.sdkOwner
	m.diagnosticMu.Unlock()
	if enabled {
		return context.WithValue(ctx, watchNativeSDKContext{}, trace)
	}
	return ctx
}

const watchNativeSDKLimit = 32

type watchNativeSDKRecord struct {
	Sequence, Begin, Callbacks uint32
	Operation                  uint8 // 1 BeginTransaction, 2 Commit; never arbitrary names.
	Code                       codes.Code
	Failed                     bool
	StartNS, EndNS             int64
}

type watchNativeSDKTrace struct {
	records  [watchNativeSDKLimit]watchNativeSDKRecord
	used     int
	begins   uint32
	callback uint32
	closed   bool
}

type watchNativeSDKProvider struct {
	noop.TracerProvider
	metrics *watchNativeTxMetrics
	clock   func() time.Time
}

type watchNativeSDKTracer struct {
	noop.Tracer
	provider *watchNativeSDKProvider
	allowed  bool
}

type watchNativeSDKSpan struct {
	noop.Span
	sc       oteltrace.SpanContext
	provider *watchNativeSDKProvider
	trace    *watchNativeTxTrace
	index    int
	ended    atomic.Bool
}

func installWatchNativeSDKObserver(t *testing.T, m *watchNativeTxMetrics, dir string) {
	t.Helper()
	run := flag.Lookup("test.run")
	// The existing script runs this exact test in its own process. An unknown
	// concrete provider is not ours to replace. Type identity alone cannot prove
	// a proxy is undelegated; the isolated process/exclusive initialization contract
	// is the ownership basis. Inspect type identity only;
	// no private fields, reflection writes, unsafe access or saved-proxy delegate.
	providerType := reflect.TypeOf(otel.GetTracerProvider())
	if run == nil || !watchNativeSDKAdmission(t.Name(), run.Value.String(), providerType) || !watchNativeSDKInstalled.CompareAndSwap(false, true) {
		t.Fatal("SDK observer requires its isolated exact native-test process and pinned proxy type")
	}
	m.sdkOwner = true
	m.sdkOwnerEpoch++
	p := &watchNativeSDKProvider{metrics: m, clock: time.Now}
	otel.SetTracerProvider(p)
	// Registered before fixture resources: LIFO cleanup runs this after their
	// existing joins. Late calls are harmless; no exporter or worker exists.
	t.Cleanup(func() {
		finishWatchNativeSDKObserver(t, m, dir, os.Getenv("DATATUG_WATCH_NATIVE_BACKEND_SHA"), os.Getenv("DATATUG_WATCH_NATIVE_SOURCE_SHA"))
	})
}

const watchNativeSDKSummaryName = "sdk-observation-summary.json"
const watchNativeSDKSummaryLimit = 4096

// Diagnostic observations only: neither this file nor its asserted build IDs
// are a native acceptance receipt. Null distinguishes unavailable from zero.
type watchNativeSDKSummary struct {
	Version            int                            `json:"version"`
	Stage              string                         `json:"stage"`
	ObservationState   string                         `json:"observationState"`
	ObserverInstalled  bool                           `json:"observerInstalled"`
	AssertedBackendSHA *string                        `json:"assertedBackendSHA"`
	AssertedCLISHA     *string                        `json:"assertedCLISHA"`
	Counters           *watchNativeSDKSummaryCounters `json:"counters"`
}

type watchNativeSDKSummaryCounters struct {
	Begins                 int64 `json:"begins"`
	Commits                int64 `json:"commits"`
	Errors                 int64 `json:"errors"`
	Dropped                int64 `json:"dropped"`
	BudgetDropped          int64 `json:"budgetDropped"`
	Active                 int64 `json:"active"`
	Incomplete             int64 `json:"incomplete"`
	Late                   int64 `json:"late"`
	StartCaptureOverheadNS int64 `json:"startCaptureOverheadNS"`
}

func watchNativeSDKAssertedSHA(value string) *string {
	if len(value) != 40 {
		return nil
	}
	decoded, err := hex.DecodeString(value)
	if err != nil {
		return nil
	}
	canonical := hex.EncodeToString(decoded)
	return &canonical
}

// Caller holds diagnosticMu; take one scalar snapshot after deactivation.
func (m *watchNativeTxMetrics) sdkSummaryLocked(installed bool, backendSHA, cliSHA string) watchNativeSDKSummary {
	summary := watchNativeSDKSummary{Version: 1, Stage: "observer_cleanup_after_joins", ObservationState: "unavailable", ObserverInstalled: installed, AssertedBackendSHA: watchNativeSDKAssertedSHA(backendSHA), AssertedCLISHA: watchNativeSDKAssertedSHA(cliSHA)}
	if !installed {
		return summary
	}
	summary.Counters = &watchNativeSDKSummaryCounters{m.sdkBegins, m.sdkCommits, m.sdkErrors, m.sdkDropped, m.sdkBudgetDropped, m.sdkActive, m.sdkIncomplete, m.sdkLate, m.sdkOverheadNS}
	summary.ObservationState = "observed"
	if m.sdkBegins == 0 || m.sdkCommits == 0 || m.sdkDropped != 0 || m.sdkBudgetDropped != 0 || m.sdkActive != 0 || m.sdkIncomplete != 0 || m.sdkLate != 0 {
		summary.ObservationState = "partial"
	}
	return summary
}

func finishWatchNativeSDKObserver(t interface{ Errorf(string, ...any) }, m *watchNativeTxMetrics, dir, backendSHA, cliSHA string) {
	m.diagnosticMu.Lock()
	m.sdkOwner = false
	m.sdkOwnerEpoch++
	begins, commits, active := m.sdkBegins, m.sdkCommits, m.sdkActive
	summary := m.sdkSummaryLocked(true, backendSHA, cliSHA)
	m.diagnosticMu.Unlock()
	if begins == 0 || commits == 0 || active != 0 {
		t.Errorf("SDK observer attachment/drain failed: begins=%d commits=%d active=%d", begins, commits, active)
	}
	// Persistence cannot abort cleanup or hide an earlier attachment/acceptance
	// failure. Never report filesystem paths or arbitrary underlying errors.
	if writeWatchNativeSDKSummary(dir, summary) != nil {
		t.Errorf("SDK observation summary persistence failed")
	}
}

var errWatchNativeSDKSummary = errors.New("SDK observation summary persistence failed")

func writeWatchNativeSDKSummary(dir string, summary watchNativeSDKSummary) error {
	// Validate all string-bearing fields before encoding. The closed struct and
	// int64 counters make retained payload size independent of runtime traffic.
	validSHA := func(value *string) bool {
		return value == nil || (watchNativeSDKAssertedSHA(*value) != nil && len(*value) == 40)
	}
	if summary.Version != 1 || summary.Stage != "observer_cleanup_after_joins" || (summary.ObservationState != "unavailable" && summary.ObservationState != "partial" && summary.ObservationState != "observed") || !validSHA(summary.AssertedBackendSHA) || !validSHA(summary.AssertedCLISHA) || summary.ObserverInstalled != (summary.Counters != nil) || (summary.ObservationState == "unavailable") != !summary.ObserverInstalled {
		return errWatchNativeSDKSummary
	}
	encoded, err := json.Marshal(summary)
	if err != nil || len(encoded)+1 > watchNativeSDKSummaryLimit {
		return errWatchNativeSDKSummary
	}
	encoded = append(encoded, '\n')
	file, err := os.CreateTemp(dir, ".sdk-observation-summary-*")
	if err != nil {
		return errWatchNativeSDKSummary
	}
	defer func() { _ = file.Close(); _ = os.Remove(file.Name()) }()
	if file.Chmod(0600) != nil {
		return errWatchNativeSDKSummary
	}
	if _, err = file.Write(encoded); err != nil {
		return errWatchNativeSDKSummary
	}
	if file.Close() != nil {
		return errWatchNativeSDKSummary
	}
	if os.Rename(file.Name(), filepath.Join(dir, watchNativeSDKSummaryName)) != nil {
		return errWatchNativeSDKSummary
	}
	return nil
}

func watchNativeSDKAdmission(testName, run string, providerType reflect.Type) bool {
	return testName == "TestWatchCloudNativeJourney" && run == "^TestWatchCloudNativeJourney$" && providerType != nil && providerType.Kind() == reflect.Pointer && providerType.Elem().PkgPath() == "go.opentelemetry.io/otel/internal/global" && providerType.Elem().Name() == "tracerProvider"
}

func (p *watchNativeSDKProvider) Tracer(scope string, _ ...oteltrace.TracerOption) oteltrace.Tracer {
	return watchNativeSDKTracer{provider: p, allowed: scope == "cloud.google.com/go"}
}

// Always mask a parent capture span, including a zero-context/non-recording
// parent. noop.Start may return that parent instance; ContextWithSpanContext
// explicitly constructs a fresh non-recording public span instead.
func watchNativeSDKNoop(ctx context.Context) (context.Context, oteltrace.Span) {
	ctx = oteltrace.ContextWithSpanContext(ctx, oteltrace.SpanContextFromContext(ctx))
	return ctx, oteltrace.SpanFromContext(ctx)
}

func (tr watchNativeSDKTracer) Start(ctx context.Context, name string, _ ...oteltrace.SpanStartOption) (context.Context, oteltrace.Span) {
	operation := uint8(0)
	if tr.allowed {
		switch name {
		case "cloud.google.com/go/firestore.Client.BeginTransaction":
			operation = 1
		case "cloud.google.com/go/firestore.Client.Commit":
			operation = 2
		}
	}
	tx, _ := ctx.Value(watchNativeSDKContext{}).(*watchNativeTxTrace)
	p := tr.provider
	if operation == 0 || tx == nil || tx.db.metrics != p.metrics {
		return watchNativeSDKNoop(ctx)
	}
	started := p.clock()
	overheadStarted := time.Now()
	m := p.metrics
	m.diagnosticMu.Lock()
	defer m.diagnosticMu.Unlock()
	defer func() { m.sdkOverheadNS += time.Since(overheadStarted).Nanoseconds() }()
	if !m.sdkOwner || tx.keyTrace == nil || tx.keyTrace.sdk.closed {
		m.sdkDropped++
		tx.admissionTaintLocked(admissionDropped)
		return watchNativeSDKNoop(ctx)
	}
	state := &tx.keyTrace.sdk
	if operation == 1 {
		state.begins++
	}
	if state.used == len(state.records) {
		tx.admissionTaintLocked(admissionOverflow)
		m.sdkDropped++
		tx.admissionTaintLocked(admissionDropped)
		return watchNativeSDKNoop(ctx)
	}
	tx.admissionSDKStartLocked(ctx, operation)
	index := state.used
	state.used++
	state.records[index] = watchNativeSDKRecord{Sequence: uint32(index + 1), Begin: state.begins, Callbacks: state.callback, Operation: operation, StartNS: started.UnixNano()}
	if operation == 1 {
		m.sdkBegins++
	} else {
		m.sdkCommits++
	}
	m.sdkActive++
	span := &watchNativeSDKSpan{sc: oteltrace.SpanContextFromContext(ctx), provider: p, trace: tx, index: index}
	return oteltrace.ContextWithSpan(ctx, span), span
}

func (s *watchNativeSDKSpan) SpanContext() oteltrace.SpanContext { return s.sc }

func (s *watchNativeSDKSpan) IsRecording() bool {
	m := s.provider.metrics
	m.diagnosticMu.Lock()
	defer m.diagnosticMu.Unlock()
	return !s.ended.Load() && m.sdkOwner && s.trace.keyTrace != nil && !s.trace.keyTrace.sdk.closed
}

func (s *watchNativeSDKSpan) RecordError(err error, _ ...oteltrace.EventOption) {
	if err == nil {
		return
	}
	if s.ended.Load() {
		m := s.provider.metrics
		m.diagnosticMu.Lock()
		s.trace.admissionTaintLocked(admissionLate)
		m.diagnosticMu.Unlock()
		return
	}
	// Extract only a typed status code. Never format, retain or forward an error,
	// description, event, options, attributes, metadata or provider message.
	code := codes.Unknown
	var grpcError interface{ GRPCStatus() *status.Status }
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		code = codes.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		code = codes.Canceled
	case errors.As(err, &grpcError):
		if v := grpcError.GRPCStatus(); v != nil {
			code = v.Code()
		}
	}
	m := s.provider.metrics
	m.diagnosticMu.Lock()
	defer m.diagnosticMu.Unlock()
	if s.ended.Load() || !m.sdkOwner || s.trace.keyTrace == nil || s.trace.keyTrace.sdk.closed {
		s.trace.admissionTaintLocked(admissionLate)
		return
	}
	record := &s.trace.keyTrace.sdk.records[s.index]
	if code > codes.Unauthenticated {
		code = codes.Unknown
	}
	if code == codes.Unknown || (record.Failed && record.Code != code) {
		s.trace.admissionTaintLocked(admissionUnknown)
	}
	record.Code, record.Failed = code, true
}

func (s *watchNativeSDKSpan) End(_ ...oteltrace.SpanEndOption) {
	ended := s.provider.clock() // Endpoint precedes locks, formatting and logging.
	if !s.ended.CompareAndSwap(false, true) {
		return
	}
	m := s.provider.metrics
	m.diagnosticMu.Lock()
	defer m.diagnosticMu.Unlock()
	m.sdkActive--
	if !m.sdkOwner || s.trace.keyTrace == nil || s.trace.keyTrace.sdk.closed {
		m.sdkLate++
		s.trace.admissionTaintLocked(admissionLate)
		return
	}
	record := &s.trace.keyTrace.sdk.records[s.index]
	record.EndNS = ended.UnixNano()
	s.trace.admissionSDKEndLocked(record.Operation, record.Code, record.Failed)
	if record.Failed {
		m.sdkErrors++
	}
}

func (trace *watchNativeTxTrace) finishSDK() {
	m := trace.db.metrics
	m.diagnosticMu.Lock()
	state := &trace.keyTrace.sdk
	state.closed = true
	records, used := state.records, state.used // Fixed-size scalar snapshot only.
	for _, record := range records[:used] {
		if record.EndNS == 0 {
			m.sdkIncomplete++
		}
	}
	m.diagnosticMu.Unlock()
	if used == 0 {
		return
	}
	class := uint8(0)
	if trace.registration != "none" || trace.completion != "none" {
		class = 1
	}
	for _, record := range records[:used] {
		if record.Failed {
			class = 2
		}
	}
	line := fmt.Sprintf("WATCH_NATIVE_SDK tx=%d fixturePhase=%s fields=sequence/begin_ordinal/callbacks_before_span/operation_1Begin_2Commit/grpc/failed/startUnixNS/endUnixNS records=%v", trace.id, watchNativeFixturePhase(trace.keyTrace.fixturePhase), records[:used])
	if m.takeDiagnostic(class, line) {
		trace.db.t.Logf("%s", line)
	} else {
		m.diagnosticMu.Lock()
		m.sdkBudgetDropped += int64(used)
		m.diagnosticMu.Unlock()
		if trace.admissionRequest != nil {
			trace.admissionRequest.admission.taint(admissionDropped)
		}
	}
}

func (trace *watchNativeTxTrace) beginAttempt() {
	now := trace.clock()
	gap := now.Sub(trace.callbackEnd).Milliseconds()
	if trace.attempt == 0 {
		trace.sdkBeforeFirstMS = gap
	} else {
		trace.sdkBetweenMS += gap
	}
	trace.attempt++
	trace.db.metrics.diagnosticMu.Lock()
	if a := trace.admissionRequest; a != nil && trace.mode == "readwrite" {
		a.reconciliation.callbackAuthorizer = false
		a.reconciliation.callbackRunner = false
		a.reconciliation.authorizer.Store(false)
		a.reconciliation.runnerAdmission.Store(false)
		a.reconciliation.freshTx.Store(0)
		a.reconciliation.freshCallback.Store(0)
	}
	if trace.registrationAttempt != nil {
		trace.registrationAuth = false
		trace.registrationCanonical = false
		trace.registrationAbsent = false
		trace.registrationReader = false
	}
	trace.admissionCallbackStartLocked()
	if trace.db.metrics.sdkOwner && trace.keyTrace != nil {
		trace.keyTrace.sdk.callback = uint32(trace.attempt)
	}
	trace.db.metrics.diagnosticMu.Unlock()
	trace.db.metrics.attempts.Add(1)
	trace.callbackStarted = now
	if trace.attempt <= len(trace.timings) {
		trace.timings[trace.attempt-1] = watchNativeAttemptTiming{Attempt: int64(trace.attempt), SDKGapBeforeMS: gap}
	} else {
		trace.attemptsTruncated++
		trace.db.metrics.attemptsTruncated.Add(1)
	}
	trace.phase = "callback"
}

func (trace *watchNativeTxTrace) endAttempt(err error) {
	ended := trace.clock() // Endpoint precedes observer locks and classification.
	trace.db.metrics.diagnosticMu.Lock()
	trace.admissionCallbackEndLocked(err)
	if a := trace.admissionRequest; a != nil && trace.mode == "readwrite" {
		// Replace callback evidence; an earlier aborted callback cannot donate it.
		a.reconciliation.authorizer.Store(err == nil && a.reconciliation.callbackAuthorizer)
		a.reconciliation.runnerAdmission.Store(err == nil && a.reconciliation.callbackRunner)
	}
	trace.db.metrics.diagnosticMu.Unlock()
	trace.callbackEnd = ended
	if trace.attempt <= len(trace.timings) {
		v := &trace.timings[trace.attempt-1]
		v.CallbackMS = trace.callbackEnd.Sub(trace.callbackStarted).Milliseconds()
		v.Code = status.Code(err)
	}
	trace.phase = "sdk_commit_or_retry"
	if err != nil {
		trace.phase = "sdk_after_callback_error"
	}
}

// The nearest semantic admission role wins by fixed precedence, independently
// of unknown frame names: recipient > runner admission > source > runner auth.
func watchNativeTraceCallerNames(names []string) string {
	rank := 0
	for _, name := range names[:min(len(names), watchNativeTraceFrameLimit)] {
		switch name {
		case "github.com/datatug/backend/facade4datatug.(*CloudWatchService).runnerInTx":
			rank = max(rank, 1)
		case "github.com/datatug/backend/facade4datatug.(*CloudWatchService).admitWatchDefinition", "github.com/datatug/backend/facade4datatug.(*CloudWatchService).bundleInTx":
			rank = max(rank, 2)
		case "github.com/datatug/backend/facade4datatug.(*CloudWatchService).admittedRunner":
			rank = max(rank, 3)
		case "github.com/datatug/backend/facade4datatug.(*CloudWatchService).admitWatchRecipient":
			rank = 4
		}
	}
	return [...]string{"unknown", "runner_authorize", "source_admission", "runner_admission", "recipient_admission"}[rank]
}

func (trace *watchNativeTxTrace) caller() string {
	trace.db.metrics.classifications.Add(1)
	var pcs [watchNativeTraceFrameLimit]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	var names [watchNativeTraceFrameLimit]string
	count := 0
	for count < len(names) {
		frame, more := frames.Next()
		names[count] = frame.Function
		count++
		if !more {
			break
		}
	}
	return watchNativeTraceCallerNames(names[:count])
}

func watchNativeTraceOperation(operation string) string {
	switch operation {
	case "get", "get_multi", "exists", "query", "query_next":
		return operation
	default:
		return "unknown"
	}
}

func (trace *watchNativeTxTrace) step(operation, table string, fn func() error, keys ...*record.Key) error {
	started := trace.clock()
	err := fn()
	ended := trace.clock() // Endpoint precedes classification, stack walking and hashing.
	if err != nil {
		var key *record.Key
		if len(keys) == 1 {
			key = keys[0]
		}
		trace.admissionFailure(operation, key, err)
	}
	elapsed := ended.Sub(started).Milliseconds()
	trace.db.metrics.stages.Add(1)
	for old := trace.db.metrics.maxStageMS.Load(); elapsed > old; old = trace.db.metrics.maxStageMS.Load() {
		if trace.db.metrics.maxStageMS.CompareAndSwap(old, elapsed) {
			break
		}
	}
	operation, table = watchNativeTraceOperation(operation), watchNativeTraceTable(table)
	caller := "unknown"
	unexpected := err != nil && !errors.Is(err, dal.ErrNoMoreRecords) && !record.IsNotFound(err)
	if unexpected || elapsed >= 1000 {
		// Fast successful reads never walk caller frames, including when their
		// transaction later retries. Suppressed details need no stack either.
		if trace.db.metrics.detail() {
			caller = trace.caller()
			trace.db.t.Logf("WATCH_NATIVE_TX_STAGE tx=%d completion=%s registration=%s mode=%s attempt=%d operation=%s table=%s durationMS=%d grpc=%s caller=%s", trace.id, trace.completion, trace.registration, trace.mode, trace.attempt, operation, table, elapsed, status.Code(err), caller)
		}
	}
	stage := fmt.Sprintf("%d:%s:%s:%dms:%s:%s", trace.attempt, operation, table, elapsed, status.Code(err), caller)
	if len(trace.stages) == watchNativeTraceStageLimit {
		copy(trace.stages, trace.stages[1:])
		trace.stages = trace.stages[:watchNativeTraceStageLimit-1]
		trace.stagesTruncated++
		trace.db.metrics.stagesTruncated.Add(1)
	}
	trace.stages = append(trace.stages, stage)
	return err
}

func (trace *watchNativeTxTrace) finish(err error) {
	if err != nil {
		trace.db.metrics.errors.Add(1)
	}
	now := trace.clock()
	trace.freezeAdmission(err)
	// Freeze the SDK-return endpoint before either diagnostic can block logging.
	defer trace.finishKeys(err, now)
	elapsed := now.Sub(trace.started).Milliseconds()
	trace.sdkAfterLastMS = now.Sub(trace.callbackEnd).Milliseconds()
	if trace.attempt == 0 {
		trace.sdkBeforeFirstMS, trace.sdkAfterLastMS = elapsed, 0
	}
	if err != nil || elapsed >= 1000 {
		if trace.db.metrics.detail() {
			// Gaps include SDK begin/commit/rollback/retry/backoff overhead; they
			// are deliberately not described as isolated commit latency.
			trace.db.t.Logf("WATCH_NATIVE_TX_TIMING tx=%d completion=%s registration=%s mode=%s phase=%s durationMS=%d attempts=%d grpc=%s sdkBeforeFirstMS=%d sdkBetweenMS=%d sdkAfterLastMS=%d attemptFields=attempt/gapBeforeMS/callbackMS/grpc callbackTimings=%v attemptsTruncated=%d stagesTruncated=%d stages=%v", trace.id, trace.completion, trace.registration, trace.mode, trace.phase, elapsed, trace.attempt, status.Code(err), trace.sdkBeforeFirstMS, trace.sdkBetweenMS, trace.sdkAfterLastMS, trace.timings[:min(trace.attempt, len(trace.timings))], trace.attemptsTruncated, trace.stagesTruncated, trace.stages)
		}
	}
}

// Only literals describing known tables may be logged. An unexpected or
// dynamic collection name is reduced to other rather than exposing its text.
func watchNativeTraceTable(table string) string {
	switch table {
	case "dt_watch_definitions", "dt_watch_observations", "dt_watch_runs", "dt_watch_runners", "dt_watch_subscriptions", "dt_watch_inbox", "dt_watch_outbox", "dt_watch_audit", "dt_watch_operations", "dt_watch_events", "dt_watch_quotas", "watchCoordinators", "watchAccountNamespaces", "watchRunnerEnrollments", "watchChanges", "watchScopes", "watchControl", "users", "spaces", "projects", "detectiveProjects", "detectiveChecks", "detectiveQueries", "queries", "projectMeanings", "environments", "shippingSources", "shippingGenerations", "shippingApplicationBlobs", "shippingRevisions", "none", "multiple":
		return table
	default:
		return "other"
	}
}

type watchNativeTraceRead struct {
	dal.ReadTransaction
	trace *watchNativeTxTrace
}

func (tx watchNativeTraceRead) Get(ctx context.Context, row record.Record) error {
	tx.trace.footprintRecord(row, 1)
	tx.trace.publication.readKey(row.Key())
	return tx.trace.registrationGet(ctx, row, func() error {
		return tx.trace.reconciliationRead(ctx, row.Key(), func() error {
			return tx.trace.step("get", row.Key().Collection(), func() error { return tx.ReadTransaction.Get(ctx, row) }, row.Key())
		})
	})
}

func (tx watchNativeTraceRead) GetMulti(ctx context.Context, rows []record.Record) error {
	for _, row := range rows {
		tx.trace.footprintRecord(row, 1)
	}
	if tx.trace.publication != nil {
		tx.trace.publication.invalid = true
	}
	return tx.trace.step("get_multi", "multiple", func() error { return tx.ReadTransaction.GetMulti(ctx, rows) })
}

func (tx watchNativeTraceRead) Exists(ctx context.Context, key *record.Key) (exists bool, err error) {
	tx.trace.footprint(key, 1)
	if tx.trace.publication != nil {
		tx.trace.publication.invalid = true
	}
	err = tx.trace.step("exists", key.Collection(), func() error {
		var callErr error
		exists, callErr = tx.ReadTransaction.Exists(ctx, key)
		return callErr
	}, key)
	return
}

func (tx watchNativeTraceRead) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (reader dal.RecordsReader, err error) {
	if tx.trace.publication != nil {
		tx.trace.publication.invalid = true
	}
	table := "other"
	if q, ok := query.(dal.StructuredQuery); ok {
		table = q.From().Base().Name()
	}
	quota := tx.trace.registrationQuery(query)
	err = tx.trace.step("query", table, func() error {
		var callErr error
		reader, callErr = tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, query)
		return callErr
	})
	if err == nil {
		reader = watchNativeTraceReader{RecordsReader: reader, trace: tx.trace, table: table, quota: quota}
	}
	return
}

type watchNativeTraceReader struct {
	dal.RecordsReader
	trace *watchNativeTxTrace
	table string
	quota *watchNativeQuotaReader
}

func (reader watchNativeTraceReader) Next() (row record.Record, err error) {
	err = reader.trace.step("query_next", reader.table, func() error {
		var callErr error
		read := func() error { row, callErr = reader.RecordsReader.Next(); return callErr }
		if reader.quota != nil {
			return reader.quota.next(read)
		}
		return read()
	})
	if reader.quota != nil {
		reader.quota.terminal(err)
	}
	if row != nil {
		reader.trace.footprintRecord(row, 1)
	}
	return
}

type watchNativeTraceWrite struct {
	dal.ReadwriteTransaction
	read watchNativeTraceRead
}

func (tx watchNativeTraceWrite) Get(ctx context.Context, row record.Record) error {
	return tx.read.Get(ctx, row)
}
func (tx watchNativeTraceWrite) GetMulti(ctx context.Context, rows []record.Record) error {
	return tx.read.GetMulti(ctx, rows)
}
func (tx watchNativeTraceWrite) Exists(ctx context.Context, key *record.Key) (bool, error) {
	return tx.read.Exists(ctx, key)
}
func (tx watchNativeTraceWrite) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	return tx.read.ExecuteQueryToRecordsReader(ctx, query)
}

func (tx watchNativeTraceWrite) Set(ctx context.Context, row record.Record) error {
	tx.read.trace.footprintRecord(row, 2)
	return tx.ReadwriteTransaction.Set(ctx, row)
}
func (tx watchNativeTraceWrite) Insert(ctx context.Context, row record.Record, opts ...dal.InsertOption) error {
	tx.read.trace.footprintRecord(row, 2)
	return tx.ReadwriteTransaction.Insert(ctx, row, opts...)
}
func (tx watchNativeTraceWrite) Delete(ctx context.Context, key *record.Key) error {
	tx.read.trace.footprint(key, 2)
	return tx.ReadwriteTransaction.Delete(ctx, key)
}
func (tx watchNativeTraceWrite) Update(ctx context.Context, key *record.Key, updates []update.Update, conditions ...dal.Precondition) error {
	tx.read.trace.footprint(key, 2)
	return tx.ReadwriteTransaction.Update(ctx, key, updates, conditions...)
}
func (tx watchNativeTraceWrite) UpdateRecord(ctx context.Context, row record.Record, updates []update.Update, conditions ...dal.Precondition) error {
	tx.read.trace.footprintRecord(row, 2)
	return tx.ReadwriteTransaction.UpdateRecord(ctx, row, updates, conditions...)
}
func (tx watchNativeTraceWrite) SetMulti(ctx context.Context, rows []record.Record) error {
	for _, row := range rows {
		tx.read.trace.footprintRecord(row, 2)
	}
	return tx.ReadwriteTransaction.SetMulti(ctx, rows)
}
func (tx watchNativeTraceWrite) InsertMulti(ctx context.Context, rows []record.Record, opts ...dal.InsertOption) error {
	for _, row := range rows {
		tx.read.trace.footprintRecord(row, 2)
	}
	return tx.ReadwriteTransaction.InsertMulti(ctx, rows, opts...)
}
func (tx watchNativeTraceWrite) DeleteMulti(ctx context.Context, keys []*record.Key) error {
	for _, key := range keys {
		tx.read.trace.footprint(key, 2)
	}
	return tx.ReadwriteTransaction.DeleteMulti(ctx, keys)
}
func (tx watchNativeTraceWrite) UpdateMulti(ctx context.Context, keys []*record.Key, updates []update.Update, conditions ...dal.Precondition) error {
	for _, key := range keys {
		tx.read.trace.footprint(key, 2)
	}
	return tx.ReadwriteTransaction.UpdateMulti(ctx, keys, updates, conditions...)
}

func TestWatchNativeTraceTableDoesNotLogDynamicNames(t *testing.T) {
	for _, name := range []string{"dt_watch_inbox", "watchCoordinators", "watchChanges", "watchScopes", "watchControl", "users", "other", "dt_watch_private-value", "projects/sensitive-id", "recipient@example.test"} {
		got := watchNativeTraceTable(name)
		if name == "dt_watch_inbox" || name == "watchCoordinators" || name == "watchChanges" || name == "watchScopes" || name == "watchControl" || name == "users" {
			if got != name {
				t.Fatal("known table was not classified")
			}
		} else if got != "other" {
			t.Fatal("dynamic collection text entered diagnostic output")
		}
	}
}

func (reader watchNativeTraceReader) Close() error {
	if reader.quota != nil {
		reader.trace.db.metrics.diagnosticMu.Lock()
		reader.quota.done = true
		reader.trace.db.metrics.diagnosticMu.Unlock()
	}
	return reader.RecordsReader.Close()
}
