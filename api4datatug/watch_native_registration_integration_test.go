//go:build integration

package api4datatug

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/datatug/datatug-cli/pkg/watch"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Registration is a heartbeat/upsert, not an exactly-once audit. A RegisterRunner
// deadline may therefore claim recovery proof only when the request is bound to a
// trusted fixture enrollment and the same registration retry was accepted by the
// same actual OS process, which then claimed and completed real work.
const watchNativeRegistrationBound = 50 * time.Second

type watchNativeRunnerIdentity struct {
	Runner, Owner string
	Scope         watch.Scope
	Capabilities  []string
}

type watchNativeRegistrationContext struct{}

type watchNativeRegistrationAttempt struct {
	runner, owner, requestHash, correlation string
	scope                                   watch.Scope
	capabilities                            []string
	started                                 time.Time
	deadline                                atomic.Int32 // 1=RegisterRunner SDK commit/retry; 2=unclassified
	deadlineEvents                          atomic.Int32
	commitBoundary                          atomic.Bool
	status                                  int
	accepted, forwarded                     bool
	responseEnded                           time.Time
	// Diagnostic-only fixture coordinates. They stay in memory, never replace
	// proof evidence and are never serialized as raw runner/request identity.
	ordinal, runnerOrdinal int
}

type watchNativeRegistrations struct {
	mu          sync.Mutex
	attempts    []*watchNativeRegistrationAttempt
	observation watchNativeRegistrationObservationState
}

type watchNativeRegistrationEvent struct {
	Correlation, Runner, Owner, RequestHash string
	Started, ResponseEnded                  time.Time
	Status                                  int
	Accepted, Forwarded                     bool
	Deadlines                               int
	// Diagnostic fixture ordinals only; proof selection ignores them.
	Ordinal, RunnerOrdinal int
}

// Diagnostic-only observation bounds. None of them gates a request, a proof or
// an acceptance decision; saturation drops projected evidence, never traffic.
const (
	watchNativeObservationRequestLimit  = 256
	watchNativeObservationFailedLimit   = 32
	watchNativeObservationRunnerSlots   = 32
	watchNativeObservationResponseLimit = 256 << 10
	watchNativeObservationArtifactLimit = 96 << 10
)

type watchNativeObservationKind string

const (
	watchNativeObservationRegister watchNativeObservationKind = "register"
	watchNativeObservationClaim    watchNativeObservationKind = "claim"
)

// Fixed classification of the existing native SDK deadline seam.
type watchNativeDeadlineClass string

const (
	watchNativeDeadlineNone           watchNativeDeadlineClass = "none"
	watchNativeDeadlineRegisterCommit watchNativeDeadlineClass = "register_commit_retry"
	watchNativeDeadlineUnclassified   watchNativeDeadlineClass = "unclassified"
)

// Literal claim shape, projected immediately from the pinned client's existing
// `claim` response field. The four values are the fixed observation vocabulary:
// a JSON object is "object", literal JSON null is "null", an absent key is
// "missing", and a non-object value, malformed body, error status, oversized or
// short response is "unknown". Presence of an object is never acceptance proof
// and never acquires claim authority.
type watchNativeClaimShape string

const (
	watchNativeClaimMissing watchNativeClaimShape = "missing"
	watchNativeClaimNull    watchNativeClaimShape = "null"
	watchNativeClaimObject  watchNativeClaimShape = "object"
	watchNativeClaimUnknown watchNativeClaimShape = "unknown"
)

// Finite reason the existing registration selection could not complete.
type watchNativeRegistrationStage string

const (
	watchNativeStageReady              watchNativeRegistrationStage = "ready"
	watchNativeStageNoSuccess          watchNativeRegistrationStage = "no_accepted_same_match_registration"
	watchNativeStageNoProcess          watchNativeRegistrationStage = "no_unique_process"
	watchNativeStageNoCompletion       watchNativeRegistrationStage = "no_completed_post_success_claim"
	watchNativeStageDurableUnavailable watchNativeRegistrationStage = "durable_evidence_unavailable"
)

// A bounded, redacted projection of one observed native request. Only fixed
// enums, scalars and the static fixture owner may leave the fixture state.
type watchNativeObservation struct {
	Ordinal       int                        `json:"ordinal"`
	RunnerOrdinal int                        `json:"runnerOrdinal,omitempty"`
	Owner         string                     `json:"owner"`
	Kind          watchNativeObservationKind `json:"kind"`
	StartMS       int64                      `json:"startMS"`
	EndMS         int64                      `json:"endMS"`
	DurationMS    int64                      `json:"durationMS"`
	Status        int                        `json:"status"`
	Accepted      bool                       `json:"accepted"`
	Forwarded     bool                       `json:"forwarded"`
	Deadlines     int                        `json:"deadlines"`
	DeadlineClass watchNativeDeadlineClass   `json:"deadlineClass"`
	Claim         watchNativeClaimShape      `json:"claim,omitempty"`
	// Diagnostic prefix full. Independent of ShortWrite, which records that the
	// real transport accepted fewer bytes than the handler produced.
	Truncated  bool `json:"truncated,omitempty"`
	ShortWrite bool `json:"shortWrite,omitempty"`
}

// A bounded, redacted projection of one rejected registration proof. The
// existing checker remains the sole verdict authority; this tuple is
// observational and never sets acceptance. Failed and successful attempts keep
// distinct subjects, and every derived count/timing is gated by an explicit
// availability flag so an unknown value is never printed as a known zero.
type watchNativeFailedProof struct {
	ObservationOnly bool                         `json:"observationOnly"`
	FailedOrdinal   int                          `json:"failedOrdinal"`
	RunnerOrdinal   int                          `json:"runnerOrdinal,omitempty"`
	Owner           string                       `json:"owner"`
	Stage           watchNativeRegistrationStage `json:"stage"`
	Predicate       string                       `json:"predicate"`
	FirstPredicate  string                       `json:"firstPredicate,omitempty"`
	Rejections      int                          `json:"rejections"`
	// The rejected attempt is always its own subject.
	FailedStatus    int  `json:"failedStatus"`
	FailedAccepted  bool `json:"failedAccepted"`
	FailedForwarded bool `json:"failedForwarded"`
	Deadlines       int  `json:"deadlines"`
	// Attempts and the success/register interval exist only relative to a
	// matching successful retry.
	Attempts          int   `json:"attempts"`
	AttemptsAvailable bool  `json:"attemptsAvailable"`
	FailedStartMS     int64 `json:"failedStartMS"`
	FailedEndMS       int64 `json:"failedEndMS"`
	SuccessAvailable  bool  `json:"successAvailable"`
	SuccessOrdinal    int   `json:"successOrdinal,omitempty"`
	SuccessStartMS    int64 `json:"successStartMS"`
	SuccessEndMS      int64 `json:"successEndMS"`
	// The successful retry is a separate subject from the failed attempt.
	SuccessAccepted  bool `json:"successAccepted"`
	SuccessForwarded bool `json:"successForwarded"`
	ProcessBound     bool `json:"processBound"`
	LifetimeKnown    bool `json:"lifetimeKnown"`
	LifetimeUnique   bool `json:"lifetimeUnique"`
	// Claim and recovery timings exist only after a unique process with a real
	// matching success selected one post-success claim/completion pair.
	ClaimAvailable      bool  `json:"claimAvailable"`
	CompletionAvailable bool  `json:"completionAvailable"`
	ClaimMS             int64 `json:"claimMS"`
	CompletionMS        int64 `json:"completionMS"`
	RegisterEndMS       int64 `json:"registerEndMS"`
	RecoveryMS          int64 `json:"recoveryMS"`
	BoundMS             int64 `json:"boundMS"`
	RunAvailable        bool  `json:"runAvailable"`
	RunMatch            bool  `json:"runMatch"`
	RunnerAvailable     bool  `json:"runnerAvailable"`
	RunnerMatch         bool  `json:"runnerMatch"`
	ScopeAvailable      bool  `json:"scopeAvailable"`
	ScopeMatch          bool  `json:"scopeMatch"`
	CapabilityAvailable bool  `json:"capabilityAvailable"`
	CapabilityMatch     bool  `json:"capabilityMatch"`
	Truncated           bool  `json:"truncated,omitempty"`
}

type watchNativeObservationToken struct {
	ordinal, runnerOrdinal int
	owner                  string
	kind                   watchNativeObservationKind
	started                time.Time
}

type watchNativeRegistrationObservationState struct {
	origin             time.Time
	nextOrdinal        int
	runnerOrdinals     map[string]int
	nextRunnerOrdinal  int
	runnerUnavailable  int
	requests           []watchNativeObservation
	droppedRequests    int
	truncatedRequests  int
	shortWriteRequests int
	failedProofs       []watchNativeFailedProof
	failedDropped      int
	lastFailed         *watchNativeFailedProof
}

type watchNativeRegistrationObservationSection struct {
	SchemaVersion          int                      `json:"schemaVersion"`
	ObservationOnly        bool                     `json:"observationOnly"`
	JourneyFailed          bool                     `json:"journeyFailed"`
	Requests               []watchNativeObservation `json:"requests"`
	RequestCount           int                      `json:"requestCount"`
	DroppedRequests        int                      `json:"droppedRequests"`
	TruncatedRequests      int                      `json:"truncatedRequests"`
	ShortWriteRequests     int                      `json:"shortWriteRequests"`
	RunnerSlotsUsed        int                      `json:"runnerSlotsUsed"`
	RunnerSlotsUnavailable int                      `json:"runnerSlotsUnavailable"`
	FailedProofs           []watchNativeFailedProof `json:"failedProofs"`
	FailedCount            int                      `json:"failedCount"`
	FailedDropped          int                      `json:"failedDropped"`
	// Artifact drops are counted separately from live capture drops so the
	// session counters keep describing the session, not the artifact budget.
	ArtifactDroppedRequests     int                     `json:"artifactDroppedRequests"`
	ArtifactDroppedFailedProofs int                     `json:"artifactDroppedFailedProofs"`
	LatestFailedProof           *watchNativeFailedProof `json:"latestFailedProof,omitempty"`
	Truncated                   bool                    `json:"truncated"`
	Reason                      string                  `json:"reason,omitempty"`
}

// begin assigns the monotonic per-fixture ordinal before the actual request is
// dispatched. Runner identity is reused only in memory to distinguish two
// trusted runners of the same static owner; it is bounded and never serialized.
// The observation origin is fixed by the first admitted request and never moves
// backwards: a concurrent request whose timestamp was captured before lock
// admission is clamped to that origin, so already-projected elapsed values stay
// coherent and unchanged.
func (o *watchNativeRegistrationObservationState) begin(kind watchNativeObservationKind, owner, runner string, started time.Time) watchNativeObservationToken {
	if o.origin.IsZero() {
		o.origin = started
	} else if started.Before(o.origin) {
		started = o.origin
	}
	o.nextOrdinal++
	if o.runnerOrdinals == nil {
		o.runnerOrdinals = map[string]int{}
	}
	runnerOrdinal := 0
	if runner != "" {
		if existing, ok := o.runnerOrdinals[runner]; ok {
			runnerOrdinal = existing
		} else if o.nextRunnerOrdinal < watchNativeObservationRunnerSlots {
			o.nextRunnerOrdinal++
			runnerOrdinal = o.nextRunnerOrdinal
			o.runnerOrdinals[runner] = runnerOrdinal
		} else {
			o.runnerUnavailable++
		}
	}
	return watchNativeObservationToken{ordinal: o.nextOrdinal, runnerOrdinal: runnerOrdinal, owner: owner, kind: kind, started: started}
}

