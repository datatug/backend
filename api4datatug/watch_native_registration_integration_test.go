//go:build integration

package api4datatug

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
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
	Runner, Owner             string
	Revision                  int64
	TelegramBotID, SourceHash string
	Scope                     watch.Scope
	Capabilities              []string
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
	outcome                                 watchNativeRegistrationOutcome
	admission                               watchNativeAdmissionRequestObservation
	status                                  int
	accepted, forwarded                     bool
	responseEnded                           time.Time
}

type watchNativeRegistrations struct {
	mu          sync.Mutex
	attempts    []*watchNativeRegistrationAttempt
	controlUsed atomic.Bool
}

type watchNativeRegistrationEvent struct {
	Correlation, Runner, Owner, RequestHash string
	Started, ResponseEnded                  time.Time
	Status                                  int
	Accepted, Forwarded                     bool
	Deadlines                               int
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
}

type watchNativeRegistrationProof struct {
	ProofKind                    string `json:"proofKind"`
	FailedCommitState            string `json:"failedCommitState,omitempty"`
	RegistrationSDKControlCredit int    `json:"registrationSDKControlCredit"`
	FinishRunControlCredit       int    `json:"finishRunControlCredit"`
	Control                      string `json:"control,omitempty"`
	FreshAdmission               bool   `json:"freshAdmission,omitempty"`
	Correlation                  string `json:"correlation"`
	RunnerID                     string `json:"runnerID"`
	Owner                        string `json:"owner"`
	RequestHash                  string `json:"requestHash"`
	Deadlines                    int    `json:"deadlines"`
	Attempts                     int    `json:"attempts"`
	RegisterAccepted             bool   `json:"registerAccepted"`
	ProcessBound                 bool   `json:"processBound"`
	RunID                        string `json:"runID"`
	Fence                        int64  `json:"fence"`
	ClaimBeforeCompletion        bool   `json:"claimBeforeCompletion"`
	RunnerRowMatched             bool   `json:"runnerRowMatched"`
	RegisterEndMS                int64  `json:"registerEndMS"`
	RecoveryMS                   int64  `json:"recoveryMS"`
	BoundMS                      int64  `json:"boundMS"`
	Verified                     bool   `json:"verified"`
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
		http.Error(w, "fixture unavailable", http.StatusServiceUnavailable)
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
	var body struct {
		TelegramBotID       string `json:"telegramBotId"`
		TelegramBotUsername string `json:"telegramBotUsername"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	a.outcome.narrow = decoder.Decode(&body) == nil && decoder.Decode(new(any)) == io.EOF && body.TelegramBotID == "" && body.TelegramBotUsername == "" && issuer.TelegramBotID == "" && issuer.Revision > 0
	a.outcome.revision = issuer.Revision
	a.outcome.sourceHash = issuer.SourceHash
	a.outcome.generationStart = f.reconciliationConfig.current()
	a.outcome.control = &f.registrationState().controlUsed
	a.correlation = watchNativeHash([]string{a.runner, a.owner, a.requestHash, fmt.Sprint(a.started.UnixNano())})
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
	state := f.registrationState()
	state.mu.Lock()
	a.status, a.accepted, a.responseEnded, a.forwarded = response.Code, accepted, time.Now(), forwarded
	a.outcome.generationEnd = f.reconciliationConfig.current()
	a.admission.close()
	state.attempts = append(state.attempts, a)
	state.mu.Unlock()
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
		ProofKind: nativeRegistrationSDKKind, RegistrationSDKControlCredit: 1,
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

func (f *watchNativeFixture) registrationEvidence(failed *watchNativeRegistrationAttempt) (watchNativeRegistrationEvidence, bool) {
	state := f.registrationState()
	state.mu.Lock()
	attempts := make([]watchNativeRegistrationEvent, 0, len(state.attempts))
	var failedEvent watchNativeRegistrationEvent
	for _, a := range state.attempts {
		event := watchNativeRegistrationEvent{
			Correlation: a.correlation, Runner: a.runner, Owner: a.owner, RequestHash: a.requestHash,
			Started: a.started, ResponseEnded: a.responseEnded, Status: a.status,
			Accepted: a.accepted, Forwarded: a.forwarded, Deadlines: int(a.deadlineEvents.Load()),
		}
		if nativeRegistrationTerminal(a) {
			event.Deadlines = int(a.outcome.deadlines.Load())
		}
		attempts = append(attempts, event)
		if a == failed {
			failedEvent = event
		}
	}
	state.mu.Unlock()
	success, found := watchNativeRegistrationSuccess(failedEvent, attempts)
	if !found {
		return watchNativeRegistrationEvidence{}, false
	}
	processes := f.registrationProcessLogs(failed.owner)
	process, found := watchNativeRegistrationProcess(failedEvent, processes)
	if !found {
		return watchNativeRegistrationEvidence{}, false
	}
	claim, _, found := watchNativeRegistrationCompletion(process, success.ResponseEnded)
	if !found {
		return watchNativeRegistrationEvidence{}, false
	}
	run, err := f.completionRun(f.ctx, claim.Run)
	if err != nil {
		return watchNativeRegistrationEvidence{}, false
	}
	row, err := f.registrationRunnerRow(f.ctx, failed.runner)
	if err != nil {
		return watchNativeRegistrationEvidence{}, false
	}
	return watchNativeRegistrationEvidence{
		Failed: failedEvent, Attempts: attempts, Processes: processes, Run: run, Runner: row,
		ExpectedScope: failed.scope, ExpectedCapabilities: append([]string(nil), failed.capabilities...),
		Bound: watchNativeRegistrationBound,
	}, true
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
			if nativeRegistrationTerminal(a) && nativeRegistrationCapture(a, true) {
				failures = append(failures, a)
				continue
			}
			state.mu.Unlock()
			f.t.Fatal("registration deadline outside the actual RegisterRunner SDK commit/retry stage cannot acquire recovery proof")
		}
	}
	state.mu.Unlock()
	sort.Slice(failures, func(i, j int) bool { return failures[i].started.Before(failures[j].started) })
	proofs := []watchNativeRegistrationProof{}
	controlProofs := 0
	for _, failed := range failures {
		reported := false
		f.wait("exact same-process registration recovery within the existing fixture wait", func() bool {
			evidence, ready := f.registrationEvidence(failed)
			if !ready {
				return false
			}
			if nativeRegistrationTerminal(failed) {
				if err := f.registrationOutcomeEligibility(failed, evidence); err != nil {
					return false
				}
			}
			if _, err := watchNativeRegistrationProofFor(evidence); err != nil {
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
		if nativeRegistrationTerminal(failed) {
			if err := f.registrationOutcomeEligibility(failed, evidence); err != nil {
				f.t.Fatal("registration outcome evidence changed after verification")
			}
			proof.ProofKind = nativeRegistrationOutcomeKind
			proof.RegistrationSDKControlCredit = 0
			proof.FailedCommitState = "unknown"
			proof.FreshAdmission = true
			proof.Control = "natural"
			if failed.outcome.injected.Load() {
				if failed.outcome.terminal.Commits != 0 || failed.outcome.terminal.Callbacks != 1 {
					f.t.Fatal("registration control was not before any Commit")
				}
				proof.Control = "precommit_quota_positive"
				controlProofs++
			}
		}
		f.t.Logf("WATCH_NATIVE_REGISTRATION correlation=%s runner=%s run=%s fence=%d attempts=%d deadlines=%d registerEndMS=%d recoveryMS=%d", proof.Correlation, proof.RunnerID, proof.RunID, proof.Fence, proof.Attempts, proof.Deadlines, proof.RegisterEndMS, proof.RecoveryMS)
		proofs = append(proofs, proof)
	}
	if controlProofs != 1 {
		f.t.Fatal("missing unique actual startup registration quota control")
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
		{"wrongscope", func(e *watchNativeRegistrationEvidence) { e.Runner.Namespace = "other-space" }},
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

const nativeRegistrationOutcomeKind = "registration_outcome_reconciliation"
const nativeRegistrationSDKKind = "registration_sdk_commit_recovery"

type watchNativeRegistrationOutcome struct {
	generationStart, generationEnd uint64
	revision                       int64
	sourceHash                     string
	narrow                         bool
	control                        *atomic.Bool
	injected                       atomic.Bool
	deadlines                      atomic.Int32
	initial                        bool
	initialTx, freshTx             int64
	freshCallback                  uint32
	terminal                       watchNativeAdmissionTxObservation
}

func nativeRegistrationParent(a *watchNativeRegistrationAttempt) *record.Key {
	storage := models4datatug.NewDetectiveDocumentKey(a.scope.Namespace, a.scope.Project, "checks", "watch-root").Parent()
	return record.NewKeyWithParentAndID(storage, "watchCoordinators", watchNativeHash([]string{a.scope.Namespace}))
}
func nativeRegistrationRowKey(a *watchNativeRegistrationAttempt) *record.Key {
	return record.NewKeyWithParentAndID(nativeRegistrationParent(a), "dt_watch_runners", watchNativeHash([]string{a.scope.Namespace, a.scope.Project, a.scope.Environment, a.runner}))
}
func nativeRegistrationQuery(query dal.Query, a *watchNativeRegistrationAttempt) bool {
	q, ok := query.(dal.StructuredQuery)
	if !ok || a == nil || q.From() == nil || len(q.From().Joins()) != 0 || q.Limit() != 102 || q.Offset() != 0 || q.Where() != nil || len(q.OrderBy()) != 0 || len(q.GroupBy()) != 0 || q.Having() != nil || q.StartFrom() != "" || q.StartAfter() != "" || len(q.Columns()) != 0 {
		return false
	}
	from, ok := q.From().Base().(dal.CollectionRef)
	return ok && from.Alias() == "" && from.Name() == "dt_watch_runners" && from.Parent() != nil && from.Parent().String() == nativeRegistrationParent(a).String()
}
func nativeRegistrationTerminal(a *watchNativeRegistrationAttempt) bool {
	return a != nil && a.status == 503 && nativeRegistrationTerminalObservation(a)
}
func nativeRegistrationTerminalObservation(a *watchNativeRegistrationAttempt) bool {
	if a == nil || !a.outcome.narrow || a.outcome.revision < 1 {
		return false
	}
	v := a.outcome.terminal
	op := v.Terminal
	if !v.Frozen || !v.OwnedAtStart || v.Readonly || v.Flags != 0 || v.RequestHash != watchNativeAdmissionHash(a.correlation) || v.TxID <= 0 || v.Callbacks == 0 || v.Callbacks > watchNativeTraceAttemptLimit || v.Callbacks != v.EndedCallbacks || v.Begins != v.Callbacks || v.Commits+1 != v.Callbacks || v.AbortedCommits != v.Commits || v.ReturnCode != codes.DeadlineExceeded || v.Stage != admissionCallbackFailed {
		return false
	}
	for _, code := range v.CallbackCodes[:v.Callbacks-1] {
		if code != codes.OK {
			return false
		}
	}
	return v.CallbackCodes[v.Callbacks-1] == codes.DeadlineExceeded && op.Present && op.Callback == v.Callbacks && op.Operation == 3 && op.Role == 2 && op.Code == codes.DeadlineExceeded && op.KeyHash == sha256.Sum256([]byte(nativeRegistrationParent(a).String()))
}

func TestWatchNativeRegistrationOutcomeQuotaSelector(t *testing.T) {
	a := &watchNativeRegistrationAttempt{runner: "runner", scope: watch.Scope{Namespace: "space", Project: "project", Environment: "uat"}}
	q := dal.From(dal.NewCollectionRef("dt_watch_runners", "", nativeRegistrationParent(a))).NewQuery().Limit(102).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithData(record.NewIncompleteKey("dt_watch_runners", reflect.String, nativeRegistrationParent(a)), map[string]any{})
	})
	if !nativeRegistrationQuery(q, a) {
		t.Fatal("exact physical parent-bound quota selector rejected")
	}
}
func TestWatchNativeRegistrationOutcomeTerminalContract(t *testing.T) {
	a := &watchNativeRegistrationAttempt{runner: "runner", scope: watch.Scope{Namespace: "space", Project: "project", Environment: "uat"}, correlation: strings.Repeat("a", 64), status: 503}
	a.outcome.narrow = true
	a.outcome.revision = 1
	a.outcome.terminal = watchNativeAdmissionTxObservation{RequestHash: watchNativeAdmissionHash(a.correlation), TxID: 1, Frozen: true, OwnedAtStart: true, Begins: 3, Callbacks: 3, EndedCallbacks: 3, Commits: 2, AbortedCommits: 2, Stage: admissionCallbackFailed, ReturnCode: codes.DeadlineExceeded, Terminal: watchNativeFailedOperation{Present: true, Operation: 3, Role: 2, Callback: 3, Code: codes.DeadlineExceeded, KeyHash: sha256.Sum256([]byte(nativeRegistrationParent(a).String()))}}
	a.outcome.terminal.CallbackCodes[2] = codes.DeadlineExceeded
	if !nativeRegistrationTerminal(a) {
		t.Fatal("two logical aborts then terminal quota read rejected")
	}
}

// Private registration association uses the same fixed transaction/request slots.
func nativeRegistrationStack(method string) bool {
	var pcs [watchNativeTraceFrameLimit]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	for {
		f, more := frames.Next()
		if f.Function == method {
			return true
		}
		if !more {
			return false
		}
	}
}

const nativeRegisterMethod = "github.com/datatug/datatug-cli/pkg/watch.(*Store).RegisterRunner"
const nativeRunnerAuthMethod = "github.com/datatug/backend/facade4datatug.(*CloudWatchService).runnerInTx"

func (trace *watchNativeTxTrace) requestObservation() *watchNativeAdmissionRequestObservation {
	if trace.admissionRequest != nil {
		return &trace.admissionRequest.admission
	}
	if trace.registrationAttempt != nil {
		return &trace.registrationAttempt.admission
	}
	return nil
}
func (trace *watchNativeTxTrace) registrationGet(ctx context.Context, row record.Record, read func() error) error {
	a := trace.registrationAttempt
	if a == nil {
		return read()
	}
	auth := row.Key().String() == record.NewKeyWithParentAndID(nativeRegistrationParent(a).Parent(), "watchRunnerEnrollments", a.runner).String() && nativeRegistrationStack(nativeRunnerAuthMethod)
	canonical := trace.registrationStore && row.Key().String() == nativeRegistrationRowKey(a).String() && nativeRegistrationStack(nativeRegisterMethod)
	err := read()
	trace.db.metrics.diagnosticMu.Lock()
	defer trace.db.metrics.diagnosticMu.Unlock()
	if trace.admission.Frozen {
		trace.admissionTaintLocked(admissionLate)
		return err
	}
	if auth && err == nil {
		grant, ok := row.Data().(*facade4datatug.WatchRunnerEnrollment)
		valid := ok && grant.ID == a.runner && grant.OwnerID == a.owner && grant.Scope == a.scope && grant.Environment == a.scope.Environment && grant.Revision == a.outcome.revision && !grant.Revoked && grant.TelegramBotID == "" && watchNativeHash(grant.SourceIDs) == a.outcome.sourceHash && sameWatchNativeCapabilities(grant.Capabilities, a.capabilities)
		if valid {
			trace.registrationAuth = true
		} else {
			trace.admissionTaintLocked(admissionUnknown)
		}
	}
	if canonical && trace.registrationAuth && (err == nil || record.IsNotFound(err)) {
		trace.registrationCanonical = true
		trace.registrationAbsent = record.IsNotFound(err)
	}
	return err
}

type watchNativeQuotaReader struct {
	trace    *watchNativeTxTrace
	callback uint32
	done     bool
}

func (trace *watchNativeTxTrace) registrationQuery(query dal.Query) *watchNativeQuotaReader {
	a := trace.registrationAttempt
	if a == nil || !trace.registrationStore {
		return nil
	}
	m := trace.db.metrics
	m.diagnosticMu.Lock()
	defer m.diagnosticMu.Unlock()
	if !nativeRegistrationStack(nativeRegisterMethod) || !nativeRegistrationQuery(query, a) || !trace.registrationAuth || !trace.registrationCanonical || !trace.registrationAbsent || trace.registrationReader || trace.admission.Stage != admissionCallbackActive {
		trace.admissionTaintLocked(admissionUnknown)
		return nil
	}
	trace.registrationReader = true
	return &watchNativeQuotaReader{trace: trace, callback: uint32(trace.attempt)}
}
func (q *watchNativeQuotaReader) next(read func() error) error {
	trace := q.trace
	a := trace.registrationAttempt
	m := trace.db.metrics
	m.diagnosticMu.Lock()
	valid := !q.done && !trace.admission.Frozen && trace.admission.Stage == admissionCallbackActive && q.callback == uint32(trace.attempt) && trace.registrationAuth && trace.registrationAbsent && trace.registrationCanonical
	if !valid {
		trace.admissionTaintLocked(admissionOrder)
	}
	inject := valid && a.outcome.narrow && trace.attempt == 1 && trace.admission.Commits == 0 && a.outcome.initial && m.fixturePhase.Load() == 1 && a.outcome.control != nil && a.outcome.control.CompareAndSwap(false, true)
	m.diagnosticMu.Unlock()
	var err error
	if inject {
		a.outcome.injected.Store(true)
		err = status.Error(codes.DeadlineExceeded, "native controlled registration quota unavailable")
	} else {
		err = read()
	}
	m.diagnosticMu.Lock()
	defer m.diagnosticMu.Unlock()
	if err != nil {
		q.done = true
	}

	return err
}
func (trace *watchNativeTxTrace) freezeRegistration(value watchNativeAdmissionTxObservation) {
	a := trace.registrationAttempt
	if a == nil {
		return
	}
	if value.Readonly {
		if value.ReturnCode == codes.OK && trace.registrationAuth {
			a.outcome.initial = true
			a.outcome.initialTx = value.TxID
		}
		return
	}
	a.outcome.freshTx = 0
	a.outcome.freshCallback = 0
	if value.ReturnCode == codes.OK && trace.registrationStore && trace.registrationAuth && trace.registrationCanonical && value.Callbacks > 0 && value.Callbacks <= watchNativeTraceAttemptLimit && value.Callbacks == value.EndedCallbacks && value.CallbackCodes[value.Callbacks-1] == codes.OK {
		a.outcome.freshTx = value.TxID
		a.outcome.freshCallback = value.Callbacks
	}
	if value.Terminal.Present {
		a.outcome.terminal = value
		if nativeRegistrationTerminalObservation(a) {
			a.outcome.deadlines.Add(1)
		}
	}
}
func nativeRegistrationCapture(a *watchNativeRegistrationAttempt, failed bool) bool {
	if a == nil || !a.outcome.narrow || !a.outcome.initial || a.outcome.initialTx <= 0 {
		return false
	}
	r := a.admission.view()
	if !r.Closed || r.Flags & ^admissionDropped != 0 || r.Started != 2 || r.Finished != 2 || r.RequestHash != watchNativeAdmissionHash(a.correlation) {
		return false
	}
	writes, reads := 0, 0
	for _, v := range r.Transactions[:r.Finished] {
		if !v.Frozen || !v.OwnedAtStart || v.RequestHash != r.RequestHash {
			return false
		}
		if v.Readonly {
			reads++
			if v.TxID != a.outcome.initialTx || v.ReturnCode != codes.OK || v.Flags & ^(admissionReadonlyUnknown|admissionAmbiguousCommit) != 0 {
				return false
			}
			continue
		}
		writes++
		if failed {
			if v != a.outcome.terminal || !nativeRegistrationTerminal(a) {
				return false
			}
		} else if v.ReturnCode != codes.OK || v.Flags & ^admissionAmbiguousCommit != 0 || v.TxID != a.outcome.freshTx || v.Callbacks == 0 || v.Callbacks != v.EndedCallbacks || v.Callbacks != a.outcome.freshCallback {
			return false
		}
	}
	return writes == 1 && reads == 1
}

func (f *watchNativeFixture) registrationOutcomeEligibility(failed *watchNativeRegistrationAttempt, e watchNativeRegistrationEvidence) error {
	if !nativeRegistrationTerminal(failed) || !nativeRegistrationCapture(failed, true) || failed.outcome.deadlines.Load() != 1 {
		return errors.New("registration terminal capture unavailable")
	}
	success, ok := watchNativeRegistrationSuccess(e.Failed, e.Attempts)
	if !ok {
		return errors.New("accepted exact registration unavailable")
	}
	state := f.registrationState()
	state.mu.Lock()
	attempts := append([]*watchNativeRegistrationAttempt(nil), state.attempts...)
	state.mu.Unlock()
	generation := failed.outcome.generationStart
	if generation == 0 {
		return errors.New("registration configuration unavailable")
	}
	accepted := false
	for _, a := range attempts {
		if a.runner != failed.runner || a.started.Before(failed.started) || a.started.After(success.Started) {
			continue
		}
		if a.owner != failed.owner || a.requestHash != failed.requestHash || a.scope != failed.scope || !sameWatchNativeCapabilities(a.capabilities, failed.capabilities) || !a.outcome.narrow || a.outcome.revision != failed.outcome.revision || a.outcome.sourceHash != failed.outcome.sourceHash || a.outcome.generationStart != generation || a.outcome.generationEnd != generation {
			return errors.New("registration chain identity or configuration changed")
		}
		if a.status == 200 {
			if !a.accepted || !a.forwarded || !nativeRegistrationCapture(a, false) {
				return errors.New("accepted registration lacks fresh final admission")
			}
			if a.started == success.Started && a.responseEnded == success.ResponseEnded {
				accepted = true
			}
		} else if !nativeRegistrationTerminal(a) || !nativeRegistrationCapture(a, true) {
			return errors.New("registration chain has unclassified failure")
		}
	}
	if !accepted || e.Runner.TelegramBotID != "" || e.Runner.TelegramBotUsername != "" {
		return errors.New("registration canonical identity unavailable")
	}
	process, ok := watchNativeRegistrationProcess(e.Failed, e.Processes)
	if !ok {
		return errors.New("registration process unavailable")
	}
	_, done, ok := watchNativeRegistrationCompletion(process, success.ResponseEnded)
	if !ok || !f.reconciliationConfig.stable(generation, failed.started, done.At) {
		return errors.New("registration configuration changed before acknowledgement")
	}
	return nil
}

func (q *watchNativeQuotaReader) terminal(err error) {
	if watchNativeAdmissionCode(err) != codes.DeadlineExceeded {
		return
	}
	trace := q.trace
	m := trace.db.metrics
	m.diagnosticMu.Lock()
	defer m.diagnosticMu.Unlock()
	if !q.done || trace.admission.Frozen || q.callback != uint32(trace.attempt) || !trace.registrationAuth || !trace.registrationAbsent || !trace.registrationCanonical {
		trace.admissionTaintLocked(admissionOrder)
		return
	}
	trace.admission.Terminal = watchNativeFailedOperation{Present: true, Callback: q.callback, Operation: 3, Role: 2, Code: codes.DeadlineExceeded, KeyHash: sha256.Sum256([]byte(nativeRegistrationParent(trace.registrationAttempt).String()))}
}

func nativeRegistrationSyntheticOutcome() (*watchNativeFixture, watchNativeRegistrationEvidence, *watchNativeRegistrationAttempt, *watchNativeRegistrationAttempt) {
	e := watchNativeRegistrationTestEvidence()
	makeAttempt := func(v watchNativeRegistrationEvent) *watchNativeRegistrationAttempt {
		a := &watchNativeRegistrationAttempt{runner: v.Runner, owner: v.Owner, requestHash: v.RequestHash, correlation: v.Correlation, scope: e.ExpectedScope, capabilities: append([]string(nil), e.ExpectedCapabilities...), started: v.Started, responseEnded: v.ResponseEnded, status: v.Status, accepted: v.Accepted, forwarded: v.Forwarded}
		a.outcome.narrow = true
		a.outcome.revision = 1
		a.outcome.sourceHash = "fixed-source"
		a.outcome.generationStart = 1
		a.outcome.generationEnd = 1
		a.outcome.initial = true
		a.outcome.initialTx = 1
		return a
	}
	failed, accepted := makeAttempt(e.Failed), makeAttempt(e.Attempts[1])
	failed.deadline.Store(2)
	failed.outcome.deadlines.Store(1)
	failed.outcome.terminal = watchNativeAdmissionTxObservation{RequestHash: watchNativeAdmissionHash(failed.correlation), TxID: 2, Frozen: true, OwnedAtStart: true, Begins: 3, Callbacks: 3, EndedCallbacks: 3, Commits: 2, AbortedCommits: 2, Stage: admissionCallbackFailed, ReturnCode: codes.DeadlineExceeded, Terminal: watchNativeFailedOperation{Present: true, Operation: 3, Role: 2, Callback: 3, Code: codes.DeadlineExceeded, KeyHash: sha256.Sum256([]byte(nativeRegistrationParent(failed).String()))}}
	failed.outcome.terminal.CallbackCodes[2] = codes.DeadlineExceeded
	for _, a := range []*watchNativeRegistrationAttempt{failed, accepted} {
		hash := watchNativeAdmissionHash(a.correlation)
		rw := watchNativeAdmissionTxObservation{RequestHash: hash, TxID: 2, Frozen: true, OwnedAtStart: true, Begins: 1, Callbacks: 1, EndedCallbacks: 1, Commits: 1, Stage: admissionAwaitBegin, Flags: admissionAmbiguousCommit}
		if a == failed {
			rw = a.outcome.terminal
		} else {
			a.outcome.freshTx = 2
			a.outcome.freshCallback = 1
		}
		a.admission.snapshot = watchNativeAdmissionRequestSnapshot{RequestHash: hash, Started: 2, Finished: 2, Closed: true}
		a.admission.snapshot.Transactions[0] = watchNativeAdmissionTxObservation{RequestHash: hash, TxID: 1, Readonly: true, Frozen: true, OwnedAtStart: true, Flags: admissionReadonlyUnknown}
		a.admission.snapshot.Transactions[1] = rw
	}
	f := &watchNativeFixture{registrations: &watchNativeRegistrations{attempts: []*watchNativeRegistrationAttempt{failed, accepted}}}
	f.reconciliationConfig.bump(e.Failed.Started.Add(-time.Second))
	return f, e, failed, accepted
}
func TestWatchNativeRegistrationOutcomeBindings(t *testing.T) {
	f, e, failed, _ := nativeRegistrationSyntheticOutcome()
	if err := f.registrationOutcomeEligibility(failed, e); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*watchNativeFixture, *watchNativeRegistrationEvidence, *watchNativeRegistrationAttempt, *watchNativeRegistrationAttempt){
		"wrong_body": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, a *watchNativeRegistrationAttempt) {
			a.requestHash = "other"
		},
		"wrong_issuer": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, a *watchNativeRegistrationAttempt) {
			a.owner = "other"
		},
		"scope": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, a *watchNativeRegistrationAttempt) {
			a.scope.Environment = "other"
		},
		"capabilities": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, a *watchNativeRegistrationAttempt) {
			a.capabilities = []string{"other"}
		},
		"telegram": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, a *watchNativeRegistrationAttempt) {
			a.outcome.narrow = false
		},
		"enrollment_revision": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, a *watchNativeRegistrationAttempt) {
			a.outcome.revision++
		},
		"source_configuration": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, a *watchNativeRegistrationAttempt) {
			a.outcome.sourceHash = "changed"
		},
		"missing_http_admission": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, a *watchNativeRegistrationAttempt) {
			a.outcome.initial = false
		},
		"stale_callback": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, a *watchNativeRegistrationAttempt) {
			a.outcome.freshCallback = 2
		},
		"missing_final_auth": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, a *watchNativeRegistrationAttempt) {
			a.outcome.freshTx = 0
		},
		"capture_drop": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, a *watchNativeRegistrationAttempt, _ *watchNativeRegistrationAttempt) {
			a.admission.snapshot.Transactions[1].Flags |= admissionDropped
		},
		"late": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, a *watchNativeRegistrationAttempt, _ *watchNativeRegistrationAttempt) {
			a.admission.snapshot.Flags |= admissionLate
		},
		"cross_request": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, a *watchNativeRegistrationAttempt, _ *watchNativeRegistrationAttempt) {
			a.admission.snapshot.RequestHash = [32]byte{}
		},
		"missing_row": func(_ *watchNativeFixture, e *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, _ *watchNativeRegistrationAttempt) {
			e.Runner.ID = ""
		},
		"other_process": func(_ *watchNativeFixture, e *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, _ *watchNativeRegistrationAttempt) {
			e.Processes = append(e.Processes, e.Processes[0])
		},
		"no_claim": func(_ *watchNativeFixture, e *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, _ *watchNativeRegistrationAttempt) {
			e.Processes[0].Entries = e.Processes[0].Entries[:2]
		},
		"bound": func(_ *watchNativeFixture, e *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, _ *watchNativeRegistrationAttempt) {
			e.Processes[0].Entries[3].At = e.Failed.Started.Add(51 * time.Second)
		},
		"inside_generation": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, a *watchNativeRegistrationAttempt, _ *watchNativeRegistrationAttempt) {
			a.outcome.generationEnd = 2
		},
		"between_generation": func(_ *watchNativeFixture, _ *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, a *watchNativeRegistrationAttempt) {
			a.outcome.generationStart = 2
			a.outcome.generationEnd = 2
		},
		"history_overlap": func(f *watchNativeFixture, e *watchNativeRegistrationEvidence, _ *watchNativeRegistrationAttempt, _ *watchNativeRegistrationAttempt) {
			f.reconciliationConfig.bump(e.Failed.Started.Add(time.Second))
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f, e, failed, a := nativeRegistrationSyntheticOutcome()
			mutate(f, &e, failed, a)
			err := f.registrationOutcomeEligibility(failed, e)
			if err == nil {
				_, err = watchNativeRegistrationProofFor(e)
			}
			if err == nil {
				t.Fatal("incomplete or contradictory registration outcome accepted")
			}
		})
	}
	f, e, failed, _ = nativeRegistrationSyntheticOutcome()
	f.reconciliationConfig.bump(e.Failed.Started.Add(time.Minute))
	if err := f.registrationOutcomeEligibility(failed, e); err != nil {
		t.Fatal("later configuration invalidated acknowledged history")
	}
}
func TestWatchNativeRegistrationOutcomeQueryRejections(t *testing.T) {
	a := &watchNativeRegistrationAttempt{runner: "runner", scope: watch.Scope{Namespace: "space", Project: "project", Environment: "uat"}}
	makeQuery := func(parent *record.Key, limit int, where bool, order bool, offset int) dal.Query {
		b := dal.From(dal.NewCollectionRef("dt_watch_runners", "", parent)).NewQuery().Limit(limit).Offset(offset)
		if where {
			b = b.Where(dal.WhereField("namespace", dal.Equal, "space"))
		}
		if order {
			b = b.OrderBy(dal.Ascending(dal.DocumentID()))
		}
		return b.SelectIntoRecord(func() record.Record {
			return record.NewRecordWithData(record.NewIncompleteKey("dt_watch_runners", reflect.String, parent), map[string]any{})
		})
	}
	for _, q := range []dal.Query{makeQuery(nil, 102, false, false, 0), makeQuery(record.NewKeyWithID("foreign", "parent"), 102, false, false, 0), makeQuery(nativeRegistrationParent(a), 101, false, false, 0), makeQuery(nativeRegistrationParent(a), 103, false, false, 0), makeQuery(nativeRegistrationParent(a), 102, true, false, 0), makeQuery(nativeRegistrationParent(a), 102, false, true, 0), makeQuery(nativeRegistrationParent(a), 102, false, false, 1)} {
		if nativeRegistrationQuery(q, a) {
			t.Fatal("foreign physical quota selector accepted")
		}
	}
}
func TestWatchNativeRegistrationOutcomeSourceRevocation(t *testing.T) {
	service, scope, grant, store, identity, _ := nativeCompletedSourceFixture(t)
	ctx := context.Background()
	if err := store.RegisterRunner(ctx, identity); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ChangeEnrollment(ctx, "alice", scope, facade4datatug.WatchEnrollmentMutation{ID: grant.Enrollment.ID, ExpectedRevision: grant.Enrollment.Revision}, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.ForRunner(ctx, grant.Token, scope); !errors.Is(err, watch.ErrForbidden) {
		t.Fatal("revoked initial registration admission accepted")
	}
	if err := store.RegisterRunner(ctx, identity); !errors.Is(err, watch.ErrForbidden) {
		t.Fatal("captured registration Store skipped fresh callback authorization")
	}
}

func TestWatchNativeRegistrationOutcomeActualReaderSeam(t *testing.T) {
	for _, prior := range []int{0, 2} {
		t.Run(fmt.Sprint(prior), func(t *testing.T) {
			a := &watchNativeRegistrationAttempt{runner: "runner", scope: watch.Scope{Namespace: "space", Project: "project", Environment: "uat"}, correlation: strings.Repeat("a", 64), status: 503}
			a.outcome.narrow = true
			a.outcome.revision = 1
			a.outcome.initial = true
			m := &watchNativeTxMetrics{sdkOwner: true}
			m.fixturePhase.Store(1)
			ctx := context.WithValue(context.Background(), watchNativeRegistrationContext{}, a)
			trace := newWatchNativeTxTrace(ctx, watchNativeObservedDB{t: t, metrics: m}, "readwrite")
			trace.registrationStore = true
			ctx = trace.sdkContext(ctx)
			p := &watchNativeSDKProvider{metrics: m, clock: time.Now}
			for range prior {
				admissionObservedBegin(p, trace, ctx)
				trace.endAttempt(nil)
				_, span := p.Tracer("cloud.google.com/go").Start(ctx, "cloud.google.com/go/firestore.Client.Commit")
				span.RecordError(status.Error(codes.Aborted, "fixed"))
				span.End()
			}
			admissionObservedBegin(p, trace, ctx)
			trace.registrationAuth = true
			trace.registrationCanonical = true
			trace.registrationAbsent = true
			calls := []string{}
			underlying := &nativeTraceContractReader{err: status.Error(codes.DeadlineExceeded, "fixed"), calls: &calls}
			q := &watchNativeQuotaReader{trace: trace, callback: uint32(trace.attempt)}
			if prior == 0 {
				a.outcome.control = &atomic.Bool{}
			}
			reader := watchNativeTraceReader{RecordsReader: underlying, trace: trace, table: "dt_watch_runners", quota: q}
			_, err := reader.Next()
			trace.endAttempt(err)
			trace.freezeAdmission(err)
			if !nativeRegistrationTerminal(a) || a.outcome.deadlines.Load() != 1 || trace.admission.Commits != uint32(prior) {
				t.Fatal("actual reader failure lost typed terminal or callback/SDK association")
			}
			if prior == 0 && (!a.outcome.injected.Load() || len(calls) != 0) {
				t.Fatal("precommit control did not inject at first Next before underlying RPC")
			}
			if prior == 2 && (a.outcome.injected.Load() || len(calls) != 1) {
				t.Fatal("natural adapter failure was relabeled as controlled")
			}
			_, _ = reader.Next()
			if a.admission.view().Flags&admissionOrder == 0 {
				t.Fatal("reused terminal reader escaped taint")
			}
		})
	}
}
func TestWatchNativeRegistrationOutcomeCaptureBudgets(t *testing.T) {
	for _, exhausted := range []bool{false, true} {
		a := &watchNativeRegistrationAttempt{correlation: strings.Repeat("a", 64)}
		a.outcome.narrow = true
		m := &watchNativeTxMetrics{sdkOwner: true, diagnosticBytes: watchNativeDiagnosticByteLimit, diagnosticEvents: watchNativeDiagnosticEventLimit}
		m.fixturePhase.Store(1)
		if exhausted {
			m.keyTraces = watchNativeKeyTraceLimit
		}
		trace := newWatchNativeTxTrace(context.WithValue(context.Background(), watchNativeRegistrationContext{}, a), watchNativeObservedDB{t: t, metrics: m}, "readwrite")
		if (trace.keyTrace == nil) != exhausted || m.keyTraces > watchNativeKeyTraceLimit || m.diagnosticBytes != watchNativeDiagnosticByteLimit || m.diagnosticEvents != watchNativeDiagnosticEventLimit {
			t.Fatal("registration capture confused output budget with actual slot availability")
		}
		if exhausted && trace.freezeAdmission(context.DeadlineExceeded).Flags&admissionMissing == 0 {
			t.Fatal("true capture exhaustion was not unavailable")
		}
	}
}

type nativeRegistrationProjectedQuery struct{ dal.StructuredQuery }

func (q nativeRegistrationProjectedQuery) Columns() []dal.Column { return []dal.Column{{}} }
func TestWatchNativeRegistrationOutcomeProjectionAndTerminalNegatives(t *testing.T) {
	a := &watchNativeRegistrationAttempt{runner: "runner", scope: watch.Scope{Namespace: "space", Project: "project", Environment: "uat"}}
	q := dal.From(dal.NewCollectionRef("dt_watch_runners", "", nativeRegistrationParent(a))).NewQuery().Limit(102).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithData(record.NewIncompleteKey("dt_watch_runners", reflect.String, nativeRegistrationParent(a)), map[string]any{})
	})
	if nativeRegistrationQuery(nativeRegistrationProjectedQuery{q.(dal.StructuredQuery)}, a) {
		t.Fatal("projected quota selector accepted")
	}
	for _, kind := range []string{"callback", "role", "selector", "return", "truncated", "foreign_request", "ambiguous_commit"} {
		t.Run(kind, func(t *testing.T) {
			_, _, a, _ := nativeRegistrationSyntheticOutcome()
			switch kind {
			case "callback":
				a.outcome.terminal.Terminal.Callback = 2
			case "role":
				a.outcome.terminal.Terminal.Role = 0
			case "selector":
				a.outcome.terminal.Terminal.KeyHash = [32]byte{}
			case "return":
				a.outcome.terminal.ReturnCode = codes.OK
			case "truncated":
				a.outcome.terminal.Flags |= admissionOverflow
			case "foreign_request":
				a.outcome.terminal.RequestHash = [32]byte{}
			case "ambiguous_commit":
				a.outcome.terminal.Flags |= admissionAmbiguousCommit
			}
			if nativeRegistrationTerminal(a) {
				t.Fatal("unsupported terminal evidence accepted")
			}
		})
	}
}
func TestWatchNativeRegistrationOutcomeBodyAndCredential(t *testing.T) {
	for _, tc := range []struct {
		body   string
		narrow bool
	}{{"{}", true}, {`{"telegramBotId":"bot"}`, false}, {`{"telegramBotUsername":"name"}`, false}, {`{"foreign":true}`, false}, {`{} {}`, false}} {
		f := &watchNativeFixture{}
		f.reconciliationConfig.bump(time.Now().Add(-time.Second))
		grant := facade4datatug.WatchRunnerEnrollment{ID: "runner", OwnerID: "bob", Revision: 1, Scope: watch.Scope{Namespace: "space", Project: "project", Environment: "uat"}}
		f.completionState().register("bob", "fixed-token", grant.ID, grant.Scope, nil, grant)
		request := httptest.NewRequest(http.MethodPost, "http://fixture/runner/register", strings.NewReader(tc.body))
		request.Header.Set("Authorization", "Bearer fixed-token")
		response := httptest.NewRecorder()
		f.observeRegistration(response, request, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"ok":true}`)) }))
		a := f.registrationState().attempts[0]
		if a.outcome.narrow != tc.narrow {
			t.Fatal("registration body/credential narrowness mismatch")
		}
		if nativeRegistrationCapture(a, false) {
			t.Fatal("similar HTTP success donated missing real SDK/ForRunner capture")
		}
	}
}
func TestWatchNativeRegistrationOutcomeScriptKinds(t *testing.T) {
	data, err := os.ReadFile("../scripts/check-watch-cloud-native.sh")
	if err != nil {
		t.Fatal(err)
	}
	code := strings.Split(strings.Split(string(data), "# REGISTRATION_KIND_VALIDATOR_BEGIN\n")[1], "# REGISTRATION_KIND_VALIDATOR_END")[0]
	for _, name := range []string{"valid", "missing_control", "wrong_kind", "old_credit", "wrong_commit_state", "missing_fresh", "old_control"} {
		t.Run(name, func(t *testing.T) {
			old := map[string]any{"correlation": "old", "proofKind": nativeRegistrationSDKKind, "registrationSDKControlCredit": 1, "finishRunControlCredit": 0}
			fresh := map[string]any{"correlation": "new", "proofKind": nativeRegistrationOutcomeKind, "registrationSDKControlCredit": 0, "finishRunControlCredit": 0, "failedCommitState": "unknown", "freshAdmission": true, "control": "precommit_quota_positive"}
			switch name {
			case "missing_control":
				fresh["control"] = "natural"
			case "wrong_kind":
				fresh["proofKind"] = "other"
			case "old_credit":
				fresh["registrationSDKControlCredit"] = 1
			case "wrong_commit_state":
				fresh["failedCommitState"] = "no_effects"
			case "missing_fresh":
				delete(fresh, "freshAdmission")
			case "old_control":
				old["control"] = "precommit_quota_positive"
			}
			body, _ := json.Marshal([]any{old, fresh})
			command := exec.Command("python3", "-c", "import json,sys\n"+code+"\nrequire_registration_kinds(json.load(sys.stdin))")
			command.Stdin = bytes.NewReader(body)
			if (command.Run() == nil) != (name == "valid") {
				t.Fatal("script kind/control accounting accepted contradiction or rejected valid synthetic schema")
			}
		})
	}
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
func TestWatchNativeRegistrationOutcomeLogSetFailsClosed(t *testing.T) {
	for _, kind := range []string{"oversized", "scanner", "unreadable"} {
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