func (o *watchNativeRegistrationObservationState) finish(t watchNativeObservationToken, status int, accepted, forwarded bool, deadlines int, deadline watchNativeDeadlineClass, claim watchNativeClaimShape, ended time.Time, truncated, shortWrite bool) {
	startMS := t.started.Sub(o.origin).Milliseconds()
	if startMS < 0 {
		startMS = 0
	}
	endMS := ended.Sub(o.origin).Milliseconds()
	if endMS < startMS {
		endMS = startMS
	}
	observation := watchNativeObservation{
		Ordinal: t.ordinal, RunnerOrdinal: t.runnerOrdinal, Owner: t.owner, Kind: t.kind,
		StartMS: startMS, EndMS: endMS,
		Status: status, Accepted: accepted, Forwarded: forwarded, Deadlines: deadlines,
		DeadlineClass: deadline, Claim: claim, Truncated: truncated, ShortWrite: shortWrite,
	}
	observation.DurationMS = endMS - startMS
	if truncated {
		o.truncatedRequests++
	}
	if shortWrite {
		o.shortWriteRequests++
	}
	if len(o.requests) < watchNativeObservationRequestLimit {
		o.requests = append(o.requests, observation)
	} else {
		o.droppedRequests++
	}
}

// recordFailed refreshes the scalar latest snapshot on every rejection, keeps a
// separately bounded per-failed-registration list, and reports whether the
// finite predicate/stage changed so the caller logs each new proof once.
func (o *watchNativeRegistrationObservationState) recordFailed(proof watchNativeFailedProof) (watchNativeFailedProof, bool) {
	proof.Rejections = 1
	changed := true
	if o.lastFailed != nil && o.lastFailed.FailedOrdinal == proof.FailedOrdinal {
		changed = o.lastFailed.Predicate != proof.Predicate || o.lastFailed.Stage != proof.Stage
		proof.Rejections = o.lastFailed.Rejections + 1
		proof.FirstPredicate = o.lastFailed.FirstPredicate
	}
	if proof.FirstPredicate == "" {
		proof.FirstPredicate = proof.Predicate
	}
	stored := false
	for i := range o.failedProofs {
		if o.failedProofs[i].FailedOrdinal != proof.FailedOrdinal {
			continue
		}
		proof.FirstPredicate = o.failedProofs[i].FirstPredicate
		o.failedProofs[i] = proof
		stored = true
		break
	}
	if !stored {
		if len(o.failedProofs) < watchNativeObservationFailedLimit {
			o.failedProofs = append(o.failedProofs, proof)
		} else if o.lastFailed == nil || o.lastFailed.FailedOrdinal != proof.FailedOrdinal {
			o.failedDropped++
		}
	}
	latest := proof
	o.lastFailed = &latest
	return proof, changed
}

func watchNativeObservationDeadline(kind int32) watchNativeDeadlineClass {
	switch kind {
	case 1:
		return watchNativeDeadlineRegisterCommit
	case 2:
		return watchNativeDeadlineUnclassified
	default:
		return watchNativeDeadlineNone
	}
}

func watchNativeFailedPredicate(err error) string {
	if err == nil {
		return "none"
	}
	message := err.Error()
	switch {
	case message == "registration failure lacks a verified SDK commit/retry deadline":
		return "missing_deadline"
	case message == "the same exact registration never succeeded after the deadline":
		return "no_accepted_same_match_registration"
	case strings.HasPrefix(message, "registration retry count "):
		return "retry_cadence"
	case message == "registration failure process is not uniquely bound":
		return "process_not_bound"
	case message == "registration failure process lifetime is not unique":
		return "process_lifetime_not_unique"
	case message == "the same OS process did not claim and complete work after the recovered registration":
		return "no_post_success_claim_completion"
	case message == "durable run does not match the recovered registration process":
		return "durable_run_mismatch"
	case message == "durable runner row does not match the trusted registration identity, scope and capabilities":
		return "durable_runner_mismatch"
	case message == "registration recovery exceeded the existing fixture wait":
		return "recovery_over_bound"
	default:
		return "unknown"
	}
}

// summary is the only log projection of a failed proof: fixed enums and
// scalars, never runner/request IDs, hashes, tokens, bodies or provider text.
func (p watchNativeFailedProof) summary() string {
	return fmt.Sprintf("ordinal=%d runnerOrdinal=%d owner=%s stage=%s predicate=%s rejections=%d failedStatus=%d failedAccepted=%t failedForwarded=%t attempts=%d attemptsAvailable=%t deadlines=%d successAvailable=%t successAccepted=%t successForwarded=%t processBound=%t lifetimeUnique=%t claimAvailable=%t completionAvailable=%t registerEndMS=%d recoveryMS=%d boundMS=%d runMatch=%t runnerMatch=%t scopeMatch=%t capabilityMatch=%t",
		p.FailedOrdinal, p.RunnerOrdinal, p.Owner, p.Stage, p.Predicate, p.Rejections, p.FailedStatus,
		p.FailedAccepted, p.FailedForwarded, p.Attempts, p.AttemptsAvailable, p.Deadlines, p.SuccessAvailable,
		p.SuccessAccepted, p.SuccessForwarded, p.ProcessBound, p.LifetimeUnique, p.ClaimAvailable,
		p.CompletionAvailable, p.RegisterEndMS, p.RecoveryMS, p.BoundMS, p.RunMatch, p.RunnerMatch, p.ScopeMatch, p.CapabilityMatch)
}

type watchNativeProcessEntry struct {
	At            time.Time
	Message, Code string
	Run           string
	Fence         int64
}

type watchNativeProcessLog struct {
	Path    string
	Entries []watchNativeProcessEntry
}

type watchNativeRegistrationEvidence struct {
	Failed               watchNativeRegistrationEvent
	Attempts             []watchNativeRegistrationEvent
	Processes            []watchNativeProcessLog
	Run                  watch.Run
	Runner               watch.Runner
	ExpectedScope        watch.Scope
	ExpectedCapabilities []string
	Bound                time.Duration
	// Diagnostic availability only; the proof checker never reads them.
	RunAvailable, RunnerAvailable bool
}

type watchNativeRegistrationProof struct {
	Correlation           string `json:"correlation"`
	RunnerID              string `json:"runnerID"`
	Owner                 string `json:"owner"`
	RequestHash           string `json:"requestHash"`
	Deadlines             int    `json:"deadlines"`
	Attempts              int    `json:"attempts"`
	RegisterAccepted      bool   `json:"registerAccepted"`
	ProcessBound          bool   `json:"processBound"`
	RunID                 string `json:"runID"`
	Fence                 int64  `json:"fence"`
	ClaimBeforeCompletion bool   `json:"claimBeforeCompletion"`
	RunnerRowMatched      bool   `json:"runnerRowMatched"`
	RegisterEndMS         int64  `json:"registerEndMS"`
	RecoveryMS            int64  `json:"recoveryMS"`
	BoundMS               int64  `json:"boundMS"`
	Verified              bool   `json:"verified"`
}

func (f *watchNativeFixture) registrationState() *watchNativeRegistrations {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.registrations == nil {
		f.registrations = &watchNativeRegistrations{}
	}
	return f.registrations
}

// The exact bounded body is hashed, then restored untouched. Neither the body nor
// the bearer token is retained or logged. Direct fixture calls are not OS runners
// and never enter the process-correlated proof.
func (f *watchNativeFixture) observeRegistration(w http.ResponseWriter, r *http.Request, handler http.Handler) bool {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/runner/register") || r.Header.Get("Watch-Native-Fixture-Direct") != "" {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if err != nil {
		f.t.Error("registration fixture could not read bounded request")
		http.Error(w, "fixture unavailable", 503)
		return true
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	s := f.completionState()
	s.mu.Lock()
	issuer := s.runners[watchNativeHash(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))]
	s.mu.Unlock()
	if issuer.Runner == "" {
		// Unknown credentials retain the real transport's denial and can never
		// acquire a recovery proof through request-controlled identity.
		handler.ServeHTTP(w, r)
		return true
	}
	a := &watchNativeRegistrationAttempt{
		runner: issuer.Runner, owner: issuer.Owner, scope: issuer.Scope,
		capabilities: append([]string(nil), issuer.Capabilities...),
		requestHash:  watchNativeHash(raw), started: time.Now(),
	}
	a.correlation = watchNativeHash([]string{a.runner, a.owner, a.requestHash, fmt.Sprint(a.started.UnixNano())})
	state := f.registrationState()
	token, observe := state.prepareRegistration(a)
	r = r.WithContext(context.WithValue(r.Context(), watchNativeRegistrationContext{}, a))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, r)
	accepted := false
	if response.Code == http.StatusOK {
		var result struct {
			OK bool `json:"ok"`
		}
		accepted = json.Unmarshal(response.Body.Bytes(), &result) == nil && result.OK
	}
	for key, values := range response.Header() {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.WriteHeader(response.Code)
	_, writeErr := w.Write(response.Body.Bytes())
	forwarded := response.Code == http.StatusOK && writeErr == nil && r.Context().Err() == nil
	state.mu.Lock()
	a.status, a.accepted, a.responseEnded, a.forwarded = response.Code, accepted, time.Now(), forwarded
	state.attempts = append(state.attempts, a)
	if observe {
		state.observation.finish(token, a.status, a.accepted, a.forwarded, int(a.deadlineEvents.Load()), watchNativeObservationDeadline(a.deadline.Load()), "", a.responseEnded, false, false)
	}
	state.mu.Unlock()
	return true
}

// prepareRegistration assigns the diagnostic request ordinal before the actual
// request is dispatched. Only a trusted static fixture owner gains observation
// authority; unknown identities keep their real transport behavior and record
// nothing here.
func (s *watchNativeRegistrations) prepareRegistration(a *watchNativeRegistrationAttempt) (watchNativeObservationToken, bool) {
	if !watchNativeProcessOwnerAllowed(a.owner) {
		return watchNativeObservationToken{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	token := s.observation.begin(watchNativeObservationRegister, a.owner, a.runner, a.started)
	a.ordinal, a.runnerOrdinal = token.ordinal, token.runnerOrdinal
	return token, true
}

func (s *watchNativeRegistrations) prepareClaim(owner, runner string, started time.Time) watchNativeObservationToken {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.observation.begin(watchNativeObservationClaim, owner, runner, started)
}

func (s *watchNativeRegistrations) recordClaim(token watchNativeObservationToken, tee *watchNativeClaimTee, shape watchNativeClaimShape, ended time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	accepted := tee.status == http.StatusOK && tee.writeErr == nil && !tee.shortWrite
	forwarded := tee.writeErr == nil && !tee.shortWrite
	s.observation.finish(token, tee.status, accepted, forwarded, 0, watchNativeDeadlineNone, shape, ended, tee.truncated, tee.shortWrite)
}

// watchNativeClaimTee forwards every original response byte, header and status
// to the real writer while retaining only a bounded diagnostic prefix. It never
// truncates, delays or alters the forwarded response and never reads the body.
// Capacity is grown explicitly and can never exceed the retained-byte limit, so
// the real backing store is bounded and not just len(prefix). A diagnostic
// prefix that filled up is kept separate from a transport short write or error.
type watchNativeClaimTee struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	prefix      []byte
	limit       int
	truncated   bool
	shortWrite  bool
	writeErr    error
}

func (t *watchNativeClaimTee) WriteHeader(code int) {
	if !t.wroteHeader {
		t.wroteHeader = true
		t.status = code
	}
	t.ResponseWriter.WriteHeader(code)
}

func (t *watchNativeClaimTee) Write(body []byte) (int, error) {
	if !t.wroteHeader {
		t.wroteHeader = true
		t.status = http.StatusOK
	}
	n, err := t.ResponseWriter.Write(body)
	if err != nil {
		t.writeErr = err
	}
	if n < 0 {
		n = 0
	}
	if n > len(body) {
		n = len(body)
	}
	if n < len(body) {
		t.shortWrite = true
	}
	t.retain(body[:n])
	return n, err
}

// retain appends only bytes the real writer accepted. Growth is capped at the
// configured limit, so cap(prefix) <= limit even after many small writes.
func (t *watchNativeClaimTee) retain(written []byte) {
	if len(written) == 0 {
		return
	}
	room := t.limit - len(t.prefix)
	if room <= 0 {
		t.truncated = true
		return
	}
	take := len(written)
	if take > room {
		take = room
		t.truncated = true
	}
	needed := len(t.prefix) + take
	if cap(t.prefix) < needed {
		grow := cap(t.prefix) * 2
		if grow < needed {
			grow = needed
		}
		if grow > t.limit {
			grow = t.limit
		}
		next := make([]byte, len(t.prefix), grow)
		copy(next, t.prefix)
		t.prefix = next
	}
	t.prefix = append(t.prefix, written[:take]...)
}

// watchNativeClaimShapeFor reads only literal `claim` shape from the pinned
// client's existing response. Non200, malformed, oversized, diagnostic-prefix
// truncated or short/error forwarding is unknown, never missing or null.
func watchNativeClaimShapeFor(status int, diagnosticTruncated, shortWrite bool, writeErr error, body []byte) watchNativeClaimShape {
	if status != http.StatusOK || diagnosticTruncated || shortWrite || writeErr != nil {
		return watchNativeClaimUnknown
	}
	var result struct {
		Claim json.RawMessage `json:"claim"`
	}
	if json.Unmarshal(body, &result) != nil {
		return watchNativeClaimUnknown
	}
	trimmed := bytes.TrimSpace(result.Claim)
	switch {
	case len(trimmed) == 0:
		// A missing key and a whole-body JSON null both leave the field absent.
		// That is recorded as "missing"; it carries no claim authority.
		return watchNativeClaimMissing
	case bytes.Equal(trimmed, []byte("null")):
		return watchNativeClaimNull
	case trimmed[0] == '{':
		return watchNativeClaimObject
	default:
		// A non-object, non-null claim value is not a shape this diagnostic
		// vocabulary can classify.
		return watchNativeClaimUnknown
	}
}

// observeClaim observes only the actual POST /runner/claim route of a trusted
// fixture enrollment. The real handler runs exactly once with the unchanged
// request context, body and headers; the diagnostic tee never drops a request.
func (f *watchNativeFixture) observeClaim(w http.ResponseWriter, r *http.Request, handler http.Handler) bool {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/runner/claim") || r.Header.Get("Watch-Native-Fixture-Direct") != "" {
		return false
	}
	s := f.completionState()
	s.mu.Lock()
	issuer := s.runners[watchNativeHash(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))]
	s.mu.Unlock()
	if issuer.Runner == "" || !watchNativeProcessOwnerAllowed(issuer.Owner) {
		handler.ServeHTTP(w, r)
		return true
	}
	state := f.registrationState()
	token := state.prepareClaim(issuer.Owner, issuer.Runner, time.Now())
	tee := &watchNativeClaimTee{ResponseWriter: w, limit: watchNativeObservationResponseLimit, status: http.StatusOK}
	handler.ServeHTTP(tee, r)
	shape := watchNativeClaimShapeFor(tee.status, tee.truncated, tee.shortWrite, tee.writeErr, tee.prefix)
	state.recordClaim(token, tee, shape, time.Now())
	tee.prefix = nil
	return true
}

// Only the actual RegisterRunner SDK commit/retry stage may correlate a deadline.
// Authorization, source-read and other callback deadlines remain unclassified.
func watchNativeRegistrationError(ctx context.Context, err error, functions []string) (string, bool) {
	a, _ := ctx.Value(watchNativeRegistrationContext{}).(*watchNativeRegistrationAttempt)
	if a == nil {
		return "none", false
	}
	register := false
	for _, name := range functions {
		register = register || strings.HasSuffix(name, "(*Store).RegisterRunner")
	}
	register = register && a.commitBoundary.Load()
	if status.Code(err) == codes.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) {
		kind := int32(2)
		if register {
			kind = 1
			a.deadlineEvents.Add(1)
		}
		a.deadline.Store(kind)
	}
	if !register {
		return "none", false
	}
	return a.correlation, true
}

func watchNativeRegistrationSuccess(failed watchNativeRegistrationEvent, attempts []watchNativeRegistrationEvent) (watchNativeRegistrationEvent, bool) {
	var success watchNativeRegistrationEvent
	found := false
	for _, a := range attempts {
		if a.Runner != failed.Runner || a.Owner != failed.Owner || a.RequestHash != failed.RequestHash {
			continue
		}
		if !a.Accepted || !a.Forwarded || a.Status != http.StatusOK || a.Started.Before(failed.ResponseEnded) {
			continue
		}
		if !found || a.Started.Before(success.Started) {
			success, found = a, true
		}
	}
	return success, found
}

func watchNativeRegistrationAttemptCount(failed, success watchNativeRegistrationEvent, attempts []watchNativeRegistrationEvent) int {
	count := 0
	for _, a := range attempts {
		if a.Runner == failed.Runner && a.Owner == failed.Owner && a.RequestHash == failed.RequestHash && !a.Started.Before(failed.Started) && !a.Started.After(success.Started) {
			count++
		}
	}
	return count
}

// The failure warning is written by the one actual OS process whose registration
// request was rejected; exactly one such process may be bound to the deadline.
func watchNativeRegistrationProcess(failed watchNativeRegistrationEvent, processes []watchNativeProcessLog) (watchNativeProcessLog, bool) {
	var bound watchNativeProcessLog
	found, ambiguous := false, false
	// The client logs its unavailable warning as soon as the rejected response
	// arrives; a later retry's warning must not be attributed to this failure.
	windowEnd := failed.ResponseEnded.Add(2 * time.Second)
	for _, process := range processes {
		matches := 0
		for _, entry := range process.Entries {
			if entry.Message == "watch_coordinator_unavailable" && entry.Code == "REGISTRATION_UNAVAILABLE" && !entry.At.Before(failed.Started) && !entry.At.After(windowEnd) {
				matches++
			}
		}
		if matches == 0 {
			continue
		}
		if found || matches > 1 {
			ambiguous = true
			continue
		}
		bound, found = process, true
	}
	if ambiguous || !found {
		return watchNativeProcessLog{}, false
	}
	return bound, true
}

func watchNativeRegistrationCompletion(process watchNativeProcessLog, after time.Time) (claim, completion watchNativeProcessEntry, ok bool) {
	for i, candidate := range process.Entries {
		if candidate.Message != "watch_job_claimed" || candidate.At.Before(after) {
			continue
		}
		for _, done := range process.Entries[i+1:] {
			if done.Message == "watch_job_completed" && done.Run == candidate.Run && done.Fence == candidate.Fence && !done.At.Before(candidate.At) {
				if !ok || candidate.At.Before(claim.At) {
					claim, completion, ok = candidate, done, true
				}
				break
			}
		}
	}
	return
}

func sameWatchNativeCapabilities(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func watchNativeRegistrationProofFor(e watchNativeRegistrationEvidence) (watchNativeRegistrationProof, error) {
	var proof watchNativeRegistrationProof
	if e.Failed.Deadlines < 1 {
		return proof, errors.New("registration failure lacks a verified SDK commit/retry deadline")
	}
	success, found := watchNativeRegistrationSuccess(e.Failed, e.Attempts)
	if !found {
		return proof, errors.New("the same exact registration never succeeded after the deadline")
	}
	attempts := watchNativeRegistrationAttemptCount(e.Failed, success, e.Attempts)
	if attempts < 2 || attempts > 10 {
		return proof, fmt.Errorf("registration retry count %d is outside the existing client cadence", attempts)
	}
	process, found := watchNativeRegistrationProcess(e.Failed, e.Processes)
	if !found {
		return proof, errors.New("registration failure process is not uniquely bound")
	}
	// The unique per-process log must describe exactly one OS process lifetime
	// that began before the rejected registration request.
	lifetimes := 0
	for _, entry := range process.Entries {
		if entry.Message == "watch_runner_started" && !entry.At.After(e.Failed.Started) {
			lifetimes++
		}
	}
	if lifetimes != 1 {
		return proof, errors.New("registration failure process lifetime is not unique")
	}
	claim, completion, found := watchNativeRegistrationCompletion(process, success.ResponseEnded)
	if !found {
		return proof, errors.New("the same OS process did not claim and complete work after the recovered registration")
	}
	run := e.Run
	if run.ID != claim.Run || run.Fence != claim.Fence || run.State != "completed" ||
		run.RunnerID != e.Failed.Runner || run.Scope != e.ExpectedScope || run.ExecutionStatus == "" ||
		run.FinishedAt.IsZero() || run.FinishedAt.Before(claim.At) {
		return proof, errors.New("durable run does not match the recovered registration process")
	}
	row := e.Runner
	if row.ID != e.Failed.Runner || row.Scope != e.ExpectedScope || !sameWatchNativeCapabilities(row.Capabilities, e.ExpectedCapabilities) ||
		row.LastSeen.IsZero() || row.LastSeen.Before(e.Failed.Started) || row.LastSeen.Before(success.Started) {
		return proof, errors.New("durable runner row does not match the trusted registration identity, scope and capabilities")
	}
	boundMS := e.Bound.Milliseconds()
	registerEndMS := success.ResponseEnded.Sub(e.Failed.Started).Milliseconds()
	recoveryMS := completion.At.Sub(e.Failed.Started).Milliseconds()
	if boundMS <= 0 || registerEndMS < 0 || recoveryMS < registerEndMS || recoveryMS > boundMS {
		return proof, errors.New("registration recovery exceeded the existing fixture wait")
	}
	proof = watchNativeRegistrationProof{
		Correlation: e.Failed.Correlation, RunnerID: e.Failed.Runner, Owner: e.Failed.Owner,
		RequestHash: e.Failed.RequestHash, Deadlines: e.Failed.Deadlines, Attempts: attempts,
		RegisterAccepted: success.Accepted && success.Forwarded, ProcessBound: true,
		RunID: run.ID, Fence: run.Fence, ClaimBeforeCompletion: !completion.At.Before(claim.At) && !claim.At.Before(success.ResponseEnded),
		RunnerRowMatched: true, RegisterEndMS: registerEndMS, RecoveryMS: recoveryMS,
		BoundMS: boundMS, Verified: true,
	}
	return proof, nil
}

func (f *watchNativeFixture) registrationProcessLogs(owner string) []watchNativeProcessLog {
	paths, globErr := filepath.Glob(filepath.Join(f.dir, owner, "runner-*.log"))
	if globErr != nil {
		return nil
	}
	if len(paths) > 32 {
		return nil
	}
	logs := make([]watchNativeProcessLog, 0, len(paths))
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			return nil
		}
		info, statErr := file.Stat()
		if statErr != nil || info.Size() > 1<<20 {
			_ = file.Close()
			return nil
		}
		data, readErr := nativeRegistrationLogBytes(file)
		after, afterErr := file.Stat()
		closeErr := file.Close()
		if readErr != nil || afterErr != nil || closeErr != nil || after.Size() != info.Size() || int64(len(data)) != info.Size() {
			return nil
		}
		log := watchNativeProcessLog{Path: path}
		scanner := bufio.NewScanner(bytes.NewReader(data))
		for scanner.Scan() {
			var entry struct {
				Time    string `json:"time"`
				Message string `json:"msg"`
				Code    string `json:"code"`
				Run     string `json:"run"`
				Fence   int64  `json:"fence"`
			}
			if json.Unmarshal(scanner.Bytes(), &entry) != nil {
				return nil
			}
			at, err := time.Parse(time.RFC3339Nano, entry.Time)
			if err != nil {
				return nil
			}
			log.Entries = append(log.Entries, watchNativeProcessEntry{At: at, Message: entry.Message, Code: entry.Code, Run: entry.Run, Fence: entry.Fence})
		}
		if scanner.Err() != nil {
			return nil
		}
		logs = append(logs, log)
	}
	return logs
}

func (f *watchNativeFixture) registrationRunnerRow(ctx context.Context, id string) (watch.Runner, error) {
	rows, err := f.client.CollectionGroup("dt_watch_runners").Where("resource", "==", id).Limit(2).Documents(ctx).GetAll()
	if err != nil {
		return watch.Runner{}, errors.New("native runner row proof read failed")
	}
	values, err := nativePayload[watch.Runner](rows)
	if err != nil || len(values) != 1 || values[0].ID != id {
		return watch.Runner{}, errors.New("native runner row proof is not unique")
	}
	return values[0], nil
}

// registrationEvidenceStage is registrationEvidence with a finite diagnostic
// stage. Selection order, reads and matching are identical to the existing
// evidence assembly; the stage is observation-only and never a verdict.
func (f *watchNativeFixture) registrationEvidenceStage(failed *watchNativeRegistrationAttempt) (watchNativeRegistrationEvidence, watchNativeRegistrationStage, bool) {
	state := f.registrationState()
	state.mu.Lock()
	attempts := make([]watchNativeRegistrationEvent, 0, len(state.attempts))
	var failedEvent watchNativeRegistrationEvent
	for _, a := range state.attempts {
		event := watchNativeRegistrationEvent{
			Correlation: a.correlation, Runner: a.runner, Owner: a.owner, RequestHash: a.requestHash,
			Started: a.started, ResponseEnded: a.responseEnded, Status: a.status,
			Accepted: a.accepted, Forwarded: a.forwarded, Deadlines: int(a.deadlineEvents.Load()),
			Ordinal: a.ordinal, RunnerOrdinal: a.runnerOrdinal,
		}
		attempts = append(attempts, event)
		if a == failed {
			failedEvent = event
		}
	}
	state.mu.Unlock()
	partial := watchNativeRegistrationEvidence{Failed: failedEvent, Attempts: attempts, Bound: watchNativeRegistrationBound}
	success, found := watchNativeRegistrationSuccess(failedEvent, attempts)
	if !found {
		return partial, watchNativeStageNoSuccess, false
	}
	processes := f.registrationProcessLogs(failed.owner)
	partial.Processes = processes
	process, found := watchNativeRegistrationProcess(failedEvent, processes)
	if !found {
		return partial, watchNativeStageNoProcess, false
	}
	claim, _, found := watchNativeRegistrationCompletion(process, success.ResponseEnded)
	if !found {
		return partial, watchNativeStageNoCompletion, false
	}
	run, err := f.completionRun(f.ctx, claim.Run)
	if err != nil {
		return partial, watchNativeStageDurableUnavailable, false
	}
	row, err := f.registrationRunnerRow(f.ctx, failed.runner)
	if err != nil {
		return partial, watchNativeStageDurableUnavailable, false
	}
	return watchNativeRegistrationEvidence{
		Failed: failedEvent, Attempts: attempts, Processes: processes, Run: run, Runner: row,
		RunAvailable: true, RunnerAvailable: true,
		ExpectedScope: failed.scope, ExpectedCapabilities: append([]string(nil), failed.capabilities...),
		Bound: watchNativeRegistrationBound,
	}, watchNativeStageReady, true
}

func (f *watchNativeFixture) registrationEvidence(failed *watchNativeRegistrationAttempt) (watchNativeRegistrationEvidence, bool) {
	evidence, _, ready := f.registrationEvidenceStage(failed)
	if !ready {
		return watchNativeRegistrationEvidence{}, false
	}
	return evidence, true
}

// watchNativeFailedProofFrom projects the original actual evidence and the
// existing checker's finite error into a redacted scalar tuple. It never
// substitutes selection: the same success/process/completion/durable selectors
// and the exact proof literals are used, and the tuple never sets acceptance.
func watchNativeFailedProofFrom(origin time.Time, failed *watchNativeRegistrationAttempt, evidence watchNativeRegistrationEvidence, stage watchNativeRegistrationStage, proofErr error) watchNativeFailedProof {
	proof := watchNativeFailedProof{
		ObservationOnly: true, FailedOrdinal: failed.ordinal, RunnerOrdinal: failed.runnerOrdinal,
		Owner: failed.owner, Stage: stage, Predicate: watchNativeFailedPredicate(proofErr),
		Deadlines: evidence.Failed.Deadlines,
		// The rejected attempt keeps its own acceptance/forwarding/status; the
		// successful retry (if any) is reported in its own fields below.
		FailedStatus:   evidence.Failed.Status,
		FailedAccepted: evidence.Failed.Accepted, FailedForwarded: evidence.Failed.Forwarded,
		BoundMS: watchNativeRegistrationBound.Milliseconds(),
	}
	if evidence.Bound > 0 {
		proof.BoundMS = evidence.Bound.Milliseconds()
	}
	if !evidence.Failed.Started.IsZero() {
		proof.FailedStartMS = evidence.Failed.Started.Sub(origin).Milliseconds()
		proof.FailedEndMS = evidence.Failed.ResponseEnded.Sub(origin).Milliseconds()
	}
	success, successFound := watchNativeRegistrationSuccess(evidence.Failed, evidence.Attempts)
	proof.SuccessAvailable = successFound
	if successFound {
		proof.SuccessOrdinal = success.Ordinal
		proof.SuccessStartMS = success.Started.Sub(origin).Milliseconds()
		proof.SuccessEndMS = success.ResponseEnded.Sub(origin).Milliseconds()
		proof.RegisterEndMS = success.ResponseEnded.Sub(evidence.Failed.Started).Milliseconds()
		proof.Attempts = watchNativeRegistrationAttemptCount(evidence.Failed, success, evidence.Attempts)
		proof.AttemptsAvailable = true
		proof.SuccessAccepted = success.Accepted
		proof.SuccessForwarded = success.Forwarded
	}
	process, processFound := watchNativeRegistrationProcess(evidence.Failed, evidence.Processes)
	proof.ProcessBound = processFound
	var claim, completion watchNativeProcessEntry
	completionFound := false
	if processFound {
		proof.LifetimeKnown = true
		lifetimes := 0
		for _, entry := range process.Entries {
			if entry.Message == "watch_runner_started" && !entry.At.After(evidence.Failed.Started) {
				lifetimes++
			}
		}
		proof.LifetimeUnique = lifetimes == 1
		// Completion selection needs a real matching success; a zero success
		// timestamp would let any earlier claim qualify and is never used.
		if successFound {
			claim, completion, completionFound = watchNativeRegistrationCompletion(process, success.ResponseEnded)
		}
		proof.ClaimAvailable = completionFound
		proof.CompletionAvailable = completionFound
		if completionFound {
			proof.ClaimMS = claim.At.Sub(evidence.Failed.Started).Milliseconds()
			proof.CompletionMS = completion.At.Sub(evidence.Failed.Started).Milliseconds()
			proof.RecoveryMS = proof.CompletionMS
		}
	}
	proof.RunAvailable = evidence.RunAvailable
	runScopeMatch := false
	if evidence.RunAvailable {
		run := evidence.Run
		runScopeMatch = run.Scope == evidence.ExpectedScope
		if completionFound {
			proof.RunMatch = run.ID == claim.Run && run.Fence == claim.Fence && run.State == "completed" &&
				run.RunnerID == evidence.Failed.Runner && run.Scope == evidence.ExpectedScope &&
				run.ExecutionStatus != "" && !run.FinishedAt.IsZero() && !run.FinishedAt.Before(claim.At)
		}
	}
	proof.RunnerAvailable = evidence.RunnerAvailable
	rowScopeMatch := false
	if evidence.RunnerAvailable {
		row := evidence.Runner
		rowScopeMatch = row.Scope == evidence.ExpectedScope
		proof.CapabilityAvailable = true
		if processFound && successFound {
			proof.CapabilityMatch = sameWatchNativeCapabilities(row.Capabilities, evidence.ExpectedCapabilities)
			proof.RunnerMatch = row.ID == evidence.Failed.Runner && rowScopeMatch &&
				proof.CapabilityMatch && !row.LastSeen.IsZero() && !row.LastSeen.Before(evidence.Failed.Started) &&
				!row.LastSeen.Before(success.Started)
		}
	}
	proof.ScopeAvailable = evidence.RunAvailable || evidence.RunnerAvailable
	proof.ScopeMatch = (evidence.RunAvailable && runScopeMatch) && (evidence.RunnerAvailable && rowScopeMatch)
	return proof
}

// recordRegistrationFailure refreshes the bounded diagnostic snapshot outside
// the existing reported bool and without changing wait/return semantics.
func (f *watchNativeFixture) recordRegistrationFailure(failed *watchNativeRegistrationAttempt, evidence watchNativeRegistrationEvidence, stage watchNativeRegistrationStage, proofErr error) (watchNativeFailedProof, bool) {
	if !watchNativeProcessOwnerAllowed(failed.owner) {
		return watchNativeFailedProof{}, false
	}
	state := f.registrationState()
	state.mu.Lock()
	defer state.mu.Unlock()
	origin := state.observation.origin
	if origin.IsZero() {
		origin = evidence.Failed.Started
	}
	return state.observation.recordFailed(watchNativeFailedProofFrom(origin, failed, evidence, stage, proofErr))
}

// observationSnapshot copies only the bounded diagnostic projection. Raw
// runner identity, request hashes and correlations stay in the proof state.
func (s *watchNativeRegistrations) observationSnapshot() *watchNativeRegistrationObservationSection {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := &s.observation
	section := &watchNativeRegistrationObservationSection{
		SchemaVersion: 1, ObservationOnly: true,
		Requests:               append([]watchNativeObservation(nil), o.requests...),
		RequestCount:           len(o.requests),
		DroppedRequests:        o.droppedRequests,
		TruncatedRequests:      o.truncatedRequests,
		ShortWriteRequests:     o.shortWriteRequests,
		RunnerSlotsUsed:        o.nextRunnerOrdinal,
		RunnerSlotsUnavailable: o.runnerUnavailable,
		FailedProofs:           append([]watchNativeFailedProof(nil), o.failedProofs...),
		FailedCount:            len(o.failedProofs),
		FailedDropped:          o.failedDropped,
	}
	if o.lastFailed != nil {
		latest := *o.lastFailed
		section.LatestFailedProof = &latest
	}
	return section
}

func (f *watchNativeFixture) registrationObservedRunners() []string {
	state := f.registrationState()
	state.mu.Lock()
	defer state.mu.Unlock()
	seen := map[string]bool{}
	for _, a := range state.attempts {
		seen[a.owner] = true
	}
	owners := make([]string, 0, len(seen))
	for owner := range seen {
		owners = append(owners, owner)
	}
	sort.Strings(owners)
	return owners
}

func (f *watchNativeFixture) verifyRegistrationRecoveries() []watchNativeRegistrationProof {
	f.t.Helper()
	state := f.registrationState()
	state.mu.Lock()
	failures := make([]*watchNativeRegistrationAttempt, 0)
	for _, a := range state.attempts {
		switch a.deadline.Load() {
		case 0:
		case 1:
			failures = append(failures, a)
		default:
			state.mu.Unlock()
			f.t.Fatal("registration deadline outside the actual RegisterRunner SDK commit/retry stage cannot acquire recovery proof")
		}
	}
	state.mu.Unlock()
	sort.Slice(failures, func(i, j int) bool { return failures[i].started.Before(failures[j].started) })
	proofs := []watchNativeRegistrationProof{}
	for _, failed := range failures {
		reported := false
		f.wait("exact same-process registration recovery within the existing fixture wait", func() bool {
			evidence, stage, ready := f.registrationEvidenceStage(failed)
			if !ready {
				if proof, changed := f.recordRegistrationFailure(failed, evidence, stage, nil); changed {
					f.t.Logf("WATCH_NATIVE_REGISTRATION_FAILED_PROOF %s", proof.summary())
				}
				return false
			}
			if _, err := watchNativeRegistrationProofFor(evidence); err != nil {
				if proof, changed := f.recordRegistrationFailure(failed, evidence, watchNativeStageReady, err); changed {
					f.t.Logf("WATCH_NATIVE_REGISTRATION_FAILED_PROOF %s", proof.summary())
				}
				if !reported {
					f.t.Logf("WATCH_NATIVE_REGISTRATION_PENDING %v", err)
					reported = true
				}
				return false
			}
			return true
		})
		evidence, ready := f.registrationEvidence(failed)
		if !ready {
			f.t.Fatal("registration recovery evidence disappeared after the existing wait")
		}
		proof, err := watchNativeRegistrationProofFor(evidence)
		if err != nil {
			f.t.Fatalf("registration recovery proof: %v", err)
		}
		f.t.Logf("WATCH_NATIVE_REGISTRATION correlation=%s runner=%s run=%s fence=%d attempts=%d deadlines=%d registerEndMS=%d recoveryMS=%d", proof.Correlation, proof.RunnerID, proof.RunID, proof.Fence, proof.Attempts, proof.Deadlines, proof.RegisterEndMS, proof.RecoveryMS)
		proofs = append(proofs, proof)
	}
	return proofs
}

func TestWatchNativeRegistrationDeadlineRequiresActualRegisterRunnerCommit(t *testing.T) {
	const registerFrame = "github.com/datatug/datatug-cli/pkg/watch.(*Store).RegisterRunner"
	const foreignFrame = "github.com/datatug/backend/facade4datatug.(*CloudWatchService).ForRunner"
	for _, tc := range []struct {
		name           string
		attempt        bool
		boundary       bool
		functions      []string
		wantCorrelated bool
		wantKind       int32
	}{
		{"commit-boundary", true, true, []string{registerFrame}, true, 1},
		{"callback-deadline", true, false, []string{registerFrame}, false, 2},
		{"authorization-deadline", true, true, []string{foreignFrame}, false, 2},
		{"uncorrelated-deadline", false, true, []string{registerFrame}, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &watchNativeRegistrationAttempt{correlation: strings.Repeat("c", 64)}
			if tc.boundary {
				a.commitBoundary.Store(true)
			}
			ctx := context.Background()
			if tc.attempt {
				ctx = context.WithValue(ctx, watchNativeRegistrationContext{}, a)
			}
			correlation, correlated := watchNativeRegistrationError(ctx, status.Error(codes.DeadlineExceeded, "fixture"), tc.functions)
			if correlated != tc.wantCorrelated || a.deadline.Load() != tc.wantKind {
				t.Fatalf("registration deadline classification correlated=%t kind=%d", correlated, a.deadline.Load())
			}
			if tc.wantCorrelated && correlation != a.correlation || !tc.wantCorrelated && correlation != "none" {
				t.Fatal("registration deadline correlation did not match its classification")
			}
			if tc.wantKind == 1 && a.deadlineEvents.Load() != 1 {
				t.Fatal("commit-boundary deadline was not counted exactly once")
			}
		})
	}
	a := &watchNativeRegistrationAttempt{correlation: strings.Repeat("d", 64)}
	a.commitBoundary.Store(true)
	ctx := context.WithValue(context.Background(), watchNativeRegistrationContext{}, a)
	if correlation, correlated := watchNativeRegistrationError(ctx, errors.New("registration unavailable"), []string{registerFrame}); !correlated || correlation != a.correlation {
		t.Fatal("non-deadline RegisterRunner error lost its caller correlation")
	}
	if a.deadline.Load() != 0 || a.deadlineEvents.Load() != 0 {
		t.Fatal("non-deadline RegisterRunner error acquired deadline proof")
	}
}

func watchNativeRegistrationTestEvidence() watchNativeRegistrationEvidence {
	const runner = "4b72cc78d13b131baee86f3898444725"
	scope := watch.Scope{Namespace: "space", Project: "project", Environment: "uat"}
	start := time.Date(2026, 10, 24, 15, 10, 5, 0, time.UTC)
	requestHash := strings.Repeat("a", 64)
	runID := strings.Repeat("b", 64)
	failed := watchNativeRegistrationEvent{
		Correlation: strings.Repeat("c", 64), Runner: runner, Owner: "bob", RequestHash: requestHash,
		Started: start, ResponseEnded: start.Add(10 * time.Second), Status: http.StatusServiceUnavailable, Deadlines: 1,
	}
	retry := watchNativeRegistrationEvent{
		Correlation: strings.Repeat("d", 64), Runner: runner, Owner: "bob", RequestHash: requestHash,
		Started: start.Add(15 * time.Second), ResponseEnded: start.Add(15*time.Second + 40*time.Millisecond), Status: http.StatusOK, Accepted: true, Forwarded: true,
	}
	claimed := start.Add(19 * time.Second)
	completed := start.Add(19*time.Second + 200*time.Millisecond)
	return watchNativeRegistrationEvidence{
		Failed:   failed,
		Attempts: []watchNativeRegistrationEvent{failed, retry},
		Processes: []watchNativeProcessLog{{Path: "/private/tmp/bob/runner-1.log", Entries: []watchNativeProcessEntry{
			{At: start, Message: "watch_runner_started"},
			{At: start.Add(10*time.Second + 10*time.Millisecond), Message: "watch_coordinator_unavailable", Code: "REGISTRATION_UNAVAILABLE"},
			{At: claimed, Message: "watch_job_claimed", Run: runID, Fence: 1},
			{At: completed, Message: "watch_job_completed", Run: runID, Fence: 1},
		}}},
		Run: watch.Run{Scope: scope, ID: runID, WatchID: "shared-assignment", State: "completed", RunnerID: runner, Fence: 1,
			ExecutionStatus: "completed", Outcome: "pass", FinishedAt: completed.Add(-50 * time.Millisecond)},
		Runner:               watch.Runner{Scope: scope, ID: runner, Capabilities: []string{}, LastSeen: retry.ResponseEnded},
		ExpectedScope:        scope,
		ExpectedCapabilities: nil,
		Bound:                watchNativeRegistrationBound,
	}
}

func TestWatchNativeRegistrationProofRejectsUncorrelatedEvidence(t *testing.T) {
	if _, err := watchNativeRegistrationProofFor(watchNativeRegistrationTestEvidence()); err != nil {
		t.Fatalf("focused registration evidence rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*watchNativeRegistrationEvidence)
	}{
		{"missing", func(e *watchNativeRegistrationEvidence) { e.Attempts = e.Attempts[:1] }},
		{"wrongscope", func(e *watchNativeRegistrationEvidence) { e.Runner.Scope.Namespace = "other-space" }},
		{"wrongcapabilities", func(e *watchNativeRegistrationEvidence) { e.Runner.Capabilities = []string{"shell"} }},
		{"wrongprocess", func(e *watchNativeRegistrationEvidence) {
			e.Processes = append(e.Processes, watchNativeProcessLog{Path: "/private/tmp/bob/runner-2.log", Entries: append([]watchNativeProcessEntry(nil), e.Processes[0].Entries[2:]...)})
			e.Processes[0].Entries = e.Processes[0].Entries[:2]
		}},
		{"unrecovered", func(e *watchNativeRegistrationEvidence) { e.Processes[0].Entries = e.Processes[0].Entries[:2] }},
		{"overbound", func(e *watchNativeRegistrationEvidence) {
			e.Processes[0].Entries[3].At = e.Failed.Started.Add(watchNativeRegistrationBound + time.Second)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence := watchNativeRegistrationTestEvidence()
			tc.mutate(&evidence)
			if _, err := watchNativeRegistrationProofFor(evidence); err == nil {
				t.Fatal("uncorrelated registration evidence acquired proof")
			}
		})
	}
}

type watchNativeClaimTestContextKey struct{}

func watchNativeObservationTestFixture(t *testing.T) *watchNativeFixture {
	t.Helper()
	return &watchNativeFixture{t: t, completions: &watchNativeCompletions{
		runners: map[string]watchNativeRunnerIdentity{}, attempts: map[string][]*watchNativeCompletionAttempt{}, faulted: map[string]bool{},
	}}
}

// The observer must be invisible to the real transport while projecting only
// fixed enums/scalars. This exercises actual claim/register HTTP requests over
// an owned ephemeral server: exact bytes/headers/status/context, once-only
// handler invocation, nullability classification, trusted-enrollment authority
// and serialized canary absence.
func TestWatchNativeRegistrationObservationsPreserveProxyAndPrivacy(t *testing.T) {
	type claimCase struct {
		name      string
		token     string
		body      string
		status    int
		claim     watchNativeClaimShape
		truncated bool
	}
	oversized := `{"claim":{"blob":"` + strings.Repeat("x", watchNativeObservationResponseLimit+1024) + `"}}`
	cases := []claimCase{
		{name: "missing", token: "fixture-token-bob", body: `{}`, status: http.StatusOK, claim: watchNativeClaimMissing},
		{name: "null", token: "fixture-token-bob", body: `{"claim":null}`, status: http.StatusOK, claim: watchNativeClaimNull},
		{name: "object", token: "fixture-token-bob-two", body: `{"claim":{"id":"fixture-claim-object"}}`, status: http.StatusOK, claim: watchNativeClaimObject},
		{name: "nonobject", token: "fixture-token-bob", body: `{"claim":"fixture-claim-text"}`, status: http.StatusOK, claim: watchNativeClaimUnknown},
		{name: "root-null", token: "fixture-token-bob", body: `null`, status: http.StatusOK, claim: watchNativeClaimMissing},
		{name: "malformed", token: "fixture-token-bob", body: `{"claim":`, status: http.StatusOK, claim: watchNativeClaimUnknown},
		{name: "error", token: "fixture-token-bob", body: `{"error":{"code":"UNAVAILABLE","message":"fixture-provider-error"}}`, status: http.StatusServiceUnavailable, claim: watchNativeClaimUnknown},
		{name: "oversized", token: "fixture-token-bob", body: oversized, status: http.StatusOK, claim: watchNativeClaimUnknown, truncated: true},
	}
	byName := make(map[string]claimCase, len(cases))
	for _, c := range cases {
		byName[c.name] = c
	}
	scope := watch.Scope{Namespace: "space", Project: "project", Environment: "uat"}
	f := watchNativeObservationTestFixture(t)
	f.completions.register("bob", "fixture-token-bob", "fixture-runner-bob-one", scope, []string{"shell"})
	f.completions.register("bob", "fixture-token-bob-two", "fixture-runner-bob-two", scope, []string{"shell"})
	const claimPath = "/v0/datatug/watch/space/project/uat/v1/watch/runner/claim"
	var calls int32
	real := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		if r.Context().Value(watchNativeClaimTestContextKey{}) != "fixture-context" {
			t.Error("claim observer changed the native request context")
		}
		if r.Header.Get("X-Request-Canary") != "fixture-header" {
			t.Error("claim observer changed native request headers")
		}
		c := byName[r.Header.Get("X-Watch-Case")]
		w.Header().Set("X-Opaque-Response", "fixture-response-header")
		w.Header().Add("Set-Cookie", "first=1")
		w.Header().Add("Set-Cookie", "second=2")
		w.WriteHeader(c.status)
		_, _ = io.WriteString(w, c.body)
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), watchNativeClaimTestContextKey{}, "fixture-context"))
		if !f.observeClaim(w, r, real) {
			real.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	for _, c := range cases {
		request, err := http.NewRequest(http.MethodPost, server.URL+claimPath, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+c.token)
		request.Header.Set("X-Request-Canary", "fixture-header")
		request.Header.Set("X-Watch-Case", c.name)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != c.body {
			t.Fatalf("claim %s bytes changed: got %d bytes", c.name, len(body))
		}
		if response.StatusCode != c.status {
			t.Fatalf("claim %s status=%d want %d", c.name, response.StatusCode, c.status)
		}
		if response.Header.Get("X-Opaque-Response") != "fixture-response-header" {
			t.Fatalf("claim %s lost an opaque response header", c.name)
		}
		if cookies := response.Header.Values("Set-Cookie"); len(cookies) != 2 || cookies[0] != "first=1" || cookies[1] != "second=2" {
			t.Fatalf("claim %s lost multi-value response headers: %v", c.name, cookies)
		}
	}
	if got := atomic.LoadInt32(&calls); got != int32(len(cases)) {
		t.Fatalf("claim handler ran %d times, want once per request (%d)", got, len(cases))
	}
	before := f.registrationState().observationSnapshot()
	if before.RequestCount != len(cases) || len(before.Requests) != len(cases) {
		t.Fatalf("claim observation count=%d want %d", before.RequestCount, len(cases))
	}
	ordinals := map[int]bool{}
	for i, c := range cases {
		observation := before.Requests[i]
		if observation.Kind != watchNativeObservationClaim || observation.Owner != "bob" {
			t.Fatalf("claim %s observation kind/owner=%s/%s", c.name, observation.Kind, observation.Owner)
		}
		if observation.Status != c.status || observation.Claim != c.claim || observation.Truncated != c.truncated {
			t.Fatalf("claim %s observation status=%d claim=%s truncated=%t", c.name, observation.Status, observation.Claim, observation.Truncated)
		}
		if observation.Ordinal != i+1 {
			t.Fatalf("claim %s ordinal=%d want %d", c.name, observation.Ordinal, i+1)
		}
		if ordinals[observation.Ordinal] {
			t.Fatal("claim observation ordinal was not unique")
		}
		ordinals[observation.Ordinal] = true
		if observation.DurationMS < 0 || observation.EndMS < observation.StartMS {
			t.Fatalf("claim %s elapsed interval is invalid", c.name)
		}
	}
	firstRunner, secondRunner := before.Requests[0].RunnerOrdinal, before.Requests[2].RunnerOrdinal
	if firstRunner == 0 || secondRunner == 0 || firstRunner == secondRunner {
		t.Fatalf("same-owner runners collapsed to one ordinal: %d/%d", firstRunner, secondRunner)
	}
	// Unknown or direct fixture traffic retains the real transport and gains no
	// observation authority.
	for _, negative := range []struct {
		name, token, marker string
	}{
		{"unknown-enrollment", "fixture-unknown-token", ""},
		{"direct-fixture", "fixture-token-bob", "1"},
	} {
		request, err := http.NewRequest(http.MethodPost, server.URL+claimPath, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+negative.token)
		request.Header.Set("X-Request-Canary", "fixture-header")
		request.Header.Set("X-Watch-Case", "missing")
		if negative.marker != "" {
			request.Header.Set("Watch-Native-Fixture-Direct", negative.marker)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s status=%d", negative.name, response.StatusCode)
		}
	}
	afterNegative := f.registrationState().observationSnapshot()
	if afterNegative.RequestCount != before.RequestCount {
		t.Fatalf("%s/%s acquired observation authority", "unknown", "direct")
	}
	// Registration observation reuses the same bounds and trusted lookup.
	registerHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	registerRequest := httptest.NewRequest(http.MethodPost, "http://fixture/v0/datatug/watch/space/project/uat/v1/watch/runner/register",
		strings.NewReader(`{"sql":"SELECT fixture-sql-body FROM hidden"}`))
	registerRequest.Header.Set("Authorization", "Bearer fixture-token-bob")
	if !f.observeRegistration(httptest.NewRecorder(), registerRequest, registerHandler) {
		t.Fatal("trusted registration was not observed")
	}
	section := f.registrationState().observationSnapshot()
	registration := section.Requests[len(section.Requests)-1]
	if registration.Kind != watchNativeObservationRegister || registration.Status != http.StatusOK ||
		!registration.Accepted || !registration.Forwarded || registration.DeadlineClass != watchNativeDeadlineNone {
		t.Fatalf("registration observation=%+v", registration)
	}
	// A failed tuple and its log summary carry the same privacy contract as a
	// request observation. This evidence embeds canary run/request/correlation
	// identifiers, which must never reach either serialization.
	failedEvidence := watchNativeRegistrationTestEvidence()
	failedEvidence.RunAvailable, failedEvidence.RunnerAvailable = true, true
	failedAttempt := &watchNativeRegistrationAttempt{
		runner: failedEvidence.Failed.Runner, owner: failedEvidence.Failed.Owner,
		started: failedEvidence.Failed.Started, ordinal: 9, runnerOrdinal: 1,
	}
	observationState := f.registrationState()
	observationState.mu.Lock()
	observationState.observation.recordFailed(watchNativeFailedProofFrom(
		time.Now().Add(-time.Minute), failedAttempt, failedEvidence, watchNativeStageReady,
		errors.New("registration recovery exceeded the existing fixture wait"),
	))
	observationState.mu.Unlock()
	section = observationState.observationSnapshot()
	if len(section.FailedProofs) != 1 || section.LatestFailedProof == nil {
		t.Fatalf("failed proof projection was not recorded: %+v", section)
	}
	encoded, err := json.Marshal(section)
	if err != nil {
		t.Fatal(err)
	}
	exported := string(encoded)
	secrets := []string{
		"fixture-token-bob", "fixture-token-bob-two", "fixture-runner-bob-one", "fixture-runner-bob-two",
		"fixture-claim-object", "fixture-claim-text", "fixture-provider-error", "fixture-sql-body",
		"fixture-context", "fixture-header", "fixture-response-header", "fixture-unknown-token",
		failedEvidence.Failed.Runner, failedEvidence.Failed.RequestHash,
		failedEvidence.Failed.Correlation, failedEvidence.Attempts[1].Correlation,
		failedEvidence.Run.ID,
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(exported, secret) {
			t.Fatalf("serialized observation leaked %q", secret)
		}
	}
	summary := section.LatestFailedProof.summary()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(summary, secret) {
			t.Fatalf("failed-proof summary leaked %q", secret)
		}
	}
	for _, key := range []string{"runner", "requestHash", "correlation", "token", "body", "sql", "path", "url"} {
		if strings.Contains(exported, `"`+key+`":`) {
			t.Fatalf("serialized observation leaked field %q", key)
		}
	}
	for _, observation := range section.Requests {
		raw, err := json.Marshal(observation)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		for field := range fields {
			switch field {
			case "ordinal", "runnerOrdinal", "owner", "kind", "startMS", "endMS", "durationMS", "status",
				"accepted", "forwarded", "deadlines", "deadlineClass", "claim", "truncated", "shortWrite":
			default:
				t.Fatalf("observation exported non-allowlisted field %q", field)
			}
		}
	}
	for _, failed := range section.FailedProofs {
		raw, err := json.Marshal(failed)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		for field := range fields {
			switch field {
			case "observationOnly", "failedOrdinal", "runnerOrdinal", "owner", "stage", "predicate",
				"firstPredicate", "rejections", "failedStatus", "failedAccepted", "failedForwarded",
				"deadlines", "attempts", "attemptsAvailable", "failedStartMS", "failedEndMS",
				"successAvailable", "successOrdinal", "successStartMS", "successEndMS",
				"successAccepted", "successForwarded", "processBound", "lifetimeKnown", "lifetimeUnique",
				"claimAvailable", "completionAvailable", "claimMS", "completionMS", "registerEndMS",
				"recoveryMS", "boundMS", "runAvailable", "runMatch", "runnerAvailable", "runnerMatch",
				"scopeAvailable", "scopeMatch", "capabilityAvailable", "capabilityMatch", "truncated":
			default:
				t.Fatalf("failed proof exported non-allowlisted field %q", field)
			}
		}
	}
	if issuer := f.completionState().runners[watchNativeHash("fixture-token-bob")]; issuer.Runner != "fixture-runner-bob-one" {
		t.Fatal("trusted enrollment map was not preserved")
	}
	t.Run("concurrent-ordinals", func(t *testing.T) {
		f := watchNativeObservationTestFixture(t)
		f.completions.register("carol", "fixture-token-carol", "fixture-runner-carol", scope, nil)
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"claim":null}`)
		})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f.observeClaim(w, r, handler)
		}))
		t.Cleanup(server.Close)
		var group sync.WaitGroup
		for i := 0; i < 50; i++ {
			group.Add(1)
			go func() {
				defer group.Done()
				request, err := http.NewRequest(http.MethodPost, server.URL+claimPath, strings.NewReader("{}"))
				if err != nil {
					t.Error(err)
					return
				}
				request.Header.Set("Authorization", "Bearer fixture-token-carol")
				response, err := http.DefaultClient.Do(request)
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
			}()
		}
		group.Wait()
		section := f.registrationState().observationSnapshot()
		if section.RequestCount != 50 {
			t.Fatalf("concurrent observation count=%d want 50", section.RequestCount)
		}
		seen := map[int]bool{}
		for _, observation := range section.Requests {
			if seen[observation.Ordinal] {
				t.Fatalf("concurrent ordinal %d was reused", observation.Ordinal)
			}
			seen[observation.Ordinal] = true
			if observation.Claim != watchNativeClaimNull {
				t.Fatalf("concurrent claim shape=%s", observation.Claim)
			}
		}
	})
}

// The diagnostic tee must bound its real backing store, not just len(prefix),
// and must never confuse a full diagnostic prefix with a short/error transport
// write. Forwarded bytes are still the exact handler bytes.
func TestWatchNativeClaimTeeBoundsRealBackingAndSeparatesCauses(t *testing.T) {
	t.Parallel()
	const limit = watchNativeObservationResponseLimit
	writer := &watchNativeShortWriter{short: -1}
	tee := &watchNativeClaimTee{ResponseWriter: writer, limit: limit, status: http.StatusOK}
	chunk := bytes.Repeat([]byte("x"), 1024)
	writes := limit/1024 + 32
	for i := 0; i < writes; i++ {
		if _, err := tee.Write(chunk); err != nil {
			t.Fatal(err)
		}
		if len(tee.prefix) > limit || cap(tee.prefix) > limit {
			t.Fatalf("diagnostic prefix len=%d cap=%d exceeds %d", len(tee.prefix), cap(tee.prefix), limit)
		}
	}
	if len(tee.prefix) != limit || cap(tee.prefix) > limit {
		t.Fatalf("many small writes retained len=%d cap=%d", len(tee.prefix), cap(tee.prefix))
	}
	if !tee.truncated || tee.shortWrite {
		t.Fatalf("diagnostic truncation conflated with transport: truncated=%t shortWrite=%t", tee.truncated, tee.shortWrite)
	}
	if writer.body.Len() != writes*len(chunk) {
		t.Fatalf("forwarded bytes=%d want %d", writer.body.Len(), writes*len(chunk))
	}
	if shape := watchNativeClaimShapeFor(tee.status, tee.truncated, tee.shortWrite, tee.writeErr, tee.prefix); shape != watchNativeClaimUnknown {
		t.Fatalf("oversized response shape=%s", shape)
	}

	writer = &watchNativeShortWriter{short: -1}
	tee = &watchNativeClaimTee{ResponseWriter: writer, limit: limit, status: http.StatusOK}
	oversized := bytes.Repeat([]byte("y"), limit+4096)
	n, err := tee.Write(oversized)
	if err != nil || n != len(oversized) {
		t.Fatalf("oversized single write n=%d err=%v", n, err)
	}
	if len(tee.prefix) != limit || cap(tee.prefix) > limit || !tee.truncated || tee.shortWrite {
		t.Fatalf("oversized single write len=%d cap=%d truncated=%t shortWrite=%t", len(tee.prefix), cap(tee.prefix), tee.truncated, tee.shortWrite)
	}

	body := []byte(`{"claim":{"id":"fixture-claim-object"}}`)
	writer = &watchNativeShortWriter{short: 3}
	tee = &watchNativeClaimTee{ResponseWriter: writer, limit: limit, status: http.StatusOK}
	if n, err := tee.Write(body); err != nil || n != 3 {
		t.Fatalf("short write n=%d err=%v", n, err)
	}
	if !tee.shortWrite || tee.truncated || tee.writeErr != nil {
		t.Fatalf("short write misclassified: truncated=%t shortWrite=%t writeErr=%v", tee.truncated, tee.shortWrite, tee.writeErr)
	}
	if shape := watchNativeClaimShapeFor(tee.status, tee.truncated, tee.shortWrite, tee.writeErr, tee.prefix); shape != watchNativeClaimUnknown {
		t.Fatalf("short write shape=%s", shape)
	}

	writer = &watchNativeShortWriter{short: -1, err: errors.New("fixture transport failure")}
	tee = &watchNativeClaimTee{ResponseWriter: writer, limit: limit, status: http.StatusOK}
	if _, err := tee.Write(body); err == nil || tee.writeErr == nil {
		t.Fatal("transport write error was not recorded")
	}
	if tee.truncated {
		t.Fatal("transport write error was reported as diagnostic truncation")
	}
	if shape := watchNativeClaimShapeFor(tee.status, tee.truncated, tee.shortWrite, tee.writeErr, tee.prefix); shape != watchNativeClaimUnknown {
		t.Fatalf("transport error shape=%s", shape)
	}

	writer = &watchNativeShortWriter{short: -1}
	tee = &watchNativeClaimTee{ResponseWriter: writer, limit: limit, status: http.StatusOK}
	tee.WriteHeader(http.StatusTeapot)
	if n, err := tee.Write(body); err != nil || n != len(body) {
		t.Fatalf("exact forwarding n=%d err=%v", n, err)
	}
	if writer.status != http.StatusTeapot || !bytes.Equal(writer.body.Bytes(), body) || tee.truncated || tee.shortWrite {
		t.Fatalf("exact forwarding status=%d bytes=%d", writer.status, writer.body.Len())
	}
	if shape := watchNativeClaimShapeFor(tee.status, tee.truncated, tee.shortWrite, tee.writeErr, tee.prefix); shape != watchNativeClaimUnknown {
		t.Fatalf("non-200 shape=%s", shape)
	}
}

type watchNativeShortWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
	short  int
	err    error
}

func (w *watchNativeShortWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *watchNativeShortWriter) WriteHeader(code int) { w.status = code }

func (w *watchNativeShortWriter) Write(body []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n := len(body)
	if w.short >= 0 && w.short < n {
		n = w.short
	}
	w.body.Write(body[:n])
	return n, nil
}

// Bounds must never influence traffic or proof, the scalar latest failure must
// survive saturation, and the existing checker must remain the sole verdict
// authority for the 50s boundary.
func TestWatchNativeRegistrationObservationBoundsAndFailureTuple(t *testing.T) {
	t.Run("request-bound-and-runner-slots", func(t *testing.T) {
		state := &watchNativeRegistrations{}
		start := time.Unix(0, 0)
		for i := 0; i < 300; i++ {
			runner := fmt.Sprintf("runner-%02d-canary", i%40)
			state.mu.Lock()
			token := state.observation.begin(watchNativeObservationRegister, "bob", runner, start.Add(time.Duration(i)*time.Millisecond))
			state.observation.finish(token, http.StatusOK, true, true, 0, watchNativeDeadlineNone, "", start.Add(time.Duration(i)*time.Millisecond+time.Millisecond), false, false)
			state.mu.Unlock()
		}
		section := state.observationSnapshot()
		if section.RequestCount != watchNativeObservationRequestLimit || len(section.Requests) != watchNativeObservationRequestLimit {
			t.Fatalf("request bound retained=%d", section.RequestCount)
		}
		if section.DroppedRequests != 300-watchNativeObservationRequestLimit {
			t.Fatalf("request dropped=%d", section.DroppedRequests)
		}
		if section.RunnerSlotsUsed != watchNativeObservationRunnerSlots || section.RunnerSlotsUnavailable != 56 {
			t.Fatalf("runner slots used=%d unavailable=%d", section.RunnerSlotsUsed, section.RunnerSlotsUnavailable)
		}
		state.mu.Lock()
		first := state.observation.begin(watchNativeObservationRegister, "bob", "runner-00-canary", start)
		again := state.observation.begin(watchNativeObservationRegister, "bob", "runner-00-canary", start)
		state.mu.Unlock()
		if first.runnerOrdinal == 0 || first.runnerOrdinal != again.runnerOrdinal {
			t.Fatalf("same runner ordinal was not reused: %d/%d", first.runnerOrdinal, again.runnerOrdinal)
		}
	})
	t.Run("failed-proof-bound-and-latest", func(t *testing.T) {
		state := &watchNativeRegistrations{}
		for i := 1; i <= 40; i++ {
			proof, changed := state.observation.recordFailed(watchNativeFailedProof{
				FailedOrdinal: i, Owner: "bob", Stage: watchNativeStageNoSuccess,
				Predicate: "no_accepted_same_match_registration", BoundMS: watchNativeRegistrationBound.Milliseconds(),
			})
			if !changed || proof.Rejections != 1 {
				t.Fatalf("fresh failed proof %d changed=%t rejections=%d", i, changed, proof.Rejections)
			}
		}
		section := state.observationSnapshot()
		if section.FailedCount != watchNativeObservationFailedLimit || len(section.FailedProofs) != watchNativeObservationFailedLimit {
			t.Fatalf("failed proof bound retained=%d", section.FailedCount)
		}
		if section.FailedDropped != 40-watchNativeObservationFailedLimit {
			t.Fatalf("failed proof dropped=%d", section.FailedDropped)
		}
		if section.LatestFailedProof == nil || section.LatestFailedProof.FailedOrdinal != 40 {
			t.Fatalf("scalar latest failed proof did not survive saturation: %+v", section.LatestFailedProof)
		}
		proof, changed := state.observation.recordFailed(watchNativeFailedProof{
			FailedOrdinal: 40, Owner: "bob", Stage: watchNativeStageReady, Predicate: "recovery_over_bound",
			BoundMS: watchNativeRegistrationBound.Milliseconds(),
		})
		if !changed || proof.Predicate != "recovery_over_bound" || proof.Rejections != 2 ||
			proof.FirstPredicate != "no_accepted_same_match_registration" {
			t.Fatalf("failed proof refresh=%+v changed=%t", proof, changed)
		}
		if _, changed = state.observation.recordFailed(watchNativeFailedProof{
			FailedOrdinal: 40, Owner: "bob", Stage: watchNativeStageReady, Predicate: "recovery_over_bound",
			BoundMS: watchNativeRegistrationBound.Milliseconds(),
		}); changed {
			t.Fatal("unchanged failed proof was reported for repeated logging")
		}
		if latest := state.observationSnapshot().LatestFailedProof; latest == nil || latest.Predicate != "recovery_over_bound" {
			t.Fatalf("latest failed proof=%+v", latest)
		}
	})
	t.Run("actual-tuple-boundaries", func(t *testing.T) {
		evidence := watchNativeRegistrationTestEvidence()
		evidence.RunAvailable, evidence.RunnerAvailable = true, true
		for i := range evidence.Attempts {
			if evidence.Attempts[i].Status == http.StatusOK {
				evidence.Attempts[i].Ordinal = 5
			}
		}
		decoy := watchNativeRegistrationEvent{
			Runner: "fixture-runner-same-owner", Owner: "bob", RequestHash: evidence.Failed.RequestHash,
			Started: evidence.Failed.Started.Add(14 * time.Second), ResponseEnded: evidence.Failed.Started.Add(14*time.Second + 10*time.Millisecond),
			Status: http.StatusOK, Accepted: true, Forwarded: true, Ordinal: 99,
		}
		evidence.Attempts = append(evidence.Attempts, decoy)
		failed := &watchNativeRegistrationAttempt{
			runner: evidence.Failed.Runner, owner: evidence.Failed.Owner, started: evidence.Failed.Started,
			ordinal: 7, runnerOrdinal: 2,
		}
		origin := evidence.Failed.Started.Add(-time.Second)
		if _, err := watchNativeRegistrationProofFor(evidence); err != nil {
			t.Fatalf("base evidence should satisfy the existing checker: %v", err)
		}
		for i := range evidence.Processes[0].Entries {
			if evidence.Processes[0].Entries[i].Message == "watch_job_completed" {
				evidence.Processes[0].Entries[i].At = evidence.Failed.Started.Add(watchNativeRegistrationBound + time.Millisecond)
			}
		}
		_, checkerErr := watchNativeRegistrationProofFor(evidence)
		if checkerErr == nil {
			t.Fatal("over-bound evidence satisfied the existing checker")
		}
		proof := watchNativeFailedProofFrom(origin, failed, evidence, watchNativeStageReady, checkerErr)
		if proof.Predicate != "recovery_over_bound" || proof.BoundMS != 50000 || proof.RecoveryMS != 50001 || proof.RegisterEndMS != 15040 {
			t.Fatalf("tuple predicate/bounds=%+v", proof)
		}
		if proof.FailedStatus != http.StatusServiceUnavailable || proof.FailedAccepted || proof.FailedForwarded {
			t.Fatalf("failed subject changed by a later success: %+v", proof)
		}
		if !proof.SuccessAvailable || !proof.SuccessAccepted || !proof.SuccessForwarded {
			t.Fatalf("success subject not reported separately: %+v", proof)
		}
		if !proof.AttemptsAvailable {
			t.Fatalf("known attempt count was not marked available: %+v", proof)
		}
		if !proof.ObservationOnly || proof.FailedOrdinal != 7 || proof.RunnerOrdinal != 2 || proof.Owner != "bob" || proof.Attempts != 2 || proof.Deadlines != 1 {
			t.Fatalf("tuple identity=%+v", proof)
		}
		if !proof.SuccessAvailable || !proof.ProcessBound || !proof.LifetimeUnique || !proof.ClaimAvailable || !proof.CompletionAvailable {
			t.Fatalf("tuple availability=%+v", proof)
		}
		if !proof.RunAvailable || !proof.RunnerAvailable || !proof.ScopeAvailable || !proof.CapabilityAvailable ||
			!proof.RunMatch || !proof.RunnerMatch || !proof.ScopeMatch || !proof.CapabilityMatch {
			t.Fatalf("tuple equality=%+v", proof)
		}
		if proof.SuccessOrdinal != 5 {
			t.Fatalf("tuple substituted same-owner runner success ordinal=%d", proof.SuccessOrdinal)
		}
		if after, err := watchNativeRegistrationProofFor(evidence); err == nil || err.Error() != checkerErr.Error() || after.Verified {
			t.Fatal("recording the diagnostic tuple changed the checker verdict")
		}
		exact := watchNativeRegistrationTestEvidence()
		for i := range exact.Processes[0].Entries {
			if exact.Processes[0].Entries[i].Message == "watch_job_completed" {
				exact.Processes[0].Entries[i].At = exact.Failed.Started.Add(watchNativeRegistrationBound)
			}
		}
		if _, err := watchNativeRegistrationProofFor(exact); err != nil {
			t.Fatalf("exactly %s must remain accepted by the existing checker: %v", watchNativeRegistrationBound, err)
		}
	})
	t.Run("availability-transitions", func(t *testing.T) {
		failedFor := func(evidence watchNativeRegistrationEvidence) *watchNativeRegistrationAttempt {
			return &watchNativeRegistrationAttempt{
				runner: evidence.Failed.Runner, owner: evidence.Failed.Owner,
				started: evidence.Failed.Started, ordinal: 3, runnerOrdinal: 1,
			}
		}
		checkerError := func(t *testing.T, evidence watchNativeRegistrationEvidence) error {
			t.Helper()
			_, err := watchNativeRegistrationProofFor(evidence)
			if err == nil {
				t.Fatal("mutated evidence satisfied the existing checker")
			}
			return err
		}

		noSuccess := watchNativeRegistrationTestEvidence()
		noSuccess.Attempts = noSuccess.Attempts[:1]
		noSuccess.Processes = nil
		noSuccessErr := checkerError(t, noSuccess)
		noSuccessProof := watchNativeFailedProofFrom(noSuccess.Failed.Started, failedFor(noSuccess), noSuccess, watchNativeStageNoSuccess, noSuccessErr)
		if noSuccessProof.Predicate != "no_accepted_same_match_registration" {
			t.Fatalf("no-success predicate=%s", noSuccessProof.Predicate)
		}
		if noSuccessProof.SuccessAvailable || noSuccessProof.AttemptsAvailable || noSuccessProof.Attempts != 0 {
			t.Fatalf("attempts were reported as known without a matching success: %+v", noSuccessProof)
		}
		if noSuccessProof.RegisterEndMS != 0 || noSuccessProof.SuccessStartMS != 0 || noSuccessProof.SuccessEndMS != 0 ||
			noSuccessProof.SuccessAccepted || noSuccessProof.SuccessForwarded {
			t.Fatalf("success timing/acceptance was invented: %+v", noSuccessProof)
		}
		if noSuccessProof.ProcessBound || noSuccessProof.ClaimAvailable || noSuccessProof.CompletionAvailable ||
			noSuccessProof.RecoveryMS != 0 || noSuccessProof.ClaimMS != 0 || noSuccessProof.CompletionMS != 0 {
			t.Fatalf("completion was reported without a unique process and success: %+v", noSuccessProof)
		}

		noProcess := watchNativeRegistrationTestEvidence()
		noProcess.Processes = nil
		noProcessErr := checkerError(t, noProcess)
		noProcessProof := watchNativeFailedProofFrom(noProcess.Failed.Started, failedFor(noProcess), noProcess, watchNativeStageNoProcess, noProcessErr)
		if noProcessProof.Predicate != "process_not_bound" || noProcessProof.ProcessBound || noProcessProof.LifetimeKnown {
			t.Fatalf("no-process tuple=%+v", noProcessProof)
		}
		if !noProcessProof.SuccessAvailable || !noProcessProof.AttemptsAvailable {
			t.Fatalf("known success/attempts were lost without a process: %+v", noProcessProof)
		}
		if noProcessProof.ClaimAvailable || noProcessProof.CompletionAvailable || noProcessProof.RecoveryMS != 0 {
			t.Fatalf("completion was reported without a unique process: %+v", noProcessProof)
		}

		noCompletion := watchNativeRegistrationTestEvidence()
		noCompletion.Processes[0].Entries = noCompletion.Processes[0].Entries[:2]
		noCompletionErr := checkerError(t, noCompletion)
		noCompletionProof := watchNativeFailedProofFrom(noCompletion.Failed.Started, failedFor(noCompletion), noCompletion, watchNativeStageNoCompletion, noCompletionErr)
		if noCompletionProof.Predicate != "no_post_success_claim_completion" ||
			!noCompletionProof.ProcessBound || !noCompletionProof.LifetimeUnique {
			t.Fatalf("no-completion tuple=%+v", noCompletionProof)
		}
		if noCompletionProof.ClaimAvailable || noCompletionProof.CompletionAvailable ||
			noCompletionProof.RecoveryMS != 0 || noCompletionProof.ClaimMS != 0 || noCompletionProof.CompletionMS != 0 {
			t.Fatalf("completion timing was invented: %+v", noCompletionProof)
		}
	})
	t.Run("predicate-projection-from-checker", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(*watchNativeRegistrationEvidence)
			want   string
		}{
			{"missing-deadline", func(e *watchNativeRegistrationEvidence) { e.Failed.Deadlines = 0 }, "missing_deadline"},
			{"no-accepted-success", func(e *watchNativeRegistrationEvidence) { e.Attempts = e.Attempts[:1] }, "no_accepted_same_match_registration"},
			{"retry-cadence", func(e *watchNativeRegistrationEvidence) {
				extra := make([]watchNativeRegistrationEvent, 0, 10)
				for i := 1; i <= 10; i++ {
					extra = append(extra, watchNativeRegistrationEvent{
						Runner: e.Failed.Runner, Owner: e.Failed.Owner, RequestHash: e.Failed.RequestHash,
						Started: e.Failed.Started.Add(time.Duration(i) * time.Second),
						Status:  http.StatusServiceUnavailable,
					})
				}
				e.Attempts = append([]watchNativeRegistrationEvent{e.Failed}, append(extra, e.Attempts[1])...)
			}, "retry_cadence"},
			{"process-not-bound", func(e *watchNativeRegistrationEvidence) { e.Processes = nil }, "process_not_bound"},
			{"process-lifetime-not-unique", func(e *watchNativeRegistrationEvidence) {
				e.Processes[0].Entries = append([]watchNativeProcessEntry{{At: e.Failed.Started.Add(-time.Second), Message: "watch_runner_started"}}, e.Processes[0].Entries...)
			}, "process_lifetime_not_unique"},
			{"no-post-success-claim-completion", func(e *watchNativeRegistrationEvidence) {
				e.Processes[0].Entries = e.Processes[0].Entries[:2]
			}, "no_post_success_claim_completion"},
			{"durable-run-mismatch", func(e *watchNativeRegistrationEvidence) { e.Run.ID = strings.Repeat("e", 64) }, "durable_run_mismatch"},
			{"durable-runner-mismatch", func(e *watchNativeRegistrationEvidence) { e.Runner.ID = "fixture-other-runner" }, "durable_runner_mismatch"},
			{"recovery-over-bound", func(e *watchNativeRegistrationEvidence) {
				for i := range e.Processes[0].Entries {
					if e.Processes[0].Entries[i].Message == "watch_job_completed" {
						e.Processes[0].Entries[i].At = e.Failed.Started.Add(watchNativeRegistrationBound + time.Second)
					}
				}
			}, "recovery_over_bound"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				evidence := watchNativeRegistrationTestEvidence()
				tc.mutate(&evidence)
				_, checkerErr := watchNativeRegistrationProofFor(evidence)
				if checkerErr == nil {
					t.Fatal("mutated evidence satisfied the existing checker")
				}
				failed := &watchNativeRegistrationAttempt{
					runner: evidence.Failed.Runner, owner: evidence.Failed.Owner,
					started: evidence.Failed.Started, ordinal: 4, runnerOrdinal: 1,
				}
				proof := watchNativeFailedProofFrom(evidence.Failed.Started, failed, evidence, watchNativeStageReady, checkerErr)
				if proof.Predicate != tc.want {
					t.Fatalf("checker error %v projected to %s want %s", checkerErr, proof.Predicate, tc.want)
				}
				if proof.Predicate == "unknown" {
					t.Fatal("modelled checker error fell through to the unknown predicate")
				}
			})
		}
		if got := watchNativeFailedPredicate(errors.New("unmodelled fixture error")); got != "unknown" {
			t.Fatalf("unmodelled error predicate=%s", got)
		}
	})
	t.Run("fixed-origin-never-moves-backwards", func(t *testing.T) {
		state := &watchNativeRegistrations{}
		base := time.Unix(1000, 0)
		state.mu.Lock()
		first := state.observation.begin(watchNativeObservationClaim, "bob", "fixture-runner-bob-one", base)
		state.observation.finish(first, http.StatusOK, true, true, 0, watchNativeDeadlineNone, watchNativeClaimNull, base.Add(5*time.Second), false, false)
		state.mu.Unlock()
		before := state.observationSnapshot()
		// A concurrent request captured its timestamp before the first request
		// reached the lock but was admitted afterwards. It must not move the
		// shared origin backwards or change the earlier elapsed values.
		state.mu.Lock()
		late := state.observation.begin(watchNativeObservationClaim, "bob", "fixture-runner-bob-one", base.Add(-2*time.Second))
		state.observation.finish(late, http.StatusOK, true, true, 0, watchNativeDeadlineNone, watchNativeClaimNull, base.Add(time.Second), false, false)
		origin := state.observation.origin
		state.mu.Unlock()
		after := state.observationSnapshot()
		if origin != base {
			t.Fatalf("observation origin moved: got %s want %s", origin, base)
		}
		if after.Requests[0] != before.Requests[0] {
			t.Fatalf("already-projected elapsed values changed: %+v -> %+v", before.Requests[0], after.Requests[0])
		}
		lateEntry := after.Requests[1]
		if lateEntry.StartMS != 0 || lateEntry.EndMS != 1000 || lateEntry.DurationMS != 1000 {
			t.Fatalf("late-admitted earlier-start request elapsed=%+v", lateEntry)
		}
	})
	t.Run("pending-to-late-bound-with-saturated-buffers", func(t *testing.T) {
		state := &watchNativeRegistrations{}
		start := time.Unix(0, 0)
		for i := 0; i < 300; i++ {
			state.mu.Lock()
			token := state.observation.begin(watchNativeObservationClaim, "bob", "fixture-runner-bob-one", start)
			state.observation.finish(token, http.StatusOK, true, true, 0, watchNativeDeadlineNone, watchNativeClaimNull, start.Add(time.Millisecond), false, false)
			state.mu.Unlock()
		}
		first, changed := state.observation.recordFailed(watchNativeFailedProof{
			FailedOrdinal: 7, Owner: "bob", Stage: watchNativeStageNoCompletion, Predicate: "none",
		})
		if !changed || first.FirstPredicate != "none" {
			t.Fatalf("pending snapshot=%+v changed=%t", first, changed)
		}
		late, changed := state.observation.recordFailed(watchNativeFailedProof{
			FailedOrdinal: 7, Owner: "bob", Stage: watchNativeStageReady, Predicate: "recovery_over_bound",
			BoundMS: watchNativeRegistrationBound.Milliseconds(),
		})
		if !changed || late.Predicate != "recovery_over_bound" || late.FirstPredicate != "none" {
			t.Fatalf("late-bound snapshot=%+v changed=%t", late, changed)
		}
		section := state.observationSnapshot()
		if section.LatestFailedProof == nil || section.LatestFailedProof.Predicate != "recovery_over_bound" {
			t.Fatalf("late-bound rejection was lost: %+v", section.LatestFailedProof)
		}
		if section.RequestCount != watchNativeObservationRequestLimit {
			t.Fatalf("saturated request buffer changed: %d", section.RequestCount)
		}
	})
}

func nativeRegistrationLogBytes(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, (1<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 1<<20 {
		return nil, errors.New("registration process log exceeds bounded read")
	}
	return data, nil
}
func TestWatchNativeRegistrationLogSetFailsClosed(t *testing.T) {
	t.Run("complete", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "bob"), 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "bob", "runner-1.log")
		if err := os.WriteFile(path, []byte(`{"time":"2026-10-24T15:10:15Z","msg":"watch_run_claimed","run":"run-1","fence":7}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		f := &watchNativeFixture{dir: dir}
		logs := f.registrationProcessLogs("bob")
		if len(logs) != 1 || logs[0].Path != path || len(logs[0].Entries) != 1 {
			t.Fatal("complete process evidence lost")
		}
		entry := logs[0].Entries[0]
		if entry.Message != "watch_run_claimed" || entry.Run != "run-1" || entry.Fence != 7 || !entry.At.Equal(time.Date(2026, 10, 24, 15, 10, 15, 0, time.UTC)) {
			t.Fatal("process evidence changed")
		}
	})
	for _, kind := range []string{"oversized", "scanner", "unreadable", "malformed", "timestamp", "too_many"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "bob"), 0700); err != nil {
				t.Fatal(err)
			}
			first := `{"time":"2026-10-24T15:10:15Z","msg":"watch_coordinator_unavailable","code":"REGISTRATION_UNAVAILABLE"}` + "\n"
			if err := os.WriteFile(filepath.Join(dir, "bob", "runner-1.log"), []byte(first), 0600); err != nil {
				t.Fatal(err)
			}
			other := filepath.Join(dir, "bob", "runner-2.log")
			var err error
			switch kind {
			case "oversized":
				err = os.WriteFile(other, bytes.Repeat([]byte("x"), (1<<20)+1), 0600)
			case "scanner":
				err = os.WriteFile(other, bytes.Repeat([]byte("x"), 128<<10), 0600)
			case "malformed":
				err = os.WriteFile(other, []byte("not-json\n"), 0600)
			case "timestamp":
				err = os.WriteFile(other, []byte(`{"time":"invalid","msg":"watch_run_claimed"}`+"\n"), 0600)
			case "too_many":
				for i := 2; i <= 33; i++ {
					err = os.WriteFile(filepath.Join(dir, "bob", fmt.Sprintf("runner-%d.log", i)), []byte(first), 0600)
					if err != nil {
						break
					}
				}
			case "unreadable":
				err = os.Symlink(filepath.Join(dir, "missing"), other)
			}
			if err != nil {
				t.Fatal(err)
			}
			f := &watchNativeFixture{dir: dir}
			if f.registrationProcessLogs("bob") != nil {
				t.Fatal("incomplete owner log set certified unique process")
			}
		})
	}
	if _, err := nativeRegistrationLogBytes(bytes.NewReader(bytes.Repeat([]byte("x"), (1<<20)+1))); err == nil {
		t.Fatal("growth beyond initial size bound was accepted")
	}
}
